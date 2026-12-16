"use strict";
// HubStick keeps the reader's place in a scrolling log. A reader at the end
// stays at the end, however the log's height or its content changes. A
// reader above it stays on the same message. Only the reader moves between
// the two: scrolling away from the end, or back to within gap pixels of it,
// or pin() and release() for a click that means the same.
//
// Whether the log follows the end (pinned) is the reader's decision and
// nothing else's: any scroll up that the reader makes (a wheel, a touch, a
// key, a drag of the scrollbar), by however little, lets go of the end at
// once and stays let go until the reader scrolls down to within gap pixels
// of the end themselves, or calls pin() (the jump button, a message sent).
// A scroll event that comes with no reader, and one whose scrollTop did not
// change, never pins; a layout change never does either.
//
// A scroll event that the layout caused is not the reader. A composer that
// grows lays the log out at an in-between height first; the browser clamps
// scrollTop there and fires an event, after the layout has settled, for a
// scrollTop nobody chose, and it looks like the reader scrolling up. Such an
// event comes with a change of the log's own height or a shorter content,
// or soon after one, and sync() undoes it. Every other scroll is the
// reader's, whatever moved it: heard() is called for a wheel, a touch, a
// navigation key or a press on the scrollbar, and its scrolls count for a
// while even next to a layout change; find in page, focus moving to a link
// and a jump to an anchor have no such call and count on their own. Content
// that grows below does not make a scroll the layout's: a reply streams.
//
// A chat just opened is at its end until the reader acts in it. Until
// then a scroll nobody announced is undone, whatever the layout did: the
// browser can still be moving the log for the chat shown before (a
// touchpad's fling, a smooth scroll), and that is not the reader reading
// this chat. It ends with the reader's first wheel, touch, pointer or key
// (heard), o.fresh ms (default 1000) after drawn() says the chat's
// history is on the page, or 15 s after the open.
//
// o.probe(log) returns {n, off}: the first message in view and how far its
// top is below the top of the log, or null. o.place(n, log) returns that
// distance now, or null when n is gone. o.changed() runs when the state
// the reader sees may have changed.
window.HubStick = (log, o) => {
  const gapMax = o.gap || 24;
  const changed = o.changed || (() => {});
  const now = o.now || Date.now;
  const hold = o.hold || 1200;
  let until = 0;
  // grace is how many frames the reader's gesture is still heard for, however
  // late they come: a busy machine draws a frame every few hundred ms, and a
  // scroll the browser applies a frame after the wheel is the reader's even
  // when the page judges it after until has passed.
  let grace = 0;
  let judging = false;
  let graceId = 0;
  const hearing = (t) => t < until || grace > 0;
  // way is the direction the reader's gesture heard until `until` goes in:
  // -1 up, 1 down, 0 not known (a drag of the scrollbar, a press).
  let way = 0;
  let pinned = true;
  let anchor = null;
  const settle = o.settle || 600;
  let rec = { h: 0, c: 0, top: 0 };
  let resized = -Infinity;
  const freshFor = o.fresh || 1000;
  let fresh = 0;
  // acted says the reader acted in the log since the last reset.
  let acted = false;
  // trail keeps the last moves of the log since the last reset, for a
  // report of a view that left the end without the reader.
  let trail = [];
  const keep = (what) => {
    if (trail.length >= 40) trail.shift();
    trail.push({ what, t: Math.round(now() - opened), top: Math.round(log.scrollTop), h: log.scrollHeight, c: log.clientHeight, pinned });
  };
  let opened = now();

  const gap = () => log.scrollHeight - log.scrollTop - log.clientHeight;
  const note = () => {
    if (log.clientHeight !== rec.c) resized = now();
    rec = { h: log.scrollHeight, c: log.clientHeight, top: log.scrollTop };
  };
  // layoutMoved says a scroll that the reader did not announce came from the
  // layout: the log changed height, shrank, or did so just before.
  const layoutMoved = (r = rec) => log.clientHeight !== r.c || log.scrollHeight < r.h || now() - resized < settle;
  const take = () => { anchor = pinned ? null : o.probe(log); };
  const set = (top) => { log.scrollTop = top; note(); };

  // sync is for after anything that may have changed the log's size or its
  // content, and for a log that was not shown: it puts the log back where
  // the reader is.
  function sync() {
    flushScroll();
    if (log.hidden) { changed(); return; }
    if (pinned) {
      if (gap() < 1) note();
      else if (held()) { note(); pinSoon(); } else set(log.scrollHeight);
      return;
    }
    // The reader scrolled and the scroll event has not come yet: the log is
    // where the reader put it, and putting it back at the anchor would undo
    // the reader's scroll.
    // scrolled() may call sync() (the layout moved the log, not the reader): judging says this sync came
    // from it, so it does not judge the same scroll again, for ever.
    if (!judging && hearing(now()) && Math.abs(log.scrollTop - rec.top) >= 1) {
      judging = true;
      try { scrolled(); } finally { judging = false; }
      if (pinned || !anchor) return;
    }
    const at = anchor ? o.place(anchor.n, log) : null;
    if (at === null) {
      take();
      note();
      return;
    }
    const d = at - anchor.off;
    if (d >= 1 || d <= -1) set(log.scrollTop + d);
    else note();
  }

  // scrolled is for each scroll event of the log.
  // from is the record the log had when the scroll event came, for a call a
  // frame later: the page may have noted a new place since.
  function scrolled(from) {
    if (log.hidden) return;
    const r = from || rec;
    const top = log.scrollTop;
    if (Math.abs(top - r.top) < 1) return;
    const t = now();
    // A log that got shorter and now sits at its new end went up because
    // the browser clamped scrollTop to the shorter log (a reply that ends
    // draws shorter, a box folds above the reader), even while the reader
    // scrolls: that move is the layout's, not the reader's, and counting it
    // as the reader's sends the reader as far again into older rows (seen
    // in Firefox with a slow wheel: 3800 px).
    const clamped = top < r.top && log.scrollHeight < r.h && gap() < 1;
    // said: the reader was heard when this scroll came.
    const said = hearing(t) && !clamped;
    if (said) until = Math.max(until, t + 300);
    // A log at its end thrown to its very top while its content changed,
    // with no wheel, touch, key or press: the page redrew it (a snapshot
    // empties the log and fills it again, which drops scrollTop to 0), not
    // the reader leaving the end, at any time after the open.
    else if (clamped || layoutMoved(r) || (pinned && t < fresh) || (pinned && !held() && top < 1 && log.scrollHeight !== r.h)) { keep("undo"); sync(); return; }
    const up = top < r.top;
    // The reader moved the log by top - r.top from where the anchor was.
    // What lies above the anchor may have changed size since the scroll
    // came (older rows put in, a box of them laid out, an image above):
    // keep the reader's move and undo that, or the reader lands that far
    // off (seen with a finger on a slow phone: 3500 px into older rows).
    if (anchor && !pinned && Math.abs(log.scrollTop - top) < 1) {
      const at = o.place(anchor.n, log);
      const d = at === null ? 0 : at - (anchor.off - (top - r.top));
      if (d >= 1 || d <= -1) {
        keep("kept");
        log.scrollTop = top + d;
      }
    }
    note();
    // The reader decides, by what they did and which way: a scroll up that
    // the reader made lets go of the end however short it is, and a scroll
    // down that the reader made takes the end again only within gapMax of
    // it. A scroll up that nobody announced lets go only from a real
    // distance from the end (find in page, a jump to an anchor): a tap's
    // jitter or a sub-pixel scrollTop after layout keeps a reader at the end
    // pinned. No scroll down that nobody announced pins.
    const g = gap();
    const was = pinned;
    // A scroll that leaves the log far from its end unpins whoever made
    // it. A scroll up that leaves it at its end is a layout's clamp (a log
    // that grew taller), not a reader leaving it.
    if (pinned && (g >= gapMax || (up && g >= 1 && said && way <= 0))) pinned = false;
    else if (!pinned && !up && said && way >= 0 && g < gapMax) pinned = true;
    if (was !== pinned) keep("scroll");
    take();
    changed();
  }

  // scrollSoon is scrolled() once per frame: a wheel or a touch sends many
  // scroll events a frame, and each need not read the layout.
  let waiting = null;
  // flushScroll judges a scroll that waits for its frame now: anything that
  // moves the log or reads where it is must know first whether the reader
  // moved it, or it would put the log back where the reader left it.
  function flushScroll() {
    if (!waiting) return;
    const from = waiting;
    waiting = null;
    scrolled(from);
  }
  function scrollSoon() {
    // A fling goes on after the finger lifts: each of its scroll events
    // keeps the log the reader's a little longer.
    const t = now();
    if (t < dragUntil) dragUntil = Math.max(dragUntil, t + coast);
    if (waiting) return;
    waiting = rec;
    // After the frame is drawn, when the layout is clean again: a scroll event
    // comes before the frame's writes, and what it reads would lay them out.
    frame(() => later(() => { flushScroll(); if (pinned) pinSoon(); }));
  }

  // drag says a finger is on the log (true) or lifted from it (false). While
  // it is on, and while the fling it started goes on, the finger owns the
  // log: a log at its end is not put back there, or a finger that moves a
  // few pixels a frame would never get away from the end (each move undone
  // by the next frame's pin). Whether it left the end is for its scroll
  // events to tell, as for any scroll; a log still at its end is put there
  // once the finger and its fling are done.
  let dragUntil = 0;
  const coast = 150;
  function drag(on) {
    dragUntil = on ? now() + 8000 : now() + coast;
    if (!on && pinned) pinSoon();
  }
  const held = () => now() < dragUntil;

  // heard says the reader is scrolling, for ms (default hold) from now, up
  // (way < 0), down (way > 0) or in a way not known (0).
  function heard(ms, dir) {
    until = now() + (ms || hold);
    way = dir < 0 ? -1 : dir > 0 ? 1 : 0;
    const id = ++graceId;
    grace = 1;
    frame(() => frame(() => frame(() => { if (id === graceId) grace = 0; })));
    fresh = 0;
    acted = true;
  }

  // frame runs fn at the start of the next frame, where the layout of the
  // last one is clean, so what it reads costs no layout of its own.
  const frame = (fn) => {
    if (o.raf) o.raf(fn);
    else if (typeof requestAnimationFrame === "function") requestAnimationFrame(fn);
    else fn();
  };

  const later = (fn) => (o.raf || typeof setTimeout !== "function" ? fn() : setTimeout(fn, 0));

  // pinSoon is pin() for a write that streams in: a pinned log is put at its
  // end at the start of the next frame, not right after the write, which
  // would lay the page out again for each write. The ResizeObserver of the
  // page has already moved the log within the frame that drew the write.
  let pinQueued = false;
  function pinSoon() {
    if (pinQueued || !pinned) return;
    pinQueued = true;
    frame(() => {
      pinQueued = false;
      flushScroll();
      // Under a finger the pin waits for the next frame.
      if (pinned && held()) pinSoon();
      else if (pinned && gap() >= 1) pin();
    });
  }

  function pin() {
    // The reader asked for the end: a wheel or a fling still going on does
    // not take it back.
    until = 0;
    grace = 0;
    way = 0;
    pinned = true;
    anchor = null;
    set(log.scrollHeight);
    changed();
  }

  // arrive is for a reader who scrolls down while the log is already at its
  // end, or within gapMax of it, where no scroll event comes to say so.
  function arrive() {
    if (pinned || log.hidden || gap() >= gapMax) return;
    keep("arrive");
    pin();
  }

  function release() {
    keep("release");
    pinned = false;
    take();
    note();
    changed();
  }

  // look takes the place the log shows now, for a caller that moved it.
  function look(target) {
    note();
    // Where the reader is now is theirs: it lets go of the end when it is
    // away from it, and never takes the end (only the reader's own scroll
    // down to it, or pin(), does).
    if (gap() >= gapMax) pinned = false;
    keep("look");
    // Opening at New anchors the line itself, not the partially visible
    // row above it whose contents may still grow. The next scroll takes
    // a normal reading anchor again.
    if (!pinned && target) anchor = { n: target, off: o.place(target, log) };
    else take();
    changed();
  }

  // reset is for a log that now shows another chat: the reader is at its
  // end, and a scroll the old chat's swipe was still heard for is not the
  // reader's (emptying the log drops scrollTop to 0).
  function reset() {
    until = 0;
    opened = now();
    fresh = opened + 15000;
    acted = false;
    trail = [];
    pin();
  }

  // drawn says the chat's history is on the page: a chat just opened is
  // the reader's to move freshFor ms from now.
  function drawn() {
    if (fresh > now()) fresh = Math.min(fresh, now() + freshFor);
  }

  // settled says the log has taken in its latest size and no layout
  // change is recent, so a scroll now is the reader's.
  const settled = () => log.clientHeight === rec.c && now() - resized >= settle && now() >= fresh;

  return { settled, sync, scrolled, scrollSoon, heard, drag, pin, pinSoon, release, arrive, look, reset, drawn, refresh: changed, pinned: () => pinned,
    acted: () => acted, hearing: () => now() < until, held, trail: () => trail.slice() };
};
