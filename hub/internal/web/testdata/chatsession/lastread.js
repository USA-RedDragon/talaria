"use strict";
// The chat controller (chatsession.js) opening at New: a window of rows around
// the first unread one (keyset pages, no offsets), the New line, paging both
// ways, Jump to latest, a search that lands outside the window, and a
// subagent in the same panel.
const fs = require("fs");
const vm = require("vm");
const assert = require("assert");

const { el, document } = require("../fakedom.js");
const chatEnv = require("../chatenv.js");
const sandbox = chatEnv.sandbox(document);
sandbox.window.HubIcons = { icon: (name) => el("svg", "ico i-" + name), button: (name, label, cls) => el("button", cls) };
sandbox.window.HubApprovals = { create: () => ({ dispose() {}, offer() {}, has: () => false, restore() {}, settled() {}, outcome() {}, cancelled() {}, lost() {}, retire() {} }) };
vm.createContext(sandbox);
for (const f of process.argv.slice(2)) vm.runInContext(fs.readFileSync(f, "utf8"), sandbox);
const W = sandbox.window;
const env = chatEnv(el);

const sameText = (text, evText) => text === evText;

// rowsOf makes n stored rows numbered from first: user, assistant, user...
function rowsOf(first, n) {
  const out = [];
  for (let i = first; i < first + n; i++) {
    out.push({ role: i % 2 ? "user" : "assistant", text: "m" + i, row_id: i, key: "k" + i, timestamp: 1796090000 + i });
  }
  return out;
}

// make builds a chat in its own log. history(url) answers the hub's paging.
function make(history, ref) {
  const asked = [];
  const ChatSession = W.HubChatSession.define({ el, api: async (method, url) => { asked.push(url); return history(url); }, t: env.t, toast() {}, env: () => env,
    splitAttachments: (text) => W.HubAttach.split(text), sameText, cards: {} });
  const log = el("div", "log");
  const ui = W.HubUIState(log);
  const jump = W.HubChatView.jumpButton(el, env.t);
  const scroll = W.HubChatView.scroller(log, jump.button, { ui, t: env.t });
  const calls = { restream: 0, onJump: 0 };
  const noop = () => {};
  const host = new Proxy({ log, ui, scroll, shown: () => true, vreport: { note: noop, excuse: noop, reconnected: noop },
    activity: { running: noop, event: noop, opens: () => false, fromTool: () => false },
    restoring: () => false, jumpFor: () => false, takeJump: () => null, restream: () => { calls.restream++; }, onJump: () => { calls.onJump++; } },
  { get: (o, k) => (k in o ? o[k] : noop) });
  const transport = { base: "/api/sessions/pc/s1", output: async () => null, inputs: async () => ({ pending: [] }), stream: () => ({ moving: noop, close: noop }) };
  const c = new ChatSession(ref || { backend: "pc", session: "s1" }, transport, host);
  c.loaded = true;
  return { c, log, asked, calls, host, jump };
}
const keys = (c) => Array.from(c.rowKeys(), (x) => x.key);
const order = (log) => {
  const out = [];
  const walk = (n) => { for (const c of n.children) { if (c.classList.contains("new")) out.push("NEW"); else if (c.dataset.key) out.push(c.dataset.key); walk(c); } };
  walk(log);
  return out;
};
const page = (rows, more) => ({ rows, has_before: !!(more && more.before), has_after: !!(more && more.after), found: true, key: "" });

