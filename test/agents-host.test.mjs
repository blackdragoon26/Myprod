// Acceptance test: each Agent fleets snapshot shows which host reported it.
// Run from the repo root: node --test test/agents-host.test.mjs
import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";

const src = readFileSync(new URL("../public/agent-fleets.js", import.meta.url), "utf8");
const NOW = 1_000_000;

function load() {
  const ctx = vm.createContext({});
  vm.runInContext(src, ctx);
  assert.equal(typeof ctx.AgentFleets?.render, "function", "globalThis.AgentFleets.render missing");
  return ctx.AgentFleets;
}
const snap = (hostname, extra = {}) => ({
  kind: "agent-fleets", hostname, generated_at: NOW - 5,
  fleets: [{ name: "phase2", available: true, counts: { running: 1 }, total_tasks: 1,
    tasks: [{ id: "t1", status: "running", revisions: 0, created: NOW - 50, last_activity: NOW - 5, summary: "x" }],
    live: [] }],
  ...extra,
});
function hostHeading(html) {
  const m = html.match(/<h3 class="agent-host"[^>]*data-host="([^"]*)"[^>]*>([\s\S]*?)<\/h3>/);
  assert.ok(m, `no <h3 class="agent-host" data-host="..."> heading in: ${html.slice(0, 300)}`);
  return { attr: m[1], body: m[2], index: m.index };
}

test("hostname heading comes before the snapshot's fleet sections", () => {
  const html = load().render(snap("vivobook"), NOW);
  const h = hostHeading(html);
  assert.equal(h.attr, "vivobook");
  assert.equal(h.body.trim(), "vivobook");
  const firstFleet = html.indexOf('data-fleet="phase2"');
  assert.ok(firstFleet > h.index, "host heading must precede the fleet sections");
});

test("two hosts with the same fleet name are told apart", () => {
  const api = load();
  const a = api.render(snap("vivobook"), NOW);
  const b = api.render(snap("oracle-1"), NOW);
  assert.equal(hostHeading(a).attr, "vivobook");
  assert.equal(hostHeading(b).attr, "oracle-1");
  assert.ok(!a.includes("oracle-1"));
});

test("hostname is HTML-escaped in text and attribute", () => {
  const evil = `x"><img src=x onerror=alert(1)>&'`;
  const html = load().render(snap(evil), NOW);
  assert.ok(!html.includes("<img"), "raw markup from hostname leaked");
  const h = hostHeading(html);
  assert.equal(h.attr, "x&quot;&gt;&lt;img src=x onerror=alert(1)&gt;&amp;&#39;");
  assert.equal(h.body.trim(), "x&quot;&gt;&lt;img src=x onerror=alert(1)&gt;&amp;&#39;");
});

test("missing or blank hostname falls back to 'unknown host'", () => {
  const api = load();
  for (const value of [undefined, null, "", "   ", 42, { a: 1 }]) {
    const s = snap("x");
    if (value === undefined) delete s.hostname; else s.hostname = value;
    const html = api.render(s, NOW);
    const h = hostHeading(html);
    assert.equal(h.body.trim(), "unknown host", `hostname=${JSON.stringify(value)}`);
    assert.ok(!html.includes("[object Object]") && !html.includes("undefined") && !html.includes("null"));
  }
});

test("hostname heading appears once and above the stale note", () => {
  const html = load().render(snap("vivobook", { generated_at: NOW - 3600 }), NOW);
  assert.equal(html.match(/class="agent-host"/g).length, 1);
  const stale = html.indexOf("Stale:");
  assert.ok(stale > hostHeading(html).index, "host heading must come before the stale note");
});

test("malformed snapshots still render the empty block", () => {
  const api = load();
  for (const bad of [null, 5, "x", { fleets: "no" }]) {
    const html = api.render(bad, NOW);
    assert.ok(html.includes("No agent fleet data"));
    assert.ok(!html.includes("agent-host"));
  }
});
