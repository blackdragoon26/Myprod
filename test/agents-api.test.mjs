// Behavioral acceptance test for api/agents.js (Clerk session + user allowlist + collector token)
// and for api/fleet.js staying unchanged in behavior.
// Run from the repo root: node --test test/agents-api.test.mjs
import { test, beforeEach } from "node:test";
import assert from "node:assert/strict";
import { generateKeyPairSync, sign } from "node:crypto";
import { readFileSync } from "node:fs";

const FRONTEND = "clerk.example.test";
const ISSUER = `https://${FRONTEND}`;
const COLLECTOR = "https://collector.example.test";
const FLEET_TOKEN = "fleet-tok-91ab";
const KID = "kid-1";
const { privateKey, publicKey } = generateKeyPairSync("rsa", { modulusLength: 2048 });
const other = generateKeyPairSync("rsa", { modulusLength: 2048 });
const jwk = { ...publicKey.export({ format: "jwk" }), kid: KID, alg: "RS256", use: "sig" };

const agents = (await import(new URL("../api/agents.js", import.meta.url))).default;
const fleet = (await import(new URL("../api/fleet.js", import.meta.url))).default;

const b64 = (v) => Buffer.from(JSON.stringify(v)).toString("base64url");
function jwt(overrides = {}, key = privateKey) {
  const now = Math.floor(Date.now() / 1000);
  const header = b64({ alg: "RS256", kid: KID, typ: "JWT" });
  const payload = b64({ iss: ISSUER, azp: "https://control.sankalpjha.dev", sub: "user_me", sid: "sess_1",
    exp: now + 300, nbf: now - 10, iat: now - 10, ...overrides });
  return `${header}.${payload}.${sign("RSA-SHA256", Buffer.from(`${header}.${payload}`), key).toString("base64url")}`;
}

let collectorCalls, collectorReply;
globalThis.fetch = async (input, init = {}) => {
  const url = new URL(String(input));
  if (url.href === `${ISSUER}/.well-known/jwks.json`) {
    return new Response(JSON.stringify({ keys: [jwk] }), { status: 200, headers: { "content-type": "application/json" } });
  }
  if (url.origin === COLLECTOR) {
    collectorCalls.push({ url, init });
    const { status, body } = collectorReply(url);
    return new Response(JSON.stringify(body), { status, headers: { "content-type": "application/json" } });
  }
  throw new Error(`unexpected fetch ${url.href}`);
};

function call(handler, { method = "GET", auth } = {}) {
  const res = { statusCode: 0, headers: {}, body: undefined };
  res.status = (code) => { res.statusCode = code; return res; };
  res.json = (body) => { res.body = body; return res; };
  res.send = (body) => { res.body = body; return res; };
  res.end = (body) => { if (body !== undefined) res.body = body; return res; };
  res.setHeader = (k, v) => { res.headers[k.toLowerCase()] = v; return res; };
  const req = { method, headers: auth ? { authorization: auth } : {}, url: "/api/x", query: {} };
  return Promise.resolve(handler(req, res)).then(() => res);
}
const bearer = (t = jwt()) => `Bearer ${t}`;
const AGENTS_BODY = { snapshots: [{ kind: "agent-fleets", hostname: "vivobook", fleets: [] }], now: 1 };
const NODES_BODY = { nodes: [{ hostname: "vivobook", cpu_total: 1 }], now: 1 };

beforeEach(() => {
  collectorCalls = [];
  collectorReply = (url) => ({ status: 200, body: url.pathname === "/api/agents" ? AGENTS_BODY : NODES_BODY });
  process.env.NEXT_PUBLIC_CLERK_PUBLISHABLE_KEY = `pk_test_${Buffer.from(`${FRONTEND}$`).toString("base64url")}`;
  process.env.FLEET_COLLECTOR_URL = COLLECTOR;
  process.env.FLEET_TOKEN = FLEET_TOKEN;
  process.env.FLEET_ALLOWED_USER_IDS = "user_other, user_me";
  delete process.env.VERCEL_URL;
  delete process.env.VERCEL_BRANCH_URL;
});

