"use strict";

// Both Firefox and managed Chromium register these hooks before dispatch.
// Policy MV3 may release requests on rejected Promises. Always return an
// explicit cancellation on failure, including a cold start or a lost RPC.
function blocking(decide) {
  return async details => {
    try {
      if (platform.protect && !await platform.protect(details)) return {};
      return await decide(details);
    } catch {
      return { cancel: true };
    }
  };
}

async function resolveAddresses(host) {
  const lookup = platform.resolve ? platform.resolve(host) : browser.dns.resolve(host);
  const result = platform.resolve ? await scriptDeadline(lookup, 2200) : await lookup;
  if (!result?.addresses?.length) throw new Error("missing address list");
  return result.addresses;
}

// Every request from an agent tab, including redirects, links, forms and
// subresources, is checked: a page or an injected instruction must not
// reach loopback or LAN services through the user's browser. Host names
// are resolved with the browser's own resolver, so a public name that
// points at a private address is caught too. A tab that ran a script is
// also held to the limits of its taint, even after it left the group.
browser.webRequest.onBeforeRequest.addListener(
  blocking(async (details) => {
    if (details.tabId < 0 && downloading > 0 && (String(details.originUrl || "").startsWith(browser.runtime.getURL("")) ||
        details.initiator === browser.runtime.getURL("").replace(/\/$/, ""))) {
      // browser_download's own fetch and its redirects: the same private
      // network and hub block as in agent tabs.
      return downloadBlocked(details);
    }
    if (details.tabId < 0) {
      // Requests a content script makes with the extension's own fetch or
      // XMLHttpRequest have no tab and no origin (measured on Firefox
      // 157), and so do those of other extensions' content scripts, which
      // look the same. They are refused only while an agent script may be
      // running in a tab: from its start until it returned and sealed the
      // extension world's network calls, plus a short grace. At any other
      // time they are not ours to judge.
      return taints.size && (unsealed.size > 0 || Date.now() < scriptGraceUntil) && !details.originUrl && !details.documentUrl &&
        Date.now() >= tablessLiftedUntil ? cancelled(details, "tabless") : {};
    }
    const lg = loginGuards.get(details.tabId);
    if (loginRequestCancels(lg, details.method, details.url)) {
      return { cancel: true };
    }
    if (lg && lg.secrets.length && carriesSecret(details.url, lg.secrets)) {
      // A page that puts the filled password into an address (a plain GET
      // form, or a script) gets no request. Nothing of the value is kept.
      lg.leaked = true;
      return { cancel: true };
    }
    const lifted = taintLifted.has(details.tabId);
    const own = taints.get(details.tabId);
    if (own && !lifted && taintBlocks(own, details)) {
      return cancelled(details, "taint");
    }
    let tab;
    try {
      tab = await browser.tabs.get(details.tabId);
    } catch (e) {
      return agentTabs.has(details.tabId) ? { cancel: true } : {};
    }
    if (!own) {
      const inherited = inheritTaint(tab);
      if (inherited && !lifted && taintBlocks(inherited, details)) {
        return cancelled(details, "taint");
      }
    }
    if (!inGroup(tab)) {
      return {};
    }
    const target = new URL(details.url);
    const nav = explicitLoad(details);
    const permits = tabPermits.get(details.tabId);
    if (hermesHost(target.host)) {
      const host = target.host.toLowerCase();
      return permits && permits.has(host) ? {} : navigationLimit(details, nav, "hub", host);
    }
    const host = target.hostname.toLowerCase();
    if (allowHosts.has(host) || (permits && permits.has(host))) {
      return {};
    }
    if (privateHost(host)) {
      return navigationLimit(details, nav, "private", host);
    }
    if (parseIPv4(host) || host.startsWith("[")) {
      return {};
    }
    try {
      const addresses = await resolveAddresses(host);
      if (addresses.every(unspecifiedAddress)) {
        // A DNS blocker's answer (0.0.0.0 or ::): Firefox does not connect
        // there either, and there is nothing for the user to allow.
        return { cancel: true };
      }
      return addresses.some(privateAddress) ? navigationLimit(details, nav, "private", host) : {};
    } catch (e) {
      // A name the browser cannot resolve here is not loaded either; failing
      // closed keeps a resolver error from skipping the check.
      return cancelled(details, "dns");
    }
  }),
  { urls: ["http://*/*", "https://*/*", "ws://*/*", "wss://*/*"] },
  ["blocking"],
);

// While browser_login waits for its submit, a POST that a 307 or 308
// redirect would send again to a host outside the login guard's hosts is
// cancelled, so the login form's body never goes to another host. The
// first other answer from an autologin host ends the submitting phase, so
// later posts (a SAML response to the application) go through.
browser.webRequest.onHeadersReceived.addListener(
  blocking(async (details) => {
    const lg = loginGuards.get(details.tabId);
    if (!lg || details.method === "GET" || details.method === "HEAD") {
      return {};
    }
    if (details.statusCode === 307 || details.statusCode === 308) {
      await platform.beforeHeaders?.(details);
      const loc = (details.responseHeaders || []).find((h) => h.name.toLowerCase() === "location");
      return loginRedirectCancels(lg, loc ? loc.value : "", details.url) ? { cancel: true } : {};
    }
    if (details.type === "main_frame" && lg.hosts.has(hostOf(details.url))) {
      lg.submitting = false;
    }
    return {};
  }),
  { urls: ["http://*/*", "https://*/*"] },
  ["blocking", "responseHeaders"],
);

browser.webRequest.onHeadersReceived.addListener(blocking(async (d) => {
  if (!redeemDownloads || !agentTabs.has(d.tabId)) return {};
  await platform.beforeHeaders?.(d);
  const file = downloadResponse(d);
  if (!file) return {};
  const tab = await browser.tabs.get(d.tabId);
  if (!redeemDownloads || !tab || !inGroup(tab)) return {};
  intercept(d.tabId, file);
  return { cancel: true };
}), { urls: ["http://*/*", "https://*/*"], types: ["main_frame", "sub_frame"] }, ["blocking", "responseHeaders"]);

// Publish the operation resolver only after all guards registered.
globalThis.talariaPlatform ??= {
  handler(op) { return OPS[op]; },
};
