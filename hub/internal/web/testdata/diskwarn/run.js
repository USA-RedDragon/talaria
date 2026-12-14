"use strict";
// Runs diskwarn.js: node run.js diskwarn.js
// The early warning that a computer is almost out of disk space: the text
// of the one banner line, and when it shows, clears and stays out of the way
// of another owner's banner.
const fs = require("fs");
const vm = require("vm");
const assert = require("assert");

const sandbox = { window: {} };
sandbox.window = sandbox;
vm.createContext(sandbox);
vm.runInContext(fs.readFileSync(process.argv[2], "utf8"), sandbox);
const W = sandbox.window.HubDiskWarn;
assert.ok(W, "HubDiskWarn is defined");

const GB = 1e9;
const TB = 1e12;
const warn = { percent: 5, free_gb: 20 };
const pc = (name, free, total, online = true) => ({ id: name, name, online, disk: { free, total, path: "/home/x", at: "2026-12-14T21:00:00Z" } });

// text: the threshold is the larger of the percent and the GB.
assert.strictEqual(W.text([pc("upstairs-pc", 3.2 * GB, 1.8 * TB)], warn), "upstairs-pc is almost out of disk space: 3.2 GB free of 1.8 TB");
assert.strictEqual(W.text([pc("a", 25 * GB, 1.8 * TB)], warn), "a is almost out of disk space: 25 GB free of 1.8 TB", "25 GB is under 5% of 1.8 TB (90 GB)");
assert.strictEqual(W.text([pc("a", 100 * GB, 1.8 * TB)], warn), "", "100 GB is above both");
assert.strictEqual(W.text([pc("a", 15 * GB, 100 * GB)], warn), "a is almost out of disk space: 15 GB free of 100 GB", "15 GB is under 20 GB although it is 15%");
assert.strictEqual(W.text([pc("a", 21 * GB, 100 * GB)], warn), "", "21 GB of 100 GB is above 20 GB and 5%");
assert.strictEqual(W.text([pc("a", 0, 1.8 * TB)], warn), "a is almost out of disk space: 0 B free of 1.8 TB");
assert.strictEqual(W.text([pc("a", 3 * GB, 1.8 * TB)], { percent: 0, free_gb: 0 }), "", "both thresholds 0 turn it off");
assert.strictEqual(W.text([pc("a", 3 * GB, 1.8 * TB)], { percent: 0, free_gb: 2 }), "", "3 GB is above a 2 GB threshold alone");
assert.strictEqual(W.text([pc("a", 3 * GB, 1.8 * TB)], undefined), "", "no thresholds, no warning");
assert.strictEqual(W.text([pc("a", 3 * GB, 1.8 * TB, false)], warn), "", "an offline computer says nothing");
assert.strictEqual(W.text([{ id: "x", name: "x", online: true }], warn), "", "no report, no warning");
assert.strictEqual(W.text([pc("a", 5 * GB, 0)], warn), "", "no total, no warning");
assert.strictEqual(W.text([pc("a", 900 * 1e6, 500 * GB)], warn), "a is almost out of disk space: 900 MB free of 500 GB");

// Several computers go in one line, each named.
assert.strictEqual(W.text([pc("upstairs-pc", 3.2 * GB, 1.8 * TB), pc("fine", 500 * GB, 1 * TB), pc("laptop", 900 * 1e6, 256 * GB)], warn),
  "upstairs-pc (3.2 GB free of 1.8 TB) and laptop (900 MB free of 256 GB) are almost out of disk space");
assert.strictEqual(W.text([pc("a", 1 * GB, 100 * GB), pc("b", 1 * GB, 100 * GB), pc("c", 1 * GB, 100 * GB)], warn),
  "a (1 GB free of 100 GB), b (1 GB free of 100 GB) and c (1 GB free of 100 GB) are almost out of disk space");

// The banner: a fake of banner(), clearBanner() and the banner element.
function fakeUI() {
  const ui = { text: "", bad: false, key: "", hidden: true, calls: 0 };
  ui.banner = (text, bad, key) => { ui.calls++; ui.text = text; ui.bad = !!bad; ui.key = text ? key || "" : ""; ui.hidden = !text; };
  ui.clearBanner = (key) => { if (ui.key === key) ui.banner(""); };
  ui.w = W.create({ banner: ui.banner, clearBanner: ui.clearBanner, hidden: () => ui.hidden, owner: () => ui.key });
  return ui;
}

