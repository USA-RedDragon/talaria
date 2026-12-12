"use strict";
// HubReconcile decides what a page keeps of itself when a snapshot
// replaces what it shows, so that the chat ends up as a fresh load of it
// would show it, plus the messages this page is still sending and the
// place the reader scrolled to.
window.HubReconcile = (() => {
  // idOf is the ID the page knows a pending input of the snapshot by: the
  // one it sent it under, or the hub's own for an input from elsewhere.
  const idOf = (p) => p.submission_id || p.id;

  // A message the hub accepted stays on screen this long when a snapshot
  // does not show it yet: Hermes stores a steered or queued message only
  // when its turn ends, and the hub's own copy of the chat, or another
  // replica's, may not know it.
  const keepFor = 10 * 60 * 1000;

  // steerText is the user's words of a row Hermes stored for a steer, or
  // null for another row. A steer has no submission ID: its row is the
  // steer marker around the text (HubOrigin.unwrapSteer), and the steers
  // one tool batch read share one row, joined by newlines.
  function steerText(m) {
    const o = window.HubOrigin;
    if (!o) return null;
    const r = o.row(m);
    const inner = o.unwrapSteer(r.text);
    if (inner !== r.text) return String(inner);
    return r.display_kind === "steer" ? r.text.trim() : null;
  }

  // words are a message's words without the lines that name its files.
  const words = (text) => String((window.HubAttach ? window.HubAttach.split(String(text)).text : text) || "").trim();

  // inSteer tells whether text is one or more whole lines of a steer row.
  const inSteer = (row, text) => row === text || row.startsWith(text + "\n") || row.endsWith("\n" + text) || row.includes("\n" + text + "\n");

  // carry tells what to do with each message this page has sent and the
  // snapshot does not account for: "done" when the snapshot's transcript
  // has it (it started), "adopt" with the index of its entry in the
  // snapshot's pending list, or "again" when the snapshot knows nothing of
  // it and the page shows it again as sending. That holds for a message
  // still in flight and for one the hub accepted lately (a steer, a queued
  // or held message): the snapshot is the hub's word for it only when it
  // lists it or shows it started. A message the hub refused is not carried.
  function carry(local, snap, now) {
    const started = new Set();
    // Each user row's words with when it was stored (ms, 0 when unknown).
    const typed = [];
    const steers = [];
    // A row Hermes no longer counts (an inactive copy) proves nothing.
    const msgs = (snap.messages || []).filter((m) => m && m.active !== 0 && m.active !== false);
    for (const m of msgs) {
      if (m.submission_id) started.add(m.submission_id);
      if (m.display_metadata && m.display_metadata.submission_id) started.add(m.display_metadata.submission_id);
      // One stored row for several steers names each (steer_parts).
      const parts = m.display_metadata && m.display_metadata.steer_parts;
      if (Array.isArray(parts)) for (const x of parts) if (x && x.submission_id) started.add(x.submission_id);
    }
    // Every user row counts, not only the last few: a long turn stores a
    // queued message where it read it, maybe hundreds of rows back.
    for (const m of msgs) {
      if (m.role !== "user") continue;
      const at = typeof m.timestamp === "number" ? m.timestamp * 1000 : 0;
      if (typeof m.text === "string") typed.push([m.text.trim(), at]);
      // The words as the chat shows them: without what Hermes adds around them.
      const o = window.HubOrigin;
      let v = null;
      try { v = o ? o.classify(m) : null; } catch (_) { /* a page without the notice cards */ }
      if (v && typeof v.text === "string") typed.push([words(v.text), at]);
      const s = steerText(m);
      if (s !== null) steers.push([s, at]);
    }
    // stored tells whether the transcript has a message the hub accepted
    // at sent: a row with its words stored after it was sent (a minute of
    // slack for clocks), so the same words sent earlier do not count.
    const stored = (text, sent) => {
      const t = String(text || "").trim();
      if (t === "") return false;
      const w = words(t);
      const late = (at) => !at || !sent || at >= sent - 60000;
      return typed.some(([x, at]) => (x === t || x === w) && late(at)) || steers.some(([s, at]) => inSteer(s, t) && late(at));
    };
    // storedFiles tells whether the transcript has a message of files alone
    // (no words, so nothing to match by words): a row stored after it was
    // sent that names each of its files, as the hub's file note does.
    const storedFiles = (p) => {
      const names = (p.files || []).map((f) => f && f.name).concat((p.atts || []).map((a) => a && a.name)).filter(Boolean);
      if (!names.length || words(p.text) !== "") return false;
      const late = (at) => !at || !p.at || at >= p.at - 60000;
      const rows = typed.concat(steers);
      return names.every((n) => rows.some(([x, rat]) => x.includes(n) && late(rat)));
    };
    const pending = snap.pending || [];
    const at = now === undefined ? Date.now() : now;
    const out = [];
    for (const p of local) {
      const lately = !!p.id && !!p.at && at - p.at < keepFor;
      if (!p.inflight && !lately) continue;
      const i = pending.findIndex((x) => idOf(x) === p.id || x.id === p.id);
      if (started.has(p.id) || (!p.inflight && (stored(p.text, p.at) || storedFiles(p)))) out.push({ p, act: "done" });
      else if (i >= 0) out.push({ p, act: "adopt", at: i });
      else out.push({ p, act: "again" });
    }
    return out;
  }

  // readSteers gives take(text, id), which tells whether the running turn of
  // the snapshot has read a steer: Hermes lists a steer as steering until the
  // turn ends, and stores it where the turn read it, after a tool result, so
  // the row shows it there and it is not drawn again at the end. A row that
  // merged several steers names each in display_metadata.steer_parts, and the
  // steer's submission ID is matched there, whatever the text. A row without
  // parts is matched by its lines: only the open turn's rows count (after its
  // prompt, the last user row that is not a steer), and each read steer
  // answers one take.
  function readSteers(snap) {
    const msgs = (snap && snap.messages) || [];
    const ids = new Set();
    for (const m of msgs) {
      const parts = m && m.role === "user" && m.display_metadata && m.display_metadata.steer_parts;
      if (Array.isArray(parts)) for (const x of parts) if (x && x.submission_id) ids.add(x.submission_id);
    }
    // Each steer row as its lines, oldest row first.
    const rows = [];
    for (let i = msgs.length - 1; i >= 0; i--) {
      const m = msgs[i];
      if (!m || m.role !== "user") continue;
      const s = steerText(m);
      if (s === null) break;
      if (m.display_metadata && Array.isArray(m.display_metadata.steer_parts)) continue;
      rows.unshift(s.split("\n"));
    }
    return (text, id) => {
      if (!snap || !snap.running) return false;
      if (id && ids.has(id)) return true;
      const want = String(text || "").trim().split("\n");
      if (want.join("") === "") return false;
      for (const lines of rows) {
        for (let i = 0; i + want.length <= lines.length; i++) {
          if (want.every((w, k) => lines[i + k] === w)) {
            // Taken: the same words sent twice match the next one.
            lines.splice(i, want.length);
            return true;
          }
        }
      }
      return false;
    };
  }

  // storedIds are the submission IDs the transcript of a snapshot shows: an
  // input with one of them has started, whatever the pending list still says.
  function storedIds(snap) {
    const ids = new Set();
    for (const m of (snap && snap.messages) || []) {
      if (!m || m.role !== "user" || m.active === 0 || m.active === false) continue;
      const md = m.display_metadata || {};
      for (const id of [m.submission_id, md.submission_id]) if (id) ids.add(id);
      if (Array.isArray(md.steer_parts)) for (const x of md.steer_parts) if (x && x.submission_id) ids.add(x.submission_id);
    }
    return ids;
  }

  // anchor remembers where a reader who is not at the end of the log is:
  // the message row in view and where it starts (place), and the distance
  // to the end of the log for a page that has no row to name. It is null
  // for a reader at the end.
  const anchor = (log, pinned, place) => (pinned ? null : { dist: log.scrollHeight - log.scrollTop, place: place || null });

  // restore scrolls the log back to an anchor, and reports whether it did.
  // find gives the place's row's distance from the top of the log now, or
  // null when the row is not there; then the distance to the end stands.
  function restore(log, kept, find) {
    if (kept === null) return false;
    const at = kept.place && find ? find(kept.place) : null;
    if (at === null || at === undefined) log.scrollTop = Math.max(0, log.scrollHeight - kept.dist);
    else log.scrollTop += at - kept.place.off;
    return true;
  }

  return { idOf, carry, readSteers, storedIds, anchor, restore };
})();
