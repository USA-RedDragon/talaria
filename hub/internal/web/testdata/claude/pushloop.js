"use strict";
// usage: node pushloop.js claude.js
// The page redraws its status line when the Claude accounts or the chat's pool
// come, and each redraw asks claude.js for the chat's account (app.js drawInfo
// does, through claude.account). On a page that takes both from the page
// stream, a chat whose pool has not been pushed yet (or never is) must not
// make a redraw ask for another redraw: that loop never leaves the microtask
// queue and freezes the tab.
const fs = require("fs");
const vm = require("vm");
const assert = require("assert");

const sandbox = { window: {}, document: {}, localStorage: { getItem() { return null; }, setItem() {} }, setInterval() {}, clearInterval() {}, clearTimeout() {}, setTimeout() {}, Promise, Date };
vm.createContext(sandbox);
sandbox.window.HubTimes = { valid: (n) => Number.isFinite(n), format: () => "" };
vm.runInContext(fs.readFileSync(process.argv[2], "utf8"), sandbox);

(async () => {
  let redraws = 0;
  let calls = 0;
  const stream = new Set();
  let C;
  // drawInfo: every redraw reads the chat's account, as the page does.
  const draw = () => {
    redraws++;
    if (redraws > 1000) throw new Error("redraw loop: " + redraws + " redraws");
    C.account("pc", "claude-pool", "s1", "claude-opus-5-5");
    C.parts("pc", { provider: "claude-pool" });
  };
  C = sandbox.window.HubClaude({
    api: async () => { calls++; return { accounts: [], pool: null }; },
    el: () => ({}), me: () => ({ claude: true }),
    pushing: () => true, pushed: (k) => stream.has(k),
    redraw: draw,
  });
  // The page draws the chat once; nothing has been pushed.
  draw();
  for (let i = 0; i < 50; i++) await Promise.resolve();
  await new Promise((r) => setImmediate(r));
  assert.ok(redraws <= 5, "a page with nothing pushed yet redrew " + redraws + " times");
  assert.ok(calls <= 2, "and asked the hub " + calls + " times");

  // Then the accounts and the pool are pushed: a redraw each, no more.
  redraws = 0;
  stream.add("claude.accounts");
  C.pushedAccounts({ pc: { accounts: [{ id: "a", label: "A", provider: "claude-pool", signed_in: true }], pool: { used_percent: 10 } } });
  stream.add("claude.pool");
  C.pushedPool({ backend: "pc", session: "s1", model: "claude-opus-5-5", pool: { account: "a" } });
  for (let i = 0; i < 50; i++) await Promise.resolve();
  await new Promise((r) => setImmediate(r));
  assert.ok(redraws <= 6, "pushes made " + redraws + " redraws");
  console.log("ok", redraws, calls);
})().catch((e) => { console.error(e.message || e); process.exit(1); });
