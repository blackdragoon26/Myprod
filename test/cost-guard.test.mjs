// Behavioral acceptance test for public/cost-guard.js (pure renderer, no DOM).
// Run from the repo root: node --test test/cost-guard.test.mjs
import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";

const pageHTML = readFileSync(new URL("../public/index.html", import.meta.url), "utf8");
const src = readFileSync(new URL("../public/cost-guard.js", import.meta.url), "utf8");
// 2026-12-09T12:00:00Z (day 9.5 of 31-day December = 204h elapsed since Dec 1 00:00Z)
const NOW = Date.UTC(2026, 11, 9, 12, 0, 0) / 1000;
const GB = 1024 ** 3;
const TB = 1024 ** 4;

function load() {
  const ctx = vm.createContext({});
  vm.runInContext(src, ctx);
  assert.equal(typeof ctx.CostGuard?.render, "function", "globalThis.CostGuard.render missing");
  return ctx.CostGuard;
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
    now: NOW,
    nodes: [
      {
        hostname: "openclaw-server",
        arch: "aarch64",
        cpu_count: 4,
        mem_total: 24 * GB,
        disk_total: 194 * GB,
        last_seen: NOW - 3,
        stale: false,
        cost_guard: {
          month: "2026-12",
          tracked_since: NOW - 204 * 3600,
          ocpu_count: 4,
          ram_gb: 24,
          disk_gb: 194,
          uptime_hours_month: 204,
          egress_bytes_month: 1.5 * TB,
          egress_iface: "ens3",
        },
      },
      {
        hostname: "oracle-main",
        arch: "aarch64",
        cpu_count: 4,
        mem_total: 24 * GB,
        disk_total: 193 * GB,
        last_seen: NOW - 4,
        stale: false,
        cost_guard: {
          month: "2026-12",
          tracked_since: NOW - 204 * 3600,
          ocpu_count: 4,
          ram_gb: 24,
          disk_gb: 193,
          uptime_hours_month: 204,
          egress_bytes_month: 8.2 * TB,
          egress_iface: "ens3",
        },
      },
      {
        hostname: "vivobook",
        arch: "x86_64",
        cpu_count: 8,
        mem_total: 6 * GB,
        disk_total: 473 * GB,
        last_seen: NOW - 2,
        stale: false,
      },
    ],
  };
}

test("renders one card per Oracle account with 3,000 OCPU-h / 18,000 GB-h / 200 GB / 10 TB baseline", () => {
  const html = load().render(fixture(), NOW);
  assert.equal(typeof html, "string");
  clean(html);
  assert.ok(html.includes('data-account="blackdragoon"'), html);
  assert.ok(html.includes('data-account="jassss"'), html);
  assert.ok(!html.includes('data-account="vivobook"'), "non-Oracle host should not render as an Oracle account");
  const t = text(html);
  assert.ok(t.includes("3,000 OCPU-h"), t);
  assert.ok(t.includes("18,000 GB-h"), t);
  assert.ok(t.includes("200"), t);
  assert.ok(t.includes("10 TB"), t);
});

test("calculates OCPU-hours and GB-hours, and 4 OCPU / 24 GB covers a full 31-day month", () => {
  const html = load().render(fixture(), NOW);
  const t = text(html);
  // 204h * 4 OCPU = 816 OCPU-h; 204h * 24 GB = 4896 GB-h
  assert.ok(t.includes("816"), `expected 816 OCPU-h in: ${t}`);
  assert.ok(t.includes("4,896") || t.includes("4896"), `expected 4896 GB-h in: ${t}`);
  // 3000 / 4 = 750h = 31.25 days, longer than any month
  assert.ok(t.includes("Covers full month"), `expected full-month coverage in: ${t}`);
  assert.ok(!html.includes('data-alert="runout-warning"'), html);
});

test("warns when a larger shape runs out of free hours before month end", () => {
  const snap = fixture();
  snap.nodes[0].cost_guard.ocpu_count = 8;
  snap.nodes[0].cost_guard.ram_gb = 48;
  const html = load().render(snap, NOW);
  // 3000 / 8 = 375h = 15.625 days -> Dec 16
  assert.ok(/day 15\.6.*Dec 16/.test(text(html)), text(html));
  assert.ok(html.includes('data-alert="runout-warning"'), html);
});

