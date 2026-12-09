// Acceptance test: CostGuard and AgentGraph page wiring and AgentFleets.mount onSnapshot hook.
// Run from repo root: node --test test/panels-wire.test.mjs
import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";

const html = readFileSync(new URL("../public/index.html", import.meta.url), "utf8");
const fleetsSrc = readFileSync(new URL("../public/agent-fleets.js", import.meta.url), "utf8");
const costGuardSrc = readFileSync(new URL("../public/cost-guard.js", import.meta.url), "utf8");
const agentGraphSrc = readFileSync(new URL("../public/agent-graph.js", import.meta.url), "utf8");

test("index.html includes cost-guard and agent-graph containers and scripts", () => {
  assert.ok(html.includes('id="cost-guard-panel"'));
  assert.ok(html.includes('id="cost-guard-list"'));
  assert.ok(html.includes('id="agent-graph"'));
  assert.ok(html.includes('<script src="/cost-guard.js"></script>'));
  assert.ok(html.includes('<script src="/agent-graph.js"></script>'));
  assert.ok(html.includes("globalThis.CostGuard?.render"));
  assert.ok(html.includes("globalThis.AgentGraph?.render"));
});

test("both renderer assets exist, expose globals, and escape XSS payloads before innerHTML", () => {
  const ctx = vm.createContext({});
  vm.runInContext(costGuardSrc, ctx);
  vm.runInContext(agentGraphSrc, ctx);
  assert.equal(typeof ctx.CostGuard?.render, "function");
  assert.equal(typeof ctx.AgentGraph?.render, "function");

  const xss = '<img src=x onerror=alert(1)>';
  const cgOut = ctx.CostGuard.render({
    now: 1796827500,
    nodes: [{
      hostname: "openclaw-server",
      cost_guard: {
        month: xss, ocpu_count: 4, ram_gb: 24, disk_gb: 100,
        uptime_hours_month: 10, egress_bytes_month: 1000, egress_iface: xss,
      },
    }],
  }, 1796827500);
  assert.ok(!cgOut.includes("<img"), "CostGuard must escape raw HTML");

  const agOut = ctx.AgentGraph.render({
    generated_at: 1796827500,
    fleets: [{
      name: xss,
      host: xss,
      available: true,
      counts: { running: 1 },
      runners: [{ runner: xss, providers: ["vibe"], task_id: xss }],
      tasks: [{ id: xss, status: "running", worker_runner: xss, worker_provider: "vibe" }],
      live: [],
    }],
  }, null, 1796827500);
  assert.ok(!agOut.includes("<img"), "AgentGraph must escape raw HTML");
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
