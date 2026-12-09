// Behavioral acceptance test for public/agent-graph.js (pure renderer, no DOM).
// Run from the repo root: node --test test/agent-graph.test.mjs
import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";

const src = readFileSync(new URL("../public/agent-graph.js", import.meta.url), "utf8");
const NOW = 1_796_827_500;

function load() {
  const ctx = vm.createContext({});
  vm.runInContext(src, ctx);
  assert.equal(typeof ctx.AgentGraph?.render, "function", "globalThis.AgentGraph.render missing");
  return ctx.AgentGraph;
}

const text = (s) => s.replace(/<[^>]*>/g, " ").replace(/&lt;/g, "<").replace(/&gt;/g, ">")
  .replace(/&quot;/g, '"').replace(/&#39;/g, "'").replace(/&amp;/g, "&").replace(/\s+/g, " ");
const clean = (s) => {
  for (const bad of ["NaN", "undefined", "[object Object]", ">null<"]) {
    assert.ok(!s.includes(bad), `output contains ${bad}: ${s}`);
  }
};

function fixture() {
  return {
    agents: {
      kind: "agent-fleets",
      generated_at: NOW - 3,
      fleets: [
        {
          name: "shared-queue",
          available: true,
          counts: { queued: 2, running: 1, review_pending: 0, reviewing: 1, ready: 5, escalated: 0 },
          runners: [
            { runner: "vivobook", arch: "amd64", online: true, providers: ["antigravity"], task_id: "t-rev", attempt_id: "review_1", kind: "review", provider: "antigravity" },
            { runner: "worker1", arch: "arm64", online: true, providers: ["vibe"], task_id: "t-work", attempt_id: "worker_2", kind: "worker", provider: "vibe" },
            { runner: "oracle-main", arch: "arm64", online: true, providers: ["vibe", "antigravity"], task_id: null },
            { runner: "mac", arch: "arm64", online: false, providers: ["claude"], task_id: null },
          ],
          tasks: [
            { id: "t-work", status: "running", worker_runner: "worker1", worker_provider: "vibe" },
            { id: "t-rev", status: "reviewing", worker_runner: "worker1", worker_provider: "vibe", reviewer_runner: "vivobook", reviewer_provider: "antigravity" },
            { id: "t-opus", status: "ready", worker_runner: "oracle-main", worker_provider: "antigravity", reviewer_runner: "mac", reviewer_provider: "claude" },
          ],
          live: [
            { provider: "vibe", task_id: "t-work", kind: "worker", runner: "worker1", mtime: NOW - 2, lines: ["working"] },
            { provider: "antigravity", task_id: "t-rev", kind: "review", runner: "vivobook", mtime: NOW - 1, lines: ["reviewing"] },
          ],
        },
      ],
    },
    nodes: {
      now: NOW,
      nodes: [
        { hostname: "vivobook", arch: "x86_64", cpu_total: 32, mem_used: 3e9, mem_total: 6e9, stale: false },
        { hostname: "openclaw-server", arch: "aarch64", cpu_total: 18, mem_used: 2e9, mem_total: 24e9, stale: false },
      ],
    },
  };
}

test("renders central queue node, machine boxes, agent nodes with provider SVG icons, and writer->reviewer arrows", () => {
  const { agents, nodes } = fixture();
  const html = load().render(agents, nodes, NOW);
  assert.equal(typeof html, "string");
  clean(html);

  // Center queue node
  assert.ok(html.includes('data-node="queue"'), html);
  // Machine boxes
  for (const m of ["vivobook", "worker1", "oracle-main", "mac"]) {
    assert.ok(html.includes(`data-machine="${m}"`), `missing machine box ${m}`);
  }
  // Provider icons (SVG) for anthropic (claude), mistral (vibe), gemini (antigravity)
  assert.ok(html.includes("<svg"), "must render SVG graph/icons");
  for (const brand of ["anthropic", "mistral", "gemini"]) {
    assert.ok(html.includes(`data-provider-icon="${brand}"`), `missing provider icon ${brand}`);
  }
  // Directed arrows with marker-end for writer -> reviewer flow
  assert.ok(html.includes("<marker"), "must define SVG arrow marker");
  assert.ok(html.includes("marker-end="), "must render directed arrow edges");
  assert.ok(
    html.includes('data-edge="writer-to-reviewer"') ||
    (html.includes('data-edge="writer-to-queue"') && html.includes('data-edge="queue-to-reviewer"')),
    html
  );
  // Cross-model active task IDs visible
  const t = text(html);
  assert.ok(t.includes("t-work") && t.includes("t-rev"), t);

  // Regression tests (Opus gate P1): edges rendered AFTER machines (z-order),
  // right-to-left t-rev arrow direction (start x > end x), and completed tasks keep agents idle
  assert.ok(
    html.indexOf("agent-graph-edges") > html.indexOf("agent-graph-machines"),
    "edges group must render after machine boxes so arrows are not hidden"
  );
  const revPath = /data-edge="writer-to-reviewer"[^>]*data-task="t-rev"[^>]*><path[^>]*d="M\s*([0-9.]+)[,\s]+[0-9.]+[^"]*?([0-9.]+)[,\s]+[0-9.]+"/.exec(html);
  assert.ok(revPath, "expected SVG path for t-rev");
  const startX = Number(revPath[1]);
  const endX = Number(revPath[2]);
  assert.ok(startX > endX, `expected t-rev path startX (${startX}) > endX (${endX})`);
  assert.ok(
    /data-agent="oracle-main:antigravity"[^>]*data-role="idle"|data-role="idle"[^>]*data-agent="oracle-main:antigravity"/.test(html),
    "oracle-main:antigravity should be idle for completed task t-opus"
  );
  assert.ok(
    /data-agent="mac:claude"[^>]*data-role="idle"|data-role="idle"[^>]*data-agent="mac:claude"/.test(html),
    "mac:claude should be idle for completed task t-opus"
  );
});

test("escapes hostile task/runner strings and degrades cleanly on bad input", () => {
  const r = load().render;
  const badSnap = {
    generated_at: NOW,
    fleets: [{
      name: "shared",
      available: true,
      counts: { running: 1 },
      runners: [{ runner: "<script>x</script>", providers: ["vibe"], task_id: '"><img onerror=1>' }],
      tasks: [{ id: '"><img onerror=1>', status: "running", worker_runner: "<script>x</script>", worker_provider: "vibe" }],
      live: [],
    }],
  };
  const h = r(badSnap, null, NOW);
  assert.ok(!h.includes("<script>"), h);
  assert.ok(!h.includes("<img onerror"), h);
  clean(h);

  for (const bad of [null, undefined, {}, { fleets: "nope" }, 5]) {
    const out = r(bad, null, NOW);
    assert.equal(typeof out, "string");
    clean(out);
  }
});
