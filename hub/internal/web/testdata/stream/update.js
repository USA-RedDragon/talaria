"use strict";
// usage: node update.js update.js
// A page that takes its state from the page stream learns of a release from
// the stream's hello: it reloads at a quiet moment (hidden, or a minute with
// no input and nothing in progress), never while the user is busy, and saves
// the draft first. It asks /api/me for nothing on a timer.
const assert = require("assert");
const { load } = require("./harness.js");

const make = (o) => {
  const listeners = {};
  const document = { hidden: false, documentElement: { classList: { add() {}, remove() {} } }, addEventListener: (t, f) => { (listeners[t] = listeners[t] || []).push(f); } };
  const intervals = [];
  const calls = { reload: 0, api: 0, flush: 0 };
  const store = (o && o.store) || {};
  const state = { busy: false, version: "v1" };
  const w = load([process.argv[2]], {
    document, navigator: {}, location: { hash: "", reload: () => { calls.reload++; } },
    sessionStorage: { setItem(k, v) { store[k] = v; }, getItem: (k) => (k in store ? store[k] : null), removeItem(k) { delete store[k]; } },
    setInterval: (fn, ms) => { intervals.push({ fn, ms }); return intervals.length; },
    getSelection: () => null, JSON,
  });
  w.win.document = document;
  const u = w.win.HubUpdate({
    api: async () => { calls.api++; return { version: "v2" }; },
    pushing: () => !(o && o.polling),
    version: () => state.version,
    busy: () => state.busy,
    flush: async () => { calls.flush++; },
    save: () => ({}),
  });
  const tick = async (ms) => { w.advance(ms); for (let i = 0; i < 5; i++) await Promise.resolve(); intervals.filter((x) => x.ms === 5000).forEach((x) => x.fn()); for (let i = 0; i < 8; i++) await Promise.resolve(); };
  return { ...w, u, store, calls, state, document, listeners, intervals, tick };
};

(async () => {
  // The same release changes nothing.
  {
    const p = make();
    p.u.seen("v1");
    await p.tick(120000);
    assert.strictEqual(p.calls.reload, 0);
  }
  // A new release named by the stream: with the tab hidden it reloads at once,
  // after saving the draft.
  {
    const p = make();
    p.document.hidden = true;
    p.u.seen("v2");
    await p.tick(10);
    assert.strictEqual(p.calls.reload, 1);
    assert.strictEqual(p.calls.flush, 1, "the draft was saved first");
  }
  // A visible page that is busy does not reload, for as long as it is busy;
  // it does when it is quiet for a minute.
  {
    const p = make();
    p.state.busy = true;
    p.u.seen("v2");
    await p.tick(120000);
    assert.strictEqual(p.calls.reload, 0, "busy: no reload");
    p.state.busy = false;
    await p.tick(5000);
    assert.strictEqual(p.calls.reload, 1, "quiet: reload");
  }
  // On the page stream nothing asks /api/me on a timer or when the tab shows.
  {
    const p = make();
    p.intervals.filter((x) => x.ms !== 5000).forEach((x) => x.fn());
    (p.listeners.visibilitychange || []).forEach((f) => f());
    await p.tick(10 * 60000);
    assert.strictEqual(p.calls.api, 0, "no /api/me");
  }
  // A page with no stream still checks, as before.
  {
    const p = make({ polling: true });
    p.intervals.filter((x) => x.ms === 5 * 60000).forEach((x) => x.fn());
    await p.tick(10);
    assert.strictEqual(p.calls.api, 1);
  }
  // A page that just reloaded for a release and still sees the hub name it (a
  // replica not updated yet) does not reload again, a loop of reloads.
  {
    const p = make();
    p.document.hidden = true;
    p.u.seen("v2");
    await p.tick(10);
    assert.strictEqual(p.calls.reload, 1);
    const again = make({ store: p.store });
    again.document.hidden = true;
    again.u.seen("v2");
    await again.tick(10);
    assert.strictEqual(again.calls.reload, 0, "reloaded again for the same release at once");
    again.u.seen("v3");
    await again.tick(10);
    assert.strictEqual(again.calls.reload, 1, "a newer release still reloads");
  }
  console.log("ok");
})().catch((e) => { console.error(e); process.exit(1); });
