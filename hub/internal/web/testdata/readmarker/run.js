"use strict";
const assert = require("node:assert/strict");
const { test } = require("node:test");
const fs = require("node:fs");
const vm = require("node:vm");
const src = fs.readFileSync("static/chatlist.js", "utf8");

function fixture() {
  let time = 0, wall = 0, tick = 0;
  const frames = new Map(), calls = [], changes = [], opens = [];
  const document = Object.assign(new EventTarget(), {
    getElementById: () => new EventTarget(), hasFocus: () => true, hidden: false,
    querySelector: () => null, elementFromPoint: () => target,
  });
  const window = new EventTarget();
  const context = { window, document, crypto, AbortController, setTimeout, clearTimeout,
    innerHeight: 500, innerWidth: 400, performance: {now: () => time}, Date: {now: () => time + wall},
    requestAnimationFrame: fn => { frames.set(++tick, fn); return tick; }, cancelAnimationFrame: id => frames.delete(id) };
  vm.runInNewContext(src, context);
  const target = {}, log = {isConnected: true, contains: n => n === target, getBoundingClientRect: () => ({top: 0, bottom: 500, left: 0, right: 400})};
  const rows = [100, 250, 600].map((b, i) => ({key: "key" + i, node: {isConnected: true, contains: n => n === target,
    getBoundingClientRect() { return {left: 20, right: 380, bottom: this.bottom, height: 100, width: 360}; }, bottom: b}}));
  const mark = {backend_id: "b", session_id: "s", key: "", next_key: "key0", unread: true};
  const api = async (method, path, body) => {
    if (method === "PUT") {
      calls.push({path, ...body});
      mark.key = body.key;
      mark.next_key = rows[rows.findIndex(r => r.key === body.key) + 1]?.key || "";
    }
    return {...mark};
  };
  const options = {api, backend: "b", session: "s", log, shown: () => true, rows: () => rows,
    open: m => opens.push({...m}), divider: m => changes.push(m)};
  const advance = async ms => {
    for (let left = ms; left > 0; left -= 50) {
      time += Math.min(50, left);
      const pending = [...frames.values()]; frames.clear();
      for (const fn of pending) fn(time);
      await new Promise(resolve => setImmediate(resolve));
    }
  };
  return { window, document, calls, changes, opens, rows, options, mark, advance, resume: () => { wall += 5000; } };
}

test("only the opening read requests a window, scoped to the panel", async () => {
  const f = fixture(), paths = [];
  const marker = f.window.HubReadMarker({...f.options, subagent: "child/1", api: async (method, path) => {
    paths.push(path);
    return {...f.mark, window: {key: f.mark.next_key}};
  }});
  await marker.start(true);
  assert.equal(f.opens[0].window.key, "key0");
  await marker.refresh();
  assert.deepEqual(paths, ["/api/sessions/b/s/read?subagent=child%2F1&window=1", "/api/sessions/b/s/read?subagent=child%2F1"]);
  marker.stop();
});

test("a list refresh cannot mark the open chat read", async () => {
  const f = fixture();
  const calls = [];
  const list = f.window.HubChatList({api: async (...a) => calls.push(a)});
  const chat = {backend_id: "b", id: "s", unread: true};
  list.seen?.(chat);
  assert.equal(chat.unread, true);
  assert.deepEqual(calls, []);
});

test("only the contiguous finished ends visible for one second advance together", async () => {
  const f = fixture();
  const marker = f.window.HubReadMarker(f.options);
  await marker.start();
  await f.advance(950);
  assert.equal(f.calls.length, 0);
  await f.advance(150);
  assert.equal(f.calls.length, 1);
  assert.equal(f.calls[0].path, "/api/sessions/b/s/read");
  assert.equal(f.calls[0].key, "key1");
  assert.equal(f.changes.length, 0, "this visit's divider stays put");
  marker.stop();
});

for (const cause of ["hidden", "blur", "covered", "different panel", "gap", "screen resumes"]) {
  test(cause + " resets an unfinished dwell", async () => {
    const f = fixture();
    let shown = true;
    const marker = f.window.HubReadMarker({...f.options, shown: () => shown});
    await marker.start();
    await f.advance(750);
    const hit = f.document.elementFromPoint;
    if (cause === "hidden") f.document.hidden = true;
    if (cause === "blur") f.document.hasFocus = () => false;
    if (cause === "covered") f.document.elementFromPoint = () => null;
    if (cause === "different panel") shown = false;
    if (cause === "gap") f.rows[0].node.bottom = -1;
    if (cause === "screen resumes") f.window.dispatchEvent(new Event("pagehide"));
    else await f.advance(500);
    f.document.hidden = false;
    f.document.hasFocus = () => true;
    f.document.elementFromPoint = hit;
    shown = true;
    f.rows[0].node.bottom = 100;
    f.window.dispatchEvent(new Event("pageshow"));
    marker.check();
    await f.advance(750);
    assert.equal(f.calls.length, 0);
    await f.advance(400);
    assert.equal(f.calls.length, 1);
    marker.stop();
  });
}
test("an initial read push binds the dwell after the divider page renders", async () => {
  const f = fixture(), hub = f.window.HubReadMarker;
  let rendered = false;
  const marker = hub({...f.options,
    api: (method, ...args) => method === "GET" ? new Promise(() => {}) : f.options.api(method, ...args),
    rows: () => rendered ? f.rows : [],
    open: async () => { await Promise.resolve(); rendered = true; },
  });
  marker.start();
  hub.changed({...f.mark, client_id: "other"});
  await f.advance(1200);
  assert.equal(f.calls.length, 1);
  marker.stop();
});

