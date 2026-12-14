"use strict";
// The chat controller (chatsession.js) with a fake host and transport in a
// small fake DOM: what becomes of the messages the user sent, as Hermes
// starts them, and the check that settles one the page missed.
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

const sameText = (text, evText) => text === evText || (evText.endsWith("...") && text.startsWith(evText.slice(0, -3)));
const ChatSession = W.HubChatSession.define({ el, api: async () => null, t: env.t, toast() {}, env: () => env,
  splitAttachments: (text) => W.HubAttach.split(text), sameText, cards: {} });

// make builds a chat shown in its own log, with a hub that answers inputs()
// with what queued holds. It counts what it asks of the host.
function make(queued) {
  const log = el("div", "log");
  const ui = W.HubUIState(log);
  const jump = W.HubChatView.jumpButton(el, env.t);
  const scroll = W.HubChatView.scroller(log, jump.button, { ui, t: env.t });
  const calls = { restream: 0, inputs: 0, healthy: 0 };
  const noop = () => {};
  const host = new Proxy({ log, ui, scroll, shown: () => true, vreport: { note: noop, excuse: noop, reconnected: noop },
    activity: { running: noop, event: noop, opens: () => false, fromTool: () => false },
    restoring: () => false, jumpFor: () => false, takeJump: () => null, restream: () => { calls.restream++; },
    streamHealthy: () => { calls.healthy++; } }, { get: (o, k) => (k in o ? o[k] : noop) });
  let handlers = null;
  const transport = { base: "/api/sessions/pc/s1", output: async () => null,
    inputs: async () => { calls.inputs++; return { pending: queued.slice() }; },
    stream: (h) => { handlers = h; return { moving: noop, close: noop }; } };
  const c = new ChatSession({ backend: "pc", session: "s1" }, transport, host);
  c.loaded = true;
  c.openedAt = Date.now();
  return { c, log, calls, queued, handlers: () => handlers };
}

// A goal continuation as Hermes writes it in the evidence style: a long goal line, the plan, the ask.
const goal = "Make the nightly export finish inside the batch window without dropping any of the late-arriving partner records, and keep the report accurate";
const goalText = "[Continuing toward your standing goal]\nGoal: " + goal + "\n\nPlan:\n  1. [ ] measure the export\n  2. [ ] fix the slow join\n\nBefore you act, answer in one or two sentences: what did your last result show, and what does it change about what you do next?";
const author = { by: "hermes", kind: "goal" };
const cards = (log) => log.querySelectorAll(".notice");
const rows = (extra) => [{ role: "user", text: "fix it", timestamp: 1796090000, display_metadata: { authorship: { by: "user" } } },
  { role: "assistant", text: "ok", timestamp: 1796090001 }, ...extra];
const stored = { role: "user", text: goalText, timestamp: 1796090002, display_metadata: { authorship: author } };
const titles = (log) => cards(log).map((n) => n.querySelector(".notice-title").textContent);

(async () => {
  // The stored row and the start of the turn that took its input in are one continuation: one card, whichever
  // came first, with the start carrying the text (as Hermes now sends it) or not (an older Hermes).
  for (const [order, startText] of [["row first", goalText], ["row first", ""], ["start first", goalText], ["start first", ""]]) {
    const { c, log } = make([]);
    c.loaded = false;
    const start = () => c.event("message.start", { authorship: author, text: startText || undefined });
    if (order === "start first") start();
    c.event("snapshot", { messages: rows(order === "row first" ? [stored] : []), running: true, pending: [] });
    if (order === "row first") start();
    else c.event("snapshot", { messages: rows([stored]), running: true, pending: [] });
    const label = order + ", start text " + (startText ? "present" : "absent");
    assert.deepStrictEqual(titles(log), ["Goal continues"], label + ": one card: " + JSON.stringify(titles(log)));
    assert.ok(cards(log)[0].rawText.includes("Plan:"), label + ": the card holds the continuation text");
  }
  // Live only: the start draws the card once with its text; a second continuation after a reply is a second card.
  {
    const { c, log } = make([]);
    c.event("message.start", { authorship: author, text: goalText });
    assert.deepStrictEqual(titles(log), ["Goal continues"]);
    c.event("message.delta", { text: "working" });
    c.event("message.complete", { text: "working", status: "complete" });
    c.event("message.start", { authorship: author, text: goalText });
    assert.deepStrictEqual(titles(log), ["Goal continues", "Goal continues"], "two continuations are two cards");
  }
  // A start that names no text draws no empty card.
  {
    const { c, log } = make([]);
    c.event("message.start", { authorship: author });
    assert.deepStrictEqual(titles(log), [], "a goal start without text shows no card");
  }
  // The card shows the whole continuation, not its first line behind Show full result.
  {
    const { c, log } = make([]);
    c.loaded = false;
    c.event("snapshot", { messages: rows([stored]), running: false, pending: [] });
    const card = cards(log)[0];
    assert.strictEqual(card.querySelectorAll(".notice-more").length, 0, "no Show full result on a goal card");
    assert.ok(card.querySelector(".notice-text").textContent.includes("what does it change"), "the whole text is in the card body");
  }
  console.log("ok");
})().catch((e) => { console.error(e); process.exit(1); });
