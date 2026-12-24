// Which AI does each job, what it can be swapped to, and which AI is working on each machine.
// Run from the repo root: node --test test/agent-jobs.test.mjs
import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";

const read = (file) => readFileSync(new URL(`../public/${file}`, import.meta.url), "utf8");
const html = read("index.html");
const load = () => {
  const ctx = vm.createContext({});
  vm.runInContext(read("agent-graph.js"), ctx);
  vm.runInContext(read("agent-jobs.js"), ctx);
  return ctx;
};
const model = (...roles) => ({ roles, efforts: ["high"] });
const pick = (provider, name, effort = "high") => ({ provider, model: name, effort });
const settings = (extra = {}) => ({
  catalog: {
    alpha: { label: "Alpha AI", models: { "alpha-1": model("boss", "worker", "critic"), "alpha-2": model("boss") } },
    beta: { label: "Beta AI", models: { "beta-1": model("worker", "critic"), "beta-2": model("critic") } }
  },
  defaults: { boss: pick("alpha", "alpha-1"), worker: pick("beta", "beta-1"), critic: pick("beta", "beta-2", "low") },
  projects: {}, ...extra
});
const runner = (extra = {}) => ({ runner: "m1", online: true, paused: false, providers: ["alpha", "beta"], active_attempts: [], ...extra });
const fleet = (...runners) => [{ name: "shared", counts: {}, tasks: [], benches: [], runners }];
const jobs = (ai, fleets = fleet(runner())) => load().AgentJobs.render(ai, fleets);
const card = (out, job) => out.match(new RegExp(`<li class="agent-job" data-job="${job}"[\\s\\S]*?(?=<li class="agent-job"|</ol>)`))?.[0] ?? "";
const swaps = (part) => part.slice(part.indexOf("Can be swapped to"));
const current = (part) => part.slice(0, part.indexOf("<h4>"));

test("each job shows its AI, and only the models that may do that job as swaps", () => {
  const out = jobs(settings());
  assert.match(current(card(out, "boss")), /alpha-1[\s\S]*Alpha AI · high effort/);
  assert.match(current(card(out, "critic")), /beta-2[\s\S]*Beta AI · low effort/);
  assert.match(swaps(card(out, "boss")), /alpha-2/);
  assert.ok(!swaps(card(out, "boss")).includes("beta"));
  assert.match(swaps(card(out, "worker")), /alpha-1/);
  assert.ok(!/alpha-2|beta-1|beta-2/.test(swaps(card(out, "worker"))));
});

test("a swap, a new model and a new job all show without a code change", () => {
  const ai = settings();
  ai.defaults.worker = pick("alpha", "alpha-1");
  ai.defaults.tester = pick("gamma", "gamma-1");
  ai.catalog.gamma = { label: "Gamma AI", models: { "gamma-1": model("tester", "worker") } };
  const out = jobs(ai);
  assert.match(current(card(out, "worker")), /alpha-1/);
  assert.match(swaps(card(out, "worker")), /Beta AI[\s\S]*beta-1[\s\S]*Gamma AI[\s\S]*gamma-1/);
  assert.match(current(card(out, "tester")), /gamma-1/);
});

test("projects are listed only where they differ from the default", () => {
  const out = jobs(settings({ projects: {
    differs: { worker: pick("alpha", "alpha-1") }, same: { worker: pick("beta", "beta-1") } } }));
  assert.match(card(out, "worker"), /Different for[\s\S]*data-project="differs"[\s\S]*alpha-1/);
  assert.ok(!out.includes('data-project="same"'));
  assert.ok(!card(out, "critic").includes("Different for"));
});

