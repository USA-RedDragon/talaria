// Unit tests of settleNav, pageQuiet and the login click check of guardCheck in background.js, with a fake
// browser and page: run with `node --test settle_test.js` (settle_node_test.go does).
"use strict";

const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");

const src = fs.readFileSync(path.join(__dirname, "background.js"), "utf8");
function slice(head, tail) {
  const start = src.indexOf(head);
  assert.ok(start >= 0, head);
  return src.slice(start, src.indexOf(tail, start) + tail.length);
}

test("an intercepted download is single-use and bound to its tab, URL, document and expiry", () => {
  const kit = new Function("Refused", "setTimeout", slice("const downloadTickets =", "// End download tickets") +
    "\nreturn {issueDownload, takeDownload};")(Error, () => {});
  const url = "https://example.test/file";
  const issue = () => kit.issueDownload(4, 123, { url }, 100).token;
  const token = issue();
  assert.equal(kit.takeDownload(token, 4, 123, url, 101).url, url);
  assert.throws(() => kit.takeDownload(token, 4, 123, url, 102));
  assert.throws(() => kit.takeDownload(issue(), 5, 123, url, 101));
  assert.throws(() => kit.takeDownload(issue(), 4, 124, url, 101));
  assert.throws(() => kit.takeDownload(issue(), 4, 123, url + "?other", 101));
  assert.throws(() => kit.takeDownload(issue(), 4, 123, url, 10101));
});

test("concurrent closes leave one unowned blank, or just the user's other window", async () => {
  for (const other of [false, true]) {
    const user = { id: 3, windowId: 2, url: "https://example.com/", active: true };
    const tabs = [{ id: 1, windowId: 1 }, { id: 2, windowId: 1 }];
    if (other) tabs.push(user);
    const browser = { tabs: {
      query: async () => tabs.slice(),
      create: async opts => tabs.push({ id: 4, ...opts }),
      remove: async id => tabs.splice(tabs.findIndex(t => t.id === id), 1),
    } };
    const ops = new Function("browser", "agentTab", "selfRemoving",
      "const closeReasons = new Map(), reportClose = () => {}, agentTabs = new Set([1,2]);" +
      slice("let closeTail =", "\n}") + "const OPS = {" + slice("async tab_close(", "\n  },") + "}; return OPS;")(
      browser, async id => tabs.find(t => t.id === id), new Map());
    await Promise.all([1, 2].map(tab_id => ops.tab_close({ tab_id })));
    assert.deepStrictEqual(tabs, other ? [user] : [{ id: 4, windowId: 1, url: "about:blank", active: false }]);
  }
});

test("moving a lone login tab preserves its source and restore empties only the temporary window", async () => {
  const tab = { id: 1, index: 0, active: true, windowId: 10 };
  const tabs = [tab];
  const browser = {
    tabs: {
      get: async () => tab, query: async q => tabs.filter(t => t.windowId === q.windowId),
      create: async opts => tabs.push({ id: 2, ...opts }),
      move: async (id, opts) => {
        assert.ok(tabs.some(t => t.windowId === opts.windowId));
        tab.windowId = opts.windowId;
        return [tab];
      },
    },
    windows: { get: async () => ({}), update: async () => {}, create: async () => {
      tab.windowId = 20;
      return { id: 20 };
    } },
  };
  const {activate, restore} = new Function("browser",
    "const windowReasons = new Map(), visibleSoon = async () => false, resolveAlias = id => id, addToGroup = async () => {}, agentTab = async () => browser.tabs.get(1);" +
    slice("async function keepIdAfterMove(", "\n}") + slice("async function activate(", "\n}") +
    slice("async function restore(", "\n}") + "return {activate, restore};")(browser);
  const before = await activate(tab);
  assert.strictEqual(await restore(before), true);
  assert.deepStrictEqual(tabs.map(t => t.windowId), [10, 10]);
  assert.strictEqual(tabs[1].url, "about:blank");
});

