// Behavioral acceptance test for public/agent-fleets.js (pure renderer, no DOM).
// Run from the repo root: node --test test/agent-fleets.test.mjs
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
const text = (s) => s.replace(/<[^>]*>/g, " ").replace(/&lt;/g, "<").replace(/&gt;/g, ">")
  .replace(/&quot;/g, '"').replace(/&#39;/g, "'").replace(/&amp;/g, "&").replace(/\s+/g, " ");
const clean = (s) => { for (const bad of ["NaN", "undefined", "[object Object]", ">null<"]) assert.ok(!s.includes(bad), `output contains ${bad}: ${s}`); };

function fixture(generatedAt = NOW - 5) {
  return {
    kind: "agent-fleets", hostname: "vivobook", generated_at: generatedAt,
    fleets: [
      { name: "phase2", available: true, counts: { ready: 25, running: 2, queued: 1, escalated: 4 }, total_tasks: 32,
        tasks: [
          { id: "gc_v2", status: "running", revisions: 1, created: NOW - 100, last_activity: NOW - 10, summary: "Harden gc.py" },
          { id: "mem<1>", status: "ready", revisions: 0, created: NOW - 200, last_activity: NOW - 150, summary: "<script>alert(1)</script>" },
        ],
        live: [{ provider: "codex", task_id: "gc_v2", kind: "worker", file: "1207-165214.gc_v2.worker.log", mtime: NOW - 3,
          lines: ["first line", "<b>bold</b>", "last line"] }] },
      { name: "phase3", available: false, error: "no fleet.db", counts: {}, total_tasks: 0, tasks: [], live: [] },
      { name: "empty", available: true, counts: {}, total_tasks: 0, tasks: [], live: [] },
    ],
  };
}
function section(html, name) {
  const start = html.indexOf(`data-fleet="${name}"`);
  assert.ok(start >= 0, `no section for ${name}`);
  const next = html.indexOf("data-fleet=", start + 1);
  return html.slice(start, next < 0 ? undefined : next);
}

test("loads without a DOM and renders one section per fleet", () => {
  const html = load().render(fixture(), NOW);
  assert.equal(typeof html, "string");
  clean(html);
  for (const name of ["phase2", "phase3", "empty"]) section(html, name);
});

test("shows queue counts in a fixed order", () => {
  const s = section(load().render(fixture(), NOW), "phase2");
  const at = {};
  for (const [status, n] of [["running", 2], ["queued", 1], ["ready", 25], ["escalated", 4]]) {
    const m = new RegExp(`data-count="${status}"[^>]*>([^<]*)<`).exec(s);
    assert.ok(m, `no count element for ${status}`);
    assert.equal(m[1].replace(/\s+/g, " ").trim(), `${status} ${n}`);
    at[status] = m.index;
  }
  assert.ok(at.running < at.queued && at.queued < at.ready && at.ready < at.escalated, JSON.stringify(at));
});

test("lists each task with its status", () => {
  const s = section(load().render(fixture(), NOW), "phase2");
  assert.ok(/data-task="gc_v2"[^>]*data-status="running"|data-status="running"[^>]*data-task="gc_v2"/.test(s), s);
  assert.ok(text(s).includes("Harden gc.py"), s);
  assert.ok(s.includes('data-task="mem&lt;1&gt;"'), s);
});

test("shows recent live output, escaped", () => {
  const s = section(load().render(fixture(), NOW), "phase2");
  const m = /<pre[^>]*data-task="gc_v2"[^>]*>([\s\S]*?)<\/pre>/.exec(s);
  assert.ok(m, "no <pre data-task=\"gc_v2\"> log block");
  assert.ok(m[1].includes("first line\n&lt;b&gt;bold&lt;/b&gt;\nlast line"), m[1]);
  const t = text(s);
  assert.ok(t.includes("codex") && t.includes("worker"), t);
});

test("escapes hostile strings everywhere", () => {
  const html = load().render(fixture(), NOW);
  assert.ok(!html.includes("<script"), html);
  assert.ok(!html.includes("<b>"), html);
  assert.ok(html.includes("&lt;script&gt;"), html);
});

test("unavailable and empty fleets", () => {
  const html = load().render(fixture(), NOW);
  assert.ok(text(section(html, "phase3")).includes("Unavailable"));
  assert.ok(text(section(html, "empty")).includes("No tasks"));
  assert.ok(!text(section(html, "phase2")).includes("No tasks"));
});

test("flags a stale snapshot", () => {
  const r = load().render;
  assert.ok(!text(r(fixture(NOW - 5), NOW)).includes("Stale"));
  assert.ok(text(r(fixture(NOW - 120), NOW)).includes("Stale"));
});

test("bad input never throws", () => {
  const r = load().render;
  for (const bad of [null, undefined, {}, { fleets: "x" }, 5, "str"]) {
    const html = r(bad, NOW);
    assert.equal(typeof html, "string");
    assert.ok(text(html).includes("No agent fleet data"), html);
    clean(html);
  }
  const html = r({ generated_at: NOW, fleets: [null, { name: 5 }, { name: "x", counts: null, tasks: [null, {}], live: [{}] }] }, NOW);
  assert.equal(typeof html, "string");
  clean(html);
});
