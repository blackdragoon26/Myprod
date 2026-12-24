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

test("every fleet starts open, with counts in its summary", () => {
  const out = fleets().render(snap("any-name", 1), NOW);
  assert.ok(out.includes('<details class="card" open>'));
  assert.match(out, /<summary[\s\S]*data-count="ready"[\s\S]*<\/summary>/);
});

test("toggles survive the next poll", async () => {
  let click, tick;
  const list = { innerHTML: "", addEventListener: (type, fn) => { if (type === "click") click = fn; }, removeEventListener() {} };
  const settle = () => new Promise((r) => setTimeout(r, 5));
  fleets().mount({ panel: {}, list, status: { textContent: "" }, getToken: async () => "t",
    fetch: async () => new Response(JSON.stringify({ now: NOW, snapshots: [snap("queue", 8), { hostname: "silent", fleets: [] }] })),
    setInterval: (fn) => { tick = fn; return 1; }, clearInterval() {} });
  await settle();
  const target = (control) => ({ target: { closest: () => control } });
  click(target({ dataset: { fleetOpen: "h/queue" }, parentElement: { open: true } }));
  click(target({ dataset: { fleetAll: "h/queue" }, getAttribute: () => "false" }));
  tick();
  await settle();
  assert.ok(!list.innerHTML.includes('<details class="card" open>'));
  assert.equal(rows(list.innerHTML).length, 8);
  assert.ok(!list.innerHTML.includes("silent"), "a machine with no fleets has no heading");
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

// ---------- The page's own pool and host code, driven through /api/fleet ----------
const GiB = 1024 ** 3;
const host = (hostname, extra = {}) => ({ hostname, os: "Linux", cpu_total: 42, cpu_cores: [42], mem_used: 6 * GiB, mem_total: 24 * GiB,
  disk_used: 50 * GiB, disk_total: 200 * GiB, uptime: 90061, stale: false, last_seen: 100, ...extra });
const telemetry = (name) => ({ name, status: "ready", cpuUsedPercent: 1, memoryUsedBytes: GiB, memoryTotalBytes: 2 * GiB, diskUsedBytes: GiB, diskTotalBytes: 4 * GiB });
const settle = () => new Promise((r) => setTimeout(r, 5));
const between = (from, to) => {
  const a = html.indexOf(from), b = html.indexOf(to);
  assert.ok(a > 0 && b > a, `missing block ${from}`);
  return html.slice(a, b);
};

function page({ connected = true, checked = true } = {}) {
  const el = (extra = {}) => ({ hidden: true, innerHTML: "", textContent: "", dataset: {}, addEventListener() {}, contains: () => false, focus() {}, ...extra });
  const listeners = {};
  const byId = { "agent-graph": el(), "agent-jobs": el({ querySelectorAll: () => [] }), "pool-view-toggle": el() };
  const ctx = vm.createContext({ AbortController, performance: { now: () => 100 }, replies: [], graph: [], costs: [],
    document: { activeElement: null, getElementById: (id) => byId[id] ??= el() },
    resourceGrid: el({ slots: [], querySelectorAll(q) { return q === "[data-host-slot]" ? this.slots : []; }, addEventListener: (type, fn) => { listeners[type] = fn; } }),
    fleetPanel: el(), fleetNodes: el(), fleetStatus: el(), fleetTitle: el(),
    window: { Clerk: { session: { getToken: async () => "t" } } }, setInterval: (fn) => { ctx.tick = fn; return 1; }, clearInterval() {},
    fetch: async () => { const next = ctx.replies.shift(); return next ? { ok: true, json: async () => ({ now: 100, nodes: next }) } : { ok: false }; } });
  vm.runInContext(`
    let latestConfig = { Nodes: [{ Name: "oracle-main", Role: "control-plane", Provider: "oracle", PublicIP: "1.2.3.4", OverlayIP: "10.0.0.1" },
      { Name: "oracle-worker-1", Provider: "oracle", PublicIP: "1.2.3.5", OverlayIP: "10.0.0.2" }], Apps: [] };
    let latestState = { Nodes: { "oracle-main": { Joined: true }, "oracle-worker-1": { Joined: true, Frozen: true } } };
    let latestResources = ${JSON.stringify(["oracle-main", "oracle-worker-1", "cachyos-compute"].map(telemetry))};
    let latestCompute = null, resourceChartExpanded = true, agentConnected = ${connected}, poolChecked = ${checked};
    let latestFleetData = null, latestHosts = [], hostsState = "signed-out", latestAgentsData = null, fleetPoller;
    globalThis.AgentGraph = { render: (a) => { graph.push(a); return ""; } };
    function renderCostGuard(data) { costs.push(data); }
    ${extract("escapeHTML")}
    ${between("function pill(", "function markUpdated(")}
    ${between("function canonicalRunners(", "const agentsPanel = ")}
  `, ctx);
  const run = (code) => vm.runInContext(code, ctx);
  return { ctx, run, listeners,
    card: (name) => run(`poolNodeCard(poolNodes().find((node) => node.name === ${JSON.stringify(name)}))`),
    async poll(...replies) {
      ctx.replies.push(...replies);
      if (!run("fleetPoller")) run(`syncFleetPanel({ id: "s" })`); else ctx.tick();
      await settle();
    } };
}
const others = (p) => [...p.ctx.fleetNodes.innerHTML.matchAll(/<h3>([^<]*)<\/h3>/g)].map((m) => m[1]);
const ALL = [host("openclaw-server"), host("main-vnic"), host("vivobook", { cpu_total: 77 })];

test("Oracle cards show live host load, reported under any alias", async () => {
  const p = page();
  await p.poll(ALL);
  for (const name of ["oracle-worker-1", "oracle-main"]) assert.match(p.card(name), /CPU · 42\.0%[\s\S]*Memory · 25\.0%/);
  assert.match(p.run("poolTotals(poolNodes())"), /12\.\d GiB|13\.0 GiB/);
  // The open page updates in place on the next poll.
  const slot = (hostSlot, machine) => ({ dataset: { hostSlot, machine }, innerHTML: "" });
  const slots = p.ctx.resourceGrid.slots = [slot("metrics", "oracle-main"), slot("totals")];
  await p.poll([host("oracle-main", { cpu_total: 91 })]);
  assert.match(slots[0].innerHTML, /CPU · 91\.0%/);
  assert.match(slots[1].innerHTML, /CPU average/);
});

test("the vivobook card keeps the guest VM and the laptop apart", async () => {
  const p = page();
  await p.poll(ALL);
  const card = p.card("cachyos-compute");
  assert.match(card, /<h4>Whole laptop<\/h4>[\s\S]*CPU · 77\.0%[\s\S]*Memory · 25\.0%[\s\S]*<h4>Compute VM[^<]*<\/h4>[\s\S]*CPU · 1\.0%[\s\S]*Memory · 50\.0%/);
  assert.match(card, /Laptop details/);
});

test("details hold uptime, cores and network, and stay open when remembered", async () => {
  const p = page();
  await p.poll(ALL);
  const card = p.card("oracle-worker-1");
  for (const part of ["1d 1h 1m", "Core 1", "1.2.3.5", "10.0.0.2", "frozen", 'aria-label="Details for oracle-worker-1"']) assert.ok(card.includes(part), part);
  assert.ok(!card.includes('<details class="machine-details" open>'));
  const summary = { dataset: { machine: "oracle-worker-1" }, parentElement: { open: false } };
  p.listeners.click({ target: { closest: () => summary } });
  assert.ok(p.card("oracle-worker-1").includes('<details class="machine-details" open>'));
  p.listeners.toggle({ target: { open: false, querySelector: () => summary } });
  assert.ok(!p.card("oracle-worker-1").includes('<details class="machine-details" open>'));
});

test("hosts on a live card are not repeated; others are", async () => {
  const p = page();
  await p.poll([...ALL, host("mac")]);
  assert.deepEqual(others(p), ["mac"]);
  assert.equal(p.ctx.fleetPanel.hidden, false);
  await p.poll(ALL);
  assert.equal(p.ctx.fleetPanel.hidden, true);
});

test("a saved pool copy never hides live hosts", async () => {
  const p = page({ connected: false });
  await p.poll(ALL);
  assert.deepEqual(others(p), ["oracle-worker-1", "oracle-main", "vivobook"]);
  assert.equal(p.ctx.fleetPanel.hidden, false);
  assert.equal(p.ctx.fleetTitle.textContent, "Live machines");
});

test("page load waits for the pool instead of flashing every host", async () => {
  const p = page({ connected: false, checked: false });
  await p.poll(ALL);
  assert.deepEqual(others(p), []);
  p.ctx.performance.now = () => 6000;
  await p.poll(ALL);
  assert.equal(others(p).length, 3);
});

test("stale hosts are flagged on the card header and in the combined view", async () => {
  const p = page();
  await p.poll([host("openclaw-server", { stale: true }), host("main-vnic"), host("vivobook", { stale: true })]);
  const head = (name) => p.card(name).split("backend-reservations")[0];
  assert.match(head("oracle-worker-1"), />Stale</);
  assert.match(head("oracle-worker-1"), /CPU · 1\.0%/, "stale host numbers must not replace pool telemetry");
  assert.ok(!head("oracle-main").includes("Stale"));
  assert.match(head("cachyos-compute"), />Laptop stale</);
  p.run("resourceChartExpanded = false; renderResources()");
  assert.equal(p.ctx.resourceGrid.innerHTML.match(/stale</gi).length, 2);
});

test("missing metrics say why", async () => {
  const p = page();
  assert.match(p.card("cachyos-compute"), /Sign in to load live metrics/);
  p.ctx.replies.push(ALL);
  p.run(`syncFleetPanel({ id: "s" })`);
  assert.match(p.card("cachyos-compute"), /Loading live metrics/);
  await settle();
  await p.poll();
  assert.match(p.card("cachyos-compute"), /Live metrics are unavailable/);
  assert.equal(p.ctx.fleetStatus.textContent, "Machine metrics are unavailable.");
  assert.equal(p.ctx.fleetPanel.hidden, false);
  await p.poll([host("main-vnic")]);
  assert.match(p.card("cachyos-compute"), /Laptop is not reporting/);
  p.run("syncFleetPanel(null)");
  assert.equal(p.ctx.fleetPanel.hidden, true);
});

test("a leftover report under an old name neither wins nor counts twice", async () => {
  for (const order of [(x) => x, (x) => x.reverse()]) {
    const p = page();
    await p.poll(order([host("main-vnic", { stale: true, last_seen: 5, cpu_total: 3 }), host("oracle-main"),
      host("openclaw-server", { last_seen: 50, cpu_total: 3 }), host("oracle-worker-1", { last_seen: 90 })]));
    assert.match(p.card("oracle-main"), /CPU · 42\.0%/);
    assert.match(p.card("oracle-worker-1"), /CPU · 42\.0%/);
    assert.deepEqual([...p.ctx.costs.at(-1).nodes.map((n) => n.hostname)].sort(), ["oracle-main", "oracle-worker-1"]);
  }
});

test("the graph gets pool names, and an offline leftover does not hide a live runner", () => {
  const p = page();
  p.ctx.agents = { now: 100, snapshots: [{ hostname: "openclaw-server", fleets: [{ name: "shared",
    runners: [{ runner: "oracle-worker-1", online: true }, { runner: "worker1", online: false }, { runner: "vivobook", online: false }], tasks: [], live: [] }] }] };
  p.run("renderAgentGraph(agents, null)");
  const fleet = p.ctx.graph[0].fleets[0];
  assert.equal(fleet.host, "oracle-worker-1");
  assert.equal(JSON.stringify(fleet.runners), JSON.stringify([{ runner: "oracle-worker-1", online: true }, { runner: "vivobook", online: false }]));
});

test("the page hands the agent list its host names", () => {
  assert.match(html, /hostName: \(name\) => canonicalHost\(name\)/);
});

test("cores are drawn as rings that stay readable, bounded and safe", () => {
  const p = page();
  const facts = (extra) => p.run(`hostFacts(${JSON.stringify(host("x", { cpu_count: 8, arch: "x86_64", ...extra }))})`);
  const out = facts({ cpu_cores: [12.5, 80, 95, 250, null, '"><img>'] });
  assert.deepEqual([...out.matchAll(/--core:([^"]*)"/g)].map((m) => m[1]), ["12.5%", "80%", "95%", "100%", "0%", "0%"]);
  assert.deepEqual([...out.matchAll(/class="core-ring([^"]*)"/g)].map((m) => m[1].trim()), ["", "warn", "bad", "bad", "", ""]);
  assert.match(out, /sr-only">Core 1 · 12\.5%</);
  assert.match(out, /sr-only">Core 5 · Unavailable</);
  assert.ok(!out.includes("<img"));
  assert.match(out, /8 cores · x86_64/);
  assert.match(out, /24\.0 GiB/);
});
