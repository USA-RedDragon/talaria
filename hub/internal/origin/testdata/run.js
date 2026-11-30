"use strict";
// Runs internal/web/static/origin.js against cases.json, as origin_test.go
// runs Classify.
const fs = require("fs");
const vm = require("vm");
const assert = require("assert");

const args = process.argv.slice(2);
const cases = args.pop();
const sandbox = { window: {} };
for (const s of args) vm.runInNewContext(fs.readFileSync(s, "utf8"), sandbox);
const { classify } = sandbox.window.HubOrigin;
const all = JSON.parse(fs.readFileSync(cases, "utf8"));
for (const c of all) {
  const got = classify(c.row);
  const want = c.want;
  assert.strictEqual(got.show, want.show, c.name + ": show");
  assert.strictEqual(got.text || "", want.text || "", c.name + ": text");
  assert.strictEqual(got.why, want.why, c.name + ": why");
  assert.strictEqual(JSON.stringify((got.after || []).map((a) => a.notice.title)), JSON.stringify(want.after || []), c.name + ": cards after");
  if (!want.notice) assert.ok(!got.notice, c.name + ": want no card");
  else {
    assert.ok(got.notice, c.name + ": want a card");
    assert.strictEqual(got.notice.kind, want.notice.kind, c.name + ": card kind");
    assert.strictEqual(got.notice.title, want.notice.title, c.name + ": card title");
  }
  // A typed send is never read by its text.
  const typed = classify({ text: c.row.text, submission_id: "web-typed" });
  assert.strictEqual(typed.show, "user", c.name + ": typed send");
  if (want.typed_text !== undefined) assert.strictEqual(typed.text, want.typed_text, c.name + ": typed text");
  else assert.strictEqual(typed.text, want.show === "user" && ((want.notice && want.notice.kind === "compaction") || sandbox.window.HubOrigin.unwrapSteer(c.row.text) !== c.row.text) ? want.text : c.row.text, c.name + ": typed text");
}
// The shapes rows come in.
assert.strictEqual(classify({ role: "user", content: [{ type: "text", text: "hi" }], display_metadata: "{\"submission_id\":\"web-1\"}" }).why, "submission");
assert.strictEqual(classify({ text: "x", display_metadata: { submission_id: "hermes-hub-agent-am_1" } }).show, "card");
// Authorship rides display_metadata (a string or an object) on a stored row, and the top level of a
// message.start payload or a pending input; it decides before any text is read.
const batch = all.find((c) => c.name === "authorship: the batch header alone").row.text;
assert.strictEqual(classify({ text: batch, submission_id: "hub:1", authorship: { by: "hermes", kind: "batch_header" } }).show, "card");
assert.strictEqual(classify({ role: "user", content: batch, display_metadata: JSON.stringify({ authorship: { by: "hermes", kind: "batch_header" } }) }).notice.title, "Background process results");
assert.strictEqual(classify({ text: "go\n\n[Runtime note: x]", display_metadata: { authorship: { by: "user", typed_text: "go" } } }).text, "go");
console.log("ok", all.length);