// Only a successful tab_open response reaches the plugin's ownership ledger.
test("failed tab opens roll back their own tab, never an existing tab or one moved out", async () => {
  for (const moved of [false, true]) {
    const closed = [];
    const browser = { tabs: {
      create: async () => ({ id: 42 }), update: async () => {}, query: async () => [{ id: 1 }],
      get: async (id) => ({ id, groupId: moved ? 2 : 1 }), remove: async (id) => closed.push(id),
    } };
    const ops = new Function("browser", "inGroup", "waitComplete", "selfRemoving",
      "const tabInfo = t => t, checkURL = s => s, checkVisit = () => {}, permitTab = () => {}, addToGroup = async () => {};" +
      "const agentTab = async id => { if (!inGroup(await browser.tabs.get(id))) throw new Error('moved'); return browser.tabs.get(id); };" +
      "const closeReasons = new Map(), reportClose = () => {}, agentTabs = new Set([42]);" +
      slice("let closeTail =", "\n}") + "const OPS = {" + slice("async tab_open(", "\n  },") + slice("async tab_close(", "\n  },") + "}; return OPS;")(
      browser, t => t.groupId === 1, async () => { throw new Error("page load timed out"); }, new Map());
    await assert.rejects(ops.tab_open({ url: "https://example.com/" }), /page load timed out/);
    assert.deepStrictEqual(closed, moved ? [] : [42]);
  }
});

// settle builds settleNav over a tab that shows the given steps one poll each, then the last one.
function settle(steps) {
  let n = 0;
  const browser = { tabs: { get: async () => steps[Math.min(n++, steps.length - 1)] } };
  const fn = new Function("browser", "SETTLE_MAX_MS", "SETTLE_QUIET_MS",
    slice("async function settleNav(", "\n}\n") + "\nreturn settleNav;")(browser, 20000, 1200);
  return fn;
}

const tab = (url, status = "complete") => ({ url, status });

test("a tab that is still redirecting is not judged on a transient address", async () => {
  const run = settle([
    tab("https://id.atlassian.com/login"),
    tab("https://login.w3.ibm.com/authsvc", "loading"),
    tab("https://login.w3.ibm.com/authsvc"),
    tab("https://id.atlassian.com/join/user-access", "loading"),
    tab("https://hashicorp.atlassian.net/wiki/x"),
  ]);
  const out = await run(1, 5000, 300);
  assert.strictEqual(out.url, "https://hashicorp.atlassian.net/wiki/x");
  assert.strictEqual(out.status, "complete");
});

