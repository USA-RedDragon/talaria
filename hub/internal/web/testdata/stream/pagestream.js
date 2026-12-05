"use strict";
// usage: node pagestream.js eventstream.js pagestream.js
// The page stream: one stream for the page, opened with the feeds it asked for,
// opened again with the chat in view when that changes, closed after the tab
// has been hidden a moment and opened when it is shown.
const assert = require("assert");
const { load } = require("./harness.js");

const doc = () => {
  const l = {};
  return { hidden: false, addEventListener: (t, f) => { (l[t] = l[t] || []).push(f); }, fire: (t) => (l[t] || []).forEach((f) => f()) };
};

const make = (opt) => {
  const document = doc();
  const wl = {};
  const window = { addEventListener: (t, f) => { (wl[t] = wl[t] || []).push(f); } };
  const w = load(process.argv.slice(2), { document, window });
  const got = [];
  const h = {};
  for (const k of ["hello", "sessions.list", "claude.pool", "activity.state"]) h[k] = (d) => got.push([k, d]);
  const ps = w.win.HubPageStream({ feeds: ["scheduled", "claude"], build: () => "v1" }, h, opt);
  const last = () => w.sources[w.sources.length - 1];
  const open = () => { last().open(); w.advance(2100); };
  return { ...w, ps, document, got, last, open, fireWin: (t, e) => (wl[t] || []).forEach((f) => f(e || {})) };
};

// It opens at once, with the feeds and the build, and hands each push on.
{
  const p = make();
  assert.strictEqual(p.sources.length, 1);
  assert.strictEqual(p.last().url, "/api/stream?feeds=scheduled%2Cclaude&build=v1");
  p.open();
  p.last().send("", JSON.stringify({ kind: "hello", data: { version: "v2" } }));
  p.last().send("", JSON.stringify({ kind: "sessions.list", data: { sessions: [] } }));
  assert.deepStrictEqual(p.got.map((x) => x[0]), ["hello", "sessions.list"]);
  assert.strictEqual(p.got[0][1].version, "v2");
  assert.ok(p.ps.greeted() && p.ps.pushing());
  assert.ok(p.ps.has("hello") && !p.ps.has("claude.pool"));
  p.advance(10 * 60000);
  assert.strictEqual(p.sources.length, 1, "an open stream is left alone");
}

// A chat in view opens the stream again with that view, once for a burst of
// changes, and the same view opens nothing.
{
  const p = make();
  p.open();
  p.ps.setView("pc", "s1", "");
  p.ps.setView("pc", "s1", "m 1");
  p.advance(250);
  assert.strictEqual(p.sources.length, 2, "the burst opened one stream");
  assert.ok(p.sources[0].closed, "the old stream was closed");
  assert.strictEqual(p.last().url, "/api/stream?feeds=scheduled%2Cclaude&build=v1&view=pc/s1&model=m%201");
  p.ps.setView("pc", "s1", "m 1");
  p.advance(1000);
  assert.strictEqual(p.sources.length, 2, "the same view opens nothing");
  p.ps.setView("", "", "");
  p.advance(250);
  assert.strictEqual(p.last().url, "/api/stream?feeds=scheduled%2Cclaude&build=v1", "no chat, no view");
}

// A push of the old stream, after the view moved on, is not handed on.
{
  const p = make();
  p.open();
  const old = p.last();
  p.ps.setView("pc", "s1", "");
  p.advance(250);
  old.send("", JSON.stringify({ kind: "claude.pool", data: { backend: "pc", session: "s0" } }));
  assert.deepStrictEqual(p.got, []);
}

// A chat's activity carries no name of its chat, so one the old stream pushes in
// the moments after the view moved on (before the new stream opens) is not handed
// on: it would show the chat left as the activity of the chat opened.
{
  const p = make();
  p.ps.setView("pc", "s1", "");
  p.advance(250);
  p.open();
  const old = p.last();
  p.ps.setView("pc", "s2", "");
  old.send("", JSON.stringify({ kind: "activity.state", data: { todos: ["s1"] } }));
  assert.deepStrictEqual(p.got, [], "the old chat's activity is dropped once the view moved");
  p.advance(250);
  p.open();
  p.last().send("", JSON.stringify({ kind: "activity.state", data: { todos: ["s2"] } }));
  assert.deepStrictEqual(p.got.map((x) => x[1].todos[0]), ["s2"], "the new stream's activity is handed on");
}

// A hidden tab keeps the stream for a moment, then closes it (the hub then
// stops counting the user as looking); a shown tab opens it again, at once.
{
  const p = make();
  p.open();
  p.document.hidden = true;
  p.document.fire("visibilitychange");
  p.advance(14000);
  assert.ok(!p.last().closed, "a short hide keeps the stream");
  p.document.hidden = false;
  p.document.fire("visibilitychange");
  p.advance(30000);
  assert.strictEqual(p.sources.length, 1, "and shown again it is the same stream");
  p.document.hidden = true;
  p.document.fire("visibilitychange");
  p.advance(16000);
  assert.ok(p.last().closed, "hidden long, it closes");
  assert.strictEqual(p.sources.length, 1);
  p.ps.setView("pc", "s2", "");
  p.advance(1000);
  assert.strictEqual(p.sources.length, 1, "a hidden tab does not open one for a view");
  p.document.hidden = false;
  p.document.fire("visibilitychange");
  assert.strictEqual(p.sources.length, 2, "shown, it opens at once");
  assert.ok(p.last().url.includes("view=pc/s2"));
}

// A page that goes away lets its stream go at once; one the browser keeps and
// shows again opens it again.
{
  const p = make();
  p.open();
  p.fireWin("pagehide");
  assert.ok(p.last().closed, "pagehide closes the stream");
  p.fireWin("pageshow", { persisted: false });
  assert.strictEqual(p.sources.length, 1, "a fresh page does not open one from pageshow");
  p.fireWin("pageshow", { persisted: true });
  assert.strictEqual(p.sources.length, 2, "a restored page opens it again");
}

// Closed for good, it opens nothing.
{
  const p = make();
  p.ps.close();
  assert.ok(p.last().closed && !p.ps.pushing());
  p.document.fire("visibilitychange");
  p.advance(60000);
  assert.strictEqual(p.sources.length, 1);
}
console.log("ok");
