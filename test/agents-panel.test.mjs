// Acceptance test for the Agent fleets panel: AgentFleets.mount (polling, auth, errors) and its page wiring.
// Run from the repo root: node --test test/agents-panel.test.mjs
import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";

const src = readFileSync(new URL("../public/agent-fleets.js", import.meta.url), "utf8");
const html = readFileSync(new URL("../public/index.html", import.meta.url), "utf8");
const NOW = Date.now() / 1000;
const SNAP = { kind: "agent-fleets", hostname: "vivobook", generated_at: NOW, received: NOW, stale: false,
  fleets: [{ name: "phase3", available: true, counts: { running: 1 }, total_tasks: 1,
    tasks: [{ id: "t1", status: "running", revisions: 0, created: NOW, last_activity: NOW, summary: "x" }], live: [] }] };

function load() {
  const ctx = vm.createContext({ AbortController });
  vm.runInContext(src, ctx);
  assert.equal(typeof ctx.AgentFleets?.render, "function");
  assert.equal(typeof ctx.AgentFleets?.mount, "function", "AgentFleets.mount missing");
  return ctx.AgentFleets;
}
const flush = () => new Promise((r) => setTimeout(r, 0));
const settle = async () => { for (let i = 0; i < 10; i++) await flush(); };

function harness(replies, { token = "tok" } = {}) {
  const el = () => ({ hidden: true, innerHTML: "", textContent: "", replaceChildren() { this.innerHTML = ""; } });
  const h = { panel: el(), list: el(), status: el(), calls: [], ticks: [], cleared: 0 };
  h.fetch = async (url, init) => {
    h.calls.push({ url: String(url), init });
    const next = replies.length > 1 ? replies.shift() : replies[0];
    if (next instanceof Error) throw next;
    if (typeof next === "function") return next();
    return new Response(JSON.stringify(next.body), { status: next.status });
  };
  h.opts = { panel: h.panel, list: h.list, status: h.status, fetch: h.fetch, getToken: async () => token,
    setInterval: (fn, ms) => { h.ticks.push({ fn, ms }); return h.ticks.length; },
    clearInterval: () => { h.cleared++; }, intervalMs: 5000 };
  h.tick = async () => { h.ticks.at(-1).fn(); await settle(); };
  return h;
}

test("renders snapshots from /api/agents with the Clerk bearer token", async () => {
  const api = load();
  const h = harness([{ status: 200, body: { snapshots: [SNAP], now: NOW } }]);
  const ctl = api.mount(h.opts);
  await settle();
  assert.equal(h.panel.hidden, false);
  assert.equal(h.calls.length, 1);
  assert.equal(h.calls[0].url, "/api/agents");
  assert.equal(h.calls[0].init.headers.authorization, "Bearer tok");
  assert.equal(h.calls[0].init.cache, "no-store");
  assert.ok(h.list.innerHTML.includes('data-fleet="phase3"'), h.list.innerHTML);
  assert.ok(h.list.innerHTML.includes(api.render(SNAP, NOW).slice(0, 40)));
  assert.equal(h.status.textContent, "");
  assert.equal(h.ticks.length, 1);
  assert.equal(h.ticks[0].ms, 5000);
  await h.tick();
  assert.equal(h.calls.length, 2);
  ctl.stop();
});

test("no snapshots shows a short status", async () => {
  const h = harness([{ status: 200, body: { snapshots: [], now: NOW } }]);
  load().mount(h.opts);
  await settle();
  assert.equal(h.status.textContent, "No agent fleets reporting.");
  assert.equal(h.list.innerHTML, "");
});

test("403 says not allowed and stops polling", async () => {
  const h = harness([{ status: 403, body: { error: "Access denied" } }]);
  load().mount(h.opts);
  await settle();
  assert.match(h.status.textContent, /not allowed/i);
  assert.equal(h.list.innerHTML, "");
  assert.ok(h.cleared >= 1, "interval not cleared on 403");
  assert.equal(h.panel.hidden, false);
});

test("errors clear the list, say unavailable, and keep polling", async () => {
  for (const reply of [{ status: 401, body: {} }, { status: 502, body: {} }, new Error("offline"),
    { status: 200, body: { nope: 1 } }, () => new Response("not json", { status: 200 })]) {
    const h = harness([{ status: 200, body: { snapshots: [SNAP] } }, reply, { status: 200, body: { snapshots: [SNAP] } }]);
    load().mount(h.opts);
    await settle();
    assert.ok(h.list.innerHTML.includes("phase3"));
    await h.tick();
    assert.equal(h.status.textContent, "Agent fleets are unavailable.", String(reply));
    assert.equal(h.list.innerHTML, "");
    assert.equal(h.cleared, 0);
    await h.tick();
    assert.ok(h.list.innerHTML.includes("phase3"), "did not recover");
    assert.equal(h.status.textContent, "");
  }
});

test("missing token never calls the API", async () => {
  const h = harness([{ status: 200, body: { snapshots: [SNAP] } }], { token: null });
  load().mount(h.opts);
  await settle();
  assert.equal(h.calls.length, 0);
  assert.equal(h.status.textContent, "Agent fleets are unavailable.");
});

test("no overlapping requests", async () => {
  let release;
  const h = harness([() => new Promise((r) => { release = () => r(new Response(JSON.stringify({ snapshots: [SNAP] }), { status: 200 })); })]);
  load().mount(h.opts);
  await settle();
  await h.tick();
  await h.tick();
  assert.equal(h.calls.length, 1);
  release();
  await settle();
  assert.ok(h.list.innerHTML.includes("phase3"));
});

test("stop hides and clears the panel and ignores late replies", async () => {
  let release;
  const h = harness([() => new Promise((r) => { release = () => r(new Response(JSON.stringify({ snapshots: [SNAP] }), { status: 200 })); })]);
  const ctl = load().mount(h.opts);
  await settle();
  ctl.stop();
  assert.equal(h.panel.hidden, true);
  assert.equal(h.list.innerHTML, "");
  assert.equal(h.status.textContent, "");
  assert.ok(h.cleared >= 1);
  if (release) release();
  await settle();
  assert.equal(h.list.innerHTML, "");
  assert.equal(h.panel.hidden, true);
});

test("page wiring", () => {
  const section = /<section\b[^>]*\bid="agents-panel"[^>]*>/.exec(html);
  assert.ok(section, "no <section id=\"agents-panel\">");
  assert.match(section[0], /\bhidden\b/);
  assert.ok(html.includes('id="agents-list"') && html.includes('id="agents-status"'));
  assert.match(html, /<script src="\/agent-fleets\.js"><\/script>/);
  assert.match(html, /function syncAgentsPanel\(session\)/);
  assert.match(html, /syncAgentsPanel\(signedIn \? window\.Clerk\.session : null\)/);
  assert.match(html, /AgentFleets\??\.mount\(/);
  assert.match(html, /\.agent-log\s*\{[^}]*max-height[^}]*\}/);
  assert.match(html, /\.agent-log\s*\{[^}]*overflow[^}]*\}/);
  const a = html.indexOf("function fleetPercent("), b = html.indexOf("function syncFleetPanel(");
  assert.ok(a > 0 && b > a && !html.slice(a, b).includes("Agent"), "agent code must not go inside the fleet helper block");
});
