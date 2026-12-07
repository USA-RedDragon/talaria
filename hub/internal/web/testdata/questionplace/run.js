"use strict";
// A subagent's question that was answered hours ago, while the subagent runs on,
// comes back with every snapshot as a settled card (the real approvals.js and
// questioncard.js in a fake DOM). It sits in the log where it was answered, among
// the messages stamped around it, and never at the bottom below newer ones.
const fs = require("fs");
const vm = require("vm");
const assert = require("assert");

const { el, document } = require("../fakedom.js");
const chatEnv = require("../chatenv.js");
const sandbox = chatEnv.sandbox(document);
sandbox.window.HubIcons = { icon: (name) => el("svg", "ico i-" + name), button: (name, label, cls) => el("button", cls) };
sandbox.window.HubToolCard = { create: (ctx, o) => { const n = el("div", "toolcard"); n.rawText = o.args.rec.questions[0].text; return { node: n }; }, memory: () => ({}) };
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

// sent draws a message as deliver does once the hub accepted it.
function sent(c, text, id, ago) {
  const bubble = c.userText(text, true);
  const p = c.pending.find((x) => x.bubble === bubble);
  p.id = id;
  p.cid = id;
  p.at = Date.now() - (ago === undefined ? 60000 : ago);
  c.queued(bubble);
  return p;
}
const bubbles = (log) => log.querySelectorAll(".msg.user").map((n) => (n.classList.contains("pending") ? "pending:" : "") + n.rawText);


const T = 1796089000;
const shape = (log) => log.children.filter((n) => n.classList.contains("notice") || n.classList.contains("msg")).map((n) => (n.classList.contains("notice") ? "CARD" : n.textContent));
const msg = (role, text, at) => ({ role, text, timestamp: at });
(async () => {
  const { c, log } = make([]);
  const q = { prompt_id: "p1", outcome: "answered", answer: "Yes, edit those four files in wt-tables (Recommended)", answered_at: T + 150, at: (T + 150) * 1000,
    question: "Allow these edits?", choices: ["Yes, edit those four files in wt-tables (Recommended)", "No"], subagent: "subagent", answered_via: "hub" };
  const rows = [msg("user", "go", T), msg("assistant", "starting", T + 100), msg("assistant", "later one", T + 300), msg("assistant", "latest one", T + 500)];
  // A running chat whose subagent has run for hours: snapshots keep coming.
  for (let i = 0; i < 3; i++) {
    c.loaded = false;
    c.event("snapshot", { messages: rows, running: true, pending: [], prompts: [], questions: [q] });
        const texts = shape(log);
    assert.ok(texts.includes("CARD"), "the card is drawn: " + JSON.stringify(texts));
    assert.deepStrictEqual(texts, ["go", "starting", "CARD", "later one", "latest one"], "snapshot " + i + ": the card is where it was answered");
  }
  // An answer newer than every message belongs at the end.
  const late = Object.assign({}, q, { prompt_id: "p2", answered_at: T + 900, at: (T + 900) * 1000 });
  c.loaded = false;
  c.event("snapshot", { messages: rows, running: true, pending: [], prompts: [], questions: [late] });
  const texts = shape(log);
  assert.deepStrictEqual(texts, ["go", "starting", "later one", "latest one", "CARD"]);
  console.log("ok");
})().catch((e) => { console.error(e); process.exit(1); });
