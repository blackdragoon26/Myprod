// Acceptance test for the compact overview: short task lists, collapsed old fleets, one card and one name per machine.
// Run from the repo root: node --test test/compact-overview.test.mjs
import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";

const read = (name) => readFileSync(new URL(`../public/${name}`, import.meta.url), "utf8");
const html = read("index.html");
const NOW = 1_000_000;
const rows = (out) => [...out.matchAll(/<tr data-task="([^"]*)"/g)].map((m) => m[1]);

function fleets() {
  const ctx = vm.createContext({ AbortController });
  vm.runInContext(read("agent-fleets.js"), ctx);
  return ctx.AgentFleets;
}
// Oldest first, so the renderer has to sort.
const snap = (name, count, total = count) => ({ hostname: "h", generated_at: NOW, fleets: [{ name, counts: { ready: count }, total_tasks: total,
  tasks: Array.from({ length: count }, (_, i) => ({ id: `t${i}`, status: "ready", revisions: 0, last_activity: NOW - 1000 + i })) }] });

function extract(name) {
  const start = html.indexOf(`function ${name}(`);
  assert.ok(start >= 0, `missing function ${name}`);
  let depth = 0;
  for (let i = html.indexOf(") {", start) + 2; i < html.length; i++) {
    if (html[i] === "{") depth++;
    if (html[i] === "}" && --depth === 0) return html.slice(start, i + 1);
  }
  throw new Error(`unbalanced function ${name}`);
}

test("shows the five newest tasks and offers the rest", () => {
  const out = fleets().render(snap("shared", 12), NOW);
  assert.deepEqual(rows(out), ["t11", "t10", "t9", "t8", "t7"]);
  assert.match(out, /Latest 5 of 12 tasks/);
  assert.match(out, />Show all<\/button>/);
  assert.equal(rows(fleets().render(snap("shared", 12), NOW, { all: { "h/shared": true } })).length, 12);
});

test("does not promise all tasks when the snapshot is capped", () => {
  const out = fleets().render(snap("shared", 50, 158), NOW);
  assert.match(out, /Latest 5 of 158 tasks/);
  assert.match(out, />Show latest 50<\/button>/);
});

test("five tasks or fewer need no button", () => {
  assert.ok(!fleets().render(snap("shared", 5), NOW).includes("data-fleet-all"));
});

test("only the finished phase fleets start collapsed, with counts still visible", () => {
  for (const [name, open] of [["shared", true], ["phase2", false], ["phase3", false]]) {
    const out = fleets().render(snap(name, 1), NOW);
    assert.equal(out.includes('<details class="card" open>'), open, name);
    assert.match(out, /<summary[\s\S]*data-count="ready"[\s\S]*<\/summary>/);
  }
});

test("toggles survive the next poll", async () => {
  let click, tick;
  const list = { innerHTML: "", addEventListener: (_, fn) => { click = fn; }, removeEventListener() {} };
  const settle = () => new Promise((r) => setTimeout(r, 5));
  fleets().mount({ panel: {}, list, status: { textContent: "" }, getToken: async () => "t",
    fetch: async () => new Response(JSON.stringify({ now: NOW, snapshots: [snap("phase2", 8)] })),
    setInterval: (fn) => { tick = fn; return 1; }, clearInterval() {} });
  await settle();
  const target = (control) => ({ target: { closest: () => control } });
  click(target({ dataset: { fleetOpen: "h/phase2" }, parentElement: { open: false } }));
  click(target({ dataset: { fleetAll: "h/phase2" }, getAttribute: () => "false" }));
  tick();
  await settle();
  assert.ok(list.innerHTML.includes('<details class="card" open>'));
  assert.equal(rows(list.innerHTML).length, 8);
});

test("every alias maps to the pool's machine name, including graph runners", () => {
  const aliases = /const HOST_ALIASES = [^\n]+/.exec(html)[0];
  const ctx = vm.createContext({});
  vm.runInContext(`${aliases}\n${extract("canonicalHost")}\n${extract("canonicalRunners")}`, ctx);
  const name = (value) => ctx.canonicalHost(value);
  assert.equal(name("openclaw-server"), "oracle-worker-1");
  assert.equal(name("worker1"), "oracle-worker-1");
  assert.equal(name("main-vnic"), "oracle-main");
  assert.equal(name("vivobook"), "vivobook");
  assert.equal(name("constructor"), "constructor");
  assert.equal(name(undefined), undefined);
  const out = ctx.canonicalRunners({ runners: [{ runner: "worker1" }, null], live: [{ runner: "worker1" }],
    tasks: [{ worker_runner: "worker1", reviewer_runner: "vivobook" }] });
  assert.equal(JSON.stringify(out), JSON.stringify({ runners: [{ runner: "oracle-worker-1" }, null],
    live: [{ runner: "oracle-worker-1" }], tasks: [{ worker_runner: "oracle-worker-1", reviewer_runner: "vivobook" }] }));
  assert.doesNotThrow(() => ctx.canonicalRunners(null));
});

test("the graph no longer repeats machine load but still flags stale hosts", () => {
  const ctx = vm.createContext({});
  vm.runInContext(read("agent-graph.js"), ctx);
  const out = ctx.AgentGraph.render({ generated_at: NOW, fleets: [{ runners: [{ runner: "vivobook", online: true, providers: ["vibe"] }] }] },
    { nodes: [{ hostname: "vivobook", arch: "x86_64", cpu_total: 32, mem_used: 3e9, mem_total: 6e9, stale: true }] }, NOW);
  assert.ok(!/CPU|RAM/.test(out), out);
  assert.ok(out.includes(">stale<"), out);
});

test("the separate Nodes section is gone and its link opens the pool", () => {
  assert.ok(!html.includes('id="nodes"') && !html.includes('href="#nodes"'));
  assert.match(html, /href="#resources"[^>]*title="Nodes"/);
});
