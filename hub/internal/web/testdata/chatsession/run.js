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

(async () => {
  // A queued message that Hermes's queue drain starts: the start names the
  // admission and the words but no submission ID (the hub had dropped the
  // input from its pending list). The page's bubble is that message.
  {
    const { c, log } = make([]);
    sent(c, "we should ack that", "hub:aaaaaaaa-1");
    c.event("message.start", { text: "we should ack that", admission_id: "adm-1" });
    assert.deepStrictEqual(bubbles(log), ["we should ack that"], "the waiting bubble became the turn's message");
    assert.strictEqual(c.pending.length, 0);
  }
  // A start that names another submission with the same words is not ours.
  {
    const { c, log } = make([]);
    sent(c, "yes", "hub:aaaaaaaa-2");
    c.event("message.start", { text: "yes", admission_id: "adm-2", submission_id: "term-1" });
    assert.deepStrictEqual(bubbles(log), ["pending:yes", "yes"]);
    assert.strictEqual(c.pending.length, 1);
  }
  // The start that names the submission settles it, as before.
  {
    const { c, log } = make([]);
    sent(c, "go on", "hub:aaaaaaaa-3");
    c.event("message.start", { text: "go on", admission_id: "adm-3", submission_id: "hub:aaaaaaaa-3" });
    assert.deepStrictEqual(bubbles(log), ["go on"]);
  }

  // The check: a message the hub still queues stays waiting, unasked again.
  {
    const { c, calls } = make([{ id: "adm-4", submission_id: "hub:aaaaaaaa-4", status: "queued" }]);
    sent(c, "later", "hub:aaaaaaaa-4");
    await c.checkPending();
    assert.strictEqual(calls.inputs, 1);
    assert.strictEqual(calls.restream, 0, "a message the hub queues needs no snapshot");
    assert.strictEqual(c.pending.length, 1);
  }
  // One the hub accepted and no longer queues started unseen: a fresh
  // snapshot settles it. Shown as waiting again after that, it stops waiting.
  {
    const { c, log, calls } = make([]);
    sent(c, "but they already set it to security", "hub:aaaaaaaa-5");
    await c.checkPending();
    assert.strictEqual(calls.restream, 1);
    await c.checkPending();
    assert.strictEqual(calls.restream, 1, "one snapshot per message");
    assert.deepStrictEqual(bubbles(log), ["but they already set it to security"]);
    assert.strictEqual(c.pending.length, 0);
  }
  // Messages in flight, held while Hermes is away, or just sent are not asked about.
  {
    const { c, calls } = make([]);
    const a = sent(c, "a", "hub:aaaaaaaa-6");
    a.inflight = true;
    const b = sent(c, "b", "hub:aaaaaaaa-7");
    b.held = true;
    sent(c, "c", "hub:aaaaaaaa-8", 0);
    await c.checkPending();
    assert.strictEqual(calls.inputs, 0);
    assert.strictEqual(calls.restream, 0);
  }
  // A stream that comes back after a drop checks at once.
  {
    const { c, calls, handlers } = make([]);
    sent(c, "ping", "hub:aaaaaaaa-9");
    c.listen();
    handlers().healthy();
    await new Promise((r) => setImmediate(r));
    assert.strictEqual(calls.healthy, 1);
    assert.strictEqual(calls.inputs, 1);
    assert.strictEqual(calls.restream, 1);
  }

  // A snapshot's word on a message the page sent: an inactive copy of a row
  // proves nothing, and the words count without what Hermes adds to them.
  {
    const R = W.HubReconcile;
    const p = { id: "hub:x-1", text: "we should ack that", at: 1000, inflight: false };
    const inactive = { messages: [{ role: "user", text: "we should ack that", active: 0 }], pending: [] };
    assert.strictEqual(R.carry([p], inactive, 2000)[0].act, "again");
    const active = { messages: [{ role: "user", text: "we should ack that", active: 1 }], pending: [] };
    assert.strictEqual(R.carry([p], active, 2000)[0].act, "done");
    // The 'ticket' chat: a queued message the long turn read at a step
    // boundary is a plain user row with no submission ID, more than a
    // hundred tool rows before the end of the snapshot a chat switch brings.
    const sentAt = Date.UTC(2026, 10, 30, 21, 18, 56);
    const q = { id: "hub:x-2", text: "we should ack that", at: sentAt, inflight: false };
    const long = [{ role: "user", text: "look at the ticket", timestamp: sentAt / 1000 - 600 },
      { role: "user", text: "we should ack that", timestamp: sentAt / 1000 + 20 }];
    for (let i = 0; i < 150; i++) long.push({ role: "assistant", tool_calls: [{ id: "c" + i }] }, { role: "tool", tool_call_id: "c" + i, content: "ok" });
    assert.strictEqual(R.carry([q], { messages: long, pending: [], running: true }, sentAt + 240000)[0].act, "done");
    // A row that holds several steers names each in steer_parts.
    const joined = { messages: [{ role: "user", text: "a\nb", submission_id: "hub:x-5", display_metadata: { steer_parts: [{ submission_id: "hub:x-5", text: "a" }, { submission_id: "hub:x-6", text: "b" }] } }], pending: [] };
    assert.strictEqual(R.carry([{ id: "hub:x-6", text: "b", at: sentAt, inflight: true }], joined, sentAt + 1000)[0].act, "done");
    // The same words stored before the message was sent are another message.
    const old = [{ role: "user", text: "yes", timestamp: sentAt / 1000 - 3600 }];
    assert.strictEqual(R.carry([{ id: "hub:x-3", text: "yes", at: sentAt }], { messages: old, pending: [] }, sentAt + 1000)[0].act, "again");
  }
  // A compaction shows one card, however many signs of it come: the status
  // event, the usage counter and the handoff row Hermes stored. A compaction
  // that was skipped (the lock was taken) shows none and ends the status.
  {
    const notes = (log) => log.querySelectorAll(".note").filter((n) => /summarized/.test(n.rawText || n.textContent || "")).length;
    const { c, log } = make([]);
    c.event("status.update", { kind: "compacting", text: "Summarizing" });
    c.event("status.update", { kind: "compaction_skipped", text: "" });
    assert.strictEqual(notes(log), 0, "a skipped compaction draws no card");
    assert.ok(!c.status, "and clears the status");
    c.event("session.usage", { usage: { compressions: 3 } });
    c.event("status.update", { kind: "compacted", text: "done" });
    assert.strictEqual(notes(log), 1, "the event and the counter tell of one");
    c.event("session.usage", { usage: { compressions: 4 } });
    assert.strictEqual(notes(log), 1, "the counter after the event is the same compaction");
    const w = make([]);
    w.c.event("session.usage", { usage: { compressions: 3 } });
    w.c.event("session.usage", { usage: { compressions: 4 } });
    w.c.event("status.update", { kind: "compacted", text: "done" });
    assert.strictEqual(notes(w.log), 1, "the counter before the event is the same compaction");
  }
  console.log("ok");
})().catch((e) => { console.error(e); process.exit(1); });