(async () => {
  // A snapshot's rows can be read back as ordered {key,node} pairs, the ends a dwell timer watches.
  {
    const { c, log } = make(async () => null);
    c.loaded = false;
    c.event("snapshot", { messages: rowsOf(1, 4), running: false, pending: [] });
    assert.deepStrictEqual(keys(c), ["k2", "k4"], "replies only: " + JSON.stringify(keys(c)));
    const ends = c.rowKeys();
    assert.strictEqual(ends[0].node.dataset.key, "k2");
    assert.ok(log.contains(ends[1].node));
    assert.strictEqual(c.hasAfter(), false);
  }

  // Ordinary stream snapshots have row IDs but no /history keys. A later
  // snapshot must not strand the timer on a detached node or lose New.
  {
    const { c, log } = make(async () => null);
    const msgs = rowsOf(1, 4);
    msgs.forEach(m => delete m.key);
    let checked = 0;
    c.marker = { check() { checked++; } };
    c.setDivider("2.abc");
    c.event("snapshot", { messages: msgs, running: false, pending: [] });
    assert.ok(log.querySelector(".new"), "ordinary snapshot dropped New");
    assert.deepStrictEqual(Array.from(c.rowKeys("4.def"), x => x.key), ["4.def"]);
    assert.ok(checked, "rebind after snapshot");
  }

  // A late history page must not replace the live snapshot and its controls.
  {
    const { c, log } = make(async () => page(rowsOf(1, 4)));
    const opening = c.openAt({ next_key: "k4" });
    c.event("snapshot", { messages: rowsOf(1, 4), running: true, pending: [] });
    const card = el("div", "approval");
    log.append(card);
    await opening;
    assert.ok(log.contains(card), "history erased live approval");
    assert.ok(log.querySelector(".new"));
  }

  // Older gateways supply IDs on history but not on the live tail.
  {
    const { c, log } = make(async () => page(rowsOf(1, 4)));
    const opening = c.openAt({ next_key: "k4" });
    const messages = rowsOf(1, 4).map(({role, text, timestamp}) => ({role, text, timestamp}));
    c.event("snapshot", { messages, running: true, pending: [] });
    const card = el("div", "approval");
    log.append(card);
    await opening;
    assert.ok(log.contains(card), "history erased live approval on a tail without row IDs");
    assert.ok(log.querySelector(".new"));
  }

  // Open at New: a window around the first unread row, the New line above it, more rows below.
  {
    const { c, log, asked } = make(async (url) => page(rowsOf(3, 5), { before: true, after: true }));
    await c.openAt({ next_key: "k6" });
    assert.ok(/\/history\?around=k6&before=\d+&after=\d+/.test(asked[0]), asked[0]);
    assert.deepStrictEqual(keys(c), ["k4", "k6"]);
    assert.deepStrictEqual(order(log), ["k3", "k4", "k5", "NEW", "k6", "k7"]);
    const line = log.querySelector(".new");
    assert.strictEqual(line.getAttribute("role"), "separator");
    assert.strictEqual(c.hasAfter(), true);
    assert.strictEqual(c.dividerKey(), "k6");
  }

  // A parked turn finished while we were away. History has its reply before
  // the fresh snapshot, but no stored row for the steer the page handed off.
  for (const after of [false, true]) {
    const { c, log } = make(async () => page(rowsOf(1, 6), {after}));
    c.event("snapshot", {messages: rowsOf(1, 4), running: true, pending: []});
    const opening = c.openAt({next_key: "k6"});
    const bubble = c.userText("steer stored out of sight", true);
    const p = c.pending.find(x => x.bubble === bubble);
    Object.assign(p, {id: "steer-local", at: Date.now(), steered: true});
    await opening;
    assert.equal(c.pending.length, 1, "history dropped the unconfirmed steer");
    if (after) c.latest();
    c.event("snapshot", {messages: rowsOf(1, 6), running: false, pending: []});
    assert.deepStrictEqual(Array.from(c.pending, x => x.text), [p.text]);
    assert.ok(log.contains(c.pending[0].bubble));
    const messages = rowsOf(1, 6);
    messages[4].submission_id = p.id;
    c.event("snapshot", {messages, running: false, pending: []});
    assert.equal(c.pending.length, 0, "confirmed steer still pending");
  }

  // A late /history result must not overwrite the next chat's shared log.
  {
    let finish;
    const { c, log } = make(() => new Promise(resolve => { finish = resolve; }));
    const opening = c.openAt({ next_key: "k6" });
    c.markerStop();
    log.replaceChildren(el("div", "other", "next chat"));
    finish(page(rowsOf(3, 5), { after: true }));
    await opening;
    assert.ok(log.querySelector(".other"), "retired window overwrote the active chat");
  }

  // Reopening a parked chat caught up elsewhere clears the old visit's divider.
  {
    const { c, log } = make(async () => page(rowsOf(1, 4)));
    await c.openAt({next_key: "k2"});
    assert.ok(log.querySelector(".new"));
    await c.openAt({next_key: ""});
    assert.ok(!log.querySelector(".new"), "caught-up reopen retained an old divider");
  }

  // No first unread: today's open at the bottom, no New line and no window.
  {
    const { c, log, asked } = make(async () => { throw new Error("no history call"); });
    await c.openAt({ next_key: "" });
    assert.deepStrictEqual(asked, []);
    assert.strictEqual(log.querySelector(".new"), null);
    assert.strictEqual(c.hasAfter(), false);
  }

  // A parked middle page can contain the new marker but lack the final replies.
  {
    const pages = [page(rowsOf(1, 4), {after: true}), page(rowsOf(1, 6))];
    const { c } = make(async () => pages.shift());
    await c.openAt({next_key: "k2"});
    await c.openAt({next_key: "k4"});
    assert.strictEqual(c.hasAfter(), false, "stale middle window reused as live tail");
    assert.deepStrictEqual(keys(c), ["k2", "k4", "k6"]);
  }
  // Setting or clearing the divider itself does not scroll the log.
  {
    const { c, log } = make(async () => page(rowsOf(3, 5), { after: true }));
    await c.openAt({ next_key: "k4" });
    log.scrollTop = 40;
    const top = log.scrollTop;
    c.setDivider("k6");
    assert.deepStrictEqual(order(log), ["k3", "k4", "k5", "NEW", "k6", "k7"]);
    assert.strictEqual(log.scrollTop, top, "the log did not scroll");
    c.setDivider(null);
    assert.strictEqual(log.querySelector(".new"), null);
    assert.strictEqual(c.dividerKey(), null);
  }

  // While the tail is not loaded, the stream's snapshot and live reply leave the window as it is; the
  // jump button shows although the log is at the end of the window.
  {
    const { c, log, jump } = make(async () => page(rowsOf(3, 3), { after: true }));
    await c.openAt({ next_key: "k4" });
    c.event("snapshot", { messages: rowsOf(1, 20), running: true, pending: [] });
    assert.deepStrictEqual(keys(c), ["k4"], "the snapshot did not replace the window");
    c.event("message.delta", { text: "live words" });
    assert.deepStrictEqual(keys(c), ["k4"]);
    assert.strictEqual(log.querySelectorAll(".msg.assistant").length + log.querySelectorAll(".msg.user").length, 3);
    c.scroll.sync();
    assert.strictEqual(jump.button.hidden, false, "Jump to latest shows while rows below are unloaded");
  }

  // Forward paging appends the rows after the last one, by key.
  {
    const answers = [page(rowsOf(3, 3), { after: true }), page(rowsOf(6, 2), { after: false })];
    const { c, log, asked } = make(async () => answers.shift());
    await c.openAt({ next_key: "k4" });
    await c.fetchLater();
    assert.ok(/\/history\?after=k5&limit=\d+/.test(asked[1]), asked[1]);
    assert.deepStrictEqual(keys(c), ["k4", "k6"]);
    assert.deepStrictEqual(order(log), ["k3", "NEW", "k4", "k5", "k6", "k7"]);
    assert.strictEqual(c.hasAfter(), false);
    assert.strictEqual(c.calls_restream, undefined);
  }

  // Backward paging prepends rows before the first one, by key, keeping the New line.
  {
    const answers = [page(rowsOf(5, 3), { before: true, after: true }), page(rowsOf(2, 3), { before: false, after: true })];
    const { c, log, asked } = make(async () => answers.shift());
    await c.openAt({ next_key: "k6" });
    await c.fetchEarlier();
    assert.ok(/\/history\?before=k5&limit=\d+/.test(asked[1]), asked[1]);
    c.showOlder(() => false);
    assert.deepStrictEqual(order(log), ["k2", "k3", "k4", "k5", "NEW", "k6", "k7"]);
  }

  // Jump to latest in a window loads the tail: the stream's snapshot is drawn again, the window ends and the host hears of it.
  {
    const { c, calls } = make(async () => page(rowsOf(3, 3), { after: true }));
    await c.openAt({ next_key: "k4" });
    c.latest();
    assert.strictEqual(c.hasAfter(), false);
    assert.strictEqual(calls.restream, 1);
    assert.strictEqual(calls.onJump, 1);
    c.event("snapshot", { messages: rowsOf(1, 9), running: false, pending: [] });
    assert.strictEqual(keys(c).length, 4, "after the jump the snapshot is drawn");
  }

  // A search whose row is outside the window opens a window around it.
  {
    const answers = [page(rowsOf(3, 3), { after: true }), page(rowsOf(40, 3), { before: true, after: true })];
    const { c, log, asked, host } = make(async () => answers.shift());
    await c.openAt({ next_key: "k4" });
    host.takeJump = () => ({ row: 41 });
    await c.jumpToAsync();
    assert.ok(/\/history\?around=k41&/.test(asked[1]) || /\/history\?around=41&/.test(asked[1]), asked[1]);
    assert.ok(order(log).includes("k41"), "the searched row is drawn");
    assert.strictEqual(log.querySelector(".note"), null, "no 'further back' note");
  }

  // A subagent in the same panel asks for its own history.
  {
    const { c, asked } = make(async () => page(rowsOf(3, 3), {}), { backend: "pc", session: "s1", subagent: "sub9" });
    await c.openAt({ next_key: "k4" });
    assert.ok(/subagent=sub9/.test(asked[0]), asked[0]);
  }

  // A reconnect (snapshot again) while open at New keeps the line where it is.
  {
    const { c, log } = make(async () => page(rowsOf(3, 3), { after: true }));
    await c.openAt({ next_key: "k4" });
    c.event("snapshot", { messages: rowsOf(1, 20), running: false, pending: [] });
    assert.deepStrictEqual(order(log), ["k3", "NEW", "k4", "k5"]);
  }

  // A full snapshot (caught up, window ended) puts the line back after the log is redrawn.
  {
    const { c, log } = make(async () => page(rowsOf(3, 3), { after: false }));
    await c.openAt({ next_key: "k4" });
    c.event("snapshot", { messages: rowsOf(1, 6), running: false, pending: [] });
    assert.deepStrictEqual(order(log), ["k1", "k2", "k3", "NEW", "k4", "k5", "k6"]);
  }
  {
    const { c } = make(async () => null);
    const scheduled = new Map();
    let seq = 0, reads = 0;
    const set = sandbox.setTimeout, clear = sandbox.clearTimeout;
    sandbox.setTimeout = fn => { scheduled.set(++seq, fn); return seq; };
    sandbox.clearTimeout = id => scheduled.delete(id);
    try {
      c.marker = { refresh: async () => { reads++; }, stop() {} };
      c.event("message.complete", {status: "complete"});
      c.event("message.complete", {status: "complete"});
      assert.strictEqual(reads, 0, "queue completed reads until the burst settles");
      for (const [id, run] of scheduled) { scheduled.delete(id); run(); }
      assert.strictEqual(reads, 1, "one read for a burst of completions");
      c.event("message.complete", {status: "complete"});
      c.markerStop();
      for (const run of scheduled.values()) run();
      assert.strictEqual(reads, 1, "closing the panel cancels its queued read");
    } finally {
      sandbox.setTimeout = set;
      sandbox.clearTimeout = clear;
    }
  }
  // The first reply streamed into a new chat has no row ID until stored.
  // Only bind a completed bubble to a verified tail, never similar old text.
  for (const hasAfter of [false, true]) {
    const { c } = make(async () => page(rowsOf(2, 1), { after: hasAfter }));
    c.marker = { refresh: async () => ({next_key: "k2"}), check() {} };
    c.event("message.delta", { text: "m2" });
    assert.deepStrictEqual(keys(c), []);
    c.turnEnd({ status: "complete", text: "m2" });
    await c.completedReply();
    assert.deepStrictEqual(keys(c), hasAfter ? [] : ["k2"], "streamed reply needs a verified tail key");
  }
  for (const hasAfter of [false, true]) {
    const { c, asked } = make(async () => null);
    c.marker = { refresh: async (window) => {
      assert.equal(window, "tail");
      return {next_key: "k2", window: {...page(rowsOf(2, 1), { after: hasAfter }), key: "k2"}};
    }, check() {} };
    c.event("message.delta", { text: "m2" });
    await c.completedReply();
    assert.deepStrictEqual(keys(c), hasAfter ? [] : ["k2"]);
    assert.deepStrictEqual(asked, [], "the combined read must not reread history");
  }
  // The read marker starts and stops with the panel, a subagent's too.
  {
    const ev = [];
    W.HubReadMarker = (o) => { ev.push("make:" + (o.subagent || "main")); return { start: () => ev.push("start"), stop: () => ev.push("stop"), refresh: () => ev.push("refresh"), check() {} }; };
    const { c } = make(async () => null, { backend: "pc", session: "s1", subagent: "sub9" });
    c.markerStart();
    c.markerStart();
    c.markerStop();
    assert.deepStrictEqual(ev, ["make:sub9", "start", "start", "stop"]);
    delete W.HubReadMarker;
  }
  for (const subagent of ["", "child"]) {
    const events = [];
    W.HubReadMarker = () => ({ start() { events.push("start"); }, stop() { events.push("stop"); }, check() {} });
    const { c } = make(async () => null, {backend: "pc", session: "s1", subagent});
    const stream = c.listen();
    stream.close();
    assert.deepStrictEqual(events, ["start", "stop"], "listen owns the read tracker, including the child stream");
    c.returningToTail = true;
    const tail = c.listen();
    assert.ok(!c.opening, "restream must not start another placement");
    tail.close();
    assert.deepStrictEqual(events, ["start", "stop", "start", "stop"], "keep tracking after returning to the tail");
    delete W.HubReadMarker;
  }
  // A command the page sent, whose stored row is among the older rows a snapshot leaves out at first
  // (the turn stored more than a screen of rows since): placeKept puts the page's copy back, and when
  // the older rows draw, the stored row takes its place. The command shows once.
  {
    const { c, log } = make(async () => null);
    const now = Date.now();
    const bubble = c.userText("/title one", true);
    bubble.classList.remove("pending");
    bubble.classList.add("command");
    c.pending = [];
    const line = c.add(el("div", "msg result", "Title set"));
    bubble.dataset.sentAt = line.dataset.sentAt = String(now);
    c.cmdKeep = [bubble, line];
    // fakedom calls every node connected: these two are connected while they are in this log.
    for (const n of [bubble, line]) Object.defineProperty(n, "isConnected", { get() { let x = this; while (x && x !== log) x = x.parentNode; return x === log; } });
    const msgs = [{ role: "user", text: "/title one", row_id: 1, timestamp: now / 1000 + 0.2,
      display_metadata: { authorship: { by: "hermes", kind: "slash_command" }, output: "Title set" } }];
    for (let i = 2; i <= 60; i++) msgs.push({ role: i % 2 ? "user" : "assistant", text: "m" + i + " " + "x".repeat(1500), row_id: i, timestamp: now / 1000 + i });
    const commands = () => Array.from(log.querySelectorAll(".msg.user.command"), (n) => (n.dataset.stored ? "stored" : "page"));
    const results = () => log.querySelectorAll(".msg.result").length;
    let atPlace = null;
    const so = c.showOlder.bind(c);
    c.showOlder = (...x) => { if (atPlace === null) atPlace = commands(); return so(...x); };
    c.event("snapshot", { messages: msgs, running: true, pending: [] });
    assert.deepStrictEqual(atPlace, ["page"], "before the older rows draw, the page's copy shows");
    c.showOlder(() => true);
    assert.deepStrictEqual(commands(), ["stored"], "the stored row takes the page's copy's place");
    assert.strictEqual(results(), 1, "one result line");
    assert.strictEqual(line.isConnected, false);
    assert.deepStrictEqual(c.cmdKeep, []);
  }
  console.log("ok");
})().catch((e) => { console.error(e); process.exit(1); });