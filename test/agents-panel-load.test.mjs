// Acceptance test: the Agent fleets panel never stays hidden because /agent-fleets.js loaded late.
// Run from the repo root: node --test test/agents-panel-load.test.mjs
import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";

const src = readFileSync(new URL("../public/agent-fleets.js", import.meta.url), "utf8");
const html = readFileSync(new URL("../public/index.html", import.meta.url), "utf8");

function extractFunction(name) {
  const start = html.indexOf(`function ${name}(`);
  assert.ok(start >= 0, `missing function ${name}`);
  let depth = 0;
  for (let i = html.indexOf("{", start); i < html.length; i++) {
    if (html[i] === "{") depth++;
    if (html[i] === "}" && --depth === 0) return html.slice(start, i + 1);
  }
  throw new Error(`unbalanced ${name}`);
}
const hookLine = /^[ \t]*globalThis\.onAgentFleetsReady = [^\n]*;[ \t]*$/m.exec(html)?.[0];

test("agent-fleets.js calls the page hook once, after AgentFleets exists", () => {
  const calls = [];
  const ctx = vm.createContext({ AbortController });
  ctx.onAgentFleetsReady = () => calls.push(typeof ctx.AgentFleets?.mount);
  vm.runInContext(src, ctx);
  assert.deepEqual(calls, ["function"]);
});

test("agent-fleets.js loads fine without a hook or with a throwing hook", () => {
  vm.runInContext(src, vm.createContext({ AbortController }));
  const ctx = vm.createContext({ AbortController });
  ctx.onAgentFleetsReady = () => { throw new Error("boom"); };
  assert.doesNotThrow(() => vm.runInContext(src, ctx));
  assert.equal(typeof ctx.AgentFleets.mount, "function");
});

test("the page defines the hook as one line after syncAgentsPanel", () => {
  assert.ok(hookLine, "no single-line `globalThis.onAgentFleetsReady = ...;` in index.html");
  assert.ok(html.indexOf(hookLine) > html.indexOf("function syncAgentsPanel("));
  assert.ok(html.indexOf(hookLine) < html.indexOf('<script src="/agent-fleets.js"></script>'));
});

function page({ signedIn, ready = true, sessionId = "s1" }) {
  const el = () => ({ hidden: true, innerHTML: "", textContent: "" });
  const ctx = vm.createContext({
    agentsPanel: el(), agentsList: el(), agentsStatus: el(),
    window: { Clerk: { isSignedIn: signedIn, session: { id: sessionId, getToken: async () => "t" } } },
    fetch() {}, setInterval() { return 1; }, clearInterval() {},
  });
  vm.runInContext(`var clerkReady = ${ready}; let agentsPoller;\n${extractFunction("syncAgentsPanel")}\n${hookLine}`, ctx);
  ctx.mounts = 0;
  ctx.stops = 0;
  ctx.fakeFleets = { mount(opts) { ctx.mounts++; opts.panel.hidden = false; return { stop() { ctx.stops++; opts.panel.hidden = true; } }; } };
  return ctx;
}

test("signed in before the script loads: the hook mounts the panel", () => {
  const ctx = page({ signedIn: true });
  vm.runInContext("syncAgentsPanel(window.Clerk.session)", ctx);   // Clerk fired first, AgentFleets missing
  assert.equal(ctx.agentsPanel.hidden, true);
  assert.equal(ctx.mounts, 0);
  vm.runInContext("globalThis.AgentFleets = fakeFleets; globalThis.onAgentFleetsReady()", ctx);
  assert.equal(ctx.mounts, 1);
  assert.equal(ctx.agentsPanel.hidden, false);
  vm.runInContext("globalThis.onAgentFleetsReady(); syncAgentsPanel(window.Clerk.session)", ctx);
  assert.equal(ctx.mounts, 1, "same session must not mount twice");
});

test("signed out or Clerk not ready: the hook mounts nothing", () => {
  for (const opts of [{ signedIn: false }, { signedIn: true, ready: false }]) {
    const ctx = page(opts);
    vm.runInContext("globalThis.AgentFleets = fakeFleets; globalThis.onAgentFleetsReady()", ctx);
    assert.equal(ctx.mounts, 0, JSON.stringify(opts));
    assert.equal(ctx.agentsPanel.hidden, true);
  }
});

test("hook after sign-out stops a mounted panel", () => {
  const ctx = page({ signedIn: true });
  vm.runInContext("globalThis.AgentFleets = fakeFleets; globalThis.onAgentFleetsReady()", ctx);
  assert.equal(ctx.mounts, 1);
  vm.runInContext("window.Clerk.isSignedIn = false; globalThis.onAgentFleetsReady()", ctx);
  assert.equal(ctx.stops, 1);
  assert.equal(ctx.agentsPanel.hidden, true);
});