{
  const ui = fakeUI();
  ui.w.update([pc("upstairs-pc", 3.2 * GB, 1.8 * TB)], warn);
  assert.strictEqual(ui.text, "upstairs-pc is almost out of disk space: 3.2 GB free of 1.8 TB");
  assert.strictEqual(ui.bad, true, "the red bar");
  assert.strictEqual(ui.key, "disk");
  // Space came back: the warning clears.
  ui.w.update([pc("upstairs-pc", 400 * GB, 1.8 * TB)], warn);
  assert.strictEqual(ui.hidden, true);
  assert.strictEqual(ui.text, "");
}
{
  // Another owner's banner stays, whether it is above or below the threshold.
  const ui = fakeUI();
  ui.banner("Could not load chats: x", true, "list");
  ui.w.update([pc("a", 1 * GB, 1 * TB)], warn);
  assert.strictEqual(ui.text, "Could not load chats: x", "not overwritten");
  ui.w.update([pc("a", 900 * GB, 1 * TB)], warn);
  assert.strictEqual(ui.text, "Could not load chats: x", "not cleared");
  assert.strictEqual(ui.key, "list");
  // A banner without an owner is someone's message too.
  ui.banner("Pick pages as a number or a range such as 3-10.", true);
  ui.w.update([pc("a", 1 * GB, 1 * TB)], warn);
  assert.strictEqual(ui.text, "Pick pages as a number or a range such as 3-10.");
  assert.strictEqual(ui.key, "");
}
{
  // The warning does not clear an owner's banner it did not write, and it
  // is shown once that banner is gone.
  const ui = fakeUI();
  ui.banner("Reconnecting.", false, "net");
  ui.w.update([pc("a", 1 * GB, 1 * TB)], warn);
  ui.banner("");
  ui.w.update([pc("a", 1 * GB, 1 * TB)], warn);
  assert.strictEqual(ui.key, "disk");
}
{
  // Text that changes (more free space, still low) updates the line; the
  // same text is not drawn again.
  const ui = fakeUI();
  ui.w.update([pc("a", 1 * GB, 1 * TB)], warn);
  const n = ui.calls;
  ui.w.update([pc("a", 1 * GB, 1 * TB)], warn);
  assert.strictEqual(ui.calls, n, "same text, no redraw");
  ui.w.update([pc("a", 2 * GB, 1 * TB)], warn);
  assert.strictEqual(ui.text, "a is almost out of disk space: 2 GB free of 1 TB");
}
{
  // A dismissed warning stays dismissed until its text changes.
  const ui = fakeUI();
  ui.w.update([pc("a", 1 * GB, 1 * TB)], warn);
  ui.banner(""); // the user pressed the close button
  ui.w.update([pc("a", 1 * GB, 1 * TB)], warn);
  assert.strictEqual(ui.hidden, true, "not shown again after dismissal");
  ui.w.update([pc("a", 1 * GB, 1 * TB), pc("b", 1 * GB, 1 * TB)], warn);
  assert.strictEqual(ui.key, "disk", "a new computer low on space shows it again");
  ui.w.update([pc("a", 500 * GB, 1 * TB)], warn);
  ui.w.update([pc("a", 1 * GB, 1 * TB)], warn);
  assert.strictEqual(ui.key, "disk", "after it cleared, a new drop shows it again");
}
{
  // Our line replaced by another owner's banner that then clears is not a dismissal.
  const ui = fakeUI();
  ui.w.update([pc("a", 1 * GB, 1 * TB)], warn);
  ui.banner("Reconnecting.", false, "net");
  ui.w.update([pc("a", 1 * GB, 1 * TB)], warn);
  assert.strictEqual(ui.key, "net");
  ui.banner("");
  ui.w.update([pc("a", 1 * GB, 1 * TB)], warn);
  assert.strictEqual(ui.key, "disk");
}
console.log("ok");