test("a job says when it is working and when no machine can take it", () => {
  const busy = jobs(settings(), fleet(runner({ active_attempts: [{ kind: "review", provider: "beta", task_id: "t" }] })));
  assert.match(card(busy, "critic"), /working now/);
  assert.ok(!card(busy, "worker").includes("working now"));
  assert.match(card(jobs(settings({ chat: { role: "boss", active: [{}] } })), "boss"), /working now/);
  const warn = /class="pill warn">not ready on any machine/;
  assert.ok(!warn.test(jobs(settings())));
  for (const down of [{ providers: ["alpha"] }, { paused: true }]) {
    const out = jobs(settings(), fleet(runner(down)));
    assert.match(card(out, "worker"), warn);
    assert.ok(!warn.test(card(out, "boss")), "the chat does not run on the queue's machines");
  }
  const benched = fleet(runner());
  benched[0].benches = [{ provider: "beta", until: 9e9 }];
  assert.match(card(jobs(settings(), benched), "worker"), warn);
});

test("models stay folded, and an AI no machine can run is marked before you pick it", () => {
  const row = (out, job, ai) => card(out, job).match(new RegExp(`<li data-swap="${ai}"[\\s\\S]*?</details>`))[0];
  const only = fleet(runner({ providers: ["beta"] }));
  const out = jobs(settings(), only);
  assert.match(row(out, "worker", "alpha"), /data-ready="false"[\s\S]*<summary[\s\S]*Alpha AI[\s\S]*not ready on any machine[\s\S]*<\/summary><ul><li>alpha-1</);
  assert.ok(!out.includes("<details open"));
  assert.match(row(out, "critic", "beta"), /data-ready="true"/);
  assert.match(row(out, "boss", "alpha"), /data-ready="true"/, "unknown is not the same as not ready");
  const chat = { role: "boss", providers: ["beta"], active: [] };
  assert.match(row(jobs(settings({ chat }), only), "boss", "alpha"), /data-ready="false"/);
  assert.match(row(jobs(settings(), fleet(runner({ online: false }))), "worker", "alpha"), /data-ready="false"/);
  assert.ok(!jobs(settings(), []).includes("not ready"));
});

test("lines and machines show task names, never ids", () => {
  const task = (id, extra) => ({ id, status: "ready", worker_runner: "m1", worker_provider: "alpha", reviewer_runner: "m2", reviewer_provider: "beta", ...extra });
  const out = graph([runner({ active_attempts: [{ kind: "worker", provider: "alpha", task_id: "t_1" }] }), runner({ runner: "m2" })], settings(),
    { tasks: [task("t_1", { short_name: "Fix <the> sidebar" }), task("t_2", { project: "demo" })] });
  const seen = [...out.matchAll(/<text[^>]*>([^<]*)<\/text>/g)].map((m) => m[1]).join("|");
  assert.match(seen, /Fix &lt;the&gt; sidebar/);
  assert.match(seen, /demo task/);
  assert.ok(!/t_[12]/.test(seen), seen);
  assert.equal(agent(out, "m1:alpha")[1], "Fix &lt;the&gt; sidebar");
});

test("only named fields are drawn, escaped, and bad input stays calm", () => {
  const ai = settings({ token: "SECRET-1", projects: { '"><img src=x>': { worker: { ...pick("alpha", "<b>x</b>"), key: "SECRET-2" } } } });
  ai.catalog.beta.api_key = "SECRET-3";
  const out = jobs(ai);
  assert.ok(!/SECRET|<img|<b>/.test(out));
  for (const bad of [undefined, null, 5, "x", [], {}, { defaults: { boss: 1 } }]) assert.match(jobs(bad, null), /not sending its AI settings yet/);
  assert.match(jobs({ defaults: { boss: pick("p", "m") }, catalog: { p: null, q: { models: 3 } }, projects: { a: null } }, [null, {}]), /Nothing else/);
});

const graph = (runners, ai, extra = {}) => load().AgentGraph.render({ fleets: [{ ...fleet(...runners)[0], ...extra }], ai }, null, 1);
const agent = (out, key) => {
  const part = out.match(new RegExp(`<g class="agent-graph-agent" data-agent="${key}"[\\s\\S]*?</text></g>`))?.[0] ?? "";
  return [...part.matchAll(/<text[^>]*>([^<]*)<\/text>/g)].map((m) => m[1]);
};

