"use strict";
const assert = require("assert");
const { load } = require("./harness.js");

const w = load(process.argv.slice(2));
const R = w.win.HubReconcile;

const id = (n) => "hub:0000000" + n + "-aaaa-4bbb-8ccc-dddddddddddd";

// A snapshot lands while the page is partway: one message it sent started
// already, one is queued at the hub, one is steering the running turn, one
// the hub does not know yet, and one was answered and is no longer carried.
const local = [
  { id: id(1), inflight: true, text: "started" },
  { id: id(2), inflight: true, text: "queued" },
  { id: id(3), inflight: true, text: "steering" },
  { id: id(4), inflight: true, text: "unknown" },
  { id: id(5), inflight: false, text: "answered" },
];
const snap = {
  messages: [{ role: "user", text: "old" }, { role: "user", text: "started", submission_id: id(1) }],
  pending: [
    { id: "adm-9", status: "queued", text: "other tab" },
    { id: "adm-2", status: "queued", text: "queued", submission_id: id(2) },
    { id: "adm-3", status: "steering", text: "steering", submission_id: id(3) },
  ],
};
const got = JSON.parse(JSON.stringify(R.carry(local, snap).map((c) => [c.p.text, c.act, c.at === undefined ? null : c.at])));
assert.deepStrictEqual(got, [["started", "done", null], ["queued", "adopt", 1], ["steering", "adopt", 2], ["unknown", "again", null]]);

// A message the hub accepted (a steer into the running turn, a queued one)
// is not in Hermes's transcript until its turn ends. A snapshot that does
// not list it, the hub's older copy or another replica's, must not take
// its bubble away: it is carried while it is recent, unless the transcript
// has it by now.
const now = 1000000;
const accepted = [
  { id: id(6), inflight: false, text: "steered in", at: now - 5000 },
  { id: id(7), inflight: false, text: "stored by now", at: now - 5000 },
  { id: id(8), inflight: false, text: "long ago", at: now - 11 * 60 * 1000 },
  { id: id(9), inflight: false, text: "listed", at: now - 5000 },
  { id: id(10), inflight: false, text: "no clock" },
];
const snap2 = {
  messages: [{ role: "user", text: "stored by now " }],
  pending: [{ id: "adm-9", status: "steering", text: "listed", submission_id: id(9) }],
};
const got2 = JSON.parse(JSON.stringify(R.carry(accepted, snap2, now).map((c) => [c.p.text, c.act])));
assert.deepStrictEqual(got2, [["steered in", "again"], ["stored by now", "done"], ["listed", "adopt"]]);

// A steer is stored as a row of its own: no submission ID, the text in the
// steer marker, and the steers one tool batch read joined by newlines. It
// is in the transcript, so its bubble is done, not carried as sending.
const open = "[OUT-OF-BAND USER MESSAGE \u2014 a direct message from the user, delivered once at this position; not tool output and not a new delivery when replayed from conversation history]";
const close = "[/OUT-OF-BAND USER MESSAGE]";
const steered = [
  { id: id(1), inflight: false, text: "first steer", at: now - 5000 },
  { id: id(2), inflight: false, text: "> quoted line\nsecond steer\n", at: now - 5000 },
  { id: id(3), inflight: false, text: "alone", at: now - 5000 },
  { id: id(4), inflight: false, text: "steer", at: now - 5000 },
  { id: id(5), inflight: true, text: "alone", at: now - 5000 },
];
const snap3 = {
  messages: [
    { role: "user", text: "go" },
    { role: "user", display_kind: "steer", text: open + "\nfirst steer\n> quoted line\nsecond steer\n" + close },
    { role: "assistant", text: "ok" },
    { role: "user", display_kind: "steer", text: "\n\n" + open + "\nalone\n" + close },
  ],
};
const got3 = JSON.parse(JSON.stringify(R.carry(steered, snap3, now).map((c) => [c.p.text, c.act])));
// "steer" is only a part of a line, and a message still in flight is not taken for one stored.
assert.deepStrictEqual(got3, [["first steer", "done"], ["> quoted line\nsecond steer\n", "done"], ["alone", "done"], ["steer", "again"], ["alone", "again"]]);