test("remote reads never reposition an open or parked panel", async () => {
  const f = fixture(), hub = f.window.HubReadMarker;
  const marker = hub(f.options);
  await marker.start();
  await f.advance(1100);
  const pushed = {...f.mark, client_id: f.calls[0].client_id, next_key: ""};
  hub.changed(pushed);
  hub.changed({...pushed, client_id: "other", subagent_id: "child"});
  assert.equal(f.changes.length, 0);
  hub.changed({...pushed, client_id: "other", key: "key2"});
  assert.equal(f.changes.length, 0);
  assert.equal(f.opens.length, 1);
  marker.stop();
  hub.changed({...pushed, client_id: "other"});
  assert.equal(f.changes.length, 0);
});

test("reconnecting refreshes a child's own position, not the main chat", async () => {
  const f = fixture(), hub = f.window.HubReadMarker;
  const marker = hub({...f.options, subagent: "child/1"});
  await marker.start();
  await f.advance(1100);
  assert.equal(f.calls[0].path, "/api/sessions/b/s/read?subagent=child%2F1");
  f.mark.key = "key2";
  f.mark.next_key = "";
  hub.reconnect();
  await f.advance(100);
  assert.equal(f.changes.length, 0);
  assert.equal(f.opens.length, 1);
  marker.stop();
});

test("a read push supersedes an in-flight mobile reconnect read", async () => {
  const f = fixture(), hub = f.window.HubReadMarker;
  let reads = 0, signal, finish;
  const marker = hub({...f.options, api: (method, path, body, meta) => {
    if (method !== "GET" || ++reads === 1) return f.options.api(method, path, body);
    signal = meta?.signal;
    return new Promise(resolve => { finish = resolve; });
  }});
  await marker.start();
  f.document.hidden = true;
  f.document.dispatchEvent(new Event("visibilitychange"));
  f.document.hidden = false;
  f.document.dispatchEvent(new Event("visibilitychange"));
  hub.reconnect();
  hub.reconnect();
  assert.equal(reads, 2, "keep one reconnect walk in flight");
  hub.changed({...f.mark, client_id: "other", key: "key2", next_key: ""});
  assert.equal(signal?.aborted, true, "cancel the superseded transcript walk");
  finish({...f.mark});
  await f.advance(1300);
  assert.equal(f.calls.length, 0, "a stale reconnect result must not start another dwell");
  marker.stop();
});

test("the focused panel alone advances when parent and child are both visible", async () => {
  const f = fixture();
  const parent = f.window.HubReadMarker(f.options);
  const child = f.window.HubReadMarker({...f.options, subagent: "lane"});
  await parent.start();
  await child.start();
  await f.advance(1200);
  assert.deepEqual(f.calls.map(c => c.path), ["/api/sessions/b/s/read?subagent=lane"]);
  child.stop();
  await f.advance(1200);
  assert.equal(f.calls[1].path, "/api/sessions/b/s/read");
  parent.stop();
});

test("a visibility gap between animation frames does not count as reading", async () => {
  const f = fixture();
  const marker = f.window.HubReadMarker(f.options);
  await marker.start();
  await f.advance(800);
  f.rows[0].node.bottom = -10;
  marker.check();
  f.rows[0].node.bottom = 100;
  marker.check();
  await f.advance(400);
  assert.equal(f.calls.length, 0);
  marker.stop();
});

test("manual menu actions use the authoritative marker API, without a device clock", async () => {
  const f = fixture(), calls = [];
  const list = f.window.HubChatList({api: async (method, path, body) => {
    calls.push([method, path, body.unread]);
    assert.equal(body.at, undefined);
    return {backend_id: "b", session_id: "s", unread: body.unread};
  }});
  const chat = {backend_id: "b", id: "s", unread: true};
  await list.read(chat, false);
  await list.read(chat, true);
  assert.deepEqual(calls, [["PUT", "/api/sessions/b/s/read", false], ["PUT", "/api/sessions/b/s/read", true]]);
});

test("a failed initial read is retried on reconnect before counting a dwell", async () => {
  const f = fixture(), hub = f.window.HubReadMarker;
  let offline = true;
  const marker = hub({...f.options, api: (...args) => {
    if (offline) throw new Error("offline");
    return f.options.api(...args);
  }});
  await marker.start();
  await f.advance(1300);
  assert.equal(f.calls.length, 0);
  offline = false;
  hub.reconnect();
  await f.advance(1300);
  assert.equal(f.opens.length, 1);
  assert.equal(f.calls.length, 1);
  marker.stop();
});

test("one uncertain second after resuming a suspended animation clock does not count", async () => {
  const f = fixture();
  const marker = f.window.HubReadMarker(f.options);
  await marker.start();
  await f.advance(900);
  f.resume();
  await f.advance(250);
  assert.equal(f.calls.length, 0);
  await f.advance(900);
  assert.equal(f.calls.length, 1);
  marker.stop();
});
