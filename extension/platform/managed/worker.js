"use strict";

// Only included in the CI-signed CRX. The ordinary Talaria host has no
// trusted managed ID. Never infer authority from management status alone.
const lookups = new Map();
const dnsDeadline = 1600;
function resolveHost(host) {
  return new Promise((resolve, reject) => {
    if (!port || lookups.size >= 32) return reject(new Error("resolver unavailable"));
    const id = crypto.randomUUID();
    const timer = setTimeout(() => finish(), dnsDeadline + 250);
    function finish(msg) {
      clearTimeout(timer);
      lookups.delete(id);
      if (msg?.ok && Array.isArray(msg.addrs) && msg.addrs.length && msg.addrs.every(a => typeof a === "string" && a)) {
        resolve({ addresses: msg.addrs });
      } else reject(new Error("resolution failed"));
    }
    lookups.set(id, finish);
    try { port.postMessage({ type: "dns_resolve", id, host, deadline_ms: dnsDeadline }); }
    catch { finish(); }
  });
}

// Session state outlives an idle/terminated worker, not a browser restart.
// Restore only entries that still match their numeric group; never infer
// ownership of a new tab from its title or membership. No grants survive.
async function restoreManaged() {
  const { owned } = await browser.storage.session.get("owned");
  if (!owned) return;
  for (const tab of await browser.tabs.query({})) {
    if (tab.groupId === owned.group && owned.tabs.includes(tab.id)) {
      groupId = owned.group;
      agentTabs.add(tab.id);
    }
  }
}
const restored = restoreManaged();
let configured = false;
const managedOps = new Set(["tab_open", "tab_close", "tabs_list", "navigate", "download", "download_chunk", "download_done"]);
globalThis.talariaPlatform = {
  hosts: ["talaria"], manual: true, resolve: resolveHost,
  async identity() {
    const self = await browser.management.getSelf();
    if (self.installType !== "admin") throw new Error("not policy-installed");
    await restored;
    let { installation_id } = await browser.storage.local.get("installation_id");
    if (!installation_id) {
      installation_id = crypto.randomUUID();
      await browser.storage.local.set({ installation_id });
    }
    return { engine: "chromium", installation_id, browser: navigator.userAgent,
      features: [self.installType, "webRequestBlocking", "daemon_dns"] };
  },
  // A cancelled Chrome navigation commits an unscriptable error document
  // after the header listener returns. Bind the ticket to its actual frame
  // document ID, not the transient blank page or a URL that can be reused.
  async downloadDocument(tab, cancelledURL) {
    const end = Date.now() + 3000;
    do {
      const frame = await browser.webNavigation.getFrame({ tabId: tab.id, frameId: 0 });
      if (frame?.documentId && (!cancelledURL || (frame.url === cancelledURL && frame.errorOccurred))) return frame.documentId;
      if (!cancelledURL) break;
      await new Promise(resolve => setTimeout(resolve, 25));
    } while (Date.now() < end);
    throw new Refused("the download's document is gone");
  },
  async saveTabs() {
    await browser.storage.session.set({ owned: { group: groupId, tabs: [...agentTabs] } });
  },
  message(msg) {
    if (msg.type === "config") configured = true;
    if (msg.type === "dns_result") lookups.get(msg.id)?.(msg);
  },
  disconnected() {
    configured = false;
    for (const finish of lookups.values()) finish();
  },
  async protect(details) {
    await restored;
    if (details.tabId < 0) return true;
    if (!agentTabs.has(details.tabId)) return false;
    if (!configured) throw new Error("waiting for configuration");
    return true;
  },
  handler(op, args) {
    if (!configured) throw new Refused("not configured");
    if (op === "check_update") return () => browser.runtime.requestUpdateCheck();
    if (!managedOps.has(op)) throw new CapabilityError("operation unavailable in managed fixture");
    if (args.tab_id !== undefined && !agentTabs.has(args.tab_id)) throw new Refused("not an agent tab");
    return OPS[op];
  },
};
// Listener registration and imports must finish in the first event turn.
// A native connection keeps the worker alive; the alarm provides a bounded
// retry even if the worker goes away before the reconnect timer fires.
browser.alarms.onAlarm.addListener(alarm => {
  if (alarm.name === "native" && !replaced) connect();
});
browser.alarms.create("native", { periodInMinutes: 0.5 });
importScripts("update.js", "loginguard.js", "psl_rules.js", "psl.js", "requests.js", "background.js", "blocker.js");