test("machines list the AIs they have ready and mark every one that is working", () => {
  const out = graph([runner({ active_attempts: [
    { kind: "worker", provider: "alpha", task_id: "t1", model: "alpha-1" }, { kind: "review", provider: "beta", task_id: "t2" }] }),
    runner({ runner: "m2" }), runner({ runner: "m3", online: false }), runner({ runner: "m4", paused: true })], settings());
  assert.deepEqual(agent(out, "m1:alpha"), ["Alpha AI", "alpha-1", "worker"]);
  assert.deepEqual(agent(out, "m1:beta"), ["Beta AI", "t2", "critic"]);
  assert.deepEqual(agent(out, "m2:alpha"), ["Alpha AI", "ready"]);
  assert.deepEqual(agent(out, "m3:alpha"), ["Alpha AI", "offline"]);
  assert.deepEqual(agent(out, "m4:alpha"), ["Alpha AI", "paused"]);
  assert.deepEqual(agent(graph([runner()], settings(), { benches: [{ provider: "beta" }] }), "m1:beta"), ["Beta AI", "resting"]);
});

test("the chat's AI appears on the machine that runs the chat", () => {
  const chat = { role: "boss", runner: "m1", providers: ["gamma", "alpha"], active: [{ provider: "gamma", model: "gamma-1" }] };
  const out = graph([runner()], settings({ chat }));
  assert.deepEqual(agent(out, "m1:gamma"), ["gamma", "gamma-1", "boss"]);
  assert.deepEqual(agent(out, "m1:alpha"), ["Alpha AI", "ready"]);
});

function wired() {
  const from = html.indexOf("let agentJobsHTML"), to = html.indexOf("function fleetPercent(");
  assert.ok(from > 0 && to > from);
  const jobsEl = { innerHTML: "", contains: () => false, querySelectorAll: () => [] };
  const els = { "agent-jobs": jobsEl, "agent-graph": { innerHTML: "" } };
  const ctx = vm.createContext({ document: { getElementById: (id) => els[id] },
    canonicalHost: (host) => (host === "old" ? "m1" : host), canonicalRunners: (f) => f });
  vm.runInContext(read("agent-graph.js") + read("agent-jobs.js") + html.slice(from, to), ctx);
  return { els, draw: (data) => { ctx.data = data; vm.runInContext("renderAgentGraph(data, null)", ctx); } };
}

test("the page prefers live settings and clears everything on sign-out", () => {
  const { els, draw } = wired();
  const old = settings(); old.defaults.boss = pick("alpha", "alpha-2");
  const chat = { role: "boss", runner: "old", providers: ["alpha"], active: [{ provider: "alpha" }] };
  draw({ now: 1, snapshots: [{ stale: true, ai: old, fleets: [] }, { stale: false, ai: settings({ chat }), fleets: fleet(runner()) }] });
  assert.match(current(card(els["agent-jobs"].innerHTML, "boss")), /alpha-1/);
  assert.deepEqual(agent(els["agent-graph"].innerHTML, "m1:alpha"), ["Alpha AI", "boss"]);
  draw(null);
  assert.equal(els["agent-jobs"].innerHTML + els["agent-graph"].innerHTML, "");
});

test("losing access clears the panel's listeners", async () => {
  const ctx = vm.createContext({ AbortController });
  vm.runInContext(read("agent-fleets.js"), ctx);
  const seen = [];
  ctx.AgentFleets.mount({ panel: {}, list: { innerHTML: "" }, status: {}, getToken: async () => "t", fetch: async () => ({ status: 403 }),
    setInterval: () => 1, clearInterval() {}, onSnapshot: (data) => seen.push(data) });
  await new Promise((r) => setTimeout(r, 5));
  assert.deepEqual(seen, [null]);
});
