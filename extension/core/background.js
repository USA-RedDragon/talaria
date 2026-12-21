"use strict";

// Talaria browser control. The ways in are the native messaging port to
// the talaria host and messages from this extension's own page chat
// (pagechat.html): there are no content scripts that listen to the page,
// no external messaging and no web accessible resources.

// The native messaging host. Before the rename to talaria it was
// hermes_device; the extension tries that name too, so it works with a
// computer that has only the old host manifest.
const platform = globalThis.talariaPlatform;
const HOSTS = platform?.hosts || ["talaria", "hermes_device"];
let hostIndex = 0;
const GROUP_TITLE = "Talaria";
const RETRY_MS = 5000;
// STANDBY_MS is how often an extension that another Firefox displaced asks
// to come back. It connects on standby, which the daemon accepts only
// while no other extension is connected, so two Firefoxes never take turns.
const STANDBY_MS = 15000;
const LOAD_TIMEOUT_MS = 30000;
const LOAD_PROBE_MS = 500;
const MAX_TEXT = 100000;
const MAX_EVAL_RESULT = 1000000;
const MAX_WAIT_MS = 30000;
const MAX_SHOT_HEIGHT = 16384;
const MAX_SHOT_PIXELS = 16 * 1024 * 1024;
const LOGIN_FILL_MS = 15000;
const SETTLE_MAX_MS = 20000;
const SETTLE_QUIET_MS = 1200;
const MAX_LOGIN_FILL_MS = 60000;

// Salesforce hosts are "protected sites" (docs/browser.md section 7.1):
// every click and every key press that can activate a control needs the
// user's approval (the plugin passes it once the user allowed it), and
// scripts may never change data there.
const PROTECTED_SUFFIXES = ["force.com", "salesforce.com", "visualforce.com", "cloudforce.com", "salesforce-setup.com",
  "salesforce-sites.com", "documentforce.com", "force-user-content.com"];

// Keys browser_press accepts, with their legacy key codes.
const KEY_CODES = {
  Enter: 13, Tab: 9, Escape: 27, Backspace: 8, Delete: 46, " ": 32, ArrowLeft: 37, ArrowUp: 38, ArrowRight: 39,
  ArrowDown: 40, Home: 36, End: 35, PageUp: 33, PageDown: 34,
};
const KEY_ALIASES = {
  esc: "Escape", escape: "Escape", enter: "Enter", return: "Enter", tab: "Tab", space: " ", spacebar: " ",
  backspace: "Backspace", delete: "Delete", del: "Delete", up: "ArrowUp", down: "ArrowDown", left: "ArrowLeft",
  right: "ArrowRight", arrowup: "ArrowUp", arrowdown: "ArrowDown", arrowleft: "ArrowLeft", arrowright: "ArrowRight",
  home: "Home", end: "End", pageup: "PageUp", pagedown: "PageDown",
};
const MODIFIERS = {
  control: "ctrlKey", ctrl: "ctrlKey", shift: "shiftKey", alt: "altKey", option: "altKey", meta: "metaKey", cmd: "metaKey",
  command: "metaKey",
};

// Publish the port only after hello. The updater starts synchronously and
// hello carries any status it reports while we await browser/build info.
let port = null;
let connecting = false;
// replaced is set when the daemon took a newer connection (another Firefox
// with this extension). This one then retries on standby, and takes over at
// once on a click on its button.
let replaced = false;
let groupId = null;
let inflight = 0;
// updateState and updateVersion are what the daemon is told about the
// extension's own update (update.js): "checking", "current", "pending",
// "throttled" or "error", and the version that waits.
let updateState = "";
let updateVersion = "";
const agentTabs = new Set();
// Hosts on loopback or private networks that the device allows, from the
// daemon's config message. Everything else private is blocked in agent tabs.
let allowHosts = new Set();
// Sites from the device config where, as on Salesforce, every click asks.
let confirmHosts = [];
// Exact hosts from the device config where browser_login may submit the
// login form that Firefox filled from its saved logins (docs/browser.md
// section 7.4). The plugin cannot change this list.
let autologinHosts = new Set();
// Per autologin host, the visible label of the sign-in method button that
// browser_login clicks on a method picker (section 7.4). Set only by the
// device config; the plugin cannot change it.
let autologinMethods = new Map();
// loginGuards holds, per tab, the hosts a login submit may post to while
// browser_login waits for the result (docs/browser.md section 7.4).
const loginGuards = new Map();
let loginBusy = false;

// The daemon's hub.url, from its config message. Agent tabs may not open
// the hub.
let hubHost = "";
let hubURL = "";
// The hub's id of this device, from the config message once the daemon's
// exec leg connected. The page chat names it, so its chat uses this
// Firefox.
let deviceID = "";

// pageGrants holds, per hub chat (session id), the user's tabs that the
// page chat let that chat read: read_text and snapshot of these tabs work
// for requests of that session, as for agent tabs (docs/browser.md
// section 6.2). Each message from the page chat replaces its chat's grant.
const pageGrants = new Map();
const PAGE_GRANT_MS = 30 * 60 * 1000;
const MAX_PAGE_TABS = 50;
const SESSION_RE = /^[A-Za-z0-9_.:-]{1,200}$/;

// Refused marks an error the extension chose: the device reports it with
// code "refused" instead of "failed".
class CapabilityError extends Error {}

class Refused extends Error {
  // allow, when set, names the check that refused ({ kind, host }): the plugin
  // can ask the user and send the action again with "<kind> <host>" in
  // guard.allow, which lets that one check pass (docs/browser.md section 7.5).
  // The message then ends with " [allow:<kind> <host>]".
  constructor(message, allow) {
    super(allow ? message + " [allow:" + allow.kind + " " + (allow.host || "-") + "]" : message);
    this.allow = allow || null;
  }
}

// allows reports whether the plugin passed the user's answer for the check
// kind on host in the guard.
function allows(g, kind, host) {
  return Array.isArray(g && g.allow) && g.allow.includes(kind + " " + (host || "-"));
}

// The badge says "on" while the extension is connected to the talaria
// daemon, in a dark green that reads on light and dark toolbars. The title
// carries the same state in words, so the color is not the only signal.
const BADGE_ON = "#167a42";
const BADGE_BUSY = "#2f6fde";

function setStatus(text, badge) {
  const action = browser.browserAction || browser.action;
  action.setTitle({ title: "Talaria: " + text });
  action.setBadgeText({ text: badge });
  action.setBadgeBackgroundColor({ color: badge === "on" ? BADGE_ON : BADGE_BUSY });
  action.setBadgeTextColor({ color: "#ffffff" });
}

function showStatus() {
  if (inflight > 0) {
    return;
  }
  if (port) {
    setStatus("connected", "on");
  } else if (replaced) {
    setStatus("another Firefox took over; open this button to use this one", "");
  } else {
    setStatus("not connected", "");
  }
}

async function connect() {
  if (port || connecting) {
    return;
  }
  const p = browser.runtime.connectNative(HOSTS[hostIndex]);
  let answered = false;
  connecting = true;
  p.onMessage.addListener((msg) => {
    answered = true;
    return onMessage(msg);
  });
  p.onDisconnect.addListener(() => {
    if (!answered) {
      hostIndex = (hostIndex + 1) % HOSTS.length;
    }
    connecting = false;
    redeemDownloads = false;
    port = null;
    platform?.disconnected?.();
    showStatus();
    setTimeout(connect, replaced ? STANDBY_MS : RETRY_MS);
  });
  try {
    const info = platform?.identity ? await platform.identity() : await firefoxIdentity();
    p.postMessage({
      type: "hello",
      version: browser.runtime.getManifest().version,
      build: await ownBuild(),
      install_type: await installType(),
      ...(replaced ? { standby: true } : {}),
      ...info,
      update: updateState,
      update_version: updateVersion,
    });
    port = p;
    connecting = false;
    showStatus();
  } catch (e) {
    // The port went away before the hello; onDisconnect retries.
  }
}

// installType is how the browser installed this extension: "normal" for a
// release, "development" for an unpacked or temporary add-on (a test
// harness), which the daemon never lets displace an installed one.
async function installType() {
  try {
    return String((await browser.management.getSelf()).installType || "");
  } catch (e) {
    return "";
  }
}

async function firefoxIdentity() {
  const info = await browser.runtime.getBrowserInfo();
  return { browser: info.name + " " + info.version, features: FEATURES };
}

// FEATURES names what this extension can do. A tool call that needs one the
// extension lacks stops with the name; keep the plugin's FEATURES_SINCE
// (plugin/device/browser.py) in step.
const FEATURES = ["script_ref_own_hosts", "upload", "download", "trusted_contenteditable_type"];

// ownBuild is the digest of this extension's files that the daemon's build
// wrote to build.txt (extension/embed.go), or "" without one. The
// daemon compares it with the extension it ships.
let buildRead = null;
function ownBuild() {
  if (!buildRead) {
    buildRead = fetch(browser.runtime.getURL("build.txt")).then((r) => (r.ok ? r.text() : ""))
      .then((s) => (/^[0-9a-f]{16}$/.test(s.trim()) ? s.trim() : ""), () => "");
  }
  return buildRead;
}

// talariaPasskeySend carries the passkey module's reverse-RPC calls to the
// daemon over the native port; background.js owns the port.
globalThis.talariaPasskeySend = (m) => {
  if (port) port.postMessage(m);
};

async function onMessage(msg) {
  if (msg) platform?.message?.(msg);
  if (msg && msg.type === "passkey_result") {
    globalThis.talariaPasskey?.daemonAnswer(msg);
    return;
  }
  if (msg && msg.type === "config") {
    // The daemon took this connection: any standby is over.
    replaced = false;
    globalThis.talariaPasskey?.config(msg);
    allowHosts = new Set((msg.allow_hosts || []).map((h) => h.toLowerCase()));
    confirmHosts = (msg.confirm_hosts || []).map((h) => String(h).toLowerCase().replace(/\.$/, "")).filter(Boolean);
    autologinHosts = new Set((msg.autologin_hosts || []).map((h) => String(h).toLowerCase().replace(/\.$/, "")).filter(Boolean));
    autologinMethods = new Map(Object.entries(msg.autologin_methods || {})
      .map(([h, l]) => [String(h).toLowerCase().replace(/\.$/, ""), String(l)])
      .filter(([h, l]) => h && l && autologinHosts.has(h)));
    hubHost = hostPortOf(msg.hub_url);
    hubURL = hubHost ? new URL(msg.hub_url).origin : "";
    deviceID = typeof msg.device_id === "string" ? msg.device_id : "";
    // A daemon or plugin newer than this extension means a fix may wait in
    // an update that Firefox has not fetched yet.
    // Older plugins discard tickets. Leave downloads entirely to Firefox
    // until the connected plugin advertises a version that can redeem one.
    redeemDownloads = compareVersions(msg.plugin_version, "0.32.63") >= 0;
    updater.noteVersions(msg.daemon_version, msg.plugin_version);
    return;
  }
  if (msg && msg.type === "replaced") {
    replaced = true;
    showStatus();
    return;
  }
  if (!msg || msg.type !== "request") {
    return;
  }
  if (msg.args && typeof msg.args === "object" && typeof msg.args.tab_id === "number") {
    msg.args.tab_id = resolveAlias(msg.args.tab_id);
  }
  let reply;
  inflight++;
  setStatus("working: " + msg.op, "...");
  try {
    const handler = platform.handler(msg.op, msg.args || {});
    if (!handler) {
      throw new Refused("unknown op " + msg.op);
    }
    const passkeyWhy = globalThis.talariaPasskey?.guardOp(msg.op, msg.args || {});
    if (passkeyWhy) {
      throw new Refused(passkeyWhy);
    }
    if (downloadActions.has(msg.op)) intercepted.delete(msg.args?.tab_id);
    reply = { type: "response", id: msg.id, ok: true, result: await handler(msg.args || {}) };
    if (downloadActions.has(msg.op)) await attachDownload(reply.result);
    const blocked = drainBlocked();
    if (blocked && reply.result && typeof reply.result === "object" && !Array.isArray(reply.result)) {
      reply.result.blocked_requests = blocked;
    } else if (blocked) {
      blocked.forEach((n) => blockedNotes.set(n.tab_id, { tab_id: n.tab_id, count: n.count, hosts: new Set(n.hosts),
        kinds: new Set(n.kinds) }));
    }
  } catch (e) {
    reply = {
      type: "response", id: msg.id, ok: false, code: e instanceof CapabilityError ? "capability_missing" : e instanceof Refused ? "refused" : "failed",
      error: String(e && e.message ? e.message : e),
    };
  }
  if (--inflight === 0) {
    showStatus();
    updater.tryReload();
  }
  if (port) {
    port.postMessage(reply);
  }
}


// reportUpdate tells the daemon how the extension's own update stands, so
// browser_status can say so.
function reportUpdate(state, version) {
  updateState = state;
  updateVersion = version || "";
  if (port) {
    port.postMessage({ type: "update_status", update: updateState, update_version: updateVersion });
  }
}

// The extension updates itself (update.js) instead of waiting for Firefox's
// daily check, and reloads for an update only while no agent action, batch,
// script or login is in flight.
const updater = createUpdater({
  runtime: platform?.manual ? { reload: () => browser.runtime.reload() } : browser.runtime,
  ownVersion: browser.runtime.getManifest().version,
  busy: () => inflight > 0 || loginBusy,
  report: reportUpdate,
});
browser.runtime.onUpdateAvailable.addListener((details) => updater.onUpdateAvailable(details));

// Script state per tab (docs/browser.md section 7.2). taints holds the
// network limits of a tab that ran browser_eval: the sites it may still
// reach and whether it may only read. scripted marks tabs whose content
// script world ran agent code: the action helpers there cannot be trusted
// until the agent navigates the tab again.
const taints = new Map();
const scripted = new Set();
// unsealed holds tabs whose extension world may still run agent code that
// can use the extension's own fetch (see sealCode). scriptGraceUntil keeps
// the window open a moment after a script returns, for a request it sent
// just before. Together they say when a request without a tab might be an
// agent script's.
const unsealed = new Set();
let scriptGraceUntil = 0;
const SCRIPT_GRACE_MS = 2000;
// SCRIPT_MAX_MS bounds an agent script's run. With the wait before it and the
// page load after it, browser_eval stays inside the plugin's 120 s.
const SCRIPT_MAX_MS = 55000;
const SCRIPT_OVERRAN = Symbol("overran");

// scriptDeadline resolves with p's value, or with SCRIPT_OVERRAN when p has
// not settled within ms.
function scriptDeadline(p, ms) {
  let timer;
  const late = new Promise((resolve) => {
    timer = setTimeout(() => resolve(SCRIPT_OVERRAN), ms);
  });
  return Promise.race([p, late]).finally(() => clearTimeout(timer));
}
// everScripted holds tabs that ran a script at any time. They may not go
// back, so a page that ran agent code is never restored from the history
// cache without its limits.
const everScripted = new Set();
// frameNums maps a tab's Firefox frame ids to the short numbers in refs
// (f1, f2, ...), which stay the same for a frame while the tab lives.
const frameNums = new Map();

// Firefox can tear down the native port before an async query completes.
// Keep only IDs, and report the intent before removal as well as the events
// Firefox actually delivers. An external close cannot distinguish the user
// from the page or Firefox itself; an EOF alone is not a browser exit.
const openWindows = new Set();
const closeReasons = new Map();
const windowReasons = new Map();
function reportClose(op, tab, win, reason, before, after) {
  try {
    port?.postMessage({ type: "event", op, args: { tab, win, reason, before, after } });
  } catch (e) { /* disconnected during shutdown */ }
}
browser.windows.getAll().then(wins => wins.forEach(w => openWindows.add(w.id)), () => {});
browser.windows.onCreated.addListener(w => openWindows.add(w.id));
browser.windows.onRemoved.addListener(win => {
  openWindows.delete(win);
  reportClose("window_closed", 0, win, windowReasons.get(win) || "user, page or Firefox",
    openWindows.size + 1, openWindows.size);
  windowReasons.delete(win);
});

browser.tabs.onRemoved.addListener((tabId, removeInfo) => {
  if (agentTabs.has(tabId)) {
    const win = removeInfo.windowId;
    const reason = closeReasons.get(tabId) || "user, page or Firefox";
    const closing = removeInfo.isWindowClosing;
    const after = openWindows.size - Number(closing && openWindows.has(win));
    if (closing && openWindows.has(win)) windowReasons.set(win, reason);
    reportClose("agent_tab_closed", tabId, win, reason, after + Number(closing), after);
  }
  closeReasons.delete(tabId);
  noteRemoval(tabId, removeInfo, agentTabs.has(tabId));
  agentTabs.delete(tabId);
  taints.delete(tabId);
  scripted.delete(tabId);
  unsealed.delete(tabId);
  knownTabs.delete(tabId);
  everScripted.delete(tabId);
  frameNums.delete(tabId);
  loginGuards.delete(tabId);
});

// removals keeps why each agent tab went away, newest last, so the plugin
// can log a close line for every tab (the tab_removals op) and a later call
// that names the tab says who closed it instead of a bare "Invalid tab ID".
// selfRemoving holds the tabs this extension is closing and the op doing it;
// any other removal came from the user, Firefox or a page.
const REMOVALS_MAX = 100;
const removals = [];
let removalSeq = 0;
const selfRemoving = new Map();

function describeRemoval(rec) {
  if (rec.by === "talaria") {
    return "closed by Talaria (" + rec.op + ")";
  }
  return "not closed by Talaria: the user, Firefox or a page closed it" +
    (rec.window_closing ? " together with its window" : "");
}

function noteRemoval(tabId, removeInfo, wasAgent) {
  const op = selfRemoving.get(tabId);
  selfRemoving.delete(tabId);
  if (!wasAgent) {
    return null;
  }
  const rec = {
    seq: ++removalSeq, tab_id: tabId, at: Date.now(),
    window_id: removeInfo && removeInfo.windowId !== undefined ? removeInfo.windowId : null,
    window_closing: !!(removeInfo && removeInfo.isWindowClosing),
    by: op ? "talaria" : "other", op: op || "",
  };
  rec.why = describeRemoval(rec);
  removals.push(rec);
  while (removals.length > REMOVALS_MAX) {
    removals.shift();
  }
  return rec;
}

// removalError is the error for a tab that tabs.get could not find: Firefox's
// own message, with who closed the tab when this extension saw it go.
function removalError(tabId, e) {
  const msg = String(e && e.message ? e.message : e);
  if (!/invalid tab id|no tab with id/i.test(msg)) {
    return e;
  }
  let rec = null;
  for (let i = removals.length - 1; i >= 0 && !rec; i--) {
    rec = removals[i].tab_id === tabId ? removals[i] : null;
  }
  if (!rec) {
    return new Error(msg + " (no close of tab " + tabId + " was seen: it was not an agent tab, or the extension restarted since)");
  }
  return new Error(msg + " (tab " + tabId + " was " + rec.why + ", " + Math.round((Date.now() - rec.at) / 1000) + " s ago)");
}

// tabAlias maps a tab id that Firefox replaced (a tab it swapped for another
// one, or one that a window move gave a new id) to the id that took over, so
// the agent keeps using the id it has. noteIdChange carries the tab's script
// limits over: they must not be lost with the old id.
const tabAlias = new Map();
function noteIdChange(oldId, newId) {
  if (oldId === newId || oldId === undefined || newId === undefined) {
    return;
  }
  tabAlias.set(oldId, newId);
  if (agentTabs.has(oldId)) {
    agentTabs.add(newId);
  }
  for (const m of [taints, tabPermits, frameNums, loginGuards]) {
    if (m.has(oldId)) {
      m.set(newId, m.get(oldId));
    }
  }
  for (const set of [scripted, unsealed, everScripted, taintLifted]) {
    if (set.has(oldId)) {
      set.add(newId);
    }
  }
  while (tabAlias.size > 200) {
    tabAlias.delete(tabAlias.keys().next().value);
  }
}
function resolveAlias(id) {
  let n = 0;
  while (tabAlias.has(id) && n++ < 8) {
    id = tabAlias.get(id);
  }
  return id;
}
if (browser.tabs.onReplaced) {
  browser.tabs.onReplaced.addListener((added, removed) => noteIdChange(removed, added));
}

// A tab that a scripted tab opens inherits its limits.
browser.tabs.onCreated.addListener((tab) => {
  inheritTaint(tab);
  knownTabs.add(tab.id);
});
// knownTabs holds the tabs that existed when the opener's limits were last
// checked: a tab inherits limits only if it was created after its opener
// got them, never later (a tab the user opened from a tab that only later
// ran a script keeps working).
const knownTabs = new Set();
browser.tabs.query({}).then((tabs) => tabs.forEach((t) => knownTabs.add(t.id)), () => {});

function inheritTaint(tab) {
  const from = tab.openerTabId !== undefined ? taints.get(tab.openerTabId) : undefined;
  if (from && !taints.has(tab.id) && !knownTabs.has(tab.id)) {
    taints.set(tab.id, { sites: new Map(from.sites), page: new Set(from.page), allowed: new Set() });
    scripted.add(tab.id);
    everScripted.add(tab.id);
  }
  return taints.get(tab.id);
}

// taintBlocks reports whether a tab with taint t may not send request d:
// it goes to a host outside the page's own (the registrable domains of the
// sites the script ran on, and the hosts that answered the page before the
// script ran) that the user did not allow, or it is not a GET or HEAD (or it
// opens a WebSocket) where scripts may only read. t.sites maps each site to
// whether writes are approved there; t.page holds the hosts that answered
// the page; t.pageAny lets a skill's read-only script leave the page its own
// loading with any method; t.allowed holds the sites the user allowed.
// blockedNotes counts, per tab (-1 for requests with no tab), the requests
// the checks below cancelled while no tool call could ask the user. The next
// response of any op carries them as blocked_requests, so the plugin can tell
// the agent and offer the user to lift the limit (op lift_limits).
const blockedNotes = new Map();
// Tabs whose script taint the user lifted, and until when requests with no
// tab are let through during scripts.
const taintLifted = new Set();
let tablessLiftedUntil = 0;
const TABLESS_LIFT_MS = 10 * 60 * 1000;

function cancelled(d, kind) {
  const key = d.tabId;
  let n = blockedNotes.get(key);
  if (!n) {
    n = { tab_id: key, count: 0, hosts: new Set(), kinds: new Set() };
    blockedNotes.set(key, n);
  }
  n.count++;
  if (n.hosts.size < 8) {
    n.hosts.add(hostPortOf(d.url) || "?");
  }
  n.kinds.add(kind);
  return { cancel: true };
}

function drainBlocked() {
  if (!blockedNotes.size) {
    return null;
  }
  const out = [...blockedNotes.values()].slice(0, 10).map((n) => ({ tab_id: n.tab_id, count: n.count, hosts: [...n.hosts],
    kinds: [...n.kinds].sort() }));
  blockedNotes.clear();
  return out;
}

function taintBlocks(t, d) {
  let host;
  try {
    host = new URL(d.url).hostname;
  } catch (e) {
    return true;
  }
  host = host.toLowerCase();
  const site = siteOf(host);
  let writes;
  if (t.sites.has(site)) {
    writes = t.sites.get(site);
  } else {
    const reg = registrableDomain(host);
    for (const [s, w] of t.sites) {
      if (registrableDomain(s) === reg) {
        writes = writes || w;
      }
    }
    if (writes === undefined && t.page && t.page.has(host)) {
      writes = [...t.sites.values()].some(Boolean);
    }
  }
  if (writes === undefined) {
    return !(t.allowed && t.allowed.has(site));
  }
  return !writes && !t.pageAny && (d.type === "websocket" || (d.method !== "GET" && d.method !== "HEAD"));
}