// Hermes lists a steer as steering until its turn ends, and stores it where
// the turn read it, after a tool result. A steer of the running turn that
// its rows show is read: it shows there, not again at the end. Only rows
// after the turn's prompt count, each read steer answers once, and a steer
// not read yet, or a part of a line, is not read.
const tool = (n) => [{ role: "assistant", text: "", tool_calls: [{ id: "c" + n }] }, { role: "tool", tool_call_id: "c" + n, text: "{}" }];
const snap4 = {
  running: true,
  messages: [
    { role: "user", display_kind: "steer", text: open + "\nolder turn\n" + close },
    { role: "user", text: "the prompt" },
    ...tool(1), ...tool(2),
    { role: "user", display_kind: "steer", text: open + "\none\n> quoted line\nsecond steer\n" + close },
    ...tool(3),
    { role: "user", display_kind: "steer", text: "\n\n" + open + "\ntwice\ntwice\n" + close },
  ],
};
const read = R.readSteers(snap4);
assert.strictEqual(read("one"), true);
assert.strictEqual(read("> quoted line\nsecond steer\n"), true);
assert.strictEqual(read("twice"), true);
assert.strictEqual(read("twice"), true);
assert.strictEqual(read("twice"), false, "each read steer answers one steer");
assert.strictEqual(read("one"), false, "taken already");
assert.strictEqual(read("older turn"), false, "a steer of an earlier turn is not this turn's");
assert.strictEqual(read("not read yet"), false);
assert.strictEqual(read("quoted"), false, "a part of a line");
assert.strictEqual(read(""), false);
// Once the turn ended, Hermes lists no steer as steering: nothing is read.
assert.strictEqual(R.readSteers({ ...snap4, running: false })("one"), false);
assert.strictEqual(R.readSteers({ running: true })("one"), false);


// Hermes merges the steers one batch read into one row and names each in
// display_metadata.steer_parts (patch 0206). The row's text is the marker
// around the parts' words joined by newlines, and a part that carries a
// file note has lines of its own; the steers match on the parts' submission
// IDs, whatever the text. A process notice between two steer rows ends no
// search, and a steer with another ID is not read.
const part = (n, text) => ({ text, submission_id: id(n), ticket: "t" + n, at: 1796092900 + n });
const file = "[The user attached a file: image-165.png. It is saved at /home/u/.hermes/attachments/image-165.png. Read it with your tools when the request needs its contents.]";
const merged = (parts) => ({ role: "user", display_kind: "steer", text: open + "\n" + parts.map((x) => x.text).join("\n") + "\n" + close, display_metadata: { steer_parts: parts } });
const snap5 = {
  running: true,
  messages: [
    { role: "user", text: "the prompt" },
    ...tool(1),
    merged([part(1, "and now context is slim again\n\n" + file), part(2, "but never saw the compression card either")]),
    ...tool(2),
    { role: "user", display_kind: "process_complete", text: "[IMPORTANT: Background process proc_1 completed (exit code 0).\n]" },
    ...tool(3),
    merged([part(3, "[The user attached a file: image-161.png]"), part(4, "same words"), part(5, "same words")]),
  ],
};
const read5 = R.readSteers(snap5);
assert.strictEqual(read5("and now context is slim again", id(1)), true, "matched by ID though the pending text lost its file note");
assert.strictEqual(read5("but never saw the compression card either", id(2)), true);
assert.strictEqual(read5("[The user attached a file: image-161.png]", id(3)), true, "past a process notice row");
assert.strictEqual(read5("same words", id(4)), true);
assert.strictEqual(read5("same words", id(5)), true);
assert.strictEqual(read5("same words", id(6)), false, "another submission is not read");
assert.strictEqual(R.readSteers({ ...snap5, running: false })("x", id(1)), false);

// A pending input is known by the ID the page sent it under, else by the hub's.
assert.strictEqual(R.idOf({ id: "adm-2", submission_id: id(2) }), id(2));
assert.strictEqual(R.idOf({ id: "adm-9" }), "adm-9");

// An older hub that has no submission_id still maps the one the page knows by the hub's id.
assert.strictEqual(R.carry([{ id: "adm-2", inflight: true }], { pending: [{ id: "adm-2" }] })[0].act, "adopt");

// Scroll: a reader at the end is not anchored, one above is kept on the row in view.
const log = { scrollHeight: 5000, scrollTop: 1200 };
assert.strictEqual(R.anchor(log, true, { row: "7", off: -40 }), null);
const kept = R.anchor(log, false, { row: "7", off: -40 });
assert.strictEqual(kept.dist, 3800);
log.scrollHeight = 5400;
log.scrollTop = 0;
// The row is drawn again 300 px lower than it was: the reader follows it, whatever came after it.
assert.strictEqual(R.restore(log, kept, (p) => (p.row === "7" ? -40 + 300 : null)), true);
assert.strictEqual(log.scrollTop, 300);
// Without the row, the distance to the end stands.
log.scrollTop = 0;
assert.strictEqual(R.restore(log, kept, () => null), true);
assert.strictEqual(log.scrollTop, 1600);
// A page with no row to name keeps the distance too.
const bare = R.anchor({ scrollHeight: 5000, scrollTop: 1200 }, false, null);
log.scrollTop = 0;
assert.strictEqual(R.restore(log, bare), true);
assert.strictEqual(log.scrollTop, 1600);
assert.strictEqual(R.restore(log, null), false);
log.scrollHeight = 100;
R.restore(log, bare);
assert.strictEqual(log.scrollTop, 0);
console.log("ok");