test("a tab that never settles returns at the deadline with its last address", async () => {
  let i = 0;
  const browser = { tabs: { get: async () => tab("https://a.example.com/" + i++) } };
  const fn = new Function("browser", "SETTLE_MAX_MS", "SETTLE_QUIET_MS",
    slice("async function settleNav(", "\n}\n") + "\nreturn settleNav;")(browser, 20000, 1200);
  const out = await fn(1, 600, 300);
  assert.match(out.url, /^https:\/\/a\.example\.com\//);
});

// guard builds guardCheck over a fake document whose password fields hold values.
function guard(values) {
  const document = { querySelectorAll: () => values.map((value) => ({ value })) };
  return new Function("document", slice("function guardCheck(", "\n  }\n") + "\nreturn guardCheck;")(document);
}

const info = (target, sensitive = ["password"]) => ({ host: "login.example.com", sensitive, target });
const g = { login_click: true, autologin_hosts: ["login.example.com"] };

test("a method button is clicked without a person; a field, a password form, a filled password or MFA are not", () => {
  const check = guard([]);
  assert.strictEqual(check(info({ kind: "other" }), "click", false, g), "");
  assert.notStrictEqual(check(info({ kind: "field", field: "password" }), "click", false, g), "");
  assert.notStrictEqual(check(info({ kind: "other", pw_form: true }), "click", false, g), "");
  assert.notStrictEqual(check(info({ kind: "other" }, ["password", "one_time_code"]), "click", false, g), "");
  assert.notStrictEqual(check(info({ kind: "other" }), "type", false, g), "");
  assert.notStrictEqual(guard([""]).call(null, info({ kind: "other" }), "click", false, {}), "");
  assert.notStrictEqual(guard(["secret"])(info({ kind: "other" }), "click", false, g), "");
});

test("a sign-in click that leads off the autologin hosts is refused", () => {
  const check = guard([]);
  assert.strictEqual(check(info({ kind: "link", host: "login.example.com" }), "click", false, g), "");
  assert.notStrictEqual(check(info({ kind: "link", host: "evil.example.net" }), "click", false, g), "");
});

// waitComplete over a fake tab: Lightning keeps long-polls open, so the tab's status stays "loading".
function loader(tabState, doc, timeoutMs) {
  const listeners = new Set();
  const errors = new Set();
  const completions = new Set();
  const browser = {
    webRequest: {
      onErrorOccurred: { addListener: f => errors.add(f), removeListener: f => errors.delete(f) },
      onCompleted: { addListener: f => completions.add(f), removeListener: f => completions.delete(f) },
    },
    tabs: {
      get: async () => tabState(),
      onUpdated: { addListener: (f) => listeners.add(f), removeListener: (f) => listeners.delete(f) },
      executeScript: async () => [doc()],
    },
  };
  const make = new Function("browser", "LOAD_TIMEOUT_MS", "LOAD_PROBE_MS",
    "const downloadListeners = new Map(), explicitLoads = new Map();\n" + slice("function waitComplete(", "\n}\n") + "\n" + slice("async function documentState(", "\n}\n") + "\nreturn waitComplete;");
  return { run: make(browser, timeoutMs, 20), listeners, errors, completions };
}

test("a cancelled main navigation does not wait for about:blank to change", async () => {
  const { run, listeners, errors } = loader(() => ({ url: "about:blank", status: "complete" }), () => null, 300);
  const load = run(1, true);
  for (const f of errors) {
    f({ tabId: 2, type: "main_frame", error: "NS_ERROR_ABORT" });
    f({ tabId: 1, type: "image", error: "NS_ERROR_ABORT" });
    f({ tabId: 1, type: "main_frame", error: "NS_ERROR_ABORT" });
  }
  await assert.rejects(load, /navigation cancelled: NS_ERROR_ABORT/);
  assert.equal(errors.size + listeners.size, 0);
});

test("a reused tab reports failure from its requested navigation, not an old request", async () => {
  const beforeURL = "https://example.test/old";
  const old = tab(beforeURL);
  const { run, listeners, errors, completions } = loader(() => old, () => ({ ready: "complete", origin: 10 }), 300);
  const load = run(1, true, 10, { url: "https://example.test/next", beforeURL, requestId: "current" });
  for (const f of listeners) f(1, { status: "complete" }, old);
  for (const f of errors) f({ tabId: 1, type: "main_frame", requestId: "previous", error: "NS_ERROR_ABORT" });
  for (const f of completions) f({ tabId: 1, type: "main_frame", requestId: "current", statusCode: 204 });
  await assert.rejects(load, /HTTP 204 without a document/);
  assert.equal(errors.size + completions.size + listeners.size, 0);
});

test("a page that stays loading but whose document is interactive does not hold waitComplete", async () => {
  const { run, listeners } = loader(() => ({ id: 1, url: "https://x.lightning.force.com/a", status: "loading" }),
    () => ({ ready: "interactive", origin: 200 }), 5000);
  const tab = await run(1, true, 100);
  assert.strictEqual(tab.url, "https://x.lightning.force.com/a");
  assert.strictEqual(listeners.size, 0);
});

test("the old document does not count as the new page", async () => {
  let n = 0;
  const { run } = loader(() => ({ id: 1, url: "https://x.lightning.force.com/a", status: "loading" }),
    () => ({ ready: "complete", origin: n++ < 3 ? 100 : 200 }), 5000);
  await run(1, true, 100);
  assert.ok(n > 3);
});

test("a page load timeout says what it waited on", async () => {
  const { run } = loader(() => ({ id: 1, url: "https://x.lightning.force.com/a?b=1", status: "loading" }),
    () => ({ ready: "loading", origin: 1 }), 150);
  await assert.rejects(run(1, true, 1), (e) => /waiting for the tab to finish loading/.test(e.message) &&
    /x\.lightning\.force\.com\/a \(|status loading/.test(e.message) && !/b=1/.test(e.message));
});

// textHas over a fake document of text nodes and one shadow host.
function hasFn(tree) {
  const shadowOf = (el) => el.shadow || null;
  const walkerOf = (root) => {
    const order = [];
    const visit = (n) => {
      for (const c of n.kids || []) {
        order.push(c);
        if (!(c.nodeType === 1 && ["STYLE", "SCRIPT", "TEMPLATE", "NOSCRIPT"].includes(c.tagName))) {
          visit(c);
        }
      }
    };
    visit(root);
    let i = 0;
    return { nextNode: () => order[i++] || null };
  };
  const document = { body: tree, createTreeWalker: (root) => walkerOf(root) };
  const NodeFilter = { SHOW_ELEMENT: 1, SHOW_TEXT: 4, FILTER_REJECT: 2, FILTER_ACCEPT: 1 };
  return new Function("document", "NodeFilter", "shadowOf", "Date",
    slice("function textHas(", "\n  }\n") + "\nreturn textHas;")(document, NodeFilter, shadowOf, Date);
}
const txt = (data) => ({ nodeType: 3, data });
const el = (tagName, kids, shadow) => ({ nodeType: 1, tagName, kids, shadow });

test("textHas finds text in the light tree and in a shadow tree, and skips scripts", () => {
  const body = el("BODY", [el("DIV", [txt("hello")]), el("X-C", [], el("#root", [txt("in shadow")])), el("SCRIPT", [txt("secret")])]);
  const has = hasFn(body);
  assert.strictEqual(has("hello", 1000), true);
  assert.strictEqual(has("in shadow", 1000), true);
  assert.strictEqual(has("secret", 1000), false);
  assert.strictEqual(has("absent", 1000), false);
});

test("textHas ends at its time cap with null on a huge page", () => {
  const kids = [];
  for (let i = 0; i < 5000; i++) {
    kids.push(txt("x" + i));
  }
  const has = hasFn(el("BODY", kids));
  assert.strictEqual(has("nope", -1), null);
});

test("the snapshot walk is capped and wait reports what it waited on", () => {
  assert.match(src, /capped = "after " \+ maxNodes/);
  assert.match(src, /did not show within/);
});

// removals: who removed an agent tab, the error of a call on a tab that is gone, and the alias of a tab
// whose id changed.
function removalKit() {
  const agentTabs = new Set([5, 6]);
  const maps = Object.fromEntries(["taints", "tabPermits", "frameNums", "loginGuards"].map((n) => [n, new Map()]));
  const sets = Object.fromEntries(["scripted", "unsealed", "everScripted", "taintLifted"].map((n) => [n, new Set()]));
  const body = slice("const REMOVALS_MAX", "if (browser.tabs.onReplaced)").replace(/if \(browser\.tabs\.onReplaced\)$/, "") +
    "return { removals, selfRemoving, noteRemoval, removalError, noteIdChange, resolveAlias, tabAlias };";
  const kit = new Function("agentTabs", "taints", "tabPermits", "frameNums", "loginGuards", "scripted", "unsealed",
    "everScripted", "taintLifted", body)(agentTabs, maps.taints, maps.tabPermits, maps.frameNums, maps.loginGuards,
    sets.scripted, sets.unsealed, sets.everScripted, sets.taintLifted);
  return Object.assign(kit, { agentTabs, maps, sets });
}

test("a removal that the extension did not start is said not to be Talaria's", () => {
  const k = removalKit();
  const rec = k.noteRemoval(5, { windowId: 3, isWindowClosing: false }, true);
  assert.strictEqual(rec.by, "other");
  assert.match(rec.why, /not closed by Talaria: the user, Firefox or a page/);
  const w = k.noteRemoval(6, { windowId: 3, isWindowClosing: true }, true);
  assert.match(w.why, /together with its window/);
  assert.strictEqual(w.window_closing, true);
});

test("a tab the extension closes names the op, and a tab that was never an agent tab is not recorded", () => {
  const k = removalKit();
  k.selfRemoving.set(5, "tab_close");
  const rec = k.noteRemoval(5, {}, true);
  assert.strictEqual(rec.by, "talaria");
  assert.strictEqual(rec.op, "tab_close");
  assert.match(rec.why, /closed by Talaria \(tab_close\)/);
  assert.strictEqual(k.selfRemoving.has(5), false);
  assert.strictEqual(k.noteRemoval(99, {}, false), null);
  assert.strictEqual(k.removals.length, 1);
});

test("the error for a tab that is gone says why, and keeps the words the plugin matches", () => {
  const k = removalKit();
  k.noteRemoval(5, { isWindowClosing: false }, true);
  const e = k.removalError(5, new Error("Invalid tab ID: 5"));
  assert.match(e.message, /^Invalid tab ID: 5 \(tab 5 was not closed by Talaria/);
  const unseen = k.removalError(8, new Error("Invalid tab ID: 8"));
  assert.match(unseen.message, /no close of tab 8 was seen/);
  const other = new Error("something else");
  assert.strictEqual(k.removalError(5, other), other);
});

test("a tab that got a new id keeps its old id and its script limits", () => {
  const k = removalKit();
  k.maps.taints.set(5, { sites: new Map() });
  k.sets.scripted.add(5);
  k.noteIdChange(5, 50);
  assert.strictEqual(k.resolveAlias(5), 50);
  assert.strictEqual(k.agentTabs.has(50), true);
  assert.strictEqual(k.maps.taints.has(50), true);
  assert.strictEqual(k.sets.scripted.has(50), true);
  k.noteIdChange(50, 500);
  assert.strictEqual(k.resolveAlias(5), 500);
});

// scriptDeadline over real timers: a script that never settles is given up on, one that
// returns keeps its value (the case page of 2026-12-08 stayed broken behind a hung script).
function deadline() {
  return new Function(slice("const SCRIPT_OVERRAN = ", ";\n") + "\n" + slice("function scriptDeadline(", "\n}\n") +
    "\nreturn { scriptDeadline, SCRIPT_OVERRAN };")();
}

test("a script that never returns is given up on at its deadline", async () => {
  const { scriptDeadline, SCRIPT_OVERRAN } = deadline();
  const t0 = Date.now();
  assert.strictEqual(await scriptDeadline(new Promise(() => {}), 200), SCRIPT_OVERRAN);
  assert.ok(Date.now() - t0 < 2000);
  assert.deepStrictEqual(await scriptDeadline(Promise.resolve([{ ok: true }]), 200), [{ ok: true }]);
  await assert.rejects(scriptDeadline(Promise.reject(new Error("gone")), 200), /gone/);
});

test("eval holds the agent's script to the deadline and still loads the page again", () => {
  const body = slice("  async eval({ tab_id, frame, script", "\n  },\n");
  assert.match(body, /scriptDeadline\(browser\.tabs\.executeScript\(/);
  assert.match(body, /if \(overran\) \{/);
  const cap = src.match(/const SCRIPT_MAX_MS = (\d+);/);
  assert.ok(cap && Number(cap[1]) <= 60000, "the script cap must leave room for the reload within the plugin's 120 s");
});

// quietKit builds pageQuiet and its activity listeners over a fake clock: each
// sleep of pageQuiet moves the clock on and delivers the browser events due by
// then, in order, as Firefox would to the background page.
function quietKit(events, status = "complete") {
  let now = 0;
  const due = events.slice().sort((a, b) => a.at - b.at);
  const listeners = {};
  const on = (name) => ({ addListener: (fn) => { listeners[name] = fn; } });
  const browser = {
    webRequest: { onBeforeRequest: on("start"), onCompleted: on("end"), onErrorOccurred: on("error"), onResponseStarted: on("response") },
    tabs: { onUpdated: on("updated"), onRemoved: on("removed"), get: async () => ({ status }) },
  };
  const deliver = () => {
    const at = now;
    while (due.length && due[0].at <= at) {
      const e = due.shift();
      now = e.at;
      if (e.kind === "complete") {
        if (listeners.updated) {
          listeners.updated(1, { status: "complete" });
        }
      } else if (listeners[e.kind]) {
        listeners[e.kind]({ tabId: 1, requestId: e.id || "first", type: e.type || "xmlhttprequest" });
      }
    }
    now = at;
  };
  const clock = { now: () => now };
  const sleep = (fn, ms) => {
    now += ms;
    deliver();
    queueMicrotask(fn);
  };
  const body = src.slice(src.indexOf("const lastActivity = new Map();"), src.indexOf("// tabScrollOf"));
  const pageQuiet = new Function("browser", "Date", "setTimeout", body + "\nreturn pageQuiet;")(browser, clock, sleep);
  return {
    run: async (at) => {
      now = at;
      deliver();
      await pageQuiet(1);
      return now;
    },
  };
}

test("a page whose load handler's request is reported after the tab is complete is not quiet yet", async () => {
  // The CI run of 2026-12-15: the document's request started long before the
  // tab was complete, and the load handler's fetch, then its POSTs, reached
  // the extension only after the tab said complete.
  const kit = quietKit([
    { at: 0, kind: "start", type: "main_frame" },
    { at: 900, kind: "end" },
    { at: 1000, kind: "complete" },
    { at: 1050, kind: "start" },
    { at: 1100, kind: "end" },
    { at: 1150, kind: "start" },
    { at: 1200, kind: "end" },
  ]);
  assert.ok(await kit.run(1000) >= 1200 + 600);
});

test("an answer counts as activity: the request it starts is waited for", async () => {
  // The answer came 550 ms after its request, and the page posted 300 ms
  // after the answer: counted from the request's start alone, the page
  // looked quiet in between.
  const kit = quietKit([
    { at: 0, kind: "start", type: "main_frame" },
    { at: 100, kind: "complete" },
    { at: 150, kind: "start" },
    { at: 700, kind: "end" },
    { at: 1000, kind: "start" },
    { at: 1050, kind: "end" },
  ]);
  assert.ok(await kit.run(200) >= 1050 + 600);
});

test("a fetch still in flight past the quiet interval can trigger more requests", async () => {
  const kit = quietKit([
    { at: 100, kind: "complete" },
    { at: 150, kind: "start" },
    { at: 200, kind: "start", id: "other" },
    { at: 250, kind: "error", id: "other" },
    { at: 1400, kind: "end" },
    { at: 1450, kind: "start", id: "post" },
    { at: 1550, kind: "end", id: "post" },
  ]);
  const done = await kit.run(300);
  assert.ok(done >= 1550 + 600 && done < 2400, String(done));
});

test("a page that loaded and went quiet long ago does not wait", async () => {
  const kit = quietKit([
    { at: 0, kind: "start", type: "main_frame" },
    { at: 100, kind: "end" },
    { at: 200, kind: "complete" },
  ]);
  assert.strictEqual(await kit.run(5000), 5000);
});

test("a page that never goes quiet holds a script only up to the cap", async () => {
  const polls = [];
  for (let at = 0; at < 20000; at += 100) {
    polls.push({ at, kind: "start" });
  }
  const kit = quietKit(polls);
  const done = await kit.run(0);
  assert.ok(done >= 10000 && done < 10300, String(done));
});
