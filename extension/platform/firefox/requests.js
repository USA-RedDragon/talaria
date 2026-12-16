"use strict";

// Firefox MV2: register the blocking hooks synchronously, before the shared
// dispatcher can accept a call. The listener bodies use the core's state.
// Every request from an agent tab, including redirects, links, forms and
// subresources, is checked: a page or an injected instruction must not
// reach loopback or LAN services through the user's browser. Host names
// are resolved with the browser's own resolver, so a public name that
// points at a private address is caught too. A tab that ran a script is
// also held to the limits of its taint, even after it left the group.
browser.webRequest.onBeforeRequest.addListener(
  async (details) => {
    if (details.tabId < 0 && downloading > 0 && String(details.originUrl || "").startsWith(browser.runtime.getURL(""))) {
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
      return {};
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
    const permits = tabPermits.get(details.tabId);
    if (hermesHost(target.host)) {
      return permits && permits.has(target.host.toLowerCase()) ? {} : cancelled(details, "hub");
    }
    const host = target.hostname.toLowerCase();
    if (allowHosts.has(host) || (permits && permits.has(host))) {
      return {};
    }
    if (privateHost(host)) {
      return cancelled(details, "private");
    }
    if (parseIPv4(host) || host.startsWith("[")) {
      return {};
    }
    try {
      const rec = await browser.dns.resolve(host);
      if (rec.addresses.length && rec.addresses.every(unspecifiedAddress)) {
        // A DNS blocker's answer (0.0.0.0 or ::): Firefox does not connect
        // there either, and there is nothing for the user to allow.
        return { cancel: true };
      }
      return rec.addresses.some(privateAddress) ? cancelled(details, "private") : {};
    } catch (e) {
      // A name the browser cannot resolve here is not loaded either; failing
      // closed keeps a resolver error from skipping the check.
      return cancelled(details, "dns");
    }
  },
  { urls: ["http://*/*", "https://*/*", "ws://*/*", "wss://*/*"] },
  ["blocking"],
);

// While browser_login waits for its submit, a POST that a 307 or 308
// redirect would send again to a host outside the login guard's hosts is
// cancelled, so the login form's body never goes to another host. The
// first other answer from an autologin host ends the submitting phase, so
// later posts (a SAML response to the application) go through.
browser.webRequest.onHeadersReceived.addListener(
  (details) => {
    const lg = loginGuards.get(details.tabId);
    if (!lg || details.method === "GET" || details.method === "HEAD") {
      return {};
    }
    if (details.statusCode === 307 || details.statusCode === 308) {
      const loc = (details.responseHeaders || []).find((h) => h.name.toLowerCase() === "location");
      return loginRedirectCancels(lg, loc ? loc.value : "", details.url) ? { cancel: true } : {};
    }
    if (details.type === "main_frame" && lg.hosts.has(hostOf(details.url))) {
      lg.submitting = false;
    }
    return {};
  },
  { urls: ["https://*/*"] },
  ["blocking", "responseHeaders"],
);

browser.webRequest.onHeadersReceived.addListener(async (d) => {
  if (!redeemDownloads || !agentTabs.has(d.tabId)) return {};
  const file = downloadResponse(d);
  if (!file) return {};
  const tab = await browser.tabs.get(d.tabId).catch(() => null);
  if (!redeemDownloads || !tab || !inGroup(tab)) return {};
  intercept(d.tabId, file);
  return { cancel: true };
}, { urls: ["http://*/*", "https://*/*"], types: ["main_frame", "sub_frame"] }, ["blocking", "responseHeaders"]);

// Publish the operation resolver only after all guards registered.
globalThis.talariaPlatform = {
  handler(op) { return OPS[op]; },
};
