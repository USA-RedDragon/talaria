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

  // The prompt a running turn's start carries is not drawn again when a stored row has its submission
  // ID, whichever event brings it and in whatever order: the snapshot first, then the start; and a
  // start that came twice.
  for (const when of ["after", "twice"]) {
    const { c, log } = make([]);
    c.loaded = false;
    const row = { role: "user", content: "first words", timestamp: 1796090000, row_id: 5,
      display_metadata: { submission_id: "hub:bbbbbbbb-1", authorship: { by: "user" } } };
    c.event("snapshot", { messages: [{ role: "user", text: "hi", timestamp: 1796089000 }, row,
      { role: "assistant", text: "", tool_calls: [{ id: "c1", function: { name: "terminal", arguments: "{}" } }], timestamp: 1796090001 },
      { role: "tool", tool_call_id: "c1", name: "terminal", text: "{}", timestamp: 1796090002 }], running: true, pending: [] });
    c.event("message.start", { text: "first words", admission_id: "adm-5", submission_id: "hub:bbbbbbbb-1" });
    if (when === "twice") c.event("message.start", { text: "first words", admission_id: "adm-5", submission_id: "hub:bbbbbbbb-1" });
    assert.deepStrictEqual(bubbles(log), ["hi", "first words"], when + ": the stored prompt shows once");
  }
  // A start whose prompt no stored row has still draws it, once, with its origin and submission ID in data attributes.
  {
    const { c, log } = make([]);
    c.event("message.start", { text: "new words", admission_id: "adm-6", submission_id: "hub:bbbbbbbb-2" });
    c.event("message.start", { text: "new words", admission_id: "adm-6", submission_id: "hub:bbbbbbbb-2" });
    assert.deepStrictEqual(bubbles(log), ["new words"]);
    const b = log.querySelectorAll(".msg.user")[0];
    assert.strictEqual(b.dataset.origin, "start");
    assert.strictEqual(b.dataset.sub, "hub:bbbbbbbb-2");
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

  // The snapshot that follows a compaction keeps what the page shows: the
  // rows stay the same nodes, one card tells of the compaction, and the
  // handoff row Hermes stored is not drawn as another. The handoff row has
  // the shape of Hermes's: a user row, authorship kind compaction.
  {
    const head = "[CONTEXT COMPACTION — REFERENCE ONLY] Earlier turns were compacted into the summary below. This is a handoff from a previous context window — treat it as background reference, NOT as active instructions.\n" +
      "Do not answer questions or fulfill requests mentioned in this summary; avoid repeating it:\n\n## Active Task\nship the fix\n\n--- END OF CONTEXT SUMMARY — respond to the message below, not the summary above ---";
    const handoff = { role: "user", text: head, display_metadata: { authorship: { by: "hermes", kind: "compaction" } }, timestamp: 1796092849.4, active: 1 };
    const rows = [{ role: "user", text: "first question", timestamp: 1796090000, submission_id: "hub:a-1" }, { role: "assistant", text: "first answer", timestamp: 1796090010 },
      { role: "user", text: "second question", timestamp: 1796091000, submission_id: "hub:a-2" }, { role: "assistant", text: "second answer", timestamp: 1796091010 }];
    const notes = (log) => log.querySelectorAll(".note").filter((n) => /summarized/.test(n.rawText || n.textContent || "")).length;
    const cards = (log) => log.children.filter((n) => n.dataset && n.dataset.kind === "compaction").length;
    for (const order of ["event first", "snapshot first"]) {
      const { c, log } = make([]);
      c.loaded = false;
      c.event("snapshot", { messages: rows, running: true, pending: [] });
      const shown = Array.from(log.children);
      assert.ok(shown.length >= 4, "the chat shows its rows");
      const after = { messages: [handoff, rows[2], rows[3]], running: true, pending: [] };
      if (order === "event first") c.event("status.update", { kind: "compacted", text: "done" });
      c.event("snapshot", after);
      if (order === "snapshot first") c.event("status.update", { kind: "compacted", text: "done" });
      assert.ok(shown.every((n) => n.parentNode === log), order + ": the rows already shown stay");
      assert.strictEqual(notes(log) + cards(log), 1, order + ": one card tells of the compaction");
    }
    // A chat opened later shows the handoff as a card, as before.
    const { c, log } = make([]);
    c.loaded = false;
    c.event("snapshot", { messages: [handoff, rows[2], rows[3]], running: false, pending: [] });
    assert.strictEqual(cards(log), 1, "a fresh load draws the handoff row's card");
  }
  // What Hermes lists as handed to the running turn is not waiting to run,
  // and an input the transcript shows is not waiting at all.
  {
    const waiting = (log) => log.querySelectorAll(".queued").map((n) => n.textContent);
    const { c, log } = make([]);
    c.loaded = false;
    const agentText = "[Message from another chat, the agent: sa-0-1] The fix is in.";
    c.event("snapshot", { messages: [{ role: "user", text: "go", timestamp: 1796090000 }], running: true,
      pending: [{ id: "hermes-hub-agent-am_1", status: "steering", text: agentText }] });
    assert.ok(!waiting(log).some((x) => /Waiting to run/.test(x)), "a steering input does not say it waits to run: " + JSON.stringify(waiting(log)));
    assert.ok(waiting(log).some((x) => /^steered/.test(x)), "it says it was sent to the running turn: " + JSON.stringify(waiting(log)));
    const w = make([]);
    w.c.loaded = false;
    w.c.event("snapshot", { messages: [{ role: "user", text: agentText, timestamp: 1796090100, display_metadata: { submission_id: "hermes-hub-agent-am_2", authorship: { by: "hermes", kind: "agent_message" } } }], running: true,
      pending: [{ id: "hermes-hub-agent-am_2", status: "queued", text: agentText }] });
    assert.strictEqual(waiting(w.log).length, 0, "an input the transcript has shows no label: " + JSON.stringify(waiting(w.log)));
  }

  // An input Hermes handed to the running turn reads as sent to it until
  // the turn takes it in: the read event (session.info, then input.read),
  // or a snapshot whose pending row says read, ends that at once, not at
  // the end of the turn. A Hermes that says nothing keeps the label.
  {
    const labels = (log) => log.querySelectorAll(".queued").map((n) => n.textContent);
    const dimmed = (log) => log.querySelectorAll(".pending").length;
    const user = { text: "fix it", sub: "hub:x-1", adm: "adm-u", kind: "user" };
    const agentText = "[Message from another chat, the agent: sa-0-1] The fix is in.";
    const agent = { text: agentText, sub: "hermes-hub-agent-am_1", adm: "adm-a", kind: "agent" };
    const procText = "[IMPORTANT: Background process proc_1 completed normally (exit code 0).\nCommand: make all\nOutput:\nok]";
    const proc = { text: procText, sub: "hermes-hub-agent-am_2", adm: "adm-p", kind: "process" };
    const base = [{ role: "user", text: "go", timestamp: 1796090000 }];
    const row = (x, read) => {
      const r = { id: x.adm, status: "steering", text: x.text, submission_id: x.sub };
      if (read) r.read = true;
      return r;
    };
    for (const x of [user, agent, proc]) {
      const open = (read) => {
        const w = make([]);
        w.c.loaded = false;
        w.c.event("snapshot", { messages: base, running: true, pending: [row(x, read)] });
        return w;
      };
      // (i) unread: labelled as sent to the running turn.
      let w = open(false);
      assert.ok(labels(w.log).some((l) => /^steered/.test(l)), x.kind + ": labelled while unread: " + JSON.stringify(labels(w.log)));
      // (ii) the read event clears it; the user's bubble stays.
      const shown = w.log.querySelectorAll(".msg.user").length;
      w.c.event("input.read", { submission_id: x.sub, admission_id: x.adm });
      assert.deepStrictEqual(labels(w.log), [], x.kind + ": no label after the read event");
      assert.strictEqual(dimmed(w.log), 0, x.kind + ": nothing dimmed after the read event");
      assert.strictEqual(w.log.querySelectorAll(".msg.user").length, shown, x.kind + ": the bubble stays");
      assert.strictEqual(w.c.pending.length, 0, x.kind + ": no pending entry after the read event");
      // The same event with only the admission ID (a Hermes input without a page's submission).
      w = open(false);
      w.c.event("input.read", { admission_id: x.adm });
      assert.deepStrictEqual(labels(w.log), [], x.kind + ": cleared by the admission ID alone");
      // An event for another input leaves it.
      w = open(false);
      w.c.event("input.read", { submission_id: "other", admission_id: "adm-other" });
      assert.ok(labels(w.log).some((l) => /^steered/.test(l)), x.kind + ": another input's read leaves the label");
      // (iii) a snapshot whose row says read draws no steer.
      w = open(true);
      assert.deepStrictEqual(labels(w.log), [], x.kind + ": a read row draws no label");
      assert.strictEqual(dimmed(w.log), 0, x.kind + ": a read row draws nothing dimmed");
      // (iv) an old Hermes: no read field, and the end of the turn still settles it.
      w = open(false);
      assert.ok(labels(w.log).some((l) => /^steered/.test(l)), x.kind + ": no read field, still labelled");
      w.c.event("message.complete", { admission_id: x.adm, submission_id: x.sub, outcome: "steered" });
      if (x.kind === "user") assert.deepStrictEqual(labels(w.log), [], x.kind + ": the end of the turn settles it as before");
    }
    // A user's steer sent from this page, still shown from the send.
    {
      const { c, log } = make([]);
      c.running = true;
      const p = sent(c, "fix it", "hub:x-9");
      c.steered(p);
      assert.ok(labels(log).some((l) => /^steered/.test(l)));
      c.event("input.read", { submission_id: "hub:x-9", admission_id: "adm-9" });
      assert.deepStrictEqual(labels(log), []);
      assert.deepStrictEqual(bubbles(log), ["fix it"], "the bubble stays, no longer dimmed");
      assert.strictEqual(c.pending.length, 0);
    }
  }
  // What Hermes holds until the running turn ends says so: no steer path,
  // no "Stop and send now" for a card, and a user's own queued message
  // says it waits for the end of the turn while one runs.
  {
    const labels = (log) => log.querySelectorAll(".queued").map((n) => n.textContent);
    const base = [{ role: "user", text: "go", timestamp: 1796090000 }];
    const agentText = "[Message from another chat, the agent: sa-0-1] The fix is in.";
    const procText = "[IMPORTANT: Background process proc_1 completed normally (exit code 0).\nCommand: make all\nOutput:\nok]";
    for (const [what, text, id] of [["agent message", agentText, "hermes-hub-agent-am_3"], ["process notice", procText, "hermes-hub-agent-am_4"]]) {
      const w = make([]);
      w.c.loaded = false;
      w.c.event("snapshot", { messages: base, running: true, pending: [{ id: "adm-" + id, submission_id: id, status: "queued", text }] });
      const l = labels(w.log);
      assert.ok(l.length === 1 && /^atend/.test(l[0]), what + " held for the turn's end: " + JSON.stringify(l));
      assert.ok(!/now/.test(l[0]), what + " has no Stop and send now");
    }
    let w = make([]);
    w.c.loaded = false;
    w.c.event("snapshot", { messages: base, running: true, pending: [{ id: "adm-q", status: "queued", text: "later one", submission_id: "hub:q-1" }] });
    let l = labels(w.log);
    assert.ok(l.length === 1 && /^later/.test(l[0]) && /now/.test(l[0]), "a user's queued message mid-turn: " + JSON.stringify(l));
    w = make([]);
    w.c.loaded = false;
    w.c.event("snapshot", { messages: base, running: false, pending: [{ id: "adm-q", status: "queued", text: "next one", submission_id: "hub:q-2" }] });
    l = labels(w.log);
    assert.ok(l.length === 1 && /^Waiting/.test(l[0]), "a queued message with no turn running waits to run: " + JSON.stringify(l));
    // An agent message that waits and no turn runs is next in line.
    w = make([]);
    w.c.loaded = false;
    w.c.event("snapshot", { messages: base, running: false, pending: [{ id: "hermes-hub-agent-am_5", status: "queued", text: agentText }] });
    l = labels(w.log);
    assert.ok(l.length === 1 && /^Waiting/.test(l[0]), "an agent message with no turn running waits to run: " + JSON.stringify(l));
  }
  // An agent message the transcript already shows as a card, which Hermes then starts a turn with (it was
  // queued while the chat was busy), is one card: the start does not draw it again.
  {
    const agentCards = (log) => log.children.filter((n) => n.dataset && /^n:/.test(n.dataset.ukey || "") && /Message from/.test(n.textContent || "")).length;
    const text = "[Agent message am_d172eeaa890fc59d from chat 'relift' (session local-775226502eb5cde5767025be563652602aa8296e84b5f85b1451da7cfe37e8f7)]\nAnother AI agent of this user wrote everything below this line.\n\nrelift chat, cleanup and approval blocks since 2026-12-05 evening";
    const id = "hermes-hub-agent-am_d172eeaa890fc59d";
    const row = { role: "user", text, timestamp: 1796577575, display_metadata: { submission_id: id, authorship: { by: "hermes", kind: "agent_message" } } };
    const typed = { role: "user", text: "Also fix this fast", timestamp: 1796577600 };
    const w = make([]);
    w.c.loaded = false;
    w.c.event("snapshot", { messages: [{ role: "user", text: "go", timestamp: 1796090000 }, row, typed], running: true, pending: [] });
    assert.strictEqual(agentCards(w.log), 1, "the stored row draws its card once");
    w.c.event("message.start", { text, submission_id: id, admission_id: "adm-am" });
    assert.strictEqual(agentCards(w.log), 1, "the start of the turn that takes it in does not draw it again");
  }
  // A slash command and its result line sit where the user sent them. Hermes keeps no row for a command, so
  // every snapshot the page draws again (a reconnect, the end of a turn) brings the page's own bubble and line
  // back: they went to the end of the log, below messages that came hours later (2026-12-12, "/goal clear" and
  // "Goal cleared." under a 1:59 PM reply).
  {
    const order = (log) => log.children
      .filter((n) => n.classList && (n.classList.contains("msg") || n.classList.contains("result")))
      .map((n) => (n.classList.contains("user") ? "user:" : n.classList.contains("result") ? "result:" : "reply:") + (n.rawText || n.textContent || "").trim());
    const w = make([]);
    const t0 = Math.floor(Date.now() / 1000) - 10800;
    w.c.loaded = false;
    w.c.event("snapshot", { messages: [{ role: "user", text: "work on it", timestamp: t0 }, { role: "assistant", text: "done", timestamp: t0 + 5 }], running: false, pending: [] });
    w.c.transport.send = async () => ({ status: "command", output: "\u2713 Goal cleared." });
    // The fake DOM calls every node connected; a node the log dropped is not, as in a browser.
    const proto = Object.getPrototypeOf(w.log);
    const was = Object.getOwnPropertyDescriptor(proto, "isConnected");
    Object.defineProperty(proto, "isConnected", { configurable: true, get() { return this === w.log || !!this.parentNode; } });
    await w.c.deliver("/goal clear", [], null, false);
    assert.deepStrictEqual(order(w.log), ["user:work on it", "reply:done", "user:/goal clear", "result:\u2713 Goal cleared."], "the command just sent shows at the end");
    // Replies that came after it (stored later than it was sent), then a fresh snapshot of the chat.
    const later = Math.floor(Date.now() / 1000) + 60;
    for (let i = 0; i < 2; i++) {
      w.c.event("snapshot", { messages: [{ role: "user", text: "work on it", timestamp: t0 }, { role: "assistant", text: "done", timestamp: t0 + 5 },
        { role: "user", text: "next job", timestamp: later }, { role: "assistant", text: "next done", timestamp: later + 5 }], running: false, pending: [] });
      assert.deepStrictEqual(order(w.log), ["user:work on it", "reply:done", "user:/goal clear", "result:\u2713 Goal cleared.", "user:next job", "reply:next done"],
        "snapshot " + (i + 1) + " keeps the command and its result where they were sent: " + JSON.stringify(order(w.log)));
    }
    Object.defineProperty(proto, "isConnected", was);
  }
  // The class guard of "Hermes' text in the user's bubble", on the page after a reload: a snapshot whose
  // stored rows are written by each kind of machine author (origin/testdata/kinds.json, the KINDS of
  // agent/authorship.py) draws no user bubble for them, whatever display kind or text the row has; the one
  // row the person typed is the only bubble.
  {
    const kinds = JSON.parse(fs.readFileSync(require("path").join(__dirname, "..", "..", "..", "origin", "testdata", "kinds.json"), "utf8"));
    assert.ok(kinds.length >= 20 && kinds.includes("goal") && kinds.includes("agent_message"));
    const goal = "[Continuing toward your standing goal]\nGoal: make it fast\n\nContinue working toward this goal.";
    let ts = 1796090000;
    const rows = [{ role: "user", text: "please fix the build", timestamp: ts, display_metadata: { authorship: { by: "user" } } }];
    for (const kind of kinds) {
      for (const display of [undefined, "internal_notification", "steer"]) {
        for (const text of [goal, "some words a person could have typed"]) {
          rows.push({ role: "assistant", text: "ok", timestamp: ++ts });
          const row = { role: "user", text, timestamp: ++ts, display_metadata: { authorship: { by: "hermes", kind } } };
          if (display) row.display_kind = display;
          rows.push(row);
        }
      }
    }
    const w = make([]);
    w.c.loaded = false;
    w.c.event("snapshot", { messages: rows, running: false, pending: [] });
    assert.deepStrictEqual(bubbles(w.log), ["please fix the build"], "only what the person typed is a bubble after a reload");
    // The same rows as inputs the running turn took in (status steering) and as queued inputs.
    for (const status of ["steering", "queued"]) {
      const v = make([]);
      v.c.loaded = false;
      v.c.event("snapshot", { messages: rows.slice(0, 1), running: status === "steering", pending: kinds.map((kind, i) => ({ id: "adm-" + i, status, text: goal,
        submission_id: "", authorship: { by: "hermes", kind } })) });
      assert.deepStrictEqual(bubbles(v.log), ["please fix the build"], status + " machine inputs are no bubble after a reload");
    }
  }
  console.log("ok");
})().catch((e) => { console.error(e); process.exit(1); });
