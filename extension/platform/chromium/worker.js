"use strict";

// This is a disposable, unpacked fixture driver, never a general browser.
// The host also requires an explicit diagnostic endpoint. No approved host,
// config message or new OPS entry can expand this surface.
const fixtureURL = "http://127.0.0.1:38471/stage-one";
function unsupported() {
  throw new CapabilityError("Unpacked Chromium lacks webRequestBlocking; only the stage-one fixture is available");
}

async function identity() {
  let { installation_id } = await browser.storage.local.get("installation_id");
  if (!installation_id) {
    installation_id = crypto.randomUUID();
    await browser.storage.local.set({ installation_id });
  }
  return { engine: "chromium", installation_id, browser: "Chromium " + (navigator.userAgent.match(/Chrome\/([\d.]+)/)?.[1] || ""),
    features: ["fixture_snapshot", "no_webRequestBlocking"] };
}

// Limit even redirects and subresources, only in the new diagnostic tab.
// The allow rule matches one GET document; this is not a replacement for
// the dynamic Firefox guards. Neither rule touches another tab.
// Tab IDs can span the full signed integer range. Allocate rule IDs
// independently, above any still-live restrictions from a previous worker.
const rulesByTab = new Map();
let nextRule;
async function restrict(id) {
  if (!nextRule) {
    const existing = await browser.declarativeNetRequest.getSessionRules();
    nextRule ??= 1 + Math.max(0, ...existing.map(r => r.id));
  }
  const block = nextRule++, allow = nextRule++;
  rulesByTab.set(id, [block, allow]);
  const tabIds = [id];
  await browser.declarativeNetRequest.updateSessionRules({ addRules: [
    { id: block, priority: 1, action: { type: "block" }, condition: { tabIds, urlFilter: "*",
      resourceTypes: Object.values(browser.declarativeNetRequest.ResourceType) } },
    { id: allow, priority: 2, action: { type: "allow" }, condition: { tabIds, urlFilter: "|" + fixtureURL + "|",
      isUrlFilterCaseSensitive: true, resourceTypes: ["main_frame"], requestMethods: ["get"] } },
  ] });
}
browser.tabs.onRemoved.addListener(id => {
  const removeRuleIds = rulesByTab.get(id);
  if (removeRuleIds) {
    rulesByTab.delete(id);
    browser.declarativeNetRequest.updateSessionRules({ removeRuleIds });
  }
});

function owned(tab) {
  return agentTabs.has(tab.id) && groupId !== null && inGroup(tab) &&
    ["about:blank", fixtureURL].includes(tab.url) && (!tab.pendingUrl || tab.pendingUrl === tab.url);
}
async function fixtureTab(id) {
  if (!agentTabs.has(id)) unsupported();
  const tab = await browser.tabs.get(id);
  if (!owned(tab)) unsupported();
  return tab;
}
async function navigateFixture({ tab_id }) {
  await fixtureTab(tab_id);
  const [loaded] = await Promise.all([waitComplete(tab_id, true), browser.tabs.update(tab_id, { url: fixtureURL })]);
  if (!owned(loaded) || loaded.url !== fixtureURL) unsupported();
  return tabInfo(loaded);
}
async function openFixture({ url }) {
  const tab = await browser.tabs.create({ url: "about:blank", active: false });
  try {
    await addToGroup(tab.id);
    await restrict(tab.id);
    // tabs.create resolves before the initial document commits. Wait only
    // for this new blank tab, never accept a different pending destination.
    const until = Date.now() + 3000;
    for (;;) {
      const current = await browser.tabs.get(tab.id);
      if (owned(current)) break;
      if (current.url || current.pendingUrl !== "about:blank" || Date.now() >= until) unsupported();
      await new Promise(resolve => setTimeout(resolve, 25));
    }
    if (url === fixtureURL) return await navigateFixture({ tab_id: tab.id });
    return tabInfo(await fixtureTab(tab.id));
  } catch (e) {
    await OPS.tab_close({ tab_id: tab.id, reason: "failed open" }).catch(() => {});
    throw e;
  }
}
async function snapshotFixture({ tab_id, interactive_only }) {
  if ((await fixtureTab(tab_id)).url !== fixtureURL) unsupported();
  return composeSnapshotIn(tab_id, interactive_only, null, null, 0, fixtureURL);
}
function handler(op, args) {
  switch (op) {
    case "tabs_list": return async () => ({ tabs: (await browser.tabs.query({})).filter(owned).map(tabInfo) });
    case "tab_open": if (args.url === "about:blank" || args.url === fixtureURL) return openFixture; break;
    case "navigate": if (args.url === fixtureURL) return navigateFixture; break;
    case "snapshot": if (!args.frame && !args.selector && !args.ref) return snapshotFixture; break;
    case "tab_close": return async ({ tab_id }) => { await fixtureTab(tab_id); return OPS.tab_close({ tab_id }); };
  }
  return unsupported();
}

globalThis.talariaPlatform = { identity, handler, manual: true, hosts: ["talaria"] };
importScripts("update.js", "loginguard.js", "psl_rules.js", "psl.js", "background.js");
