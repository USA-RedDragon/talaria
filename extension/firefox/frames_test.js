// Unit tests of the frame addressing in background.js (frameNum, syncFrames, frameIdOf), with a fake
// tab whose iframe the page replaces: run with `node --test frames_test.js` (frames_node_test.go does).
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

const REPORT = "https://x.lightning.force.com/reports/report.app";

// rig builds the frame functions over a fake tab: tab.frames is the live frames,
// [{frameId, url, iframe: {id, name}}] with the iframe element that holds each.
function rig() {
  const tab = { frames: [{ frameId: 0, url: "https://x.lightning.force.com/lightning/r/Report/1/view" }] };
  class Refused extends Error {}
  const browser = {
    scripting: {
      executeScript: async ({ target, func, args }) => {
        if (func.name === "installHelpers") {
          return [];
        }
        return tab.frames.map((f) => {
          const doc = { querySelector: (sel) => (f.frameId === 0 ? tab.frames.map((c) => c.iframe).filter(Boolean)
            .map((e) => ({ tagName: "IFRAME", ...e })).find((e) => sel === "#" + e.id || sel === "iframe[name=" + e.name + "]") || null : null) };
          const g = { location: { href: f.url }, document: doc, __hermesFrameId: (el) => el.frameId };
          const run = new Function("location", "document", "globalThis", "return (" + func.toString() + ").apply(null, arguments[3]);");
          return { frameId: f.frameId, result: run(g.location, g.document, g, args || []) };
        });
      },
    },
  };
  const code = "function installHelpers() {}\n" + slice("const frameNums = new Map();", "\n") + "\n" + slice("function frameNum(", "\n}\n") + "\n" +
    slice("// frameKey is", "// parseRef splits") + "\n" + slice("async function inAllFrames(", "\n}\n") +
    "\nreturn { frameNum, frameIdOf, syncFrames };";
  const fns = new Function("browser", "Refused", code)(browser, Refused);
  // The page adds an iframe: frames with an iframe element carry the element's frame id.
  tab.add = (frameId, url, id, name) => tab.frames.push({ frameId, url, iframe: { id, name, frameId } });
  tab.drop = (frameId) => { tab.frames = tab.frames.filter((f) => f.frameId !== frameId); };
  return { tab, Refused, ...fns };
}

test("a snapshot's f1 still finds the report after Lightning replaces the iframe", async () => {
  const r = rig();
  r.tab.add(773094113281, REPORT + "?id=1&t=111", "rpt", "report");
  assert.strictEqual(r.frameNum(7, 773094113281), 1);
  await r.syncFrames(7); // the snapshot records the frame's address
  r.tab.drop(773094113281);
  r.tab.add(773094113999, REPORT + "?id=1&t=222", "rpt", "report");
  assert.strictEqual(await r.frameIdOf(7, "f1"), 773094113999);
  assert.strictEqual(r.frameNum(7, 773094113999), 1, "the new frame keeps number 1");
});

test("a frame that really is gone is refused with its address", async () => {
  const r = rig();
  r.tab.add(5, REPORT + "?a=1", "rpt", "report");
  r.frameNum(7, 5);
  await r.syncFrames(7);
  r.tab.drop(5);
  await assert.rejects(r.frameIdOf(7, "f1"), (e) => e instanceof r.Refused && e.message.includes(REPORT) && /is gone/.test(e.message));
});

test("a frame name that was never given out is unknown", async () => {
  const r = rig();
  await assert.rejects(r.frameIdOf(7, "f9"), /unknown frame f9/);
});

test("a frame is found by part of its URL", async () => {
  const r = rig();
  r.tab.add(5, REPORT + "?a=1", "rpt", "report");
  r.tab.add(6, "https://x.vf.force.com/apex/page", "vf", "vf");
  assert.strictEqual(await r.frameIdOf(7, "report.app"), 5);
  assert.strictEqual(await r.frameIdOf(7, "/apex/"), 6);
  await assert.rejects(r.frameIdOf(7, "force.com/"), /matches 2 frames/);
});

test("a frame is found by the CSS selector of its iframe", async () => {
  const r = rig();
  r.tab.add(5, REPORT, "rpt", "report");
  assert.strictEqual(await r.frameIdOf(7, "#rpt"), 5);
  assert.strictEqual(await r.frameIdOf(7, "iframe[name=report]"), 5);
  await assert.rejects(r.frameIdOf(7, "#nothing"), /no frame matches/);
});

test("two frames of one address keep their own numbers across a replacement", async () => {
  const r = rig();
  r.tab.add(5, REPORT + "?n=1", "a", "a");
  r.tab.add(6, REPORT + "?n=2", "b", "b");
  r.frameNum(7, 5);
  r.frameNum(7, 6);
  await r.syncFrames(7);
  r.tab.drop(5);
  r.tab.drop(6);
  r.tab.add(15, REPORT + "?n=3", "a", "a");
  r.tab.add(16, REPORT + "?n=4", "b", "b");
  assert.strictEqual(await r.frameIdOf(7, "f1"), 15);
  assert.strictEqual(await r.frameIdOf(7, "f2"), 16);
});