test("allowed user gets the collector's agent snapshot, fetched with the collector token", async () => {
  const res = await call(agents, { auth: bearer() });
  assert.equal(res.statusCode, 200, JSON.stringify(res.body));
  assert.deepEqual(res.body, AGENTS_BODY);
  assert.equal(res.headers["cache-control"], "no-store");
  assert.equal(collectorCalls.length, 1);
  const { url, init } = collectorCalls[0];
  assert.equal(url.pathname, "/api/agents");
  assert.equal(url.searchParams.get("token"), FLEET_TOKEN);
  assert.equal(init.redirect, "error");
});

test("no or bad Clerk session is 401 and never reaches the collector", async () => {
  for (const auth of [undefined, "Bearer nope", bearer(jwt({ exp: Math.floor(Date.now() / 1000) - 5 })),
    bearer(jwt({}, other.privateKey)), bearer(jwt({ iss: "https://evil.example" })), bearer(jwt({ azp: "https://evil.example" }))]) {
    const res = await call(agents, { auth });
    assert.equal(res.statusCode, 401, `${auth}: ${JSON.stringify(res.body)}`);
  }
  assert.equal(collectorCalls.length, 0);
});

test("missing, empty or non-matching allowlist denies everyone with 403", async () => {
  for (const value of [undefined, "", "  ", " , ,", "user_other", "user_me_not", "USER_ME"]) {
    if (value === undefined) delete process.env.FLEET_ALLOWED_USER_IDS;
    else process.env.FLEET_ALLOWED_USER_IDS = value;
    const res = await call(agents, { auth: bearer() });
    assert.equal(res.statusCode, 403, `allowlist ${JSON.stringify(value)}`);
  }
  assert.equal(collectorCalls.length, 0);
  process.env.FLEET_ALLOWED_USER_IDS = "user_me";
  assert.equal((await call(agents, { auth: bearer() })).statusCode, 200);
});

test("only GET", async () => {
  const res = await call(agents, { method: "POST", auth: bearer() });
  assert.equal(res.statusCode, 405);
  assert.equal(res.headers.allow, "GET");
  assert.equal(collectorCalls.length, 0);
});

test("collector configuration problems are 503", async () => {
  for (const [k, v] of [["FLEET_TOKEN", ""], ["FLEET_COLLECTOR_URL", ""], ["FLEET_COLLECTOR_URL", "http://collector.example.test"]]) {
    const saved = process.env[k];
    process.env[k] = v;
    const res = await call(agents, { auth: bearer() });
    assert.equal(res.statusCode, 503, `${k}=${v}`);
    process.env[k] = saved;
  }
  assert.equal(collectorCalls.length, 0);
});

test("collector failures and credential leaks are 502 without the token", async () => {
  collectorReply = () => ({ status: 500, body: { error: "x" } });
  assert.equal((await call(agents, { auth: bearer() })).statusCode, 502);
  collectorReply = () => ({ status: 401, body: { error: "unauthorized" } });
  assert.equal((await call(agents, { auth: bearer() })).statusCode, 502);
  collectorReply = () => ({ status: 200, body: { snapshots: [{ lines: [`leak ${FLEET_TOKEN}`] }] } });
  const res = await call(agents, { auth: bearer() });
  assert.equal(res.statusCode, 502);
  assert.ok(!JSON.stringify(res.body ?? "").includes(FLEET_TOKEN));
});

test("api/fleet.js behaves as before: any valid session, /api/nodes, no allowlist", async () => {
  delete process.env.FLEET_ALLOWED_USER_IDS;
  assert.equal((await call(fleet)).statusCode, 401);
  const res = await call(fleet, { auth: bearer(jwt({ sub: "user_someone_else" })) });
  assert.equal(res.statusCode, 200, JSON.stringify(res.body));
  assert.deepEqual(res.body, NODES_BODY);
  assert.equal(collectorCalls.at(-1).url.pathname, "/api/nodes");
  assert.equal(collectorCalls.at(-1).url.searchParams.get("token"), FLEET_TOKEN);
});

test("Clerk verification lives in one shared module", () => {
  for (const f of ["../api/agents.js", "../api/fleet.js"]) {
    const src = readFileSync(new URL(f, import.meta.url), "utf8");
    assert.ok(!src.includes("jwks.json"), `${f} still has its own JWKS code`);
    assert.ok(src.includes("./_lib/"), `${f} does not import from api/_lib/`);
  }
});