test("a VM that runs all month stays free without compute alerts, right up to month end", () => {
  const r = load().render;
  for (const hours of [570, 680, 743]) {
    const snap = fixture();
    snap.nodes[0].cost_guard.uptime_hours_month = hours;
    const html = r(snap, Date.UTC(2026, 11, 1) / 1000 + hours * 3600);
    const card = html.slice(html.indexOf('data-account="blackdragoon"'), html.indexOf('data-account="jassss"'));
    assert.ok(!/data-alert="compute/.test(card), `${hours}h: ${text(card)}`);
    const compute = card.slice(card.indexOf('data-metric="ocpu-hours"'), card.indexOf('data-metric="projection"'));
    assert.ok(!/class="(warn|bad)"/.test(compute), `${hours}h meter: ${compute}`);
  }
});

test("compute alerts still fire when the month will not fit", () => {
  const r = load().render;
  // Bigger shape: 8 OCPU for 350h = 2,800 of 3,000.
  const big = fixture();
  Object.assign(big.nodes[0].cost_guard, { ocpu_count: 8, ram_gb: 48, uptime_hours_month: 350 });
  assert.match(r(big, NOW), /data-alert="compute-critical"/);
  // Small shape now, but most of the pool was already used by a bigger one: 2,400 used + 2 x 540h left.
  const resized = fixture();
  Object.assign(resized.nodes[0].cost_guard, { ocpu_count: 2, ram_gb: 12, uptime_hours_month: 1200 });
  assert.match(r(resized, NOW), /data-alert="compute-warning"/);
  // Already over the limit.
  const over = fixture();
  over.nodes[0].cost_guard.uptime_hours_month = 760;
  assert.match(r(over, Date.UTC(2026, 11, 31, 23) / 1000), /Compute pool exhausted/);
});

test("flags high egress (>=75% of 10 TB), disk over 200 GB, non-zero bill, and free-limit change warnings", () => {
  const snap = fixture();
  snap.nodes[0].cost_guard.disk_gb = 210;
  snap.nodes[0].cost_guard.month_spend = 4.25;
  snap.nodes[0].cost_guard.free_limits_changed = true;
  const html = load().render(snap, NOW);
  const t = text(html);
  // oracle-main has 8.2 TB egress -> amber/red warning
  assert.ok(t.includes("8.2") && /egress/i.test(t), t);
  // blackdragoon has 210 GB > 200 GB, $4.25 bill, free_limits_changed
  assert.ok(t.includes("210"), t);
  assert.ok(t.includes("4.25"), t);
  assert.ok(/limit/i.test(t), t);
  assert.ok(/data-severity="critical"/i.test(html), html);
});

test("renders spaced layout CSS, bars, and uses each VM's own counters independently", () => {
  const snap = fixture();
  snap.nodes[0].cost_guard.uptime_hours_month = 120;
  snap.nodes[0].cost_guard.egress_bytes_month = 0.5 * TB;
  snap.nodes[1].cost_guard.uptime_hours_month = 210;
  snap.nodes[1].cost_guard.egress_bytes_month = 3.2 * TB;
  const html = load().render(snap, NOW);
  assert.ok(html.includes("<style data-cost-guard-style>"), "expected self-contained row/bar layout CSS");
  assert.ok(html.includes("gap:6px") && html.includes(".meter>span"), html);
  const bdIdx = html.indexOf('data-account="blackdragoon"');
  const jsIdx = html.indexOf('data-account="jassss"');
  const bdCard = text(html.slice(bdIdx, jsIdx));
  const jsCard = text(html.slice(jsIdx));
  // blackdragoon: 120*4 = 480 OCPU-h; jassss: 210*4 = 840 OCPU-h (independent per VM!)
  assert.ok(bdCard.includes("480") && !bdCard.includes("840"), bdCard);
  assert.ok(jsCard.includes("840") && !jsCard.includes("480"), jsCard);

  // Node without cost_guard counters shows awaiting message rather than fabricating numbers
  const noCg = {
    now: NOW,
    nodes: [{ hostname: "openclaw-server", cpu_count: 4, mem_total: 24 * GB, disk_total: 194 * GB, last_seen: NOW - 2 }],
  };
  const noCgText = text(load().render(noCg, NOW));
  assert.ok(noCgText.includes("Awaiting host counter"), noCgText);
});

test("escapes hostile strings and degrades cleanly on malformed input", () => {
  const r = load().render;
  const hostile = {
    now: NOW,
    nodes: [{
      hostname: "openclaw-server",
      cost_guard: {
        month: "<script>alert(1)</script>",
        ocpu_count: 4, ram_gb: 24, disk_gb: 100,
        uptime_hours_month: 10, egress_bytes_month: 1000,
        egress_iface: "<b>ens3</b>",
      },
    }],
  };
  const h = r(hostile, NOW);
  assert.ok(!h.includes("<script>"), h);
  assert.ok(!h.includes("<b>ens3</b>"), h);
  clean(h);

  for (const bad of [null, undefined, {}, { nodes: "nope" }, 42]) {
    const out = r(bad, NOW);
    assert.equal(typeof out, "string");
    clean(out);
  }
});

test("a disk within the free size is a plain fact, and labels use the page's colours", () => {
  const snap = (disk_gb) => ({ nodes: [{ hostname: "oracle-main", last_seen: NOW - 2, cost_guard: { ocpu_count: 1, ram_gb: 1, disk_gb, uptime_hours_month: 1 } }] });
  const card = (disk) => load().render(snap(disk), NOW).match(/data-account="jassss"[\s\S]*?<\/section>/)[0];
  for (const disk of [193.6, 200]) {
    assert.match(card(disk), /data-severity="ok"/);
    assert.match(card(disk).match(/data-metric="disk"[\s\S]*?class="meter"><span class="([^"]*)"/)[1], /^$/);
  }
  assert.match(card(201), /data-alert="disk-critical"/);
  const css = load().render(snap(1), NOW).match(/<style[\s\S]*?<\/style>/)[0];
  for (const name of [...css.matchAll(/var\((--[a-z0-9-]+)/g)].map((m) => m[1])) assert.ok(pageHTML.includes(`${name}:`), `${name} is not defined by the page`);
});

test("leaves out the counters of a host that last reported in an earlier month", () => {
  const dec2 = Date.UTC(2026, 11, 2, 12) / 1000;
  const host = (hostname, month, hours, last_seen) => ({
    hostname, last_seen,
    cost_guard: { month, ocpu_count: 2, ram_gb: 12, disk_gb: 50, uptime_hours_month: hours,
      egress_bytes_month: 1 * TB, month_spend: month === "2026-11" ? 5 : 0 },
  });
  const live = host("a", "2026-12", 36, dec2 - 2);
  const offline = host("b", "2026-11", 720, dec2 - 3 * 86400);
  const options = { accounts: [{ name: "acct", region: "r", hosts: ["a", "b"] }] };
  for (const nodes of [[live, offline], [offline, live]]) {
    const html = load().render({ now: dec2, nodes }, dec2, options);
    clean(html);
    const t = text(html);
    assert.match(t, /· 2026-12/, t);
    assert.match(t, /\b72 \/ 3,000 OCPU-h/, t);
    assert.match(t, /\b432 \/ 18,000 GB-h/, t);
    assert.ok(!html.includes('data-metric="spend"'), "last month's bill must not show as this month's");
    assert.match(t, /Not counted, last report is from an earlier month: b \(2026-11\)/, t);
    assert.ok(html.includes('data-alert="stale-warning"'), html);
  }
  const both = load().render({ now: dec2, nodes: [live, host("b", "2026-12", 36, dec2 - 2)] }, dec2, options);
  assert.match(text(both), /\b144 \/ 3,000 OCPU-h/);
  assert.ok(!both.includes("data-old-month"), both);
});