function protectedHost(host) {
  const h = String(host || "").toLowerCase().replace(/\.$/, "");
  return PROTECTED_SUFFIXES.concat(confirmHosts).some((s) => h === s || h.endsWith("." + s));
}

// autologinHost reports whether host is one of the device's
// browser.autologin-hosts. Exact host names, no subdomains.
function autologinHost(host) {
  return autologinHosts.has(String(host || "").toLowerCase().replace(/\.$/, ""));
}

function hostOf(url) {
  try {
    return new URL(url).hostname.toLowerCase();
  } catch (e) {
    return "";
  }
}

function frameNum(tabId, frameId) {
  if (!frameId) {
    return 0;
  }
  let m = frameNums.get(tabId);
  if (!m) {
    m = { byNum: new Map(), byId: new Map(), next: 1 };
    frameNums.set(tabId, m);
  }
  let n = m.byId.get(frameId);
  if (n === undefined) {
    n = m.next++;
    m.byId.set(frameId, n);
    m.byNum.set(n, frameId);
  }
  return n;
}

// frameKey is the stable part of a frame's address: the URL without its query
// and fragment.
function frameKey(url) {
  const s = String(url || "");
  const i = s.search(/[?#]/);
  return i < 0 ? s : s.slice(0, i);
}

// probeFrames lists the tab's live frames as [{frameId, url}].
async function probeFrames(tabId) {
  const res = await browser.scripting.executeScript({ target: { tabId, allFrames: true }, func: () => location.href });
  return res.filter((r) => r && !r.error && typeof r.result === "string").map((r) => ({ frameId: r.frameId, url: r.result }));
}

// syncFrames reads the tab's live frames and keeps the numbers of the
// snapshots (f1, f2, ...) on the frames they were given to. A frame that a page
// replaced (Lightning re-renders its report iframe) gets a new Firefox frame id;
// when a numbered frame's id is gone and one new frame has the same address
// (query and fragment aside), the number moves to it. It also records each
// numbered frame's address and its place among the frames of that address.
async function syncFrames(tabId) {
  const live = await probeFrames(tabId);
  const m = frameNums.get(tabId);
  if (!m) {
    return live;
  }
  if (!m.keys) {
    m.keys = new Map();
  }
  const liveIds = new Set(live.map((f) => f.frameId));
  const ordOf = new Map();
  const seenKeys = new Map();
  for (const f of live.slice().sort((a, b) => a.frameId - b.frameId)) {
    const k = frameKey(f.url);
    const o = seenKeys.get(k) || 0;
    seenKeys.set(k, o + 1);
    ordOf.set(f.frameId, o);
  }
  for (const [n, id] of [...m.byNum]) {
    const key = m.keys.get(n);
    if (liveIds.has(id)) {
      const f = live.find((x) => x.frameId === id);
      m.keys.set(n, { url: frameKey(f.url), ord: ordOf.get(id) });
      continue;
    }
    if (!key) {
      continue;
    }
    const fresh = live.filter((f) => f.frameId && !m.byId.has(f.frameId) && frameKey(f.url) === key.url);
    if (!fresh.length) {
      continue;
    }
    const pick = fresh.find((f) => ordOf.get(f.frameId) === key.ord) || fresh[0];
    m.byId.delete(id);
    m.byId.set(pick.frameId, n);
    m.byNum.set(n, pick.frameId);
    m.keys.set(n, { url: frameKey(pick.url), ord: ordOf.get(pick.frameId) });
  }
  return live;
}

// frameIdOf turns a frame name into Firefox's frame id, now: "" is the top
// frame; "f2" is the frame the snapshot called f2, found again by its address
// when the page replaced it; anything else is part of a frame's URL or a CSS
// selector of its iframe in the page.
async function frameIdOf(tabId, name) {
  if (!name) {
    return 0;
  }
  const spec = String(name).trim();
  const fm = /^f(\d{1,6})$/.exec(spec);
  if (fm) {
    const ids = frameNums.get(tabId);
    const num = Number(fm[1]);
    if (!ids || !ids.byNum.has(num)) {
      throw new Refused("unknown frame " + spec.slice(0, 20) + "; take a new snapshot");
    }
    const live = await syncFrames(tabId);
    const id = ids.byNum.get(num);
    if (live.some((f) => f.frameId === id)) {
      return id;
    }
    const key = ids.keys && ids.keys.get(num);
    throw new Refused("frame " + spec + (key ? " (" + key.url + ")" : "") + " is gone: the page replaced or removed it; " +
      "take a new snapshot");
  }
  if (spec.length > 500) {
    throw new Refused("frame is too long; use a frame name such as f2, part of its URL, or a CSS selector");
  }
  const bySelector = async () => {
    const res = await inAllFrames(tabId, (sel) => {
      try {
        const el = document.querySelector(sel);
        if (el && (el.tagName === "IFRAME" || el.tagName === "FRAME")) {
          return { id: globalThis.__hermesFrameId(el) };
        }
      } catch (e) {
        // not a selector, or a frame Firefox cannot name
      }
      return { id: null };
    }, [spec], true);
    const hit = res.find((r) => r.result && r.result.id);
    return hit ? hit.result.id : 0;
  };
  const byUrl = async () => {
    const hits = (await probeFrames(tabId)).filter((f) => f.frameId && f.url.toLowerCase().includes(spec.toLowerCase()));
    if (hits.length > 1) {
      throw new Refused("frame " + JSON.stringify(spec.slice(0, 60)) + " matches " + hits.length + " frames (" +
        hits.slice(0, 5).map((f) => frameKey(f.url)).join(", ") + "); use more of the URL or a CSS selector");
    }
    return hits.length ? hits[0].frameId : 0;
  };
  const selectorFirst = /^(iframe|frame|#|\[|\.)/i.test(spec);
  const id = selectorFirst ? (await bySelector()) || (await byUrl()) : (await byUrl()) || (await bySelector());
  if (!id) {
    throw new Refused("no frame matches " + JSON.stringify(spec.slice(0, 60)) + " as a frame name, part of a URL or a CSS " +
      "selector of an iframe; take a new snapshot");
  }
  frameNum(tabId, id);
  await syncFrames(tabId);
  return id;
}

// parseRef splits a ref such as "e12" or "f2e12" into its frame and the
// frame's own ref.
async function parseRef(tabId, ref) {
  const m = /^@?(f\d{1,6})?(e\d{1,6})$/.exec(String(ref || ""));
  if (!m) {
    throw new Refused("bad ref " + String(ref).slice(0, 20) + "; use a ref from the last snapshot, such as e12 or f1e3");
  }
  return { frameId: await frameIdOf(tabId, m[1]), ref: m[2] };
}

// parseKey reads a key such as "Enter", "Shift+Tab" or "Control+a".
function parseKey(text) {
  const raw = String(text || "");
  const plus = raw.endsWith("++") || raw === "+";
  const parts = (plus ? raw.slice(0, -1) : raw).split("+");
  let name = plus ? "+" : parts.pop();
  if (plus && parts.length && parts[parts.length - 1] === "") {
    parts.pop();
  }
  const key = { key: "", ctrlKey: false, shiftKey: false, altKey: false, metaKey: false };
  for (const p of parts) {
    const m = MODIFIERS[p.trim().toLowerCase()];
    if (!m) {
      throw new Refused("unknown modifier " + p.slice(0, 20) + "; use Control, Shift, Alt or Meta");
    }
    key[m] = true;
  }
  name = name || "";
  if (name.length === 1) {
    key.key = name;
  } else {
    key.key = KEY_ALIASES[name.trim().toLowerCase()] || "";
    if (!key.key) {
      throw new Refused("unknown key " + name.slice(0, 20) + "; use Enter, Tab, Escape, Space, Backspace, Delete, an " +
        "arrow, Home, End, PageUp, PageDown or one character");
    }
  }
  key.code = KEY_CODES[key.key] || key.key.toUpperCase().charCodeAt(0);
  key.activates = key.key === "Enter" || key.key === " ";
  return key;
}


async function addToGroup(tabId) {
  agentTabs.add(tabId);
  if (!browser.tabs.group) {
    return;
  }
  try {
    if (groupId !== null) {
      await browser.tabs.group({ tabIds: [tabId], groupId });
      return;
    }
  } catch (e) {
    groupId = null;
  }
  groupId = await browser.tabs.group({ tabIds: [tabId] });
  await browser.tabGroups.update(groupId, { title: GROUP_TITLE, color: "purple" });
}

// inGroup reports whether the agent may act on tab: it must be in the
// Talaria tab group, so a tab the user drags out of the group is no longer
// the agent's. Without the tab groups API, the tabs the agent opened.
function inGroup(tab) {
  if (platform?.protect && !agentTabs.has(tab.id)) return false;
  return groupId !== null ? tab.groupId === groupId : agentTabs.has(tab.id);
}

// agentTab returns the tab if the agent may act on it. Unless anyURL is
// set, the tab must also show an http or https page, so a tab that went
// back or redirected to file: or about: cannot be read. With sessions (the
// session and its ancestors), a tab the page chat granted to one of them
// also counts; only reads pass sessions.
async function agentTab(tabId, anyURL, sessions) {
  let tab;
  try {
    tab = await browser.tabs.get(tabId);
  } catch (e) {
    throw removalError(tabId, e);
  }
  if (!inGroup(tab) && !(Array.isArray(sessions) && sessions.some((s) => typeof s === "string" && granted(s, tab)))) {
    throw new Refused("tab " + tabId + " is not in the Talaria tab group");
  }

  if (!anyURL && !/^https?:/.test(tab.url || "")) {
    throw new Refused("tab " + tabId + " shows " + String(tab.url).split(":")[0] + ": content, which the agent may not use");
  }
  return tab;
}

// pageTab reports whether the page chat may offer tab to the agent: an
// http or https page that is not the hub.
function pageTab(tab) {
  return /^https?:/.test(tab.url || "") && !hermesHost(hostPortOf(tab.url));
}

function granted(session, tab) {
  const g = pageGrants.get(session);
  if (!g || g.until < Date.now()) {
    pageGrants.delete(session);
    return false;
  }
  return g.tabs.has(tab.id) && pageTab(tab);
}

// grantPage lets session read tabIds, the tabs the user's page chat
// message covers, and returns those it may read.
async function grantPage(session, tabIds) {
  if (typeof session !== "string" || !SESSION_RE.test(session) || !Array.isArray(tabIds)) {
    throw new Error("bad grant");
  }
  const tabs = new Set();
  for (const id of tabIds.slice(0, MAX_PAGE_TABS)) {
    try {
      const tab = await browser.tabs.get(id);
      if (pageTab(tab)) {
        tabs.add(tab.id);
      }
    } catch (e) {
      // The tab closed.
    }
  }
  for (const [k, g] of pageGrants) {
    if (g.until < Date.now()) {
      pageGrants.delete(k);
    }
  }
  pageGrants.set(session, { tabs, until: Date.now() + PAGE_GRANT_MS });
  return Array.from(tabs);
}

function pageState() {
  return { connected: Boolean(port), replaced, hub_url: hubURL, device_id: deviceID,
    version: browser.runtime.getManifest().version };
}

// The page chat (pagechat.html, the toolbar popup and the sidebar) asks
// for the hub and this device, and grants its chat the tabs a message
// covers. Only this extension's own pages may.
browser.runtime.onMessage.addListener((msg, sender) => {
  if (sender.id !== browser.runtime.id) {
    return undefined;
  }
  // The passkey relay (the isolated content script) and the extension's own
  // passkey windows both talk to the background here.
  if (msg && msg.type === "passkey_ceremony") {
    return globalThis.talariaPasskey.ceremony(msg, sender);
  }
  if (msg && msg.type === "passkey_ui") {
    return globalThis.talariaPasskey.uiCommand(msg, sender);
  }
  if (!String(sender.url || "").startsWith(browser.runtime.getURL("pagechat.html"))) {
    return undefined;
  }
  if (msg && msg.type === "page_open") {
    if (!port) {
      replaced = false;
      connect();
    }
    return Promise.resolve(pageState());
  }
  if (msg && msg.type === "page_grant") {
    return grantPage(msg.session, msg.tabs).then((tabs) => ({ tabs }));
  }
  return undefined;
});

// siteOf is the host name without a leading "www.", the unit the user
// approves (docs/browser.md section 7). The plugin uses the same rule.
function siteOf(host) {
  const h = String(host || "").toLowerCase().replace(/\.$/, "");
  return h.startsWith("www.") ? h.slice(4) : h;
}

// checkVisit refuses a navigation to another site than from (a host, or
// "" for a new tab) unless the plugin approved that site in guard.
function checkVisit(target, from, guard) {
  const to = siteOf(new URL(target).hostname);
  const approved = ((guard && guard.visit_hosts) || []).map(siteOf);
  if (to !== siteOf(from) && !approved.includes(to) && !allows(guard, "visit", to)) {
    throw new Refused("opening " + to + " needs the user's approval", { kind: "visit", host: to });
  }
}

// hostPortOf is url's host with its port, lower case, or "".
function hostPortOf(url) {
  try {
    return url ? new URL(url).host.toLowerCase() : "";
  } catch (e) {
    return "";
  }
}

// hermesHost reports whether host (with its port) is the daemon's hub.
// Agent tabs may not open it, so the agent cannot use the user's hub
// session, for example to pair another computer.
function hermesHost(host) {
  return hubHost !== "" && String(host || "").toLowerCase().replace(/\.$/, "") === hubHost;
}

// checkURL refuses a URL an agent tab may not open. The hub and loopback
// or private hosts are allowed when the user allowed them on a card (guard
// allow "hub <host>" or "private <host>"); permitTab then lets that tab's
// requests reach the host.
function checkURL(url, guard) {
  const u = new URL(url);
  if (u.protocol !== "https:" && u.protocol !== "http:") {
    throw new Refused("only http and https URLs are allowed, got " + u.protocol);
  }
  if (hermesHost(u.host) && !allows(guard, "hub", u.host.toLowerCase())) {
    throw new Refused("opening the Talaria hub in an agent tab needs the user's OK, since the tab has the user's hub " +
      "session", { kind: "hub", host: u.host.toLowerCase() });
  }
  const name = u.hostname.toLowerCase();
  if (privateHost(u.hostname) && !allowHosts.has(name) && !allows(guard, "private", name)) {
    throw new Refused(u.hostname + " is on a loopback or private network; opening it needs the user's OK",
      { kind: "private", host: name });
  }
  return u.href;
}

// tabPermits holds, per tab, the hub and private hosts the user allowed for
// it, so the request check lets them through.
const tabPermits = new Map();

function permitTab(tabId, url, guard) {
  const u = new URL(url);
  const add = (h) => {
    if (!tabPermits.has(tabId)) {
      tabPermits.set(tabId, new Set());
    }
    tabPermits.get(tabId).add(h);
  };
  if (allows(guard, "hub", u.host.toLowerCase())) {
    add(u.host.toLowerCase());
  }
  if (allows(guard, "private", u.hostname.toLowerCase())) {
    add(u.hostname.toLowerCase());
  }
}

function ipv4Private(a) {
  const [x, y] = a;
  return x === 0 || x === 10 || x === 127 || (x === 169 && y === 254) || (x === 172 && y >= 16 && y < 32) ||
    (x === 192 && y === 168) || (x === 100 && y >= 64 && y < 128);
}

function parseIPv4(h) {
  const m = /^(\d{1,3})\.(\d{1,3})\.(\d{1,3})\.(\d{1,3})$/.exec(h);
  return m ? m.slice(1).map(Number) : null;
}

// privateAddress reports whether an IP literal is loopback, private,
// link-local, CGNAT (Tailscale) or unspecified.
function privateAddress(ip) {
  const h = ip.replace(/^\[|\]$/g, "").toLowerCase();
  const v4 = parseIPv4(h);
  if (v4) {
    return ipv4Private(v4);
  }
  if (!h.includes(":")) {
    return false;
  }
  const mapped = /::ffff:(\d+\.\d+\.\d+\.\d+)$/.exec(h);
  if (mapped) {
    return ipv4Private(parseIPv4(mapped[1]) || [0]);
  }
  // WHATWG URLs write an IPv4-mapped address in hex: [::ffff:7f00:1].
  // NAT64 (64:ff9b::/96) embeds an IPv4 address the same way.
  const hex = /^(?:::ffff|64:ff9b:):([0-9a-f]{1,4}):([0-9a-f]{1,4})$/.exec(h);
  if (hex) {
    const hi = parseInt(hex[1], 16);
    const lo = parseInt(hex[2], 16);
    return ipv4Private([hi >> 8, hi & 255, lo >> 8, lo & 255]);
  }
  return h === "::" || h === "::1" || /^f[cd]/.test(h) || /^fe[89ab]/.test(h);
}

function unspecifiedAddress(ip) {
  const h = String(ip).replace(/^\[|\]$/g, "").toLowerCase();
  return h === "0.0.0.0" || h === "::" || h === "0:0:0:0:0:0:0:0";
}

function privateHost(host) {
  const h = host.toLowerCase().replace(/\.$/, "");
  return h === "localhost" || h.endsWith(".localhost") || h.endsWith(".local") || h.endsWith(".internal") ||
    h.endsWith(".home.arpa") || privateAddress(h);
}

// carriesSecret reports whether the path or query of an address holds one
// of the secrets, as typed, percent-encoded or form-encoded, or after the
// address is decoded. The host is not looked at.
function carriesSecret(raw, secrets) {
  let u;
  try {
    u = new URL(raw);
  } catch (e) {
    return false;
  }
  const rest = u.pathname + u.search + u.hash;
  const views = new Set([rest]);
  let cur = rest;
  for (let i = 0; i < 3; i++) {
    try {
      cur = decodeURIComponent(cur.replace(/\+/g, " "));
    } catch (e) {
      break;
    }
    views.add(cur);
  }
  try {
    views.add(decodeURIComponent(rest));
  } catch (e) {
    // not valid percent-encoding: the raw view still counts
  }
  for (const secret of secrets) {
    const enc = [secret, encodeURIComponent(secret), encodeURI(secret), encodeURIComponent(secret).replace(/%20/g, "+")];
    for (const v of views) {
      if (enc.some((e) => e && v.includes(e))) {
        return true;
      }
    }
  }
  return false;
}

// downloadBlocked cancels a request of browser_download's fetch to the
// hub or to a loopback or private host, other than the one the user let
// the download reach.
async function downloadBlocked(details) {
  const u = new URL(details.url);
  const host = u.hostname.toLowerCase();
  if (downloadHosts.has(host) || downloadHosts.has(u.host.toLowerCase())) {
    return {};
  }
  if (hermesHost(u.host)) {
    return { cancel: true };
  }
  if (allowHosts.has(host)) {
    return {};
  }
  if (privateHost(host)) {
    return { cancel: true };
  }
  if (parseIPv4(host) || host.startsWith("[")) {
    return {};
  }
  try {
    return (await resolveAddresses(host)).some(privateAddress) ? { cancel: true } : {};
  } catch (e) {
    return { cancel: true };
  }
}

// A download can reach the picker before Firefox adds it to the download
// list. Stop it at response headers; the existing daemon pulls the file on
// the plugin's next call. Never match global downloads by URL or filename.
let redeemDownloads = false;
const downloadTickets = new Map();
function issueDownload(tabId, documentId, file, now = Date.now()) {
  const token = crypto.randomUUID();
  const expires = now + 10000;
  downloadTickets.set(token, { tabId, documentId, file, expires });
  setTimeout(() => downloadTickets.delete(token), 10000);
  return { token, url: file.url };
}
function takeDownload(token, tabId, documentId, url, now = Date.now()) {
  const ticket = downloadTickets.get(token);
  downloadTickets.delete(token);
  if (!ticket || ticket.tabId !== tabId || ticket.documentId !== documentId ||
      ticket.file.url !== url || now >= ticket.expires) {
    throw new Refused("the intercepted download expired or does not match this tab, document and URL");
  }
  return ticket.file;
}
// End download tickets

// A detached <a download> has no event path, and blob: and data: have no
// HTTP headers. Catch click() in both worlds for the action only. Resolve
// the bytes here, not by giving page code a privileged background fetch.
function watchAnchors(max) {
  const restores = [];
  let file;
  function capture(a) {
    if (!(a instanceof HTMLAnchorElement) || !a.hasAttribute("download") || !a.href) return false;
    const u = new URL(a.href);
    const local = u.protocol === "blob:" || u.protocol === "data:";
    if (!local && (u.origin !== location.origin || !/^https?:$/.test(u.protocol))) return false;
    const name = a.download || "download";
    // Start reading synchronously: pages revoke their object URL immediately after click().
    file = (async () => {
      const response = await (local ? fetch(u.href) : content.fetch(u.href, { redirect: "error" }));
      if (!response.ok) throw new Error("download returned HTTP " + response.status);
      const reader = response.body.getReader();
      const chunks = [];
      let size = 0;
      for (;;) {
        const { done, value } = await reader.read();
        if (done) break;
        size += value.length;
        if (size > max) {
          reader.cancel();
          throw new Error("download exceeds the size limit");
        }
        chunks.push(value);
      }
      return { name, url: u.protocol === "data:" ? "data:sha256," + Array.from(new Uint8Array(
        await crypto.subtle.digest("SHA-256", new TextEncoder().encode(u.href))), (b) => b.toString(16).padStart(2, "0")).join("") : u.href, type: response.headers.get("content-type"),
        bytes: await new Blob(chunks).arrayBuffer() };
    })().catch((error) => ({ error: String(error) }));
    return true;
  }
  const onClick = (e) => {
    if (!e.defaultPrevented && capture(e.composedPath().find((x) => x instanceof HTMLAnchorElement))) e.preventDefault();
  };
  window.addEventListener("click", onClick, true);
  const nativeClick = HTMLElement.prototype.click;
  for (const proto of [HTMLAnchorElement.prototype, window.wrappedJSObject.HTMLAnchorElement.prototype]) {
    const prior = Object.getOwnPropertyDescriptor(proto, "click");
    const click = function () {
      if (!capture(this)) return nativeClick.call(this);
    };
    try {
      if (proto === HTMLAnchorElement.prototype) Object.defineProperty(proto, "click", { value: click, configurable: true });
      else exportFunction(click, proto, { defineAs: "click" });
      restores.push(() => {
        if (prior) Object.defineProperty(proto, "click", prior);
        else delete proto.click;
      });
    } catch (_) { /* A page may have frozen its own prototype. */ }
  }
  globalThis.__talariaFinishAnchors = () => {
    window.removeEventListener("click", onClick, true);
    for (const restore of restores) restore();
    delete globalThis.__talariaFinishAnchors;
    return file || null;
  };
}

async function captureAnchors(tabId, frameId, act) {
  if (!redeemDownloads) return act();
  await inFrame(tabId, frameId, watchAnchors, [MAX_DOWNLOAD_BYTES]);
  try {
    return await act();
  } finally {
    // An ordinary navigation may already have destroyed this document.
    const file = await inFrame(tabId, frameId, () => globalThis.__talariaFinishAnchors?.()).catch(() => null);
    if (file?.error) throw new Error(file.error);
    if (file?.bytes instanceof ArrayBuffer && file.bytes.byteLength <= MAX_DOWNLOAD_BYTES) {
      intercept(tabId, { method: "GET", url: String(file.url), name: String(file.name),
        type: String(file.type || ""), bytes: new Uint8Array(file.bytes) });
    }
  }
}

function stageDownload(bytes, type, name, url, status) {
  const id = crypto.randomUUID();
  downloads.set(id, bytes);
  setTimeout(() => downloads.delete(id), UPLOAD_TTL_MS);
  return { download_id: id, size: bytes.length, type, status, url, name };
}

const downloadActions = new Set(["tab_open", "navigate", "back", "click", "press", "type", "select", "eval"]);
const intercepted = new Map();
const downloadListeners = new Map();
function intercept(tabId, file) {
  intercepted.set(tabId, file);
  downloadListeners.get(tabId)?.();
}
function downloadResponse(details) {
  const header = (name) => (details.responseHeaders || []).find((h) => h.name.toLowerCase() === name)?.value || "";
  const disposition = header("content-disposition");
  const mime = header("content-type").split(";")[0].trim().toLowerCase();
  if (details.statusCode < 200 || details.statusCode >= 300 || details.statusCode === 204) return null;
  // Do not turn renderable documents (in particular PDF, JSON and XML) into files.
  const binary = mime.startsWith("application/") &&
    !/^application\/(?:pdf|json|xml|xhtml\+xml|javascript|x-javascript|[^;]+\+(?:xml|json))$/.test(mime);
  if (!/^\s*attachment\b/i.test(disposition) && !binary && mime !== "text/csv") return null;
  return { url: details.url, method: details.method };
}
async function downloadDocument(tabId, cancelledURL) {
  const tab = await agentTab(tabId, true);
  if (platform?.downloadDocument) return platform.downloadDocument(tab, cancelledURL);
  if (tab.url === "about:blank") return "blank:" + tabId;
  const state = await documentState(tabId);
  if (!state) throw new Refused("the download's document is gone");
  return state.origin;
}
async function attachDownload(result) {
  const id = result?.tab_id;
  const file = intercepted.get(id);
  if (!file) return;
  intercepted.delete(id);
  if (file.method !== "GET") throw new Refused("stopped a download rather than replay a " + file.method + " request");
  result.pending_download = issueDownload(id, await downloadDocument(id, file.url), file);
}

const explicitLoads = new Map();

function explicitLoad(d) {
  const nav = explicitLoads.get(d.tabId);
  if (!nav || d.type !== "main_frame" || (d.method !== "GET" && d.method !== "HEAD")) return null;
  if (nav.requestId === undefined && d.url.split("#", 1)[0] === nav.url.split("#", 1)[0]) {
    nav.requestId = d.requestId;
  }
  return nav.requestId === d.requestId ? nav : null;
}

function navigationLimit(d, nav, kind, host) {
  if (!nav || explicitLoads.get(d.tabId) !== nav) return cancelled(d, kind);
  if (allows(nav.guard, kind, host)) {
    permitTab(d.tabId, d.url, nav.guard);
    return {};
  }
  const reason = kind === "hub" ? "navigation reaches the Talaria hub" : "navigation reaches a loopback or private network";
  nav.refusal = new Refused(reason, { kind, host });
  return { cancel: true };
}

// waitComplete resolves when the tab finishes loading an http(s) page.
// With fresh set it ignores the tab's current state and waits for the next
// load; register it before starting the navigation. A page whose status
// stays "loading" (Salesforce Lightning keeps long-polls and streams open)
// does not hold it: once the new document is interactive (origin is the
// time origin of the document before, so the old page does not count) it
// resolves. On a timeout the error says what it waited on.
function waitComplete(tabId, fresh, origin, nav) {
  if (nav) explicitLoads.set(tabId, nav);
  return new Promise((resolve, reject) => {
    let last = null;
    let probing = false;
    const timer = setTimeout(() => {
      done();
      const seen = last ? " (" + (last.url || "no address").split(/[?#]/)[0] + ", status " + last.status + ", document " +
        (last.ready || "not readable") + ")" : "";
      reject(new Error("page load timed out after " + Math.round(LOAD_TIMEOUT_MS / 1000) + " s waiting for the tab to " +
        "finish loading" + seen));
    }, LOAD_TIMEOUT_MS);
    const isNewPage = (tab, doc) => !nav?.beforeURL || tab.url !== nav.beforeURL ||
      (doc && origin != null && doc.origin !== origin);
    const listener = (id, change, tab) => {
      if (id === tabId && change.status === "complete" && tab.url !== "about:blank" && isNewPage(tab)) {
        done();
        resolve(tab);
      }
    };
    const probe = setInterval(async () => {
      if (probing) {
        return;
      }
      probing = true;
      try {
        const tab = await browser.tabs.get(tabId);
        last = { url: tab.url, status: tab.status };
        if (tab.status === "complete" && tab.url !== "about:blank" && isNewPage(tab)) {
          done();
          resolve(tab);
          return;
        }
        if (!/^https?:/.test(tab.url || "") || (tab.status !== "loading" && !(nav?.beforeURL && tab.status === "complete"))) {
          return;
        }
        const doc = await documentState(tabId);
        last.ready = doc && doc.ready;
        if (doc && doc.ready !== "loading" && (origin == null || doc.origin !== origin) && isNewPage(tab, doc)) {
          done();
          resolve(tab);
        }
      } catch (e) {
        // The tab is changing documents; look again.
      } finally {
        probing = false;
      }
    }, LOAD_PROBE_MS);
    const done = () => {
      clearTimeout(timer);
      clearInterval(probe);
      browser.tabs.onUpdated.removeListener(listener);
      browser.webRequest?.onErrorOccurred.removeListener(onError);
      if (nav) browser.webRequest?.onCompleted.removeListener(onComplete);
      downloadListeners.delete(tabId);
      if (nav && explicitLoads.get(tabId) === nav) explicitLoads.delete(tabId);
    };
    const isRequest = d => nav?.requestId !== undefined && d.requestId === nav.requestId;
    const onError = d => {
      const cancelled = ["NS_ERROR_ABORT", "net::ERR_BLOCKED_BY_CLIENT"].includes(d.error);
      if (d.tabId !== tabId || d.type !== "main_frame" || (nav?.requestId !== undefined ? !isRequest(d) : !cancelled)) return;
      done();
      reject((isRequest(d) && nav.refusal) || new Error((cancelled ? "navigation cancelled: " : "navigation failed: ") + d.error));
    };
    const onComplete = d => {
      if (d.tabId !== tabId || !isRequest(d) || (d.statusCode !== 204 && d.statusCode !== 205)) return;
      done();
      reject(new Error("navigation returned HTTP " + d.statusCode + " without a document"));
    };
    const topFrames = { urls: ["http://*/*", "https://*/*"], types: ["main_frame"] };
    browser.webRequest?.onErrorOccurred.addListener(onError, topFrames);
    if (nav) browser.webRequest?.onCompleted.addListener(onComplete, topFrames);
    downloadListeners.set(tabId, () => {
      done();
      browser.tabs.get(tabId).then(resolve, reject);
    });
    browser.tabs.onUpdated.addListener(listener);
    if (fresh) {
      return;
    }
    browser.tabs.get(tabId).then(
      (tab) => {
        if (tab.status === "complete" && tab.url !== "about:blank") {
          done();
          resolve(tab);
        }
      },
      (e) => {
        done();
        reject(e);
      },
    );
  });
}

// documentState reads the top document's readyState and time origin (which
// differs between two documents), or null where no script can run.
async function documentState(tabId) {
  try {
    if (!browser.tabs.executeScript) {
      const [r] = await browser.scripting.executeScript({ target: { tabId, frameIds: [0] },
        func: () => ({ ready: document.readyState, origin: performance.timeOrigin }) });
      return r?.result || null;
    }
    const [r] = await browser.tabs.executeScript(tabId, {
      code: "({ ready: document.readyState, origin: performance.timeOrigin })", frameId: 0, runAt: "document_start",
    });
    return r && typeof r === "object" ? r : null;
  } catch (e) {
    return null;
  }
}

// settle waits for a navigation that an action may have started.
async function settle(tabId) {
  await new Promise((r) => setTimeout(r, 300));
  const tab = await browser.tabs.get(tabId);
  return tab.status === "loading" ? waitComplete(tabId) : tab;
}

// settleNav waits, up to maxMs, until the tab stops navigating: its status is
// complete and its address has not changed for quietMs. A sign-in goes through
// several redirects (an account chooser, then the identity provider, then back
// to the site), and a page read in between is a transient one. It returns the
// last tab it saw, whether or not it settled.
async function settleNav(tabId, maxMs, quietMs) {
  const deadline = Date.now() + (maxMs || SETTLE_MAX_MS);
  const quiet = quietMs || SETTLE_QUIET_MS;
  let tab = await browser.tabs.get(tabId);
  let url = tab.url;
  let since = Date.now();
  while (Date.now() < deadline) {
    await new Promise((r) => setTimeout(r, 150));
    tab = await browser.tabs.get(tabId);
    if (tab.url !== url || tab.status === "loading" || tab.url === "about:blank") {
      url = tab.url;
      since = Date.now();
    } else if (Date.now() - since >= quiet) {
      return tab;
    }
  }
  return tab;
}

// loadIn navigates an agent tab for the agent. A tab that ran a script
// first goes to about:blank, which needs no request, so the scripted page
// is gone before its limits end; then the new page loads without them.
async function loadIn(tabId, url, guard) {
  if (taints.has(tabId) || scripted.has(tabId)) {
    await browser.tabs.update(tabId, { url: "about:blank" });
    const deadline = Date.now() + 10000;
    for (;;) {
      const tab = await browser.tabs.get(tabId);
      if (tab.url === "about:blank" && tab.status === "complete") {
        break;
      }
      if (Date.now() > deadline) {
        throw new Error("the page that ran a script did not unload");
      }
      await new Promise((r) => setTimeout(r, 100));
    }
    taints.delete(tabId);
    scripted.delete(tabId);
    unsealed.delete(tabId);
  }
  const beforeURL = guard && (await browser.tabs.get(tabId)).url;
  const before = await documentState(tabId);
  const [loaded] = await Promise.all([
    waitComplete(tabId, true, before?.origin, guard && { url, guard, beforeURL }),
    browser.tabs.update(tabId, { url }),
  ]);
  return loaded;
}

// lastActivity holds, per tab, when the tab last started or finished a
// request or finished loading a page. A script waits for a quiet page
// (pageQuiet) before it runs: a page that is still loading (Salesforce
// Lightning loads a record with POSTs to /aura after the document is
// complete) would have those requests cancelled by the script's limits.
// The load's end counts because the requests of the page's load handlers
// can reach us after the tab reports complete, and a request's end counts
// because its answer is what starts the page's next request.
const lastActivity = new Map();
// Fetch/XHR can outlast QUIET_MS. Track concurrent requests separately so
// an unrelated response cannot make the page look idle before the slow one.
const pendingFetches = new Map();
function finishRequest(d) {
  const pending = pendingFetches.get(d.tabId);
  if (pending && pending.delete(d.requestId) && !pending.size) {
    pendingFetches.delete(d.tabId);
  }
  noteActivity(d);
}
function noteActivity(d) {
  if (d.tabId >= 0) {
    lastActivity.set(d.tabId, Date.now());
  }
}
browser.webRequest?.onBeforeRequest.addListener((d) => {
  noteActivity(d);
  if (d.tabId >= 0 && d.type === "xmlhttprequest") {
    const pending = pendingFetches.get(d.tabId) || new Set();
    pending.add(d.requestId);
    pendingFetches.set(d.tabId, pending);
  }
  if (d.tabId >= 0 && d.type === "main_frame") {
    pendingFetches.delete(d.tabId);
    pageHosts.set(d.tabId, new Set());
  }
}, { urls: ["http://*/*", "https://*/*", "ws://*/*", "wss://*/*"] });
browser.webRequest?.onCompleted.addListener(finishRequest, { urls: ["http://*/*", "https://*/*", "ws://*/*", "wss://*/*"] });
browser.webRequest?.onErrorOccurred.addListener(finishRequest, { urls: ["http://*/*", "https://*/*", "ws://*/*", "wss://*/*"] });
browser.tabs.onUpdated.addListener((tabId, info) => {
  if (info.status === "complete") {
    noteActivity({ tabId });
  }
}, ...(browser.browserAction ? [{ properties: ["status"] }] : []));
// pageHosts holds, per tab, the hosts that answered the tab's current page
// while no script limited it: the page's own hosts (a CDN, a static host).
const pageHosts = new Map();
browser.webRequest?.onResponseStarted.addListener((d) => {
  if (d.tabId < 0 || (taints.has(d.tabId) && !taintLifted.has(d.tabId))) {
    return;
  }
  const h = hostOf(d.url);
  const set = pageHosts.get(d.tabId);
  if (h && set && set.size < 64) {
    set.add(h);
  }
}, { urls: ["http://*/*", "https://*/*", "ws://*/*", "wss://*/*"] });
browser.tabs.onRemoved.addListener((tabId) => {
  lastActivity.delete(tabId);
  pendingFetches.delete(tabId);
  intercepted.delete(tabId);
  downloadListeners.delete(tabId);
  pageHosts.delete(tabId);
  tabPermits.delete(tabId);
  taintLifted.delete(tabId);
  blockedNotes.delete(tabId);
});
const QUIET_MS = 600;
const QUIET_MAX_MS = 10000;

// pageQuiet waits until the tab has finished loading and neither loaded nor
// started or finished a request for QUIET_MS, at most QUIET_MAX_MS (a page
// that polls is never quiet).
async function pageQuiet(tabId) {
  const deadline = Date.now() + QUIET_MAX_MS;
  for (;;) {
    const tab = await browser.tabs.get(tabId);
    const idle = Date.now() - (lastActivity.get(tabId) || 0);
    if ((tab.status === "complete" && !pendingFetches.has(tabId) && idle >= QUIET_MS) || Date.now() >= deadline) {
      return;
    }
    await new Promise((r) => setTimeout(r, Math.max(50, Math.min(QUIET_MS - idle, 200))));
  }
}

// tabScrollOf returns the top frame's scroll position, clamped numbers.
async function tabScrollOf(tabId) {
  const [s] = await browser.tabs.executeScript(tabId, { code: "[window.scrollX, window.scrollY]", frameId: 0 });
  return (Array.isArray(s) ? s : [0, 0]).slice(0, 2).map((v) => (Number.isFinite(v) && v > 0 ? Math.min(Math.round(v), 1e7) : 0));
}

async function tabScrollTo(tabId, x, y) {
  const [ok] = await browser.tabs.executeScript(tabId, { frameId: 0,
    code: "window.scrollTo(" + x + ", " + y + "); Math.abs(window.scrollX - " + x + ") < 2 && Math.abs(window.scrollY - " + y + ") < 2" });
  return ok === true;
}

// resetAfterScript loads the page again after a read-only script returned,
// the way browser_navigate does (about:blank first, so the page that ran
// the script is gone before its limits end), at the address the browser
// had before the script ran, never one the script set. The page then works
// again, its own writes included, and clicks are allowed. Values the script
// left on window are gone. The scroll position comes back as far as the new
// page allows within a few seconds.
async function resetAfterScript(tabId, url, scroll) {
  await loadIn(tabId, url);
  const [x, y] = scroll || [0, 0];
  if (!(x > 0 || y > 0)) {
    return;
  }
  const deadline = Date.now() + 3000;
  for (;;) {
    let ok = false;
    try {
      ok = await tabScrollTo(tabId, x, y);
    } catch (e) {
      // The page may still be swapping documents; try again.
    }
    if (ok || Date.now() >= deadline) {
      return;
    }
    await new Promise((r) => setTimeout(r, 250));
  }
}

async function inFrame(tabId, frameId, func, args, withHelpers) {
  const target = { tabId, frameIds: [frameId] };
  if (withHelpers) {
    await browser.scripting.executeScript({ target, func: installHelpers });
  }
  const [res] = await browser.scripting.executeScript({ target, func, args: args || [] });
  if (!res) {
    throw new Error("the frame is gone; take a new snapshot");
  }
  if (res.error) {
    throw new Error(String(res.error));
  }
  return res.result;
}

// inAllFrames runs func in every frame of the tab and returns
// [{frameId, result}] for the frames that answered.
async function inAllFrames(tabId, func, args, withHelpers) {
  const target = { tabId, allFrames: true };
  if (withHelpers) {
    await browser.scripting.executeScript({ target, func: installHelpers });
  }
  const res = await browser.scripting.executeScript({ target, func, args: args || [] });
  return res.filter((r) => r && !r.error && r.result !== undefined && r.result !== null);
}

async function inPage(tabId, func, args, withHelpers) {
  return inFrame(tabId, 0, func, args, withHelpers);
}

function tabInfo(tab) {
  return { tab_id: tab.id, url: tab.url, title: tab.title, active: tab.active, group_id: tab.groupId, agent: inGroup(tab) };
}

// tabSensitive lists the kinds of secret fields in any frame of the tab.
async function tabSensitive(tabId) {
  const all = await inAllFrames(tabId, pageInspect, ["", false], true);
  return [...new Set(all.flatMap((r) => r.result.sensitive || []))].sort();
}

// prepare checks an action on an agent tab before it runs and returns the
// frame and the frame's own ref. kind is click, type, submit (type with
// submit), key (a key press), activate (Enter or Space) or hover.
async function prepare(tabId, ref, kind, guard) {
  const tab = await agentTab(tabId);
  const g = guard || {};
  if (kind !== "hover" && scripted.has(tabId) && !allows(g, "scripted", hostOf(tab.url))) {
    throw new Refused("this tab ran a script that could have changed the page's helpers, so clicks, typing and key " +
      "presses in it need the user's OK until browser_navigate loads a page again", { kind: "scripted", host: hostOf(tab.url) });
  }
  const { frameId, ref: local } = ref ? await parseRef(tabId, ref) : { frameId: 0, ref: "" };
  if (kind === "hover") {
    return { frameId, local };
  }
  const frameHost = String(await inFrame(tabId, frameId, () => location.hostname) || "").toLowerCase();
  if ((kind === "click" || kind === "submit" || kind === "activate") &&
    (protectedHost(hostOf(tab.url)) || protectedHost(frameHost)) && !g.confirmed &&
    !allows(g, "click", siteOf(hostOf(tab.url)))) {
    const topHost = hostOf(tab.url);
    const site = (h) => (h.startsWith("www.") ? h.slice(4) : h);
    const ruleHost = frameHost && frameHost !== topHost && protectedHost(topHost) && protectedHost(frameHost) ? topHost :
      (frameHost || topHost);
    throw new Refused("on Salesforce (and the sites in browser.confirm-hosts) every click and every Enter or Space key " +
      "press needs the user's approval, and the plugin passed none for this " + kind + " (page host " + topHost +
      ", frame host " + (frameHost || "none") + "; it needs the approval rule browser:click:" + site(ruleHost) + ")",
    { kind: "click", host: siteOf(hostOf(tab.url)) });
  }
  const sensitive = await tabSensitive(tabId);
  // A click on a sign-in method button or account entry needs no person: the page
  // function checks the element (not a field, no password form, no filled password).
  const loginClick = Boolean(g.login_click) && kind === "click" && sensitive.every((x) => x === "password");
  if (sensitive.includes("password") && (autologinHost(hostOf(tab.url)) || autologinHost(frameHost)) && !g.login_page &&
    !loginClick) {
    throw new Refused("this is a login page on a host in browser.autologin-hosts; clicks, typing and key presses here " +
      "need the user's OK on each action, and the plugin passed none (an older plugin). Use browser_login, or update Talaria");
  }
  if (sensitive.length && !g.sensitive && !loginClick && !allows(g, "sensitive", hostOf(tab.url))) {
    throw new Refused("this page has " + sensitive.join(", ") + " fields; the user must confirm each action here",
      { kind: "sensitive", host: hostOf(tab.url) });
  }
  return { frameId, local };
}

// pageGuard is the guard the page functions check right before they act,
// with the device's autologin hosts, which the plugin cannot set.
function pageGuard(guard) {
  return Object.assign({}, guard || {}, { autologin_hosts: [...autologinHosts] });
}

// onLoginPage reports whether the tab shows a host in
// browser.autologin-hosts, at the top or in a frame, and has a password
// field. Screenshots and selector waits are refused there.
async function onLoginPage(tab) {
  if (!autologinHosts.size) {
    return false;
  }
  const hosts = await inAllFrames(tab.id, () => (/^https?:$/.test(location.protocol) ? location.hostname.toLowerCase() : null));
  if (!autologinHost(hostOf(tab.url)) && !hosts.some((r) => autologinHost(r.result))) {
    return false;
  }
  return (await tabSensitive(tab.id)).includes("password");
}

// visibleSoon waits up to ms for the tab's page to be visible.
async function visibleSoon(tabId, ms) {
  const end = Date.now() + ms;
  for (;;) {
    let seen = null;
    try {
      seen = await inPage(tabId, pageVisibility);
    } catch (e) {
      seen = null; // the page is loading
    }
    if (seen && seen.visibility === "visible") {
      return true;
    }
    if (Date.now() >= end) {
      return false;
    }
    await new Promise((r) => setTimeout(r, 150));
  }
}

// keepIdAfterMove makes the agent's tab id keep working when a window move
// gave the tab a new one (Firefox keeps the id when it moves a tab; this
// covers a Firefox that does not): the only tab of the new window is it.
async function keepIdAfterMove(oldId, windowId) {
  try {
    const tabs = await browser.tabs.query({ windowId });
    if (tabs.length === 1 && tabs[0].id !== oldId) {
      noteIdChange(oldId, tabs[0].id);
    }
  } catch (e) {
    // A window that is gone has no tab to follow.
  }
}

// activate shows tab in its window, and the window when it is minimized,
// and returns what restore needs to put things back. On Wayland Firefox is
// not told when the compositor minimizes its window (windows.get still says
// normal or maximized), so a page that stays hidden gets its window
// focused, and when that does not show it either, the tab moves into a new
// window of its own until restore moves it back.
async function activate(tab) {
  const before = { tabId: tab.id, windowId: tab.windowId, prev: null, minimized: false, moved: null, shown: "" };
  if (!tab.active) {
    const [prev] = await browser.tabs.query({ active: true, windowId: tab.windowId });
    before.prev = prev ? prev.id : null;
    await browser.tabs.update(tab.id, { active: true });
  }
  const win = await browser.windows.get(tab.windowId);
  if (win.state === "minimized") {
    before.minimized = true;
    await browser.windows.update(tab.windowId, { state: "normal" });
  }
  if (await visibleSoon(tab.id, 1000)) {
    return before;
  }
  try {
    await browser.windows.update(tab.windowId, { focused: true });
  } catch (e) {
    // A window that cannot take focus still gets the new window below.
  }
  if (await visibleSoon(tab.id, 1500)) {
    before.shown = "focus";
    return before;
  }
  // Moving the last tab out destroys the window restore needs. Leave a
  // blank behind in that case, even when Firefox was launched by Talaria.
  const siblings = await browser.tabs.query({ windowId: tab.windowId });
  if (!siblings.some(t => t.id !== tab.id)) {
    await browser.tabs.create({ windowId: tab.windowId, url: "about:blank", active: false });
  }
  const { index } = await agentTab(tab.id, true);
  const own = await browser.windows.create({ tabId: tab.id, focused: true });
  await keepIdAfterMove(tab.id, own.id);
  before.moved = { index, windowId: own.id };
  before.shown = "window";
  await visibleSoon(tab.id, 3000);
  return before;
}

// restore makes the previously active tab active again, and minimizes the
// window again, unless the user changed the active tab meanwhile. A tab
// that activate moved into a window of its own goes back to its place and
// its tab group; the emptied window closes.
async function restore(before) {
  let restored = false;
  try {
    if (before.moved) {
      before.tabId = resolveAlias(before.tabId);
      const current = await browser.tabs.get(before.tabId);
      if (current.windowId !== before.moved.windowId) return false;
      // Only a move into a still-open destination may empty the login
      // window. Never remove the window (it may now have other tabs).
      await browser.windows.get(before.windowId);
      windowReasons.set(current.windowId, "login restore");
      try {
        const [back] = await browser.tabs.move(before.tabId, { windowId: before.windowId, index: before.moved.index });
        if (back && back.id !== before.tabId) {
          noteIdChange(before.tabId, back.id);
          before.tabId = back.id;
        }
      } finally {
        const win = before.moved.windowId;
        if (await browser.windows.get(win).catch(() => null)) windowReasons.delete(win);
      }
      await addToGroup(before.tabId);
      if (before.prev !== null) {
        await browser.tabs.update(before.prev, { active: true });
      }
      return true;
    }
    const [now] = await browser.tabs.query({ active: true, windowId: before.windowId });
    if (before.prev !== null && now && now.id === before.tabId) {
      await browser.tabs.update(before.prev, { active: true });
      restored = true;
    }
    if (before.minimized) {
      await browser.windows.update(before.windowId, { state: "minimized" });
    }
  } catch (e) {
    // A tab or window the user closed meanwhile needs nothing restored.
  }
  return restored;
}

// pageVisibility reads what Firefox's login autofill waits for.
function pageVisibility() {
  return { visibility: document.visibilityState, ready: document.readyState, focus: document.hasFocus() };
}

// pageLogin finds the one visible password field of the top frame and its
// username field, the way Firefox's login autofill does for a simple form,
// and reports only whether each is filled. With submit it also submits
// that form, after checking that the page and the form's target are on an
// autologin host and that it stays in this tab. It never
// returns a field value. It is self-contained, so nothing a page or an
// earlier script left in this world is used.
function pageLogin(hosts, tabHost, submit) {
  const allowed = new Set(hosts);
  if (location.protocol !== "https:") {
    return { error: "the page is not https" };
  }
  const here = location.hostname.toLowerCase();
  if (here !== tabHost || !allowed.has(here)) {
    return { error: "the page's host " + here + " is not the tab's autologin host" };
  }
  const shown = (el) => {
    const r = el.getBoundingClientRect();
    if (r.width === 0 && r.height === 0) {
      return false;
    }
    const s = getComputedStyle(el);
    return s.visibility !== "hidden" && s.display !== "none";
  };
  const passwords = [...document.querySelectorAll("input[type=password]")].filter(shown);
  const out = { visibility: document.visibilityState, ready: document.readyState, passwords: passwords.length };
  if (passwords.length !== 1) {
    return out;
  }
  const pw = passwords[0];
  const form = pw.form;
  const fields = form ? [...form.elements] : [...document.querySelectorAll("input")];
  const texty = (f) => f.tagName === "INPUT" && ["text", "email", "tel", "search", ""].includes(f.type) && shown(f);
  let user = fields.find((f) => texty(f) && /\b(username|email)\b/.test((f.getAttribute("autocomplete") || "").toLowerCase()));
  if (!user) {
    for (let i = fields.indexOf(pw) - 1; i >= 0; i--) {
      if (texty(fields[i])) {
        user = fields[i];
        break;
      }
    }
  }
  let autofilled = false;
  try {
    autofilled = pw.matches(":autofill");
  } catch (e) {
    autofilled = false;
  }
  Object.assign(out, {
    form: Boolean(form), password_filled: pw.value !== "", username_present: Boolean(user),
    username_filled: Boolean(user) && user.value !== "", autofilled,
    new_password: /new-password/.test((pw.getAttribute("autocomplete") || "").toLowerCase()),
  });
  if (!submit) {
    return out;
  }
  if (submit === "secret") {
    // Only for the background script's address guard; it is never returned
    // to the agent.
    return { secret: pw.value };
  }
  if (!form) {
    return Object.assign(out, { error: "the password field is not in a form" });
  }
  if (!out.password_filled || !out.username_filled) {
    return Object.assign(out, { error: "the login form is no longer filled" });
  }
  // Read the form through its prototype, so fields named "action" or
  // "method" cannot stand in for the form's own values.
  const get = (name) => Reflect.apply(Object.getOwnPropertyDescriptor(HTMLFormElement.prototype, name).get, form, []);
  const isSubmit = (e) => !e.disabled && ((e.tagName === "BUTTON" && e.type === "submit") ||
    (e.tagName === "INPUT" && (e.type === "submit" || e.type === "image")));
  const controls = [...get("elements")];
  const after = controls.slice(controls.indexOf(pw) + 1);
  const submitter = after.find(isSubmit) || controls.find(isSubmit);
  const has = (a) => submitter && submitter.hasAttribute(a);
  const action = String(has("formaction") ? submitter.formAction : get("action"));
  const tgt = String(has("formtarget") ? submitter.formTarget : get("target")).toLowerCase();
  let to;
  try {
    to = new URL(action || location.href, location.href);
  } catch (e) {
    return Object.assign(out, { error: "the login form has no usable action" });
  }
  if (to.protocol !== "https:" || !allowed.has(to.hostname.toLowerCase())) {
    return Object.assign(out, { error: "the login form submits to " + to.hostname + ", which is not in browser.autologin-hosts" });
  }
  if (tgt && tgt !== "_self") {
    return Object.assign(out, { error: "the login form submits into another tab or frame" });
  }
  if (submitter) {
    form.requestSubmit(submitter);
  } else {
    form.requestSubmit();
  }
  return Object.assign(out, { submitted: true });
}

// Labels of sign-in methods that browser_login never clicks, whatever the
// config says: passkeys, security keys and approvals on another device.
// The daemon's config check uses the same words.
const REFUSED_METHOD = /passkey|pass key|security key|verify|verification|push|approve|approval|authenticator|biometric|fingerprint|face id|touch id|windows hello|sms|text message|one-time|otp|phone|notification|another device|other device/i;

// pageMethod handles a sign-in method picker: a page of an autologin host
// with no password field that offers the ways to sign in as buttons or
// links. It lists their labels and, with a label and click, clicks the one
// element whose whole visible text is that label, or, when none is, the one
// element whose text starts with the label, a space and a description of at
// least three words (a button "w3id Password Use your w3id and password" for
// the label "w3id Password").
// It does nothing when the page has a password field, when the label names a
// passkey or an approval on another device, when the words right after the
// label on a button that only starts with it do, when no element or more
// than one matches (a paragraph that only contains the label is not a
// match), and when the click would leave the autologin hosts. It never
// returns more than labels. It is self-contained, so nothing a page left in
// this world is used.
function pageMethod(hosts, tabHost, label, click, refusedSource) {
  const allowed = new Set(hosts);
  if (location.protocol !== "https:") {
    return { error: "the page is not https" };
  }
  const here = location.hostname.toLowerCase();
  if (here !== tabHost || !allowed.has(here)) {
    return { error: "the page's host " + here + " is not the tab's autologin host" };
  }
  const shown = (el) => {
    const r = el.getBoundingClientRect();
    if (r.width === 0 && r.height === 0) {
      return false;
    }
    const s = getComputedStyle(el);
    return s.visibility !== "hidden" && s.display !== "none";
  };
  const passwords = [...document.querySelectorAll("input[type=password]")].filter(shown).length;
  if (passwords > 0) {
    return { passwords, labels: [], matched: 0, clicked: false };
  }
  const norm = (t) => String(t || "").replace(/\s+/g, " ").trim();
  // Whether the page asks to sign in at all: its title, text or address
  // says so, or it shows a username or email field. A page of the site
  // with none of that (an account menu, a dashboard) is signed in already.
  const cue = /\b(sign|log)[ -]?(in|on)\b|\b(login|signin|logon)\b|\bauthenticat|\bchoose (how|a way|an account)\b|\bcontinue with\b|\bpick an account\b/i;
  const body = document.body ? String(document.body.innerText || document.body.textContent || "").slice(0, 20000) : "";
  const userField = [...document.querySelectorAll("input[type=email], input[autocomplete~=username], input[autocomplete~=email]")].filter(shown).length > 0;
  const signin = cue.test(norm(document.title)) || cue.test(body) || userField ||
    /(^|[\/_.-])((log|sign)[-_]?(in|on)|login|signin|auth|sso|oauth\d?|saml|session)([\/_.?-]|$)/i.test(String(location.pathname || ""));
  const textOf = (el) => norm(el.tagName === "INPUT" ? el.value : (el.innerText || el.textContent)) || norm(el.getAttribute("aria-label"));
  const choices = [...document.querySelectorAll(
    "button, a[href], input[type=button], input[type=submit], [role=button], [role=link], [role=radio], [role=option], [role=tab], [role=menuitem]")]
    .filter((el) => shown(el) && !el.disabled && el.getAttribute("aria-disabled") !== "true")
    .map((el) => ({ el, text: textOf(el) }))
    .filter((c) => c.text !== "" && c.text.length <= 300);
  // An outer element with the same text as one inside it is one choice.
  const own = choices.filter((c) => !choices.some((d) => d !== c && c.el.contains(d.el) && d.text.toLowerCase() === c.text.toLowerCase()));
  // A label is at most 80 characters, cut at a word break.
  const short = (t) => (t.length <= 80 ? t : (t.slice(0, 81).replace(/\s+\S*$/, "") || t.slice(0, 80)));
  const labels = [...new Set(own.map((c) => short(c.text)))].slice(0, 12);
  const out = { passwords: 0, labels, matched: 0, clicked: false, signin, ready: document.readyState, text: body.trim() !== "" };
  if (!click || !label) {
    return out;
  }
  if (new RegExp(refusedSource, "i").test(label)) {
    return Object.assign(out, { error: "the configured sign-in method names a passkey or an approval on another device, which browser_login never chooses" });
  }
  const want = norm(label).toLowerCase();
  let hits = own.filter((c) => c.text.toLowerCase() === want);
  if (!hits.length) {
    const refused = new RegExp(refusedSource, "i");
    hits = own.filter((c) => {
      const t = c.text.toLowerCase();
      if (!t.startsWith(want) || !/\s/.test(t.charAt(want.length))) {
        return false;
      }
      // The rest must be a description of at least three words ("Password help" is
      // another link), and "Password with passkey" is not the label "Password".
      const rest = t.slice(want.length).trim().split(/\s+/);
      return rest.length >= 3 && !refused.test(rest.slice(0, 3).join(" "));
    });
    out.prefix = hits.length > 0;
  }
  out.matched = hits.length;
  if (hits.length !== 1) {
    return out;
  }
  const el = hits[0].el;
  // Where the click would go must stay on the autologin hosts.
  let target = null;
  if (el.tagName === "A") {
    target = el.href;
  } else if (el.form) {
    const own = (name) => Reflect.apply(Object.getOwnPropertyDescriptor(HTMLFormElement.prototype, name).get, el.form, []);
    target = el.hasAttribute("formaction") ? el.formAction : String(own("action"));
  }
  if (target) {
    let to;
    try {
      to = new URL(target, location.href);
    } catch (e) {
      return Object.assign(out, { error: "the method button has no usable target" });
    }
    const samePage = to.origin === location.origin && to.pathname === location.pathname && to.search === location.search;
    if (!samePage && (to.protocol !== "https:" || !allowed.has(to.hostname.toLowerCase()))) {
      return Object.assign(out, { error: "the method button leads to " + to.hostname + ", which is not in browser.autologin-hosts" });
    }
  }
  el.click();
  return Object.assign(out, { clicked: true });
}

// methodName is the name of a sign-in method button: its label, or, when
// the label names a passkey or an approval only in a description after the
// name ("w3id Password Use your w3id and password if you can't use a
// passkey."), the words before that description. The same rule as
// method_name in the plugin.
function methodName(label, refusedSource) {
  const refused = new RegExp(refusedSource, "i");
  const text = String(label || "").replace(/\s+/g, " ").trim();
  const hit = refused.exec(text);
  if (!hit) {
    return text;
  }
  const words = text.split(" ");
  let best = "";
  let end = 0;
  for (let i = 0; i < words.length - 1; i++) {
    end += words[i].length + (i ? 1 : 0);
    if (end >= hit.index) {
      break;
    }
    const rest = words.slice(i + 1);
    if (/^[A-Z]/.test(rest[0]) && rest.length >= 3 && !refused.test(rest.slice(0, 3).join(" "))) {
      const name = words.slice(0, i + 1).join(" ");
      if (!refused.test(name)) {
        best = name;
      }
    }
  }
  return best;
}

// passwordMethod returns the one sign-in method of labels that signs in
// with a password, which browser_login chooses itself when the user chose
// none: "" when no label or more than one names a password, so a page that
// offers two password logins still needs the user's pick.
function passwordMethod(labels, refusedSource) {
  const refused = new RegExp(refusedSource, "i");
  const names = new Set();
  for (const label of labels || []) {
    const name = methodName(label, refusedSource);
    if (name && /\bpassword\b/i.test(name) && !refused.test(name) &&
      !/\b(forgot|forgotten|reset|change|recover|help|show|hide|new|create|set|setup|manage|update|lost)\b/i.test(name)) {
      names.add(name);
    }
  }
  return names.size === 1 ? [...names][0] : "";
}

// SIGNED_IN_MS is how long a page of the site must show no login and
// nothing that asks to sign in before browser_login reports it signed in.
const SIGNED_IN_MS = 4000;

// chooseMethod runs the picker step of browser_login on a tab of an
// autologin host that has no password field. It returns { state, method }
// once the page shows a password field after the configured button was
// clicked, or { result } with the answer of browser_login when it stops:
// no method is configured for the host (the answer names the labels the
// page offers), the button is not there or is not one element, or the
// password form did not come.
async function chooseMethod(tabId, host, hosts, timeoutMs) {
  let label = autologinMethods.get(host) || "";
  let auto = false;
  let quiet = 0;
  let quietURL = "";
  const limit = Math.max(1000, Math.min(Number(timeoutMs) || LOGIN_FILL_MS, MAX_LOGIN_FILL_MS));
  const start = Date.now();
  const stop = (reason, extra) => ({ result: Object.assign({ tab_id: tabId, filled: false, submitted: false, landed_host: host, reason }, extra) });
  let seen = [];
  let clicked = false;
  for (;;) {
    const tab = await browser.tabs.get(tabId);
    const here = hostOf(tab.url);
    if (!/^https?:/.test(tab.url || "") && Date.now() - start < limit) {
      await new Promise((r) => setTimeout(r, 250)); // the next page has no address yet
      continue;
    }
    if (!/^https:/.test(tab.url || "") || !autologinHost(here)) {
      return stop("the page left the autologin hosts (" + (here || "no page") + ") while browser_login chose a sign-in method");
    }
    let s;
    try {
      s = await inPage(tabId, pageMethod, [hosts, here, label, Boolean(label) && !clicked, REFUSED_METHOD.source]);
    } catch (e) {
      s = null; // the page is loading
    }
    if (s && s.error) {
      throw new Refused(s.error);
    }
    if (s && s.passwords > 0) {
      const state = await inPage(tabId, pageLogin, [hosts, here, false]);
      if (state.error) {
        throw new Refused(state.error);
      }
      return { state, method: clicked ? label : "", auto: clicked && auto };
    }
    if (s && !clicked && !s.signin && s.ready === "complete" && (s.text || s.labels.length)) {
      if (!quiet || quietURL !== tab.url) {
        quiet = Date.now();
        quietURL = tab.url;
      } else if (Date.now() - quiet >= Math.min(SIGNED_IN_MS, limit / 2)) {
        return { result: { tab_id: tabId, filled: false, submitted: false, landed_host: here, signed_in: true } };
      }
    } else {
      quiet = 0;
    }
    if (s) {
      seen = s.labels.length ? s.labels : seen;
      if (s.clicked) {
        clicked = true;
      } else if (!clicked && seen.length && s.signin) {
        if (!label) {
          label = passwordMethod(seen, REFUSED_METHOD.source);
          auto = Boolean(label);
        }
        if (!label) {
          return stop("the page asks how to sign in (it offers: " + seen.map((l) => JSON.stringify(l)).join(", ") + ") and no " +
            "method is chosen for " + here + " (no method is configured). The user picks one on the sign-in card. " +
            "browser_login never picks a passkey or an approval on another device.", { methods_seen: seen, needs_method: true });
        }
        if (s.matched === 0 && Date.now() - start >= Math.min(limit, 5000)) {
          return stop("the page offers sign-in methods (" + seen.map((l) => JSON.stringify(l)).join(", ") + ") but none is or starts " +
            "with the chosen text " + JSON.stringify(label) + " for " + here + ". The user picks one on the sign-in card",
          { methods_seen: seen, needs_method: true });
        }
        if (s.matched > 1) {
          return stop("more than one button has the chosen text " + JSON.stringify(label) + ", so none was clicked", { methods_seen: seen,
            needs_method: true });
        }
      }
    }
    if (Date.now() - start >= limit) {
      return stop(clicked ? "the password form did not appear after the " + JSON.stringify(label) + " button was clicked" :
        "the page shows no password field and no sign-in method to choose", Object.assign(seen.length && s && s.signin ?
        { methods_seen: seen } : {}, auto ? { method: label, method_auto: true } : {}));
    }
    await new Promise((r) => setTimeout(r, 250));
  }
}

const NOT_FILLED = "Firefox did not fill the login form. Likely causes: no login is saved for this host in this " +
  "Firefox profile; more than one login is saved for it (Firefox then fills nothing until the user picks one); the " +
  "primary password is locked; or autofill is off (signon.autofillForms). The user must sign in once by hand.";

// composeSnapshot joins the snapshots of the tab's frames: each frame's
// outline goes under its iframe line, and its refs carry the frame's
// number (f2e5). With a selector or a ref it outlines only the matching
// elements (and the frames inside them), and keeps the refs that earlier
// snapshots gave out.
async function composeSnapshot(tabId, interactiveOnly, selector, ref, frame) {
  if (frame && (selector || ref)) {
    throw new Refused("give frame without selector or ref; a ref already names its frame");
  }
  await syncFrames(tabId);
  const rootFrame = frame ? await frameIdOf(tabId, frame) : 0;
  const out = await composeSnapshotIn(tabId, interactiveOnly, selector, ref, rootFrame);
  await syncFrames(tabId).catch(() => {});
  return out;
}

async function composeSnapshotIn(tabId, interactiveOnly, selector, ref, rootFrame, exactURL) {
  const tab = await browser.tabs.get(tabId);
  let scope = null;
  if (ref) {
    const r = await parseRef(tabId, ref);
    scope = { frame: r.frameId, ref: r.ref };
  } else if (selector) {
    scope = { selector: String(selector).slice(0, 500) };
  }
  // A fixture-only grant covers the top document, never a child frame.
  // Check the URL in the injected function as well as before dispatch.
  const res = exactURL ? [{ frameId: 0, result: await inPage(tabId, pageSnapshot,
    [Boolean(interactiveOnly), true, [], null, exactURL], true) }] :
    await inAllFrames(tabId, pageSnapshot, [Boolean(interactiveOnly), autologinHost(hostOf(tab.url)),
      [...autologinHosts], scope], true);
  const byFrame = new Map(res.map((r) => [r.frameId, r.result]));
  const top = byFrame.get(0);
  if (!top) {
    throw new Error("could not read the page");
  }
  const bad = res.find((r) => r.result.scope_error);
  if (bad) {
    throw new Refused(bad.result.scope_error);
  }
  const lines = [];
  const seen = new Set();
  let count = 0;
  const capNotes = res.filter((r) => r.result.capped).map((r) => "- [snapshot stopped " + r.result.capped + (r.frameId ?
    " in frame f" + frameNum(tabId, r.frameId) : "") + "; the rest of the page is not listed: use selector or ref to read a part]");
  const emit = (frameId, base) => {
    seen.add(frameId);
    const prefix = frameId ? "f" + frameNum(tabId, frameId) : "";
    for (const e of byFrame.get(frameId).entries) {
      const indent = "  ".repeat(base + e.d);
      if (e.r === undefined) {
        if (e.frame && byFrame.has(e.frame) && !seen.has(e.frame)) {
          lines.push(indent + "- " + e.t + " [frame=f" + frameNum(tabId, e.frame) + "]");
          emit(e.frame, base + e.d + 1);
        } else {
          lines.push(indent + "- " + e.t + " [frame not readable]");
        }
        continue;
      }
      count++;
      lines.push(indent + "- " + e.t + " [ref=" + prefix + e.r + "]");
    }
  };
  if (!scope) {
    if (rootFrame && !byFrame.has(rootFrame)) {
      throw new Refused("frame " + rootFrame + " cannot be read; take a new snapshot");
    }
    emit(rootFrame, 0);
    return { title: top.title, url: top.url, snapshot: lines.concat(capNotes).join("\n"), element_count: count };
  }
  // A scoped frame outlines only its matches; the others outline everything,
  // for when a match holds their iframe.
  const roots = res.filter((r) => r.result.matched > 0).map((r) => r.frameId).sort((a, b) => (a ? 1 : 0) - (b ? 1 : 0));
  if (scope.ref !== undefined && !roots.includes(scope.frame)) {
    throw new Refused("unknown or stale ref " + ref + "; take a new snapshot without ref or selector");
  }
  for (const frameId of roots) {
    if (seen.has(frameId)) {
      continue;
    }
    if (frameId) {
      lines.push("- frame f" + frameNum(tabId, frameId) + " " + JSON.stringify(hostOf(byFrame.get(frameId).url)));
      emit(frameId, 1);
    } else {
      emit(0, 0);
    }
  }
  return { title: top.title, url: top.url, snapshot: lines.concat(capNotes).join("\n"), element_count: count,
    scope: scope.ref !== undefined ? "ref" : "selector", matched: res.reduce((n, r) => n + (r.result.matched || 0), 0) };
}

// composeText joins the text of the tab's frames, each frame's text after
// its parent's under a "[frame f2: host]" line.
async function composeText(tabId) {
  await syncFrames(tabId);
  const out = await composeTextIn(tabId);
  await syncFrames(tabId).catch(() => {});
  return out;
}

async function composeTextIn(tabId) {
  const res = await inAllFrames(tabId, pageText, [], true);
  const byFrame = new Map(res.map((r) => [r.frameId, r.result]));
  const top = byFrame.get(0);
  if (!top) {
    throw new Error("could not read the page");
  }
  const seen = new Set();
  const text = (frameId) => {
    seen.add(frameId);
    const f = byFrame.get(frameId);
    let out = f.text;
    for (const child of f.frames) {
      if (byFrame.has(child) && !seen.has(child)) {
        out += "\n\n[frame f" + frameNum(tabId, child) + ": " + hostOf(byFrame.get(child).url) + "]\n" + text(child);
      }
    }
    return out;
  };
  return { title: top.title, url: top.url, text: text(0) };
}

// evalCode wraps the agent's script, the body of an async function, so
// its result comes back as JSON. fetch and XMLHttpRequest are the page's
// own, so requests go out as the page's, with its cookies and origin.
// sealCode runs after agent code returned. It makes the extension world's
// own network calls throw, so a timer or listener the script left behind
// cannot use them later; the browser reports these requests without a tab
// or origin, and the request filter refuses them only while a script may be
// running. Calls through the page (content.fetch) are not sealed: they
// carry the tab and its limits. It sets __hermesSealed to true when every
// call is sealed.
function sealCode() {
  return "let __hermesSealed = true;\n" +
    "{\n" +
    "  const refuse = function __hermesRefuse() { throw new TypeError('network calls of the extension world are not available after a script returned; use fetch inside the script'); };\n" +
    "  for (const k of ['fetch', 'XMLHttpRequest', 'WebSocket', 'EventSource']) {\n" +
    "    if (globalThis[k] && globalThis[k].name === '__hermesRefuse') { continue; }\n" +
    "    try { Object.defineProperty(globalThis, k, { value: refuse, writable: false, configurable: false }); } catch (e) {}\n" +
    "    if (globalThis[k] !== refuse) { __hermesSealed = false; }\n" +
    "  }\n" +
    "}\n";
}

function evalCode(script, site, blocked, filledOK) {
  // The extension API (native messaging, tabs) is
  // taken out of this world before agent code runs; the helpers keep only
  // getFrameId, saved by installHelpers. The script runs only in a document
  // on the approved site that is not an autologin host and has no filled
  // password field: the frame can load another document between the checks
  // and the injection, and a password Firefox filled must never be read.
  return "(async () => {\n" +
    "{\n" +
    "  const h = location.hostname.toLowerCase().replace(/\\.$/, '');\n" +
    "  const s = h.startsWith('www.') ? h.slice(4) : h;\n" +
    "  if (!/^https?:$/.test(location.protocol) || s !== " + JSON.stringify(site) + " || " + JSON.stringify(blocked) + ".includes(h)) {\n" +
    "    return { ok: false, refused: true, sealed: true, error: 'the frame shows another page than the one approved; take a new snapshot' };\n" +
    "  }\n" +
    "  if (!" + JSON.stringify(Boolean(filledOK)) + " && [...document.querySelectorAll('input[type=password]')].some((f) => f.value !== '')) {\n" +
    "    return { ok: false, refused: true, sealed: true, filled: true, error: 'a script on a page with a filled password field could read the password, so it needs the user\\'s OK' };\n" +
    "  }\n" +
    "}\n" +
    "for (const k of ['browser', 'chrome', 'messenger']) {\n" +
    "  try { delete globalThis[k]; } catch (e) {}\n" +
    "  try { if (globalThis[k] !== undefined) { Object.defineProperty(globalThis, k, {value: undefined}); } } catch (e) {}\n" +
    "  if (globalThis[k] !== undefined) { return { ok: false, sealed: true, error: 'the extension API could not be hidden from the script' }; }\n" +
    "}\n" +
    "const fetch = (...a) => content.fetch(...a);\n" +
    "const XMLHttpRequest = content.XMLHttpRequest;\n" +
    "let __hermesOut;\n" +
    "try {\n" +
    "const __hermesValue = await (async () => {\n" + script + "\n})();\n" +
    "__hermesOut = { ok: true, json: JSON.stringify(__hermesValue === undefined ? null : __hermesValue), undef: __hermesValue === undefined };\n" +
    "} catch (e) {\n" +
    "__hermesOut = { ok: false, error: String((e && e.message) || e) };\n" +
    "}\n" +
    sealCode() +
    "__hermesOut.sealed = __hermesSealed;\n" +
    "return __hermesOut;\n" +
    "})();\n";
}

// Page functions run in the extension's isolated world in the page, so the
// page cannot see or change the element refs. Each function is sent alone,
// so helpers it needs come from installHelpers.

function pageText() {
  if (!/^https?:$/.test(location.protocol)) {
    return null;
  }
  const frames = [];
  for (const f of document.querySelectorAll("iframe, frame")) {
    const r = f.getBoundingClientRect();
    if (r.width > 0 && r.height > 0) {
      try {
        frames.push(globalThis.__hermesFrameId(f));
      } catch (e) {
        // A frame Firefox cannot name is left out.
      }
    }
  }
  return { title: document.title, url: location.href, text: globalThis.__hermesHelpers.textOf(), frames };
}

function pageSnapshot(interactiveOnly, hideValues, hideHosts, scope, exactURL) {
  if (exactURL && location.href !== exactURL) return null;
  if (!/^https?:$/.test(location.protocol)) {
    return null;
  }
  // On an autologin host no field value is shown at all, so a field whose
  // type a page changed cannot show a filled password.
  const noValues = Boolean(hideValues) || (hideHosts || []).includes(location.hostname.toLowerCase());
  // A scoped snapshot keeps the frame's refs and adds to them, so refs from
  // the last full snapshot still work.
  const kept = scope && globalThis.__hermes;
  const state = kept || (globalThis.__hermes = { refs: new Map(), next: 1 });
  const known = new Map();
  if (kept) {
    for (const [r, w] of state.refs) {
      const el = w.deref();
      if (el) {
        known.set(el, r);
      }
    }
  }
  const implicit = {
    A: "link", BUTTON: "button", SELECT: "combobox", TEXTAREA: "textbox", H1: "heading", H2: "heading",
    H3: "heading", H4: "heading", H5: "heading", H6: "heading", IMG: "img", SUMMARY: "button", P: "paragraph",
    LI: "listitem", NAV: "navigation", MAIN: "main", FORM: "form", TABLE: "table", DIALOG: "dialog",
  };
  const inputRoles = { checkbox: "checkbox", radio: "radio", submit: "button", button: "button", reset: "button", range: "slider", search: "searchbox" };
  const roles = new Set(["link", "button", "textbox", "searchbox", "combobox", "checkbox", "radio", "slider", "spinbutton", "tab",
    "menuitem", "option", "switch", "heading", "img", "paragraph", "listitem", "navigation", "main", "form", "table",
    "dialog", "listbox", "menu", "tablist", "tabpanel", "alert", "banner", "contentinfo", "region", "search"]);
  const role = (el) => {
    const r = (el.getAttribute("role") || "").trim().toLowerCase();
    if (r) {
      return roles.has(r) ? r : null;
    }
    if (el.tagName === "INPUT") {
      return el.type === "hidden" ? null : inputRoles[el.type] || "textbox";
    }
    if (el.tagName === "A" && !el.hasAttribute("href")) {
      return null;
    }
    if (el.isContentEditable && el.parentElement && !el.parentElement.isContentEditable) {
      return "textbox";
    }
    return implicit[el.tagName] || null;
  };
  // Names come from the page, so they are quoted as JSON strings and lose
  // brackets: page text cannot forge snapshot lines or refs.
  const clean = (s) => (s || "").replace(/\s+/g, " ").replace(/[[\]]/g, "").trim().slice(0, 120);
  const name = (el) => {
    const by = el.getAttribute("aria-labelledby");
    if (by) {
      const root = el.getRootNode();
      const byId = (id) => (root.getElementById ? root.getElementById(id) : document.getElementById(id));
      const t = by.split(/\s+/).map(byId).filter(Boolean).map((e) => e.textContent).join(" ");
      if (clean(t)) {
        return clean(t);
      }
    }
    const direct = el.getAttribute("aria-label") || el.getAttribute("alt") || el.getAttribute("title");
    if (clean(direct)) {
      return clean(direct);
    }
    // The first label that has text: a framework can render an empty label
    // (only slots) for an input that is named by its placeholder.
    for (const l of el.labels || []) {
      if (clean(l.textContent)) {
        return clean(l.textContent);
      }
    }
    // Never aria-describedby text and never an id: a generated id such as
    // "2786:0" names nothing.
    if (el.tagName === "INPUT" || el.tagName === "TEXTAREA") {
      return clean(el.getAttribute("placeholder")) || clean(el.getAttribute("name"));
    }
    return clean(el.innerText || el.textContent);
  };
  const visible = (el) => {
    const r = el.getBoundingClientRect();
    if (r.width === 0 && r.height === 0) {
      return false;
    }
    const s = getComputedStyle(el);
    return s.visibility !== "hidden" && s.display !== "none";
  };
  // The outline follows the rendered tree: a shadow host's shadow tree in
  // place of its children, and a slot's assigned elements.
  const kids = (el) => {
    if (el.tagName === "SLOT") {
      const assigned = el.assignedElements({ flatten: true });
      return assigned.length ? assigned : [...el.children];
    }
    const sr = el.openOrClosedShadowRoot || el.shadowRoot;
    return sr ? [...sr.children] : [...el.children];
  };
  const interactive = new Set(["link", "button", "textbox", "searchbox", "combobox", "checkbox", "radio", "slider", "spinbutton", "tab", "menuitem", "option", "switch"]);
  const entries = [];
  // The walk stops at a cap of elements or time, so a huge page returns what
  // it has (the plugin cuts that into parts with an offset) instead of
  // running past the call's timeout. This function is sent to the page alone,
  // so the caps are local.
  const maxNodes = 40000;
  const maxMs = 15000;
  const stopAt = Date.now() + maxMs;
  let visited = 0;
  let capped = "";
  const walk = (list, depth) => {
    for (const el of list) {
      if (capped) {
        return;
      }
      if (++visited > maxNodes) {
        capped = "after " + maxNodes + " elements";
        return;
      }
      if (visited % 256 === 0 && Date.now() > stopAt) {
        capped = "after " + maxMs + " ms";
        return;
      }
      if (el.tagName === "IFRAME" || el.tagName === "FRAME") {
        if (visible(el)) {
          let frame = null;
          try {
            frame = globalThis.__hermesFrameId(el);
          } catch (e) {
            frame = null;
          }
          const n = clean(el.getAttribute("title") || el.getAttribute("aria-label") || el.getAttribute("name") || "");
          entries.push({ d: depth, t: "iframe" + (n ? " " + JSON.stringify(n) : ""), frame });
        }
        continue;
      }
      const r = role(el);
      let next = depth;
      if (r && visible(el) && (!interactiveOnly || interactive.has(r))) {
        let ref = known.get(el);
        if (!ref) {
          ref = "e" + state.next++;
          state.refs.set(ref, new WeakRef(el));
        }
        let line = r;
        const n = name(el);
        if (n) {
          line += " " + JSON.stringify(n);
        }
        if (r === "heading") {
          const level = /^H[1-6]$/.test(el.tagName) ? el.tagName[1] : parseInt(el.getAttribute("aria-level"), 10) || 2;
          line += " [level=" + level + "]";
        }
        const secret = el.type === "password" ||
          /\bcc-|one-time-code|password/.test((el.getAttribute("autocomplete") || "").toLowerCase()) ||
          /(card.?num|cc.?num|cvc|cvv|csc|card.?code|security.?code|otp|one.?time|totp|2fa|mfa|verification.?code|auth.?code)/
            .test(((el.name || "") + " " + (el.id || "")).toLowerCase());
        if ((el.tagName === "INPUT" || el.tagName === "TEXTAREA") && !secret && !noValues && el.value) {
          line += " value=" + JSON.stringify(clean(el.value));
        }
        if (el.type === "checkbox" || el.type === "radio") {
          line += el.checked ? " [checked]" : "";
        }
        entries.push({ d: depth, t: line, r: ref });
        next = depth + 1;
      }
      walk(kids(el), next);
    }
  };
  const out = { title: document.title, url: location.href, entries };
  const finish = () => {
    if (capped) {
      out.capped = capped;
    }
    return out;
  };
  if (!scope) {
    if (document.body) {
      walk(kids(document.body), 0);
    }
    return finish();
  }
  let matches = [];
  let self = null;
  try {
    self = globalThis.__hermesFrameId(window);
  } catch (e) {
    self = null;
  }
  if (scope.ref !== undefined) {
    if (self === scope.frame) {
      const w = state.refs.get(scope.ref);
      const el = w && w.deref();
      if (el && el.isConnected) {
        matches = [el];
      }
    }
  } else if (document.body) {
    try {
      document.body.matches(scope.selector);
    } catch (e) {
      return Object.assign(out, { scope_error: "selector is not a valid CSS selector: " + String(scope.selector).slice(0, 100) });
    }
    const all = globalThis.__hermesHelpers.allElements(document.body).filter((el) => el.matches(scope.selector));
    matches = all.filter((el) => !all.some((o) => o !== el && o.contains(el))).slice(0, 50);
  }
  if (matches.length) {
    walk(matches, 0);
  } else if (document.body) {
    walk(kids(document.body), 0);
  }
  out.matched = matches.length;
  return finish();
}

// installHelpers defines the classification helpers in the page's isolated
// world, where the other page functions find them. executeScript sends one
// function's source, so the helpers travel inside this one.
function installHelpers() {
  if (!globalThis.__hermesFrameId && typeof browser !== "undefined") {
    const runtime = browser.runtime;
    globalThis.__hermesFrameId = (target) => runtime.getFrameId(target);
  }
  const shadowOf = (el) => el.openOrClosedShadowRoot || el.shadowRoot || null;

  // allElements lists every element under root, also inside shadow roots.
  function allElements(root) {
    const out = [];
    const visit = (r) => {
      for (const el of r.querySelectorAll("*")) {
        out.push(el);
        const sr = shadowOf(el);
        if (sr) {
          visit(sr);
        }
      }
    };
    visit(root);
    return out;
  }

  // textHas looks for text inside one text node of the page, shadow trees
  // included, without laying the page out. It returns true on a hit, false
  // when the whole page was walked, and null when the time cap (ms) ended it.
  function textHas(text, ms) {
    const stop = Date.now() + ms;
    const skip = new Set(["STYLE", "SCRIPT", "TEMPLATE", "NOSCRIPT"]);
    let n = 0;
    const scan = (root) => {
      const walker = document.createTreeWalker(root, NodeFilter.SHOW_ELEMENT | NodeFilter.SHOW_TEXT, {
        acceptNode: (node) => (node.nodeType === 1 && skip.has(node.tagName) ? NodeFilter.FILTER_REJECT : NodeFilter.FILTER_ACCEPT),
      });
      for (let node = walker.nextNode(); node; node = walker.nextNode()) {
        if (++n % 512 === 0 && Date.now() > stop) {
          return null;
        }
        if (node.nodeType === 3) {
          if (node.data.includes(text)) {
            return true;
          }
          continue;
        }
        const sr = shadowOf(node);
        if (sr) {
          const r = scan(sr);
          if (r !== false) {
            return r;
          }
        }
      }
      return false;
    };
    return document.body ? scan(document.body) : false;
  }

  // textOf is the page's visible text, with the text of shadow trees that
  // innerText leaves out added at the end.
  function textOf() {
    const body = document.body;
    const text = body ? body.innerText : "";
    if (!body) {
      return text;
    }
    const skip = new Set(["STYLE", "SCRIPT", "TEMPLATE", "NOSCRIPT"]);
    const extra = [];
    for (const el of allElements(body)) {
      const sr = shadowOf(el);
      if (!sr) {
        continue;
      }
      const t = [...sr.children].filter((c) => !skip.has(c.tagName)).map((c) => c.innerText || "").join("\n").trim();
      if (t && !text.includes(t)) {
        extra.push(t);
      }
    }
    return extra.length ? text + "\n" + extra.join("\n") : text;
  }

  function deepActive() {
    let el = document.activeElement;
    while (el && shadowOf(el) && shadowOf(el).activeElement) {
      el = shadowOf(el).activeElement;
    }
    return el && el !== document.body ? el : null;
  }

  // elementFor returns the element of a ref from the last snapshot, or
  // with focus and no ref the focused element.
  function elementFor(ref, focus) {
    if (!ref) {
      return focus ? deepActive() : null;
    }
    const state = globalThis.__hermes;
    const entry = state && state.refs.get(String(ref).replace(/^@/, ""));
    const el = entry && entry.deref();
    if (!el || !el.isConnected) {
      throw new Error("unknown or stale ref " + ref + "; take a new snapshot");
    }
    return el;
  }

  // pageClassify describes the frame and, with a ref (or with focus, the
  // focused element), that element, so the plugin can decide what to ask
  // the user (docs/browser.md section 7). sensitive lists the kinds of
  // secret fields in the frame: password, payment and one_time_code.
  function pageClassify(ref, focus) {
    const host = (u) => {
      try {
        return new URL(u, location.href).hostname.toLowerCase();
      } catch (e) {
        return "";
      }
    };
    const payHosts = /(^|\.)(stripe\.com|stripe\.network|braintreegateway\.com|braintree-api\.com|adyen\.com|paypal\.com|checkout\.com|squareup\.com|klarna\.com|recurly\.com)$/;
    const sensitive = new Set();
    const elements = allElements(document);
    for (const el of elements) {
      if (el.tagName === "IFRAME" && el.src && payHosts.test(host(el.src))) {
        sensitive.add("payment");
      }
      if (el.tagName !== "INPUT" && el.tagName !== "TEXTAREA" && el.tagName !== "SELECT") {
        continue;
      }
      const ac = (el.getAttribute("autocomplete") || "").toLowerCase();
      const id = ((el.name || "") + " " + (el.id || "")).toLowerCase();
      if (el.type === "password" || /current-password|new-password/.test(ac)) {
        sensitive.add("password");
      }
      if (/\bcc-(number|csc|exp|exp-month|exp-year|name|type)\b/.test(ac) || /(card.?num|cc.?num|cvc|cvv|csc|card.?code|security.?code|expir)/.test(id)) {
        sensitive.add("payment");
      }
      if (/one-time-code/.test(ac) || /(otp|one.?time|totp|2fa|mfa|verification.?code|auth.?code)/.test(id)) {
        sensitive.add("one_time_code");
      }
    }
    const out = { url: location.href, host: location.hostname.toLowerCase(), sensitive: [...sensitive].sort() };
    let el;
    try {
      el = elementFor(ref, focus);
    } catch (e) {
      return Object.assign(out, { error: e.message });
    }
    if (!el) {
      return out;
    }
    // A click activates the nearest button or link around the element, or
    // the control of a label around it.
    const label = el.closest("label");
    const actor = (label && label.control) || el;
    const button = actor.closest("button, input[type=submit], input[type=image]");
    const link = actor.closest("a[href]");
    const form = (button && button.form) || actor.form || actor.closest("form");
    const submitter = button && button.form && (button.type === "submit" || button.type === "image");
    let target = { kind: "other" };
    if (submitter) {
      target = { kind: "submit", host: host(button.formAction || button.form.action || location.href) };
    } else if (link && !/^(javascript|mailto|tel):/i.test(link.getAttribute("href"))) {
      target = { kind: "link", host: host(link.href), url: link.href };
    } else if (el.tagName === "INPUT" || el.tagName === "TEXTAREA" || el.isContentEditable) {
      target = { kind: "field", host: host(form ? form.action || location.href : location.href), form: Boolean(form) };
      if (el.isContentEditable) {
        target.rich = true;
      }
      if (el.type === "password" || /current-password|new-password/.test((el.getAttribute("autocomplete") || "").toLowerCase())) {
        target.field = "password";
      }
    }
    // A field's value is never a label: it can be a password.
    const buttonValue = actor.tagName === "INPUT" && ["submit", "button", "reset"].includes(actor.type) ? actor.value : "";
    const name = (actor.getAttribute("aria-label") || actor.innerText || buttonValue || actor.getAttribute("title") || "")
      .replace(/\s+/g, " ").trim().slice(0, 80);
    if (name) {
      target.label = name;
    }
    if (form && form.querySelector("input[type=password]")) {
      target.pw_form = true;
    }
    return Object.assign(out, { target });
  }

  // guardCheck refuses an action the plugin did not get approved: a submit,
  // a link to another host, or any action on a page with secret fields. It
  // runs in the page right before the action, so a page that changed since
  // the plugin asked cannot slip an action past the user.
  function guardCheck(info, action, submit, guard) {
    const g = guard || {};
    // login_click: a click on a method button or account entry of a sign-in page of an
    // autologin host. Never a field, never a form with a password field, never while any
    // password field holds text, and a link or submit stays on the autologin hosts.
    let loginClick = false;
    if (g.login_click && action === "click" && info.sensitive.every((x) => x === "password")) {
      const t0 = info.target || { kind: "other" };
      const filled = [...document.querySelectorAll("input[type=password]")].some((e) => e.value !== "");
      if (t0.kind === "field" || t0.pw_form || filled) {
        return "a click here could send a password; only the user may click on this part of a sign-in page";
      }
      if ((t0.kind === "link" || t0.kind === "submit") && t0.host && !(g.autologin_hosts || []).includes(t0.host)) {
        return "the sign-in click leads to " + t0.host + ", which is not in browser.autologin-hosts";
      }
      loginClick = true;
    }
    if (!loginClick && (g.autologin_hosts || []).includes(info.host) && info.sensitive.includes("password") && !g.login_page) {
      return "this is a login page on a host in browser.autologin-hosts; clicks, typing and key presses here need the " +
        "user's OK on each action. Use browser_login";
    }
    if (info.sensitive.length && !g.sensitive && !loginClick) {
      return "this page has " + info.sensitive.join(", ") + " fields; the user must confirm each action here";
    }
    const t = info.target || { kind: "other" };
    const submits = (action === "click" && t.kind === "submit") || (action === "type" && submit);
    if (submits && !(g.submit_hosts || []).includes(t.host || info.host)) {
      return "submitting a form to " + (t.host || info.host) + " needs the user's approval";
    }
    const site = (h) => {
      const x = String(h || "").toLowerCase();
      return x.startsWith("www.") ? x.slice(4) : x;
    };
    if (action === "click" && t.kind === "link" && t.host && site(t.host) !== site(info.host) &&
      !(g.visit_hosts || []).map(site).includes(site(t.host))) {
      return "following a link to " + t.host + " needs the user's approval";
    }
    return "";
  }

  // findText returns the element whose text contains needle, searching
  // text nodes in the document and in shadow trees.
  function findText(needle) {
    const want = String(needle);
    const lower = want.toLowerCase();
    let loose = null;
    const roots = [document.body || document.documentElement];
    for (const el of allElements(document)) {
      const sr = shadowOf(el);
      if (sr) {
        roots.push(sr);
      }
    }
    for (const root of roots) {
      const w = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
      for (let n = w.nextNode(); n; n = w.nextNode()) {
        const t = n.nodeValue.replace(/\s+/g, " ");
        if (t.includes(want)) {
          return n.parentElement;
        }
        if (!loose && t.toLowerCase().includes(lower)) {
          loose = n.parentElement;
        }
      }
    }
    return loose;
  }

  // editorLines is the editor's content as lines, one entry per block
  // element or <br> line, with the spaces of each line collapsed. Blank
  // lines count: an empty block (Gmail's <div><br></div>) is one empty
  // line, and the <br> that only holds a block open is not another. The
  // browser's innerText is no model of this: Firefox gives three line
  // breaks for <div>A</div><div><br></div><div>B</div> where Chrome gives
  // two.
  function editorLines(root) {
    const win = root.ownerDocument.defaultView;
    const out = [];
    let cur = null;
    const flush = () => {
      if (cur !== null) {
        out.push(cur);
        cur = null;
      }
    };
    const clean = (s) => s.replace(/[\s\u00a0]+/g, " ").trim();
    const visit = (n) => {
      if (n.nodeType === Node.TEXT_NODE) {
        const pre = n.parentElement && /^pre/.test(win.getComputedStyle(n.parentElement).whiteSpace);
        const parts = pre ? n.nodeValue.split("\n") : [n.nodeValue];
        parts.forEach((part, i) => {
          if (i) {
            out.push(cur === null ? "" : cur);
            cur = null;
          }
          if (part !== "") {
            cur = (cur === null ? "" : cur) + part;
          }
        });
        return;
      }
      if (n.nodeType !== Node.ELEMENT_NODE) {
        return;
      }
      if (n.tagName === "BR") {
        out.push(cur === null ? "" : cur);
        cur = null;
        return;
      }
      const display = win.getComputedStyle(n).display;
      if (display === "none") {
        return;
      }
      const inline = display === "contents" || display.startsWith("inline");
      if (!inline) {
        flush();
      }
      for (const c of n.childNodes) {
        visit(c);
      }
      if (!inline) {
        flush();
      }
    };
    for (const c of root.childNodes) {
      visit(c);
    }
    flush();
    if (!out.length) {
      out.push("");
    }
    return out.map(clean);
  }

  // lineMismatch says how the editor's lines differ from the text's, or
  // returns "" when they are the same, blank lines included.
  function lineMismatch(has, want) {
    let at = 0;
    while (at < has.length && at < want.length && has[at] === want[at]) {
      at++;
    }
    if (at === has.length && at === want.length) {
      return "";
    }
    const blanks = (a) => a.filter((l) => l === "").length;
    const text = (a) => a.filter((l) => l !== "").join("\n");
    let why;
    if (text(has) === text(want)) {
      why = "the editor holds " + blanks(has) + " blank lines where the text has " + blanks(want) + " (line " + (at + 1) + " on)";
    } else {
      why = "the editor holds " + JSON.stringify(has[at] === undefined ? "(no line)" : has[at].slice(0, 120)) + " as line " + (at + 1) +
        " where the text has " + JSON.stringify(want[at] === undefined ? "(no line)" : want[at].slice(0, 120));
    }
    return why + " (" + has.length + " lines against " + want.length + ", spaces counted as one); fix or clear it before sending";
  }

  // typeRich replaces the text of a contenteditable editor so that rich
  // editors take it (Gmail's body, Draft.js, Lexical, ProseMirror). Gmail
  // saves a draft only from a trusted input event that comes between a
  // keydown and its keyup. The browser's own insertText and
  // insertParagraph, run from the content script, edit through Firefox's
  // editor and fire trusted beforeinput and input events, also in a
  // background tab without the focus; each goes between the keydown and
  // keyup of an input method's key (see keyed). So, in order, until the
  // editor shows the text: those commands per line; then per line a
  // synthetic cancelable beforeinput, doing the edit and an input event
  // itself when the page did not cancel it; then a synthetic paste. It
  // returns the way that worked, or "none".
  async function typeRich(el, text) {
    const doc = el.ownerDocument;
    const norm = (s) => String(s || "").replace(/\s+/g, " ").trim();
    const want = norm(text);
    const shows = () => (want ? norm(el.innerText || el.textContent).includes(want) : !norm(el.innerText || el.textContent));
    const tick = () => new Promise((res) => setTimeout(res, 0));
    const selectAll = () => {
      const sel = doc.getSelection();
      const r = doc.createRange();
      r.selectNodeContents(el);
      sel.removeAllRanges();
      sel.addRange(r);
      return sel;
    };
    el.focus();
    selectAll();
    // keyed wraps an edit in the keydown and keyup of an input method's key
    // (key Process, keyCode 229), which names no character, and sends no
    // keypress. A key that names a character or Enter is one the page may
    // type itself: Gmail's reply box, right after it opens, typed each
    // line's last character and an Enter for each line again at the end.
    const keyed = (edit) => {
      const init = { key: "Process", code: "", keyCode: 229, which: 229, bubbles: true, cancelable: true, composed: true };
      el.dispatchEvent(new KeyboardEvent("keydown", init));
      edit();
      el.dispatchEvent(new KeyboardEvent("keyup", init));
    };
    try {
      if (text === "") {
        keyed(() => doc.execCommand("delete", false));
      }
      String(text).split("\n").forEach((line, i) => {
        if (i) {
          keyed(() => doc.execCommand("insertParagraph", false));
        }
        if (line) {
          keyed(() => doc.execCommand("insertText", false, line));
        }
      });
    } catch (e) {
      // The synthetic events below.
    }
    await tick();
    if (shows()) {
      return "insertText";
    }
    selectAll();
    let handled = 0;
    const step = (inputType, data) => {
      const sel = doc.getSelection();
      const go = el.dispatchEvent(new InputEvent("beforeinput", { bubbles: true, cancelable: true, composed: true, inputType, data }));
      if (!go) {
        handled++;
        return;
      }
      let r = sel.rangeCount ? sel.getRangeAt(0) : null;
      if (!r || !el.contains(r.commonAncestorContainer)) {
        r = doc.createRange();
        r.selectNodeContents(el);
        r.collapse(false);
      }
      r.deleteContents();
      if (!inputType.startsWith("delete")) {
        const node = data === null ? doc.createElement("br") : doc.createTextNode(data);
        r.insertNode(node);
        r.setStartAfter(node);
        r.collapse(true);
      }
      sel.removeAllRanges();
      sel.addRange(r);
      el.dispatchEvent(new InputEvent("input", { bubbles: true, composed: true, inputType, data }));
    };
    if (text === "") {
      step("deleteContentBackward", null);
    }
    String(text).split("\n").forEach((line, i) => {
      if (i) {
        step("insertParagraph", null);
      }
      if (line) {
        step("insertText", line);
      }
    });
    await tick();
    if (shows()) {
      return handled ? "beforeinput" : "input";
    }
    selectAll();
    const dt = new DataTransfer();
    dt.setData("text/plain", text);
    el.dispatchEvent(new ClipboardEvent("paste", { bubbles: true, cancelable: true, composed: true, clipboardData: dt }));
    await tick();
    return shows() ? "paste" : "none";
  }

  globalThis.__hermesHelpers = { pageClassify, guardCheck, elementFor, textOf, textHas, findText, deepActive, allElements, typeRich, editorLines, lineMismatch };
}

function pageInspect(ref, focus) {
  if (!/^https?:$/.test(location.protocol)) {
    return null;
  }
  return globalThis.__hermesHelpers.pageClassify(ref, focus);
}

function pageAct(action, ref, text, submit, guard) {
  const { pageClassify, guardCheck, elementFor } = globalThis.__hermesHelpers;
  const info = pageClassify(ref);
  if (info.error) {
    throw new Error(info.error);
  }
  const why = guardCheck(info, action, submit, guard);
  if (why) {
    return { refused: why };
  }
  const el = elementFor(ref);
  el.scrollIntoView({ block: "center", inline: "center" });
  const r = el.getBoundingClientRect();
  const opts = { bubbles: true, cancelable: true, composed: true, clientX: r.x + r.width / 2, clientY: r.y + r.height / 2, view: window };
  if (action === "click") {
    el.dispatchEvent(new PointerEvent("pointerdown", opts));
    el.dispatchEvent(new MouseEvent("mousedown", opts));
    if (el.focus) {
      el.focus();
    }
    el.dispatchEvent(new PointerEvent("pointerup", opts));
    el.dispatchEvent(new MouseEvent("mouseup", opts));
    // Page handlers of the events above can rewrite links and forms, so
    // check again right before the activation.
    const again = guardCheck(pageClassify(ref), action, submit, guard);
    if (again) {
      return { refused: again };
    }
    el.click();
    return { clicked: ref };
  }
  if (action === "type") {
    el.focus();
    if (el.isContentEditable) {
      return globalThis.__hermesHelpers.typeRich(el, String(text)).then(async (method) => {
        if (method === "none") {
          throw new Error("the editor " + ref + " did not take the text (tried the browser's insertText, beforeinput and " +
            "input events, and a paste); take a snapshot to see it");
        }
        // A page can still change the text after the edit (Gmail did), so
        // compare the lines the editor holds a moment later with the
        // text's lines. Blank lines count: a doubled one is not exact.
        await new Promise((res) => setTimeout(res, 500));
        const { editorLines, lineMismatch } = globalThis.__hermesHelpers;
        const want = String(text).split("\n").map((l) => l.replace(/[\s\u00a0]+/g, " ").trim());
        const mismatch = lineMismatch(editorLines(el), want);
        if (mismatch) {
          return { typed: ref, submitted: false, method, exact: false, mismatch };
        }
        if (submit) {
          const enter = { key: "Enter", code: "Enter", keyCode: 13, bubbles: true, cancelable: true };
          el.dispatchEvent(new KeyboardEvent("keydown", enter));
          el.dispatchEvent(new KeyboardEvent("keyup", enter));
        }
        return { typed: ref, submitted: Boolean(submit), method, exact: true };
      });
    }
    {
      el.value = text;
      el.dispatchEvent(new InputEvent("input", { bubbles: true, inputType: "insertText", data: text }));
      el.dispatchEvent(new Event("change", { bubbles: true }));
    }
    if (submit) {
      const enter = { key: "Enter", code: "Enter", keyCode: 13, bubbles: true, cancelable: true };
      const go = el.dispatchEvent(new KeyboardEvent("keydown", enter));
      el.dispatchEvent(new KeyboardEvent("keyup", enter));
      const again = guardCheck(pageClassify(ref), action, submit, guard);
      if (again) {
        return { refused: again };
      }
      if (go && el.form) {
        el.form.requestSubmit();
      }
    }
    return { typed: ref, submitted: Boolean(submit) };
  }
  if (action === "select") {
    if (el.tagName !== "SELECT") {
      throw new Error("ref " + ref + " is not a select box; use browser_click on a custom menu, then click its option");
    }
    const want = String(text);
    const options = [...el.options];
    const norm = (t) => String(t).replace(/\s+/g, " ").trim().toLowerCase();
    const opt = options.find((o) => o.value === want) || options.find((o) => o.label === want || norm(o.text) === norm(want)) ||
      options.find((o) => norm(o.text).startsWith(norm(want)) && norm(want) !== "");
    if (!opt || opt.disabled) {
      const names = options.filter((o) => !o.disabled).slice(0, 20).map((o) => JSON.stringify(norm(o.text).slice(0, 60)));
      throw new Error("no option " + JSON.stringify(want.slice(0, 60)) + " in " + ref + "; options: " + names.join(", "));
    }
    el.focus();
    if (el.multiple) {
      opt.selected = true;
    } else {
      el.value = opt.value;
    }
    el.dispatchEvent(new InputEvent("input", { bubbles: true, composed: true }));
    el.dispatchEvent(new Event("change", { bubbles: true }));
    return { selected: ref, option: opt.text.replace(/\s+/g, " ").trim().slice(0, 80) };
  }
  throw new Error("unknown action " + action);
}

// pageKey presses one key on the ref's element (focused first) or on the
// focused element. Synthetic key events have no default action in
// Firefox, so it does the usual one itself when the page did not cancel
// the keydown: Enter and Space activate buttons and links and Enter
// submits a field's form (both checked against the guard first), Tab moves
// the focus, the arrow and page keys scroll, and a character is typed. In
// a contenteditable the editing keys edit or move the caret (richEdit).
function pageKey(ref, key, guard) {
  const { pageClassify, guardCheck, elementFor, deepActive } = globalThis.__hermesHelpers;
  const info = pageClassify(ref, true);
  if (info.error) {
    throw new Error(info.error);
  }
  let el = elementFor(ref, true);
  if (el && ref && el.focus) {
    el.focus();
  }
  el = el || document.body || document.documentElement;
  const textField = (e) => e && (e.tagName === "TEXTAREA" || e.isContentEditable ||
    (e.tagName === "INPUT" && !["button", "submit", "reset", "checkbox", "radio", "image", "file", "range", "color"].includes(e.type)));
  const t = info.target || { kind: "other" };
  // richEdit does an editing key's usual action in a contenteditable with
  // Firefox's own editing commands and selection, which edit through the
  // editor and fire trusted beforeinput and input events. It returns what
  // it did, or "" for a key it does not edit with.
  const richEdit = (ed, k) => {
    const sel = document.getSelection();
    if (!sel) {
      return "";
    }
    if (!sel.rangeCount || !ed.contains(sel.anchorNode)) {
      sel.selectAllChildren(ed);
      sel.collapseToEnd();
    }
    const word = k.ctrlKey || k.altKey || k.metaKey;
    const alter = k.shiftKey ? "extend" : "move";
    if (k.key === "Backspace" || k.key === "Delete") {
      if (word && sel.isCollapsed) {
        sel.modify("extend", k.key === "Backspace" ? "backward" : "forward", "word");
      }
      document.execCommand(k.key === "Backspace" ? "delete" : "forwardDelete", false);
      return "deleted";
    }
    if (k.key === "Enter" && !word) {
      document.execCommand(k.shiftKey ? "insertLineBreak" : "insertParagraph", false);
      return "new line";
    }
    if ((k.key === "Home" || k.key === "End") && word) {
      // The first or last text, as a click there puts the caret.
      const walk = document.createTreeWalker(ed, NodeFilter.SHOW_TEXT);
      let node = null;
      for (let n = walk.nextNode(); n; n = walk.nextNode()) {
        node = n;
        if (k.key === "Home") {
          break;
        }
      }
      const end = document.createRange();
      end.selectNodeContents(node || ed);
      end.collapse(k.key === "Home");
      if (k.shiftKey) {
        sel.extend(end.startContainer, end.startOffset);
      } else {
        sel.removeAllRanges();
        sel.addRange(end);
      }
      return k.shiftKey ? "selected" : "caret moved";
    }
    const moves = {
      Home: ["backward", "lineboundary"], End: ["forward", "lineboundary"],
      ArrowLeft: ["backward", word ? "word" : "character"], ArrowRight: ["forward", word ? "word" : "character"],
      ArrowUp: ["backward", "line"], ArrowDown: ["forward", "line"],
    };
    if (moves[k.key]) {
      sel.modify(alter, moves[k.key][0], moves[k.key][1]);
      return k.shiftKey ? "selected" : "caret moved";
    }
    if (k.key.toLowerCase() === "a" && (k.ctrlKey || k.metaKey) && !k.shiftKey) {
      sel.selectAllChildren(ed);
      return "selected all";
    }
    return "";
  };
  let action = "";
  if (key.key === "Enter" && t.kind === "field" && el.tagName === "INPUT" && el.form) {
    action = "submit";
  } else if (key.key === "Enter" && (t.kind === "submit" || t.kind === "link" || el.tagName === "BUTTON" ||
    (el.getAttribute && el.getAttribute("role") === "button"))) {
    action = "click";
  } else if (key.key === " " && !textField(el) && (t.kind === "submit" || el.tagName === "BUTTON" ||
    (el.tagName === "INPUT" && ["checkbox", "radio", "button", "submit", "reset"].includes(el.type)) ||
    (el.getAttribute && ["button", "checkbox", "switch", "radio", "tab", "menuitem", "option"].includes(el.getAttribute("role"))))) {
    action = "click";
  }
  const check = () => (action ? guardCheck(pageClassify(ref, true), action === "submit" ? "type" : "click", action === "submit", guard) : "");
  const why = check();
  if (why) {
    return { refused: why };
  }
  const init = {
    key: key.key, code: key.key.length === 1 ? (/[a-z]/i.test(key.key) ? "Key" + key.key.toUpperCase() : "") : key.key,
    keyCode: key.code, which: key.code, ctrlKey: key.ctrlKey, shiftKey: key.shiftKey, altKey: key.altKey,
    metaKey: key.metaKey, bubbles: true, cancelable: true, composed: true,
  };
  if (key.key === " ") {
    init.code = "Space";
  }
  const go = el.dispatchEvent(new KeyboardEvent("keydown", init));
  const printable = key.key.length === 1 && !key.ctrlKey && !key.metaKey && !key.altKey;
  let pressGo = go;
  if (go && (printable || key.key === "Enter")) {
    pressGo = el.dispatchEvent(new KeyboardEvent("keypress", Object.assign({}, init, { charCode: key.key === "Enter" ? 13 : key.key.charCodeAt(0) })));
  }
  let done = "";
  if (go && pressGo) {
    if (action) {
      const again = check();
      if (again) {
        el.dispatchEvent(new KeyboardEvent("keyup", init));
        return { refused: again };
      }
      if (action === "submit") {
        el.form.requestSubmit();
        done = "submitted";
      } else {
        el.click();
        done = "clicked";
      }
    } else if (key.key === "Tab") {
      const sel = "a[href], button, input:not([type=hidden]), select, textarea, [tabindex], [contenteditable=true], summary";
      const all = [...document.querySelectorAll(sel)].filter((e) => !e.disabled && e.tabIndex >= 0 && e.getClientRects().length);
      const cur = deepActive();
      let i = all.indexOf(cur);
      i = key.shiftKey ? (i <= 0 ? all.length - 1 : i - 1) : (i + 1) % Math.max(all.length, 1);
      if (all[i]) {
        all[i].focus();
        done = "focus moved";
      }
    } else if (printable && textField(el)) {
      if (el.isContentEditable) {
        document.execCommand("insertText", false, key.key);
      } else {
        el.setRangeText(key.key, el.selectionStart ?? el.value.length, el.selectionEnd ?? el.value.length, "end");
        el.dispatchEvent(new InputEvent("input", { bubbles: true, inputType: "insertText", data: key.key }));
      }
      done = "typed";
    } else if (el.isContentEditable && (done = richEdit(el, key))) {
      // Done by Firefox's own editing commands.
    } else if (key.key === "Backspace" && textField(el)) {
      const s = el.selectionStart ?? el.value.length;
      const e = el.selectionEnd ?? s;
      el.setRangeText("", s === e ? Math.max(s - 1, 0) : s, e, "end");
      el.dispatchEvent(new InputEvent("input", { bubbles: true, inputType: "deleteContentBackward" }));
      done = "deleted";
    } else if ((key.ctrlKey || key.metaKey) && key.key.toLowerCase() === "a" && textField(el) && el.select) {
      el.select();
      done = "selected all";
    } else if (!textField(el) && ["ArrowDown", "ArrowUp", "PageDown", "PageUp", "Home", "End", " "].includes(key.key)) {
      const page = window.innerHeight * 0.85;
      const by = { ArrowDown: 40, ArrowUp: -40, PageDown: page, PageUp: -page, " ": key.shiftKey ? -page : page }[key.key];
      if (key.key === "Home") {
        window.scrollTo({ top: 0, behavior: "instant" });
      } else if (key.key === "End") {
        window.scrollTo({ top: document.documentElement.scrollHeight, behavior: "instant" });
      } else {
        window.scrollBy({ top: by, behavior: "instant" });
      }
      done = "scrolled";
    }
  }
  el.dispatchEvent(new KeyboardEvent("keyup", init));
  const now = deepActive();
  return {
    pressed: key.key === " " ? "Space" : key.key, default_action: done || (go ? "none" : "cancelled by the page"),
    focused: now ? (now.tagName.toLowerCase() + (now.getAttribute("aria-label") ? " " + JSON.stringify(now.getAttribute("aria-label").slice(0, 80)) : "")) : "",
  };
}

// pageHover moves the pointer onto the ref's element, as far as page
// scripts can tell.
function pageHover(ref) {
  const el = globalThis.__hermesHelpers.elementFor(ref);
  el.scrollIntoView({ block: "center", inline: "center" });
  const r = el.getBoundingClientRect();
  const opts = { bubbles: true, cancelable: true, composed: true, clientX: r.x + r.width / 2, clientY: r.y + r.height / 2, view: window };
  el.dispatchEvent(new PointerEvent("pointerover", opts));
  el.dispatchEvent(new PointerEvent("pointerenter", Object.assign({}, opts, { bubbles: false })));
  el.dispatchEvent(new MouseEvent("mouseover", opts));
  el.dispatchEvent(new MouseEvent("mouseenter", Object.assign({}, opts, { bubbles: false })));
  el.dispatchEvent(new PointerEvent("pointermove", opts));
  el.dispatchEvent(new MouseEvent("mousemove", opts));
  return { hovered: ref };
}

function pageFind(text) {
  if (!/^https?:$/.test(location.protocol)) {
    return null;
  }
  return { found: Boolean(globalThis.__hermesHelpers.findText(text)) };
}

// pageScroll scrolls the frame, the scrollable area around the ref's
// element, or brings an element (by ref or by text) into view.
function pageScroll(ref, direction, pages, toText) {
  const { elementFor, findText } = globalThis.__hermesHelpers;
  const doc = document.scrollingElement || document.documentElement;
  let el = ref ? elementFor(ref) : null;
  if (toText) {
    el = findText(toText);
    if (!el) {
      return { found: false };
    }
  }
  let box = doc;
  if (el && direction) {
    for (let p = el; p && p !== document.body && p !== document.documentElement;) {
      const s = getComputedStyle(p);
      if (/(auto|scroll|overlay)/.test(s.overflowY) && p.scrollHeight > p.clientHeight + 1) {
        box = p;
        break;
      }
      p = p.parentElement || (p.getRootNode && p.getRootNode().host) || null;
    }
  } else if (el) {
    el.scrollIntoView({ block: "center", inline: "nearest", behavior: "instant" });
  }
  const view = box === doc ? window.innerHeight : box.clientHeight;
  if (direction) {
    const by = view * 0.85 * (pages || 1);
    const top = { down: box.scrollTop + by, up: box.scrollTop - by, top: 0, bottom: box.scrollHeight }[direction];
    box.scrollTo({ top, behavior: "instant" });
  }
  const out = {
    scrolled: box === doc ? "page" : "area", scroll_y: Math.round(box.scrollTop), scroll_height: box.scrollHeight,
    view_height: view, at_top: box.scrollTop <= 0, at_bottom: box.scrollTop + view >= box.scrollHeight - 2,
  };
  if (toText) {
    out.found = true;
  }
  return out;
}

function pageHas(text, selector, blocked, fullEveryMs) {
  if (!/^https?:$/.test(location.protocol)) {
    return null;
  }
  if (selector && (blocked || []).includes(location.hostname.toLowerCase()) && document.querySelector("input[type=password]")) {
    return { error: "CSS selector waits are refused on a login page of a host in browser.autologin-hosts; wait for a text" };
  }
  if (selector) {
    try {
      if (document.querySelector(selector)) {
        return { found: true };
      }
    } catch (e) {
      return { error: "bad CSS selector: " + e.message };
    }
  }
  if (text) {
    // A walk over the text nodes (shadow trees too) that stops at the first
    // hit and at a time cap: cheap on a huge page. A text that spans several
    // nodes is found by the slower full read, which runs at most every
    // fullEveryMs for this page.
    const quick = globalThis.__hermesHelpers.textHas(text, 1500);
    if (quick === true) {
      return { found: true };
    }
    const w = globalThis.__hermesWait || (globalThis.__hermesWait = { last: 0 });
    if (Date.now() - w.last >= fullEveryMs) {
      w.last = Date.now();
      if (globalThis.__hermesHelpers.textOf().includes(text)) {
        return { found: true };
      }
    }
  }
  return { found: false };
}

// Uploads and downloads in flight (OPS upload_begin and download).
const uploads = new Map();
const downloads = new Map();
let downloading = 0;
// downloadHosts are the hosts the running downloads were allowed to reach.
const downloadHosts = new Set();
const MAX_UPLOAD_FILES = 10;
const MAX_UPLOAD_BYTES = 50 * 1024 * 1024;
const MAX_DOWNLOAD_BYTES = 50 * 1024 * 1024;
const UPLOAD_TTL_MS = 10 * 60 * 1000;

// uploadTarget checks an upload into the element ref of an agent tab: the
// tab's checks (prepare), the user's approval for the site, and what the
// element takes. It returns the frame, the frame's ref and how the files
// go in: a file input, a drop, or the input a picker button clicks.
async function uploadTarget(tabId, ref, mode, guard, count) {
  const tab = await agentTab(tabId);
  const { frameId, local } = await prepare(tabId, String(ref), "upload", guard);
  const frameHost = String(await inFrame(tabId, frameId, () => location.hostname) || "").toLowerCase();
  const site = siteOf(frameHost || hostOf(tab.url));
  const approved = ((guard && guard.upload_hosts) || []).map(siteOf);
  if (!approved.includes(site) && !allows(guard, "upload", site)) {
    throw new Refused("uploading files to " + site + " needs the user's approval", { kind: "upload", host: site });
  }
  const res = await inFrame(tabId, frameId, pageUpload, [local, null, mode, pageGuard(guard)], true);
  if (res.refused) {
    throw new Refused(res.refused);
  }
  if (res.how === "click") {
    // The picker opens with a click: on Salesforce and the confirm hosts
    // that click needs its own approval.
    await prepare(tabId, String(ref), "click", guard);
  }
  if (res.how === "input" && !res.multiple && count > 1) {
    throw new Refused("the file input " + ref + " takes one file; upload the files one at a time");
  }
  return { frameId, local, how: res.how };
}

// readCapped reads a response body, failing once it passes max bytes.
async function readCapped(res, max) {
  const reader = res.body.getReader();
  const parts = [];
  let n = 0;
  for (;;) {
    const { done, value } = await reader.read();
    if (done) {
      break;
    }
    n += value.length;
    if (n > max) {
      reader.cancel();
      throw new Refused("the file is over the " + max + " byte limit");
    }
    parts.push(value);
  }
  const out = new Uint8Array(n);
  let at = 0;
  for (const p of parts) {
    out.set(p, at);
    at += p.length;
  }
  return out;
}

// fileNameOf is the file name a Content-Disposition header gives, else the
// last part of the URL's path.
function fileNameOf(disposition, url) {
  const d = String(disposition || "");
  const star = /filename\*\s*=\s*(?:UTF-8|utf-8)''([^;]+)/.exec(d);
  if (star) {
    try {
      return decodeURIComponent(star[1].trim().replace(/^"|"$/g, ""));
    } catch (e) {
      // fall through to the plain name
    }
  }
  const plain = /filename\s*=\s*("([^"]*)"|[^;]+)/i.exec(d);
  if (plain) {
    return (plain[2] !== undefined ? plain[2] : plain[1]).trim();
  }
  try {
    const last = new URL(url).pathname.split("/").filter(Boolean).pop() || "";
    return decodeURIComponent(last);
  } catch (e) {
    return "";
  }
}

function base64Of(bytes) {
  let s = "";
  for (let i = 0; i < bytes.length; i += 0x8000) {
    s += String.fromCharCode.apply(null, bytes.subarray(i, i + 0x8000));
  }
  return btoa(s);
}

// pageLinks reports whether the frame links url: an element whose href,
// src or a data-href, data-url or data-src attribute resolves to it.
function pageLinks(url) {
  const want = String(url).split("#")[0];
  const abs = (v) => {
    try {
      return new URL(v, document.baseURI).href.split("#")[0];
    } catch (e) {
      return "";
    }
  };
  const attrs = ["href", "src", "data-href", "data-url", "data-src", "data-download-url"];
  for (const el of globalThis.__hermesHelpers.allElements(document)) {
    for (const a of attrs) {
      const v = el.getAttribute && el.getAttribute(a);
      if (v && abs(v) === want) {
        return true;
      }
    }
  }
  return false;
}

// pageUpload puts files into the element ref, as a user's pick or drop
// would. With files null it only says how: "input" for a file input (or a
// label of one, or an element with one inside), "click" for a button or
// link, whose click makes the page open its picker (the input it clicks is
// caught and gets the files, even one the page never put in the document,
// as Gmail's paperclip does), and "drop" for anything else (a drop zone:
// dragenter, dragover and drop with the files). A click that opens no
// picker drops the files on the element instead.
async function pageUpload(ref, files, mode, guard) {
  const { pageClassify, guardCheck, elementFor } = globalThis.__hermesHelpers;
  const info = pageClassify(ref);
  if (info.error) {
    throw new Error(info.error);
  }
  const why = guardCheck(info, "upload", false, guard);
  if (why) {
    return { refused: why };
  }
  const el = elementFor(ref);
  const isFileInput = (x) => Boolean(x) && x.tagName === "INPUT" && String(x.type).toLowerCase() === "file";
  let input = isFileInput(el) ? el : (el.tagName === "LABEL" && isFileInput(el.control) ? el.control : null);
  if (!input && mode !== "drop" && mode !== "click" && el.querySelectorAll) {
    input = [...el.querySelectorAll("input[type=file]")].find((x) => !x.disabled) || null;
  }
  const role = (el.getAttribute("role") || "").toLowerCase();
  const clickable = ["BUTTON", "A", "LABEL", "SUMMARY"].includes(el.tagName) || ["button", "link", "menuitem"].includes(role);
  const how = input ? "input" : mode === "drop" ? "drop" : (mode === "click" || clickable) ? "click" : "drop";
  if (mode === "input" && !input) {
    throw new Error("ref " + ref + " is not a file input and has none inside; give the drop zone or the attach button");
  }
  if (input && input.disabled) {
    throw new Error("the file input " + ref + " is disabled");
  }
  if (files === null) {
    return { how, multiple: input ? input.multiple : true };
  }
  const made = files.map((f) => {
    const bin = atob(f.data);
    const bytes = new Uint8Array(bin.length);
    for (let i = 0; i < bin.length; i++) {
      bytes[i] = bin.charCodeAt(i);
    }
    return new File([bytes], f.name, { type: f.type, lastModified: Date.now() });
  });
  const names = made.map((f) => f.name);
  const dt = new DataTransfer();
  made.forEach((f) => dt.items.add(f));
  const setFiles = (inp) => {
    if (!inp.multiple && made.length > 1) {
      throw new Error("the file input takes one file; upload the files one at a time");
    }
    inp.files = dt.files;
    inp.dispatchEvent(new Event("input", { bubbles: true, composed: true }));
    inp.dispatchEvent(new Event("change", { bubbles: true }));
  };
  if (how === "input") {
    setFiles(input);
    return { uploaded: names, via: "input" };
  }
  el.scrollIntoView({ block: "center", inline: "center" });
  const r = el.getBoundingClientRect();
  const at = { bubbles: true, cancelable: true, composed: true, clientX: r.x + r.width / 2, clientY: r.y + r.height / 2, view: window };
  if (how === "click") {
    const again = guardCheck(pageClassify(ref), "click", false, guard);
    if (again) {
      return { refused: again };
    }
    let caught = null;
    const onClick = (e) => {
      const t = e.composedPath ? e.composedPath()[0] : e.target;
      if (isFileInput(t)) {
        caught = t;
        e.preventDefault();
      }
    };
    window.addEventListener("click", onClick, true);
    // An input the page made but never added to the document gets its
    // click() outside any event path, so the page world's click() of file
    // inputs is caught too, for the length of this click.
    let restore = () => {};
    try {
      const proto = window.wrappedJSObject.HTMLInputElement.prototype;
      const had = Object.getOwnPropertyDescriptor(proto, "click");
      const nativeClick = HTMLElement.prototype.click;
      exportFunction(function () {
        if (isFileInput(this)) {
          caught = this;
          return undefined;
        }
        return nativeClick.call(this);
      }, proto, { defineAs: "click" });
      restore = () => {
        if (had) {
          Object.defineProperty(proto, "click", had);
        } else {
          delete proto.click;
        }
      };
    } catch (e) {
      restore = () => {};
    }
    try {
      el.dispatchEvent(new PointerEvent("pointerdown", at));
      el.dispatchEvent(new MouseEvent("mousedown", at));
      el.dispatchEvent(new PointerEvent("pointerup", at));
      el.dispatchEvent(new MouseEvent("mouseup", at));
      el.click();
      if (!caught) {
        await new Promise((res) => setTimeout(res, 0));
      }
    } finally {
      window.removeEventListener("click", onClick, true);
      restore();
    }
    if (caught) {
      setFiles(caught);
      return { uploaded: names, via: "picker" };
    }
  }
  // A drop's files reach the page only from a DataTransfer and DragEvent
  // of the page's own world: one made here arrives with no files.
  const W = window.wrappedJSObject;
  const pageDT = new W.DataTransfer();
  made.forEach((f) => pageDT.items.add(f));
  const { view, ...plain } = at;
  const drag = (type) => el.dispatchEvent(new W.DragEvent(type,
    cloneInto(Object.assign({ dataTransfer: pageDT }, plain), window, { wrapReflectors: true })));
  drag("dragenter");
  drag("dragover");
  const taken = !drag("drop");
  return { uploaded: names, via: "drop", accepted: taken };
}

// Firefox quits with its last window. Serialize the census and removal so
// two simultaneous closes cannot each rely on the other's tab surviving.
let closeTail = Promise.resolve();
async function closeAgentTab(tabId, reason) {
  if (!agentTabs.has(tabId)) throw new Refused("not an agent-created tab");
  const tab = await agentTab(tabId, true);
  const tabs = await browser.tabs.query({ windowType: "normal" });
  if (!tabs.some(t => t.id !== tabId && !t.incognito)) {
    // No opener or group: the replacement must never enter agent cleanup.
    await browser.tabs.create({ windowId: tab.windowId, url: "about:blank", active: false });
  }
  await agentTab(tabId, true); // ownership may have changed during the census
  const before = new Set(tabs.map(t => t.windowId)).size;
  const lastInWindow = !tabs.some(t => t.windowId === tab.windowId && t.id !== tabId);
  closeReasons.set(tabId, reason);
  reportClose("agent_tab_closing", tabId, tab.windowId, reason, before, before - Number(lastInWindow && before > 1));
  selfRemoving.set(tabId, "tab_close");
  try {
    await browser.tabs.remove(tabId);
  } catch (e) {
    selfRemoving.delete(tabId);
    closeReasons.delete(tabId);
    throw e;
  }
  return { closed: tabId };
}

const OPS = {
  async passkey_status(args) {
    return globalThis.talariaPasskey.status(args || {});
  },
  // passkey_creds and passkey_open come only from the daemon's gate (the
  // device refuses them from the hub): credential metadata for the hub's
  // Settings, and the user's own Backups or Delete window.
  async passkey_creds() {
    return globalThis.talariaPasskey.creds();
  },
  async passkey_open(args) {
    return globalThis.talariaPasskey.open(args || {});
  },
  async tabs_list() {
    const tabs = await browser.tabs.query({});
    return { tabs: tabs.filter(inGroup).map(tabInfo) };
  },
  async tab_open({ url, guard }) {
    const target = checkURL(url || "https://example.com/", guard);
    checkVisit(target, "", guard);
    // Group the blank tab first, so the private network block covers the
    // first request and its redirects.
    const tab = await browser.tabs.create({ url: "about:blank", active: false });
    try {
      permitTab(tab.id, target, guard);
      await addToGroup(tab.id);
      await globalThis.talariaPlatform?.saveTabs?.();
      const [loaded] = await Promise.all([
        waitComplete(tab.id, true, null, { url: target, guard }), browser.tabs.update(tab.id, { url: target }),
      ]);
      return tabInfo(loaded);
    } catch (error) {
      // Without a successful reply the plugin cannot record this tab for
      // cleanup. Use the normal ownership check in case the user moved it.
      await OPS.tab_close({ tab_id: tab.id, reason: "failed open" }).catch(() => {});
      throw error;
    }
  },
  // lift_limits lifts, after the user allowed it on a card, the request
  // limits that cancelled requests of a tab: its script taint (taint), the
  // block of requests with no tab during scripts (tabless, for ten minutes),
  // or loopback, private and hub hosts (private, hub: the hosts given).
  async lift_limits({ tab_id, kinds, hosts }) {
    const k = new Set(Array.isArray(kinds) ? kinds : []);
    const out = { lifted: [] };
    if (k.has("tabless")) {
      tablessLiftedUntil = Date.now() + TABLESS_LIFT_MS;
      out.lifted.push("tabless");
    }
    if (tab_id === undefined || tab_id === null || tab_id < 0) {
      return out;
    }
    await agentTab(tab_id, true);
    if (k.has("taint")) {
      // A taint is lifted for the hosts the user allowed, or for every host
      // when the blocked requests named none.
      const t = taints.get(tab_id);
      const named = (Array.isArray(hosts) ? hosts : []).slice(0, 8).map((h) => siteOf(String(h).replace(/:\d+$/, "")))
        .filter((h) => h && h !== "?");
      if (t && named.length) {
        t.allowed = new Set([...(t.allowed || []), ...named]);
      } else {
        taintLifted.add(tab_id);
      }
      out.lifted.push("taint");
    }
    for (const kind of ["private", "hub"]) {
      if (k.has(kind)) {
        const set = tabPermits.get(tab_id) || new Set();
        for (const h of (Array.isArray(hosts) ? hosts : []).slice(0, 8)) {
          const name = String(h).toLowerCase();
          // The hub is matched with its port, other hosts without.
          set.add(kind === "hub" ? name : name.replace(/:\d+$/, ""));
        }
        tabPermits.set(tab_id, set);
        out.lifted.push(kind);
      }
    }
    return out;
  },
  async tab_close({ tab_id, reason = "tab_close" }) {
    const close = closeTail.then(() => closeAgentTab(tab_id, reason));
    closeTail = close.catch(() => {});
    return close;
  },
  // tab_removals lists why agent tabs went away (see removals), those after
  // since. seq is the newest number, which lets the caller notice a restart.
  async tab_removals({ since }) {
    const after = typeof since === "number" ? since : 0;
    return { seq: removalSeq, removals: removals.filter((r) => r.seq > after) };
  },
  async navigate({ tab_id, url, guard }) {
    const tab = await agentTab(tab_id, true);
    const target = checkURL(url, guard);
    let from = "";
    try {
      from = /^https?:/.test(tab.url || "") ? new URL(tab.url).hostname : "";
    } catch (e) {
      from = "";
    }
    checkVisit(target, from, guard);
    permitTab(tab_id, target, guard);
    return tabInfo(await loadIn(tab_id, target, guard || {}));
  },
  async back({ tab_id, guard }) {
    const tab = await agentTab(tab_id);
    if (everScripted.has(tab_id) && !allows(guard, "scripted", hostOf(tab.url))) {
      throw new Refused("this tab ran a script, so going back needs the user's OK (the earlier page could be one the " +
        "script set up); browser_navigate opens a page without asking", { kind: "scripted", host: hostOf(tab.url) });
    }
    const loaded = waitComplete(tab_id, true);
    await browser.tabs.goBack(tab_id);
    return tabInfo(await loaded);
  },
  async read_text({ tab_id, max_chars, offset, sessions }) {
    await agentTab(tab_id, false, sessions);
    const page = await composeText(tab_id);
    const max = Math.max(1, Math.min(Number(max_chars) || MAX_TEXT, MAX_TEXT));
    const start = Math.max(0, Math.min(Number(offset) || 0, page.text.length));
    const end = Math.min(start + max, page.text.length);
    const out = { title: page.title, url: page.url, text: page.text.slice(start, end), truncated: end < page.text.length,
      total_chars: page.text.length };
    if (end < page.text.length) {
      out.next_offset = end;
    }
    return out;
  },
  async snapshot({ tab_id, interactive_only, selector, ref, frame, sessions }) {
    await agentTab(tab_id, false, sessions);
    return composeSnapshot(tab_id, interactive_only, selector, ref, frame);
  },
  async inspect({ tab_id, ref, url, frame, focus }) {
    const out = {};
    if (url) {
      const u = new URL(url);
      out.url_host = u.hostname.toLowerCase();
      out.url_autologin = u.protocol === "https:" && autologinHost(out.url_host);
    }
    if (tab_id === undefined || tab_id === null) {
      return out;
    }
    const tab = await agentTab(tab_id);
    const { frameId, ref: local } = ref ? await parseRef(tab_id, ref) : { frameId: await frameIdOf(tab_id, frame), ref: "" };
    const info = await inFrame(tab_id, frameId, pageInspect, [local, Boolean(focus)], true);
    if (!info) {
      throw new Refused("the frame does not show an http or https page");
    }
    const topHost = hostOf(tab.url);
    return Object.assign(info, out, {
      sensitive: await tabSensitive(tab_id), top_host: topHost, scripted: scripted.has(tab_id),
      protected: protectedHost(topHost) || protectedHost(info.host),
      autologin: autologinHost(topHost) || autologinHost(info.host),
      top_autologin: /^https:/.test(tab.url || "") && autologinHost(topHost),
    });
  },
  async click({ tab_id, ref, guard }) {
    const { frameId, local } = await prepare(tab_id, String(ref), "click", guard);
    const was = await browser.tabs.get(tab_id);
    const res = await captureAnchors(tab_id, frameId, () =>
      inFrame(tab_id, frameId, pageAct, ["click", local, "", false, pageGuard(guard)], true));
    if (res.refused) {
      throw new Refused(res.refused);
    }
    // A click that starts a redirect chain (an account chooser, a sign-in method) reports where
    // the tab landed, not a transient address.
    if (intercepted.has(tab_id)) return Object.assign(res, tabInfo(was));
    const out = await settle(tab_id);
    if (out.url !== was.url || autologinHost(hostOf(was.url))) {
      return Object.assign(res, tabInfo(await settleNav(tab_id)));
    }
    return Object.assign(res, tabInfo(out));
  },
  async type({ tab_id, ref, text, submit, guard }) {
    const { frameId, local } = await prepare(tab_id, String(ref), submit ? "submit" : "type", guard);
    const res = await inFrame(tab_id, frameId, pageAct, ["type", local, String(text), Boolean(submit), pageGuard(guard)], true);
    if (res.refused) {
      throw new Refused(res.refused);
    }
    return Object.assign(res, tabInfo(await settle(tab_id)));
  },
  async select({ tab_id, ref, value, guard }) {
    const { frameId, local } = await prepare(tab_id, String(ref), "type", guard);
    const res = await inFrame(tab_id, frameId, pageAct, ["select", local, String(value), false, pageGuard(guard)], true);
    if (res.refused) {
      throw new Refused(res.refused);
    }
    return Object.assign(res, tabInfo(await settle(tab_id)));
  },
  async press({ tab_id, ref, key, guard }) {
    const k = parseKey(key);
    const { frameId, local } = await prepare(tab_id, ref ? String(ref) : "", k.activates ? "activate" : "key", guard);
    const press = () => inFrame(tab_id, frameId, pageKey, [local, k, pageGuard(guard)], true);
    const res = await (k.activates ? captureAnchors(tab_id, frameId, press) : press());
    if (res.refused) {
      throw new Refused(res.refused);
    }
    return Object.assign(res, tabInfo(await settle(tab_id)));
  },
  async hover({ tab_id, ref }) {
    const { frameId, local } = await prepare(tab_id, String(ref), "hover", {});
    const res = await inFrame(tab_id, frameId, pageHover, [local], true);
    await new Promise((r) => setTimeout(r, 300));
    return Object.assign(res, tabInfo(await browser.tabs.get(tab_id)));
  },
  async scroll({ tab_id, ref, frame, direction, pages, to_text }) {
    const tab = await agentTab(tab_id);
    if (direction && !["down", "up", "top", "bottom"].includes(direction)) {
      throw new Refused("direction must be down, up, top or bottom");
    }
    if (!direction && !ref && !to_text) {
      throw new Refused("give a direction, a ref to scroll into view, or to_text");
    }
    let frameId = await frameIdOf(tab_id, frame);
    let local = "";
    if (ref) {
      ({ frameId, ref: local } = await parseRef(tab_id, ref));
    } else if (to_text) {
      const found = (await inAllFrames(tab_id, pageFind, [String(to_text)], true)).filter((r) => r.result.found);
      if (!found.length) {
        return { found: false, tab_id, url: tab.url, title: tab.title };
      }
      frameId = (found.find((r) => r.frameId === 0) || found[0]).frameId;
    }
    const n = Math.max(0.1, Math.min(Number(pages) || 1, 20));
    const res = await inFrame(tab_id, frameId, pageScroll, [local, direction || "", n, to_text ? String(to_text) : ""], true);
    if (frameId) {
      res.frame = "f" + frameNum(tab_id, frameId);
    }
    return Object.assign(res, { tab_id, url: tab.url, title: tab.title });
  },
  async wait({ tab_id, text, selector, timeout_ms, guard }) {
    const tab = await agentTab(tab_id);
    if (!text && !selector) {
      throw new Refused("give the text or the CSS selector to wait for");
    }
    const loginOK = allows(guard, "login_page", hostOf(tab.url));
    if (selector && !loginOK && await onLoginPage(tab)) {
      throw new Refused("a CSS selector wait on a login page of a host in browser.autologin-hosts could test the filled " +
        "password, so it needs the user's OK; a wait for a text does not", { kind: "login_page", host: hostOf(tab.url) });
    }
    const limit = Math.max(0, Math.min(Number(timeout_ms) || 10000, MAX_WAIT_MS));
    const start = Date.now();
    const what = (text ? "the text " + JSON.stringify(String(text).slice(0, 80)) : "") + (text && selector ? " or " : "") +
      (selector ? "the selector " + JSON.stringify(String(selector).slice(0, 80)) : "");
    let polls = 0;
    let slow = 0;
    for (;;) {
      // A frame that never answers (a page busy in a script) must not hold the
      // wait past its limit: give up on the poll when the time is up.
      const left = Math.max(1000, limit - (Date.now() - start) + 2000);
      let timer = null;
      const stuck = new Promise((r) => {
        timer = setTimeout(() => r(null), left);
      });
      const pollStart = Date.now();
      const res = await Promise.race([inAllFrames(tab_id, pageHas, [text ? String(text) : "", selector ? String(selector) : "",
        loginOK ? [] : [...autologinHosts], 2000], true), stuck]);
      clearTimeout(timer);
      polls++;
      slow = Math.max(slow, Date.now() - pollStart);
      if (res === null) {
        return { found: false, waited_ms: Date.now() - start, waiting_for: what, polls,
          reason: "the page did not answer a check for " + what + " (a script on the page is busy)" };
      }
      const bad = res.find((r) => r.result.error);
      if (bad) {
        throw new Refused(bad.result.error);
      }
      const hit = res.find((r) => r.result.found);
      if (hit) {
        const out = { found: true, waited_ms: Date.now() - start };
        if (hit.frameId) {
          out.frame = "f" + frameNum(tab_id, hit.frameId);
        }
        return out;
      }
      if (Date.now() - start >= limit) {
        const now = await browser.tabs.get(tab_id).catch(() => null);
        return { found: false, waited_ms: Date.now() - start, waiting_for: what, polls, slowest_check_ms: slow,
          tab_status: now ? now.status : "gone", url: now && now.url ? now.url.split(/[?#]/)[0] : "",
          reason: what + " did not show within " + Math.round(limit / 1000) + " s (page status " + (now ? now.status : "gone") +
            ", " + polls + " checks, the slowest took " + slow + " ms)" };
      }
      await new Promise((r) => setTimeout(r, 300));
    }
  },
  async eval({ tab_id, frame, script, allow_writes, guard, max_chars }) {
    const tab = await agentTab(tab_id);
    if (typeof script !== "string" || !script.trim()) {
      throw new Refused("script is empty");
    }
    const g = guard || {};
    if (tab.openerTabId !== undefined && !allows(g, "opener", hostOf(tab.url))) {
      throw new Refused("this tab was opened from another tab, which a script could reach, so a script here needs the " +
        "user's OK; a page opened in a new agent tab with browser_navigate does not", { kind: "opener", host: hostOf(tab.url) });
    }
    const frameId = await frameIdOf(tab_id, frame);
    if (frameId && scripted.has(tab_id) && !allows(g, "scripted", hostOf(tab.url))) {
      throw new Refused("a script already ran in this tab, so a script in its frames needs the user's OK until " +
        "browser_navigate loads a page in it again", { kind: "scripted", host: hostOf(tab.url) });
    }
    // The top frame's address comes from the browser, not from the page's
    // world, which an earlier script could have changed.
    const where = frameId ? await inFrame(tab_id, frameId, () => (/^https?:$/.test(location.protocol) ? location.href : ""))
      : (/^https?:/.test(tab.url || "") ? tab.url : "");
    if (!where) {
      throw new Refused("the frame does not show an http or https page");
    }
    const topHost = hostOf(tab.url);
    const host = hostOf(where);
    const site = siteOf(host);
    const loginHostHere = autologinHost(topHost) ? topHost : host;
    if ((autologinHost(topHost) || autologinHost(host)) && !allows(g, "login_script", loginHostHere)) {
      throw new Refused("a script on a host in browser.autologin-hosts (" + loginHostHere + "), where Firefox fills a saved " +
        "password, needs the user's OK", { kind: "login_script", host: loginHostHere });
    }
    const protHost = protectedHost(topHost) ? topHost : host;
    if (allow_writes && (protectedHost(topHost) || protectedHost(host)) && !allows(g, "protected_write", protHost)) {
      throw new Refused("a script that changes data on Salesforce (or a site in browser.confirm-hosts) needs the user's OK " +
        "(a person-only card); without allow_writes it does not", { kind: "protected_write", host: protHost });
    }
    const writes = (g.write_hosts || []).map(siteOf);
    if (!writes.includes(site) && !(g.script_hosts || []).map(siteOf).includes(site) && !allows(g, "script", site) &&
      !allows(g, "script_write", site)) {
      throw new Refused("running scripts on " + site + " needs the user's approval", { kind: "script", host: site });
    }
    if (allow_writes && !writes.includes(site) && !allows(g, "script_write", site)) {
      throw new Refused("scripts that change data on " + site + " need the user's separate approval",
        { kind: "script_write", host: site });
    }
    const sensitive = await tabSensitive(tab_id);
    if (sensitive.length && allow_writes && !allows(g, "sensitive_write", host)) {
      throw new Refused("a script that changes data on a page with " + sensitive.join(", ") + " fields needs the user's OK " +
        "each time", { kind: "sensitive_write", host });
    }
    if (sensitive.length && !g.sensitive && !allows(g, "sensitive", host)) {
      throw new Refused("this page has " + sensitive.join(", ") + " fields; the user must confirm each script here",
        { kind: "sensitive", host });
    }
    // The script runs on a page that finished loading, so the page's own
    // requests are not cut by the limits below.
    await pageQuiet(tab_id);
    // A page may change its address while it loads (pushState); another
    // host is another page.
    const before = await browser.tabs.get(tab_id);
    if (hostOf(before.url) !== topHost) {
      throw new Refused("the page went to " + (hostOf(before.url) || "another page") + " while the script waited for it " +
        "to load; take a new snapshot and run it again");
    }
    let scroll = [0, 0];
    if (!allow_writes) {
      try {
        scroll = await tabScrollOf(tab_id);
      } catch (e) {
        // No scroll position to bring back.
      }
    }
    // The limits apply before the script runs. A read-only script's stay
    // until the extension loaded the page again after it returned; a
    // script with allow_writes keeps them until the agent loads another
    // page in the tab (docs/browser.md section 7.2). Writes are allowed only
    // to the site the user approved them for.
    const old = taints.get(tab_id);
    const sites = new Map(old ? old.sites : []);
    if (!sites.has(siteOf(topHost))) {
      sites.set(siteOf(topHost), false);
    }
    sites.set(site, Boolean(allow_writes));
    // The page keeps the hosts that answered it before its first script.
    // g.page_hosts: the plugin runs a skill's script file, read only, and
    // the page may load from those with any method; a tab already held to
    // a stricter limit keeps it. g.taint_hosts: the sites the user allowed
    // for this chat or always.
    const page = new Set([...(old ? old.page || [] : pageHosts.get(tab_id) || []), topHost]);
    const pageAny = g.page_hosts === true && !allow_writes && (!old || Boolean(old.pageAny));
    const allowed = new Set((Array.isArray(g.taint_hosts) ? g.taint_hosts : []).slice(0, 256).map((h) => siteOf(String(h))));
    taints.set(tab_id, { sites, page, pageAny, allowed });
    taintLifted.delete(tab_id); // a new script is a new taint
    scripted.add(tab_id);
    everScripted.add(tab_id);
    unsealed.add(tab_id);
    let res;
    let resetError = "";
    let overran = false;
    try {
      const blocked = allows(g, "login_script", loginHostHere) ? [] : [...autologinHosts];
      // A script that does not return in time (a long sleep in a background
      // tab whose timers Firefox throttles, a promise that never settles)
      // must not keep the page under its limits: the page's own requests
      // stay cancelled until the reset below, and Lightning shows "Sorry to
      // interrupt" for good.
      const ran = await captureAnchors(tab_id, frameId, () => scriptDeadline(browser.tabs.executeScript(tab_id, {
        code: evalCode(script, site, blocked, allows(g, "filled_password", host)), frameId }), SCRIPT_MAX_MS));
      if (ran === SCRIPT_OVERRAN) {
        overran = true;
      } else {
        [res] = ran;
      }
    } finally {
      scriptGraceUntil = Date.now() + SCRIPT_GRACE_MS;
      // A script that did not report its seal (it threw before, the frame
      // went away) leaves the window open until the tab loads a page again.
      if (res && typeof res === "object" && res.sealed === true) {
        unsealed.delete(tab_id);
      }
      // A read-only script's page is loaded again, so the page can send its
      // own writes and reach its other sites (a login page's check, a
      // captcha, telemetry) again. A page with allow_writes is kept: the
      // user approved writes there, and a reload would undo the script's
      // work in progress.
      if (!allow_writes) {
        try {
          await resetAfterScript(tab_id, before.url, scroll);
        } catch (e) {
          resetError = String(e && e.message ? e.message : e);
        }
      }
    }
    if (overran) {
      throw new Error("the script did not return within " + Math.round(SCRIPT_MAX_MS / 1000) + " s, so it was stopped" +
        (allow_writes ? "; the tab keeps the script's limits until browser_navigate loads a page in it"
          : resetError ? " (loading the page again failed: " + resetError + ")" : " and the page was loaded again") +
        ". Wait for the page with wait_for or wait_selector instead of a long sleep in the script");
    }
    if (!res || typeof res !== "object") {
      throw new Error("the script did not finish");
    }
    if (res.refused) {
      throw new Refused(String(res.error), res.filled ? { kind: "filled_password", host } : null);
    }
    if (!res.ok) {
      throw new Error("script error: " + String(res.error).slice(0, 2000));
    }
    const max = Math.max(1, Math.min(Number(max_chars) || MAX_TEXT, MAX_EVAL_RESULT));
    const out = { tab_id, url: tab.url, title: tab.title, read_only: !allow_writes };
    if (!allow_writes) {
      // Values the script put on window are gone with the old page.
      out.reloaded = !resetError;
      if (resetError) {
        out.reload_error = resetError.slice(0, 300);
        out.hint = "the page did not load again after the script; load it with browser_navigate before clicking";
      }
    }
    if (frameId) {
      out.frame = "f" + frameNum(tab_id, frameId);
    }
    const json = typeof res.json === "string" ? res.json : "null";
    if (json.length > max) {
      out.result_text = json.slice(0, max);
      out.truncated = true;
      out.result_chars = json.length;
    } else {
      out.result = JSON.parse(json);
    }
    if (res.undef) {
      out.hint = (out.hint ? out.hint + "; " : "") + "the script returned nothing; end it with return <value>";
    }
    return out;
  },
  async login({ tab_id, url, guard, timeout_ms, reload }) {
    const approved = new Set(((guard && guard.login_hosts) || []).map((h) => String(h).toLowerCase()));
    // The daemon sets post_hosts from the user's sign-in grants: per login
    // host, the other hosts its form may send the login to.
    const postHosts = (guard && guard.post_hosts) || {};
    if (loginBusy) {
      throw new Refused("another browser_login is running");
    }
    loginBusy = true;
    let before = null;
    let tabId = tab_id;
    try {
      if (url) {
        const target = new URL(checkURL(url));
        if (target.protocol !== "https:" || !autologinHost(target.hostname) || !approved.has(target.hostname.toLowerCase())) {
          throw new Refused("browser_login opens only https pages on an approved host in browser.autologin-hosts; " +
            target.hostname + " is not one");
        }
        tabId = (await OPS.tab_open({ url: target.href, guard: { visit_hosts: [target.hostname] } })).tab_id;
      }
      let tab = await agentTab(tabId);
      if (reload && !url && /^https:/.test(tab.url || "") && approved.has(hostOf(tab.url))) {
        // A second try after the user allowed another host: a fresh page,
        // which Firefox fills again.
        const loaded = waitComplete(tabId, true).catch(() => null);
        await browser.tabs.reload(tabId);
        await Promise.race([loaded, new Promise((r) => setTimeout(r, LOAD_TIMEOUT_MS))]);
        tab = await browser.tabs.get(tabId);
      }
      // A tab that is still redirecting shows a transient address: wait until
      // it stops, then judge where it landed.
      tab = await settleNav(tabId);
      let host = hostOf(tab.url);
      if (!/^https:/.test(tab.url || "") || !autologinHost(host)) {
        throw new Refused("browser_login works only on an https page whose host is in this device's " +
          "browser.autologin-hosts; tab " + tabId + " settled on " + (tab.url ? tab.url.split(/[?#]/)[0] : "no page"));
      }
      if (!approved.has(host)) {
        throw new Refused("browser_login on " + host + " needs the user's approval");
      }
      if ((taints.has(tabId) || scripted.has(tabId)) && !allows(guard, "scripted", host)) {
        throw new Refused("this tab ran a script, which could read the password Firefox fills, so signing in here needs " +
          "the user's OK; a login page opened in a new tab with browser_navigate does not", { kind: "scripted", host });
      }
      const hosts = [...autologinHosts];
      let state = await inPage(tabId, pageLogin, [hosts, host, false]);
      if (state.error) {
        throw new Refused(state.error);
      }
      let method = "";
      let methodAuto = false;
      if (state.passwords === 0) {
        // A method picker (such as Passkey, Password and Approve on phone)
        // comes before the password form. The device config or the user's
        // sign-in grant names the button to click; nothing else is ever
        // clicked.
        before = await activate(tab);
        const step = await chooseMethod(tabId, host, hosts, timeout_ms);
        if (step.result) {
          return step.result;
        }
        method = step.method;
        methodAuto = Boolean(step.auto);
        state = step.state;
        tab = await browser.tabs.get(tabId);
        if (hostOf(tab.url) !== host) {
          host = hostOf(tab.url);
          if (!approved.has(host)) {
            throw new Refused("browser_login on " + host + " needs the user's approval");
          }
        }
      }
      const noted = (r) => Object.assign(r, method ? { method } : {}, methodAuto ? { method_auto: true } : {},
        before && before.shown ? { shown_by: before.shown } : {});
      if (state.passwords !== 1 || state.new_password || !state.username_present) {
        const why = !state.passwords ? "no password field" : state.passwords > 1 || state.new_password ?
          "more than one password field, or a new password field" : "no username field next to its password field";
        return noted({ tab_id: tabId, filled: false, submitted: false, landed_host: host,
          reason: "the page has " + why + ", so it is not a simple login form" });
      }
      before = before || await activate(tab);
      const limit = Math.max(1000, Math.min(Number(timeout_ms) || LOGIN_FILL_MS, MAX_LOGIN_FILL_MS));
      const start = Date.now();
      let now = state;
      for (;;) {
        now = await inPage(tabId, pageLogin, [hosts, host, false]);
        if (now.error) {
          throw new Refused(now.error);
        }
        if (now.passwords === 1 && now.password_filled && now.username_filled) {
          break;
        }
        if (now.passwords !== 1 || Date.now() - start >= limit) {
          const out = { tab_id: tabId, filled: false, submitted: false, landed_host: hostOf((await browser.tabs.get(tabId)).url) };
          out.reason = now.passwords !== 1 ? "the login form changed while waiting for Firefox to fill it"
            : now.visibility !== "visible" ? "the tab did not become visible (document.visibilityState is " +
              now.visibility + ")" + (before && before.shown === "window" ? ", not even in a window of its own" : "") +
              ", and Firefox fills saved logins only in a visible tab. Is the screen locked or off?" : NOT_FILLED;
          if (now.password_filled && now.username_present && !now.username_filled) {
            out.reason = "Firefox filled the password but not the username field. " + NOT_FILLED;
          }
          return noted(out);
        }
        await new Promise((r) => setTimeout(r, 250));
      }
      // The page's host is checked again in the page right before the
      // submit; the guard keeps the posted form on the autologin hosts.
      const read = await inPage(tabId, pageLogin, [hosts, host, "secret"]);
      const secrets = typeof read.secret === "string" && read.secret ? [read.secret] : [];
      read.secret = "";
      if (!secrets.length) {
        return noted({ tab_id: tabId, filled: true, submitted: false, landed_host: host, reason: read.error || "the login form is no longer filled" });
      }
      const guard = { hosts: new Set([...hosts, ...loginPostHosts(postHosts, host)]), submitting: true, secrets, leaked: false,
        blocked: null };
      loginGuards.set(tabId, guard);
      const loaded = waitComplete(tabId, true).catch(() => null);
      const sent = await inPage(tabId, pageLogin, [hosts, host, true]);
      if (sent.error || !sent.submitted) {
        guard.secrets = [];
        loginGuards.delete(tabId);
        return noted({ tab_id: tabId, filled: true, submitted: false, landed_host: host, reason: sent.error || "not submitted" });
      }
      await Promise.race([loaded, new Promise((r) => setTimeout(r, LOAD_TIMEOUT_MS))]);
      const after = await settle(tabId).catch(() => browser.tabs.get(tabId));
      if (guard.leaked) {
        return noted({ tab_id: tabId, filled: true, submitted: false, landed_host: hostOf(after.url),
          reason: "the site tried to send the password in the address; stopped" });
      }
      if (guard.blocked) {
        return noted(loginBlockedResult(guard, { tab_id: tabId, filled: true, landed_host: hostOf(after.url), login_host: host }));
      }
      return noted({ tab_id: tabId, filled: true, submitted: true, landed_host: hostOf(after.url) });
    } finally {
      // The redirect rule stays a while for a post that is still pending.
      const g = loginGuards.get(tabId);
      if (g) {
        setTimeout(() => {
          if (loginGuards.get(tabId) === g) {
            loginGuards.delete(tabId);
          }
        }, 2 * LOAD_TIMEOUT_MS);
      }
      if (before) {
        await restore(before);
      }
      loginBusy = false;
    }
  },
  async check({ tab_id }) {
    let tab = null;
    if (tab_id !== undefined && tab_id !== null) {
      tab = await agentTab(tab_id);
    } else {
      tab = (await browser.tabs.query({})).find((t) => inGroup(t) && /^https?:/.test(t.url || "")) || null;
    }
    const win = await browser.windows.getLastFocused();
    const out = { window_state: win.state, window_focused: win.focused, autologin_hosts: [...autologinHosts].sort() };
    if (!tab) {
      out.note = "no agent tab with a web page to check; open one with browser_navigate";
      return out;
    }
    out.tab_id = tab.id;
    out.tab_active_before = tab.active;
    out.before = await inPage(tab.id, pageVisibility);
    if (loginBusy) {
      out.note = "browser_login is running, so the tab was not activated";
      return out;
    }
    if (!autologinHost(hostOf(tab.url)) && (await tabSensitive(tab.id)).includes("password")) {
      out.note = "the tab has a password field and is not on a host in browser.autologin-hosts, so it was not " +
        "activated (Firefox would fill a saved login there)";
      return out;
    }
    loginBusy = true;
    const before = await activate(tab);
    try {
      const start = Date.now();
      let seen = await inPage(tab.id, pageVisibility);
      while (seen.visibility !== "visible" && Date.now() - start < 3000) {
        await new Promise((r) => setTimeout(r, 200));
        seen = await inPage(tab.id, pageVisibility);
      }
      out.after_activate = seen;
      out.waited_ms = Date.now() - start;
      const w = await browser.windows.get(tab.windowId);
      out.tab_window_state = w.state;
      out.tab_window_focused = w.focused;
    } finally {
      out.restored = await restore(before);
      loginBusy = false;
    }
    out.would_fill = out.after_activate.visibility === "visible";
    return out;
  },
  async screenshot({ tab_id, format, quality, full_page, guard }) {
    const tab = await agentTab(tab_id);
    const loginOK = allows(guard, "login_page", hostOf(tab.url));
    if (!loginOK && await onLoginPage(tab)) {
      throw new Refused("a screenshot of a login page of a host in browser.autologin-hosts shows how long a filled password " +
        "is, so it needs the user's OK", { kind: "login_page", host: hostOf(tab.url) });
    }
    const opts = format === "jpeg" ? { format: "jpeg", quality: Math.max(10, Math.min(Number(quality) || 80, 100)) } : { format: "png" };
    const out = { tab_id, url: tab.url, title: tab.title };
    if (full_page) {
      const d = await inPage(tab_id, () => {
        const e = document.scrollingElement || document.documentElement;
        return { w: Math.max(e.scrollWidth, window.innerWidth), h: Math.max(e.scrollHeight, window.innerHeight) };
      });
      const w = Math.min(d.w, 4096);
      const h = Math.min(d.h, MAX_SHOT_HEIGHT);
      opts.rect = { x: 0, y: 0, width: w, height: h };
      opts.scale = Math.min(1, Math.sqrt(MAX_SHOT_PIXELS / (w * h)));
      Object.assign(out, { page_height: d.h, clipped: d.h > h, scale: Math.round(opts.scale * 1000) / 1000 });
    }
    out.data_url = await browser.tabs.captureTab(tab_id, opts);
    const now = await browser.tabs.get(tab_id);
    if (!allows(guard, "login_page", hostOf(now.url)) && await onLoginPage(now)) {
      throw new Refused("the tab loaded a login page of a host in browser.autologin-hosts during the screenshot, so it " +
        "was dropped; showing it needs the user's OK", { kind: "login_page", host: hostOf(now.url) });
    }
    return out;
  },
  // Uploads (docs/browser.md section 3.6). The daemon reads the files on
  // the device and sends them in chunks, since Firefox takes at most 1 MiB
  // per native message: upload_begin checks the element and the approval
  // before any bytes move, upload_chunk carries base64 pieces, and upload
  // checks again and sets the files on the page.
  async upload_begin({ upload_id, tab_id, ref, files, mode, guard }) {
    if (!/^[0-9a-f]{24}$/.test(String(upload_id)) || uploads.has(upload_id)) {
      throw new Refused("bad upload id");
    }
    if (!Array.isArray(files) || files.length < 1 || files.length > MAX_UPLOAD_FILES) {
      throw new Refused("give 1 to " + MAX_UPLOAD_FILES + " files");
    }
    let total = 0;
    const list = files.map((f) => {
      const size = Number(f && f.size);
      if (!Number.isSafeInteger(size) || size < 0) {
        throw new Refused("bad file size");
      }
      total += size;
      return { name: String(f.name || "file").slice(0, 255), type: String(f.type || "").slice(0, 200), size, parts: [], got: 0 };
    });
    if (total > MAX_UPLOAD_BYTES) {
      throw new Refused("the files are over the " + MAX_UPLOAD_BYTES + " byte limit of one upload");
    }
    const m = ["", "input", "drop", "click"].includes(mode || "") ? (mode || "") : "";
    const target = await uploadTarget(tab_id, ref, m, guard, list.length);
    uploads.set(upload_id, Object.assign(target, { tab_id, ref: String(ref), files: list, mode: m, guard }));
    setTimeout(() => uploads.delete(upload_id), UPLOAD_TTL_MS);
    return { how: target.how };
  },
  async upload_chunk({ upload_id, file, offset, data }) {
    const u = uploads.get(upload_id);
    const f = u && u.files[file];
    if (!f) {
      throw new Refused("no such upload; start again");
    }
    const s = String(data || "");
    const n = s.length / 4 * 3 - (s.endsWith("==") ? 2 : s.endsWith("=") ? 1 : 0);
    if (Number(offset) !== f.got || s.length % 4 !== 0 || f.got + n > f.size) {
      uploads.delete(upload_id);
      throw new Refused("upload chunk out of order");
    }
    f.parts.push(s);
    f.got += n;
    return { got: f.got };
  },
  async upload({ upload_id }) {
    const u = uploads.get(upload_id);
    uploads.delete(upload_id);
    if (!u) {
      throw new Refused("no such upload; start again");
    }
    if (u.files.some((f) => f.got !== f.size)) {
      throw new Refused("the upload is incomplete");
    }
    // The page may have changed while the bytes moved: check it again.
    const { frameId, local } = await uploadTarget(u.tab_id, u.ref, u.mode, u.guard, u.files.length);
    const files = u.files.map((f) => ({ name: f.name, type: f.type, data: f.parts.join("") }));
    const res = await inFrame(u.tab_id, frameId, pageUpload, [local, files, u.mode, pageGuard(u.guard)], true);
    if (res.refused) {
      throw new Refused(res.refused);
    }
    return Object.assign(res, tabInfo(await settle(u.tab_id)));
  },
  async upload_abort({ upload_id }) {
    return { aborted: uploads.delete(upload_id) };
  },
  // download fetches a file the page in an agent tab links to, with the
  // user's cookies, from the background page: a page's own fetch to another
  // origin (an attachment host) fails on CORS. The daemon then reads it
  // with download_chunk and frees it with download_done.
  async download({ tab_id, url, guard, max_bytes }) {
    const pending = guard?.pending_download ? takeDownload(guard.pending_download, tab_id,
      await downloadDocument(tab_id), url) : null;
    const tab = await agentTab(tab_id, Boolean(pending));
    if (pending?.bytes) return stageDownload(pending.bytes, pending.type, pending.name, url, 200);
    let target;
    try {
      target = new URL(String(url), tab.url);
    } catch (e) {
      throw new Refused("bad URL " + String(url).slice(0, 200));
    }
    const href = checkURL(target.href, guard);
    const site = siteOf(target.hostname);
    if (!pending && !((guard && guard.download_hosts) || []).map(siteOf).includes(site) && !allows(guard, "download", site)) {
      throw new Refused("downloading a file from " + site + " needs the user's approval", { kind: "download", host: site });
    }
    const linked = pending ? [] : await inAllFrames(tab_id, pageLinks, [href], true);
    if (!pending && !linked.some((r) => r.result === true) && !allows(guard, "unlinked", site)) {
      throw new Refused("the page in tab " + tab_id + " does not link " + href.slice(0, 300) + "; browser_download " +
        "fetches only files the page links to", { kind: "unlinked", host: site });
    }
    const max = Math.min(Number(max_bytes) || MAX_DOWNLOAD_BYTES, MAX_DOWNLOAD_BYTES);
    downloading++;
    const permitted = [];
    if (allows(guard, "private", target.hostname.toLowerCase())) {
      permitted.push(target.hostname.toLowerCase());
    }
    if (allows(guard, "hub", target.host.toLowerCase())) {
      permitted.push(target.host.toLowerCase());
    }
    permitted.forEach((h) => downloadHosts.add(h));
    let res;
    let bytes;
    try {
      res = await fetch(href, { credentials: "include", cache: "no-store", redirect: pending ? "error" : "follow" });
      if (!res.ok) {
        throw new Error("the site answered " + res.status + " for " + href.slice(0, 300));
      }
      if (Number(res.headers.get("content-length")) > max) {
        throw new Refused("the file is over the " + max + " byte limit");
      }
      bytes = await readCapped(res, max);
    } finally {
      downloading--;
      permitted.forEach((h) => downloadHosts.delete(h));
    }
    return stageDownload(bytes, res.headers.get("content-type") || "",
      fileNameOf(res.headers.get("content-disposition"), res.url), res.url, res.status);
  },
  async download_chunk({ download_id, offset, length }) {
    const bytes = downloads.get(download_id);
    if (!bytes) {
      throw new Refused("no such download");
    }
    const start = Math.max(0, Number(offset) || 0);
    return { data: base64Of(bytes.subarray(start, Math.min(bytes.length, start + Math.min(Number(length) || 0, 1 << 20)))) };
  },
  async download_done({ download_id }) {
    return { done: downloads.delete(download_id) };
  },
};

connect();
if (platform?.manual) updater.check();
else updater.start();
