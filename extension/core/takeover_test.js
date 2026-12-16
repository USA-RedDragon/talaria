// How the extension behaves when the daemon gives its place to another
// connection. Run: node --test extension/core/takeover_test.js
"use strict";
const test = require("node:test");
const assert = require("node:assert/strict");
const fs = require("node:fs");
const vm = require("node:vm");
const { createUpdater, compareVersions } = require("./update.js");

const settle = () => new Promise((r) => setImmediate(r));

function load(installType) {
  const src = fs.readFileSync(require.resolve("./background.js"), "utf8");
  const ports = [];
  const timers = [];
  const event = { addListener() {} };
  const browser = {
    management: { getSelf: async () => ({ installType }) },
    runtime: {
      connectNative: () => {
        const p = { sent: [], postMessage(m) { this.sent.push(m); } };
        p.onMessage = { addListener(fn) { p.receive = fn; } };
        p.onDisconnect = { addListener(fn) { p.disconnect = fn; } };
        ports.push(p);
        return p;
      },
      getManifest: () => ({ version: "0.32.66" }), getBrowserInfo: async () => ({ name: "Firefox", version: "160" }),
      getURL: (path) => path, onMessage: event, onUpdateAvailable: event,
    },
    windows: { onRemoved: event, onCreated: event, getAll: async () => [] },
    tabs: { onRemoved: event, onCreated: event, onUpdated: event, query: async () => [] },
    webRequest: { onBeforeRequest: event, onHeadersReceived: event, onResponseStarted: event, onCompleted: event, onErrorOccurred: event },
    browserAction: { setTitle() {}, setBadgeText() {}, setBadgeBackgroundColor() {}, setBadgeTextColor() {} },
  };
  const ctx = {
    browser, compareVersions, fetch: async () => ({ ok: false }), createUpdater: (env) => createUpdater({ ...env, setInterval() {} }),
    setTimeout: (fn, ms) => { const t = { fn, ms }; timers.push(t); return t; },
    clearTimeout: () => {},
  };
  vm.runInNewContext(src, ctx);
  // fire runs the retry timer the disconnect scheduled, as Firefox would.
  const fire = async () => {
    const t = timers.pop();
    assert.ok(t, "no retry was scheduled");
    t.fn();
    await settle();
    return t;
  };
  return { ports, timers, fire };
}

const hello = (p) => p.sent.find((m) => m.type === "hello");

test("hello says how Firefox installed the extension", async () => {
  for (const kind of ["development", "normal"]) {
    const { ports } = load(kind);
    await settle();
    assert.equal(hello(ports[0]).install_type, kind);
    assert.ok(!hello(ports[0]).standby);
  }
});

test("a displaced extension retries on standby until it gets back in", async () => {
  const { ports, timers, fire } = load("normal");
  await settle();
  await ports[0].receive({ type: "replaced" });
  ports[0].disconnect();
  // It comes back by itself, but only as a standby: it must not kick the
  // Firefox that took its place.
  let t = await fire();
  assert.ok(t.ms >= 5000, `standby retry after ${t.ms} ms`);
  assert.equal(ports.length, 2);
  assert.equal(hello(ports[1]).standby, true);
  // Refused while the other Firefox is connected: it keeps trying.
  await ports[1].receive({ type: "replaced" });
  ports[1].disconnect();
  t = await fire();
  assert.equal(hello(ports[2]).standby, true);
  // The other Firefox went away and the daemon accepted it.
  await ports[2].receive({ type: "config" });
  assert.equal(timers.length, 0);
  // A later plain disconnect (daemon restart) retries as usual, not on standby.
  ports[2].disconnect();
  await fire();
  assert.ok(!hello(ports[3]).standby);
});
