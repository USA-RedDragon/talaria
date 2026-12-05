"use strict";
// HubPageStream is the one connection an open page keeps to the hub (GET
// /api/stream). Everything the page shows that changes on its own reaches it
// as a push on this stream: the hub's release (hello), the chat list and
// places, scheduled jobs, leftovers, memory notes, computers, devices,
// Claude accounts, and for the chat in view its activity, its place and the
// account its next turn runs on. The page never asks for any of it on a timer.
//
// The stream is also the page's presence: while it is open with a chat in
// view the hub marks the user present in that chat. So the stream is closed
// when the tab has been hidden for a moment (the hub then stops counting the
// user as looking) and opened again when it is shown, which also brings a
// fresh copy of everything missed. A change of the chat in view opens it
// again with the new view; nothing about the view lives in a hub replica.
//
// ctx.feeds: the feed names to ask for. ctx.build(): the release this page
// loaded with. h[kind](data) takes the push of that kind. o.hideAfter: ms
// hidden before the stream closes (default 15 s); o.viewDelay: ms a change of
// view waits for the next one (default 200).
window.HubPageStream = (ctx, h, o) => {
  const opt = o || {};
  const hideAfter = opt.hideAfter === undefined ? 15000 : opt.hideAfter;
  const viewDelay = opt.viewDelay === undefined ? 200 : opt.viewDelay;
  let view = { b: "", s: "", model: "" };
  let st = null;
  let closed = false;
  let hideTimer = 0;
  let viewTimer = 0;
  const got = new Set();

  function url() {
    const q = ["feeds=" + encodeURIComponent((ctx.feeds || []).join(","))];
    if (ctx.build) q.push("build=" + encodeURIComponent(ctx.build()));
    if (view.b && view.s) {
      q.push("view=" + encodeURIComponent(view.b) + "/" + encodeURIComponent(view.s));
      if (view.model) q.push("model=" + encodeURIComponent(view.model));
    }
    return "/api/stream?" + q.join("&");
  }

  function open() {
    if (closed || st) return;
    const mine = { hello: false, s: null, view };
    mine.s = window.HubStream(url(), {
      message: (m) => {
        if (st !== mine) return;
        let e;
        try { e = JSON.parse(m.data); } catch (_) { return; }
        if (!e || !e.kind) return;
        if (e.kind === "hub.reconnect") { mine.s.moving(); return; }
        if (e.kind === "hello") mine.hello = true;
        // A chat's activity names no chat: from a stream opened for another view
        // it is the activity of the chat the page left.
        if (e.kind === "activity.state" && mine.view !== view) return;
        got.add(e.kind);
        const f = h[e.kind];
        if (f) f(e.data);
      },
      lost: () => { if (h.lost) h.lost(); },
      back: () => { if (h.back) h.back(); },
      healthy: () => { if (h.healthy) h.healthy(); },
      failed: () => { if (h.failed) h.failed(); },
    }, { showAfter: 10000, noEarly: true });
    st = mine;
  }

  function shut() {
    if (!st) return;
    const s = st;
    st = null;
    s.s.close();
  }

  document.addEventListener("visibilitychange", () => {
    clearTimeout(hideTimer);
    hideTimer = 0;
    if (document.hidden) {
      if (hideAfter >= 0) hideTimer = setTimeout(() => { hideTimer = 0; if (document.hidden) shut(); }, hideAfter);
    } else {
      open();
    }
  });

  // A page that is going away lets its connection go at once, so a page that
  // loads next (a reload) has the browser's few connections to the hub, and the
  // hub clears the presence now. A page the browser keeps (back-forward cache)
  // opens it again when it is shown.
  window.addEventListener("pagehide", () => { clearTimeout(viewTimer); shut(); });
  window.addEventListener("pageshow", (e) => { if (e.persisted) open(); });

  function reopen() {
    viewTimer = 0;
    shut();
    if (!document.hidden) open();
  }

  open();
  return {
    // setView says which chat the page shows (model: the chat's model, for the
    // account its next turn runs on). A change opens the stream again.
    setView(b, s, model) {
      const next = { b: b || "", s: s || "", model: model || "" };
      if (next.b === view.b && next.s === view.s && next.model === view.model) return;
      view = next;
      clearTimeout(viewTimer);
      viewTimer = setTimeout(reopen, viewDelay);
    },
    // has is whether a push of the kind came since the page loaded.
    has: (kind) => got.has(kind),
    // pushing is whether the page takes its state from the stream, so it asks
    // for nothing on a timer, on a tab shown or on the network back. The
    // stream opens again by itself; one that cannot (h.failed) is the page's
    // cue to read what it shows once.
    pushing: () => !closed,
    // greeted is whether the open stream has said hello.
    greeted: () => !!st && st.hello,
    close() { closed = true; clearTimeout(hideTimer); clearTimeout(viewTimer); shut(); },
  };
};
