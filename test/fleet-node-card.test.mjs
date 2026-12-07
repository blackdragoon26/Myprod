// Behavioral acceptance test for the Fleet node card in public/index.html.
// Run from the repo root: node --test test/fleet-node-card.test.mjs
import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";

const html = readFileSync(new URL("../public/index.html", import.meta.url), "utf8");
const GiB = 1024 ** 3;

function extract(name) {
  const start = html.indexOf(`function ${name}(`);
  assert.ok(start >= 0, `missing function ${name}`);
  let depth = 0;
  for (let i = html.indexOf("{", start); i < html.length; i++) {
    if (html[i] === "{") depth++;
    if (html[i] === "}" && --depth === 0) return html.slice(start, i + 1);
  }
  throw new Error(`unbalanced function ${name}`);
}

const blockStart = html.indexOf("function fleetPercent(");
const blockEnd = html.indexOf("function syncFleetPanel(");
assert.ok(blockStart > 0 && blockEnd > blockStart, "fleet helper block not found");
const ctx = vm.createContext({});
vm.runInContext([
  extract("escapeHTML"), extract("pill"), extract("formatBytes"), extract("boundedPercent"),
  html.slice(blockStart, blockEnd),
].join("\n"), ctx);
const card = (node) => vm.runInContext("fleetNodeCard", ctx)(node);
const text = (s) => s.replace(/<[^>]*>/g, " ").replace(/&lt;/g, "<").replace(/&gt;/g, ">")
  .replace(/&quot;/g, '"').replace(/&#39;/g, "'").replace(/&amp;/g, "&").replace(/\s+/g, " ");
const clean = (s) => { for (const bad of ["NaN", "undefined", "Infinity", "[object Object]"]) assert.ok(!s.includes(bad), `output contains ${bad}: ${s}`); };

test("renders the collector's native node shape", () => {
  const out = card({ hostname: "vivobook", os: "Linux 7.3.6", cpu_total: 42.5, cpu_cores: [10, 20, 30, 40],
    mem_used: 3 * GiB, mem_total: 6 * GiB, disk_used: 100 * GiB, disk_total: 400 * GiB,
    uptime: 90061, stale: false, last_seen: 1 });
  const t = text(out);
  clean(out);
  assert.ok(t.includes("vivobook"), t);
  assert.ok(t.includes("42.5%"), t);
  assert.ok(t.includes("Core 4 · 40.0%"), t);
  assert.ok(t.includes("3.0 GiB / 6.0 GiB · 50.0%"), t);
  assert.ok(t.includes("100.0 GiB / 400.0 GiB · 25.0%"), t);
  assert.ok(t.includes("1d 1h 1m"), t);
  assert.ok(!t.includes("Unavailable"), t);
  assert.ok(!t.includes("Stale"), t);
});

test("still renders the older documented shape", () => {
  const out = card({ hostname: "old", cpu_percent: 12, cpu_per_core: [5],
    ram: { used_bytes: GiB, total_bytes: 4 * GiB }, disk: 55, uptime_seconds: 60 });
  const t = text(out);
  clean(out);
  assert.ok(t.includes("12.0%"), t);
  assert.ok(t.includes("Core 1 · 5.0%"), t);
  assert.ok(t.includes("1.0 GiB / 4.0 GiB · 25.0%"), t);
  assert.ok(t.includes("55.0%"), t);
  assert.ok(t.includes("1m"), t);
});

test("marks stale nodes", () => {
  const t = text(card({ hostname: "phone", cpu_total: 1, mem_used: 1, mem_total: 2, disk_used: 1, disk_total: 2, uptime: 5, stale: true }));
  assert.ok(t.includes("Stale"), t);
});

test("zero or missing totals never produce NaN", () => {
  for (const node of [
    { hostname: "x", cpu_total: 5, mem_used: 0, mem_total: 0, disk_used: 1, disk_total: 0 },
    { hostname: "y" },
    {},
  ]) clean(card(node));
});

test("native gpu percent is shown", () => {
  const t = text(card({ hostname: "g", cpu_total: 1, gpu: 33, mem_used: 1, mem_total: 2, disk_used: 1, disk_total: 2, uptime: 5 }));
  assert.ok(/GPU.*33\.0%/.test(t), t);
});

test("escapes hostile strings", () => {
  const out = card({ hostname: "<img src=x onerror=alert(1)>", os: "<script>x</script>", cpu_total: 1 });
  assert.ok(!out.includes("<img"), out);
  assert.ok(!out.includes("<script"), out);
  assert.ok(out.includes("&lt;img"), out);
});
