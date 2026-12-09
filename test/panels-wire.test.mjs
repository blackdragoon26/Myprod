// Acceptance test: CostGuard and AgentGraph page wiring and AgentFleets.mount onSnapshot hook.
// Run from repo root: node --test test/panels-wire.test.mjs
import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";

const html = readFileSync(new URL("../public/index.html", import.meta.url), "utf8");
const fleetsSrc = readFileSync(new URL("../public/agent-fleets.js", import.meta.url), "utf8");

test("index.html includes cost-guard and agent-graph containers and scripts", () => {
  assert.ok(html.includes('id="cost-guard-panel"'));
  assert.ok(html.includes('id="cost-guard-list"'));
  assert.ok(html.includes('id="agent-graph"'));
  assert.ok(html.includes('<script src="/cost-guard.js"></script>'));
  assert.ok(html.includes('<script src="/agent-graph.js"></script>'));
  assert.ok(html.includes("globalThis.CostGuard?.render"));
  assert.ok(html.includes("globalThis.AgentGraph?.render"));
});

test("AgentFleets.mount invokes onSnapshot with live data and null on stop", async () => {
  const ctx = vm.createContext({ AbortController });
  vm.runInContext(fleetsSrc, ctx);
  const seen = [];
  const el = () => ({ hidden: true, innerHTML: "", textContent: "" });
  const payload = {
    now: 1000,
    snapshots: [{
      kind: "agent-fleets",
      hostname: "vivobook",
      generated_at: 998,
      fleets: [{ name: "shared", available: true, counts: { running: 1 }, tasks: [], live: [] }],
    }],
  };
  let resolveFetch;
  const fetchDone = new Promise((r) => { resolveFetch = r; });
  const handle = ctx.AgentFleets.mount({
    panel: el(),
    list: el(),
    status: el(),
    getToken: async () => "tok",
    fetch: async () => {
      resolveFetch();
      return { ok: true, status: 200, json: async () => payload };
    },
    setInterval: () => 1,
    clearInterval: () => {},
    onSnapshot: (d) => seen.push(d),
  });
  await fetchDone;
  await new Promise((r) => setTimeout(r, 20));
  assert.equal(seen.length, 1);
  assert.deepEqual(seen[0], payload);
  handle.stop();
  assert.equal(seen[seen.length - 1], null);
});
