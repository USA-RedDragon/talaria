"use strict";
const test = require("node:test");
const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");

// Exercise the worker entry point, not a copy of its allowlist. Deliberately
// omit webRequest, getBrowserInfo and tabs.executeScript as in unpacked MV3.
async function diagnostic(overrides = {}) {
  const messages = [];
  const event = { addListener() {} };
  let receive;
  const port = { onMessage: { addListener(fn) { receive = fn; } }, onDisconnect: event,
    postMessage(m) { messages.push(m); } };
  const browser = {
    runtime: { connectNative: () => port, getManifest: () => ({ version: "1.2.3" }),
      getURL: p => p, onMessage: event, onUpdateAvailable: event },
    storage: { local: { get: async () => ({ installation_id: "test-install" }) } },
    windows: { getAll: async () => [], onCreated: event, onRemoved: event },
    tabs: { onRemoved: event, onCreated: event, onUpdated: event, query: async () => [] },
    action: { setTitle() {}, setBadgeText() {}, setBadgeBackgroundColor() {}, setBadgeTextColor() {} },
  };
  Object.assign(browser, overrides);
  const ctx = vm.createContext({ browser, chrome: browser, navigator: { userAgent: "Chrome/159" },
    fetch: async () => ({ ok: false }), setTimeout, clearTimeout, setInterval, clearInterval, URL,
    importScripts(...files) {
      for (const f of files) vm.runInContext(fs.readFileSync(path.join(__dirname, f), "utf8"), ctx);
    } });
  ctx.importScripts("../platform/chromium/worker.js");
  await new Promise(resolve => setImmediate(resolve));
  const hello = messages.shift();
  assert.equal(hello.type, "hello");
  assert.equal(hello.installation_id, "test-install");
  assert.deepEqual([...hello.features], ["fixture_snapshot", "no_webRequestBlocking"]);
  return async (op, args) => {
    await receive({ type: "request", id: "test", op, args });
    return messages.findLast(m => m.type === "response");
  };
}

test("rules fit Chrome's signed IDs and a group mate does not become owned", async () => {
  const tab = { id: 2000000000, url: "about:blank", windowId: 1 };
  const other = { ...tab, id: 1, groupId: 7 };
  const closed = [];
  const event = { addListener() {} };
  const call = await diagnostic({
    tabs: { onRemoved: event, onCreated: event, onUpdated: event, query: async () => [tab, other],
      create: async () => tab, get: async id => id === tab.id ? tab : other,
      group: async () => (tab.groupId = 7), remove: async id => closed.push(id) },
    tabGroups: { update: async () => {} },
    declarativeNetRequest: { getSessionRules: async () => [], ResourceType: { MAIN_FRAME: "main_frame" }, updateSessionRules: async ({ addRules }) => {
      for (const r of addRules) {
        assert.ok(r.id > 0 && r.id <= 2147483647, `invalid DNR rule ${r.id}`);
        assert.deepEqual([...r.condition.tabIds], [tab.id]);
      }
    } },
  });
  const opened = await call("tab_open", { url: "about:blank" });
  assert.equal(opened.ok, true, opened.error);
  assert.deepEqual(Array.from((await call("tabs_list")).result.tabs, t => t.tab_id), [tab.id]);
  assert.equal((await call("tab_close", { tab_id: other.id })).code, "capability_missing");
  assert.deepEqual(closed, []);
  assert.equal((await call("tab_close", { tab_id: tab.id })).result.closed, tab.id);
  assert.deepEqual(closed, [tab.id]);
});

test("unpacked dispatch refuses everything outside the fixture before any tab access", async () => {
  const call = await diagnostic();
  for (const op of ["eval", "login", "upload", "download", "lift_limits", "click", "constructor", "__proto__"]) {
    const result = await call(op, {});
    assert.equal(result.code, "capability_missing", op);
    assert.match(result.error, /webRequestBlocking/);
  }
  for (const url of ["https://example.org/", "http://127.0.0.1:38471/stage-one?other", "http://127.0.0.1:38472/stage-one",
    "http://127.0.0.1:38471@localhost/stage-one", "file:///etc/hosts", undefined]) {
    for (const op of ["tab_open", "navigate"]) {
      assert.equal((await call(op, { url, guard: { allow: ["private 127.0.0.1"] } })).code, "capability_missing");
    }
  }
});
