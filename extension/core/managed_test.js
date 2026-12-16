"use strict";
const test = require("node:test");
const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const { webcrypto } = require("node:crypto");

async function worker(installType = "admin") {
  const messages = [], before = [], headers = [];
  const event = { addListener() {} };
  let receive, disconnect;
  const tab = { id: 5, groupId: 9, url: "https://fixture.test/" };
  const port = { onMessage: { addListener(fn) { receive = fn; } },
    onDisconnect: { addListener(fn) { disconnect = fn; } }, postMessage(m) { messages.push(m); } };
  const browser = {
    management: { getSelf: async () => ({ installType }) },
    runtime: { connectNative: () => port, getManifest: () => ({ version: "1.0.0" }),
      getURL: p => p, onMessage: event, onUpdateAvailable: event, onStartup: event, onInstalled: event },
    storage: { local: { get: async () => ({ installation_id: "test-install" }) },
      session: { get: async () => ({ owned: { group: 9, tabs: [5] } }) } },
    alarms: { onAlarm: event, create() {} },
    windows: { getAll: async () => [], onCreated: event, onRemoved: event },
    tabs: { onRemoved: event, onCreated: event, onUpdated: event, query: async () => [tab], get: async () => tab },
    webRequest: { onBeforeRequest: { addListener(fn) { before.push(fn); } },
      onHeadersReceived: { addListener(fn) { headers.push(fn); } }, onResponseStarted: event, onCompleted: event, onErrorOccurred: event },
    action: { setTitle() {}, setBadgeText() {}, setBadgeBackgroundColor() {}, setBadgeTextColor() {} },
  };
  const ctx = vm.createContext({ browser, chrome: browser, crypto: webcrypto, navigator: { userAgent: "Chrome/159" },
    fetch: async () => ({ ok: false }), setTimeout, clearTimeout, setInterval, clearInterval, URL,
    importScripts(...files) {
      for (const f of files) {
        if (f === "blocker.js") continue;
        const file = f === "requests.js" ? "../platform/firefox/requests.js" : f;
        vm.runInContext(fs.readFileSync(path.join(__dirname, file), "utf8"), ctx);
      }
    } });
  ctx.importScripts("../platform/managed/worker.js");
  await new Promise(resolve => setImmediate(resolve));
  return { messages, before: before[0], headers, receive, disconnect, ctx };
}
const req = { tabId: 5, method: "GET", url: "https://mixed.talaria.test/", type: "main_frame" };

test("managed tickets bind to the browser document even for an unscriptable error page", async () => {
  const {ctx} = await worker();
  const tab = await ctx.browser.tabs.get(5);
  tab.status = "complete";
  let frame = { url: tab.url, documentId: "cancelled", errorOccurred: true };
  ctx.browser.webNavigation = { getFrame: async () => frame };
  assert.equal(await ctx.downloadDocument(5, tab.url), "cancelled");
  frame = { ...frame, documentId: "replacement" };
  assert.equal(await ctx.downloadDocument(5), "replacement");
  frame = null;
  await assert.rejects(ctx.downloadDocument(5), /document is gone/);
});

test("only a policy installation can send a managed hello", async () => {
  assert.equal((await worker("development")).messages.length, 0);
  assert.ok((await worker()).messages[0].features.includes("admin"));
});
test("restored tabs wait for matching native lookup; mixed and failed results cancel", async () => {
  const { messages, before, receive } = await worker();
  await receive({type:"config", plugin_version:"0.32.63"});
  for (const result of [{ok:true, addrs:["8.8.8.8", "127.0.0.1"]}, {ok:false}, {ok:true, addrs:[]}]) {
    const pending = before(req);
    await new Promise(resolve => setImmediate(resolve));
    const rpc = messages.pop();
    assert.equal(rpc.type, "dns_resolve");
    assert.equal(rpc.host, "mixed.talaria.test");
    await receive({type:"dns_result", id:"wrong", ok:true, addrs:["8.8.8.8"]});
    await receive({type:"dns_result", id:rpc.id, ...result});
    assert.equal((await pending).cancel, true);
  }
});
test("throwing header hooks and cold protected requests cancel rather than reject", async () => {
  const { before, headers, ctx, receive } = await worker();
  assert.equal((await before(req)).cancel, true);
  await receive({type:"config", plugin_version:"0.32.63"});
  ctx.talariaPlatform.beforeHeaders = async () => { throw new Error("failed"); };
  const results = await Promise.all(headers.map(fn => fn({...req, statusCode:200, responseHeaders:[{name:"Content-Disposition",value:"attachment"}]})));
  assert.ok(results.some(r => r.cancel));
});
