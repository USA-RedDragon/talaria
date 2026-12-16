"use strict";
// HubCompanion makes the Companion an ordinary chat with a few additions: its
// line above Pinned in the chat list, the Why footer and the actions on its
// notes (chatview.js calls note() for a row that carries display_metadata.
// companion), the "Replying to" chip over the message box, the header menu
// of what it watches, and the Send that forks a chat from a note instead of
// sending to the feed. The log, the rows, the composer and the send are the
// chat's own; the hub keeps the notes' live state (GET /api/companion/state),
// since a stored row never changes. A hub whose agent has no Companion (the
// state answers unsupported) shows none of this.
//
// setup(ctx): api, el, chatHash(b, s), view() (the open chat), openChat(b, s)
// -> Promise of the chat once it has loaded, deliver(chat, text), clearInput,
// setInput(text), focusInput, redraw() (the chat list), mark(s), ago(iso),
// banner(text, bad).
window.HubCompanion = (() => {
  const ID = "companion";
  const S = { supported: false, dead: false, backend: "", st: null, latest: null, sess: null, version: null, target: undefined, was: false, sending: false, menu: false, chip: false, loading: null };
  let ctx = null;
  const recs = new Set();
  const $ = (id) => document.getElementById(id);
  const I = () => window.HubIcons;

  const notes = () => (S.st && S.st.notes) || {};
  const live = () => Array.from(recs).filter((r) => r.node.isConnected);
  const backendOf = (base) => decodeURIComponent((String(base || "").split("/")[3]) || "");
  const day = (at, long) => {
    const d = new Date(at * 1000);
    return isNaN(d) ? "" : d.toLocaleDateString(undefined, long ? { weekday: "short", month: "short", day: "numeric" } : { month: "short", day: "numeric" });
  };
  const shortOf = (raw) => {
    const t = String(raw || "").replace(/\s+/g, " ").trim();
    const first = t.split(/(?<=[.!?])\s/)[0] || t;
    return first.length > 34 ? first.slice(0, 33).trimEnd() + "…" : first;
  };

  function sparkle(cls) {
    const s = I().icon("sparkle");
    if (cls) s.setAttribute("class", cls);
    return s;
  }

  // ---- state
  async function load(version) {
    if (!ctx || S.dead) return;
    if (S.loading) { S.again = true; return; }
    S.loading = true;
    try {
      const q = (S.backend ? "?backend=" + encodeURIComponent(S.backend) : "") + (version ? (S.backend ? "&" : "?") + "v=" + encodeURIComponent(version) : "");
      const previous = S.st;
      const st = await ctx.api("GET", "/api/companion/state" + q);
      // Opening the menu refreshes it. A settings write may already have
      // replaced its state while that older GET was in flight.
      if (S.st !== previous) {
        S.again = true;
      } else {
        S.supported = true;
        S.backend = st.backend || S.backend;
        S.st = st;
        S.latest = st.latest || null;
      }
    } catch (e) {
      if (e && (e.status === 404 || /no Companion/.test(e.message || ""))) { S.supported = false; S.dead = true; }
    } finally {
      S.loading = null;
    }
    renderAll();
    ctx.redraw();
    if (S.again) { S.again = false; load(S.version); }
  }

  // listed is called with each chat list the page takes: the Companion's own
  // update says its state may have changed.
  function listed(sessions) {
    if (!ctx || S.dead) return;
    const s = S.backend ? sessions.find((x) => x.id === ID && x.backend_id === S.backend) : sessions.find((x) => x.id === ID);
    S.sess = s || null;
    const v = s ? s.updated_at + "|" + s.message_count : "none";
    if (S.version !== v) { S.version = v; load(v); }
  }

  const isCompanion = (s) => !!s && s.id === ID && (!S.backend || s.backend_id === S.backend);
  const active = () => {
    const v = ctx && ctx.view();
    return !!(S.supported && v && v.session === ID && v.backend === S.backend);
  };

  // ---- sidebar line
  function line(q, current) {
    if (!S.supported) return null;
    if (q && !"companion".includes(q)) return null;
    const s = S.sess;
    const unread = !!(s && s.unread && !s.running);
    const row = ctx.el("div", "item cmp" + (unread ? " unread" : "") + (current ? " active" : ""));
    row.dataset.key = S.backend + "\n" + ID;
    const a = ctx.el("a", "go");
    a.href = ctx.chatHash(S.backend, ID);
    a.draggable = false;
    if (s) a.append(ctx.mark(s));
    const col = ctx.el("span", "col");
    const name = ctx.el("span", "name");
    name.append(sparkle("sp"), "Companion");
    col.append(name, ctx.el("span", "where", S.latest && S.latest.text ? S.latest.text.replace(/\s+/g, " ") : "Nothing yet"));
    a.append(col);
    const w = s ? ctx.ago(s.updated_at) : "";
    const when = ctx.el("span", "when", S.latest ? w : "");
    a.append(when);
    a.setAttribute("aria-label", "Companion" + (unread ? ", new note" : ""));
    a.onclick = () => ctx.openSide(false);
    row.append(a);
    return [row, ctx.el("div", "cmprule")];
  }

  // ---- a note in the log
  function why(rec) {
    const w = rec.meta.why;
    if (!w || !w.reason) return null;
    const d = ctx.el("div", "why");
    d.append("Why: " + w.reason);
    if (w.title) {
      d.append(" · from ");
      const a = ctx.el("a", "src", "“" + w.title + "”");
      if (w.session_id) a.href = ctx.chatHash(rec.backend || S.backend, w.session_id);
      d.append(a);
      if (w.date) d.append(", " + w.date);
    } else if (w.date) d.append(" · " + w.date);
    return d;
  }

  function forkIcon() {
    const s = I().icon("fork");
    return s;
  }

  function btn(text, cls, fn) {
    const b = ctx.el("button", cls || "", text);
    b.type = "button";
    b.onclick = fn;
    return b;
  }

  function actions(rec) {
    const id = rec.meta.note_id;
    const n = notes()[id] || { state: "open" };
    const box = ctx.el("div", "nacts");
    const reply = btn("Reply", "", () => retarget(id));
    reply.dataset.act = "reply";
    reply.style.marginLeft = "auto";
    if (n.state !== "open" && n.state) {
      const done = ctx.el("span", "done", n.state_text || "Done. It won't come back.");
      const undo = btn("Undo", "undo", () => act(id, "undo"));
      box.append(done, undo, reply);
    } else if (rec.snooze) {
      box.append(ctx.el("span", "lbl", "Remind me"),
        btn("Tomorrow", "", () => { rec.snooze = false; act(id, "snooze", "tomorrow"); }),
        btn("Friday", "", () => { rec.snooze = false; act(id, "snooze", "friday"); }),
        btn("Next week", "", () => { rec.snooze = false; act(id, "snooze", "next_week"); }),
        btn("Cancel", "quiet", () => { rec.snooze = false; renderAll(); }));
    } else {
      box.append(btn("Done", "", () => act(id, "done")),
        btn("Snooze", "", () => { rec.snooze = true; renderAll(); }),
        btn("Not interested", "quiet", () => act(id, "mute")), reply);
    }
    return box;
  }

  function render(rec) {
    for (const p of rec.parts || []) p.remove();
    rec.parts = [];
    const add = (n) => { if (n) { rec.node.append(n); rec.parts.push(n); } };
    add(why(rec));
    if (rec.origin) {
      const f = ctx.el("div", "fork");
      f.dataset.origin = ID;
      f.dataset.at = String(rec.at || 0);
      f.append(forkIcon(), "Note from the ");
      const a = ctx.el("a", "src", "Companion");
      a.href = ctx.chatHash(rec.backend || S.backend, ID);
      f.append(a);
      add(f);
      return;
    }
    add(actions(rec));
    const n = notes()[rec.meta.note_id];
    if (n && n.chat_id) {
      const f = ctx.el("div", "fork");
      f.append(forkIcon(), "Continued in ");
      const a = ctx.el("a", "src", "“" + (n.chat_title || "chat") + "”");
      a.href = ctx.chatHash(S.backend, n.chat_id);
      f.append(a);
      add(f);
    }
  }

  // note is called by chatview.js for an assistant row with a Companion note.
  function note(node, meta, row, base) {
    if (!ctx || !meta || typeof meta !== "object") return;
    const origin = meta.origin_session === ID;
    const rec = { node, meta, origin, at: row && row.timestamp, backend: backendOf(base), raw: node.raw };
    node.classList.add("cmpnote");
    for (const r of recs) if (r.node === node) recs.delete(r);
    recs.add(rec);
    render(rec);
    if (origin) scanFork();
    else if (S.st) renderChip();
    emptyCheck();
  }

  function renderAll() {
    for (const r of Array.from(recs)) { if (!r.node.isConnected && !r.node.parked) { /* kept: a parked chat's rows are off the page */ } render(r); }
    sync();
  }

  async function act(id, action, until) {
    try {
      const body = { note_id: id, action, backend: S.backend };
      if (until) body.until = until;
      const n = await ctx.api("POST", "/api/companion/act", body);
      if (S.st) S.st.notes = Object.assign({}, S.st.notes, { [id]: n });
      renderAll();
    } catch (e) {
      ctx.banner("Could not change the note: " + e.message, true);
    }
  }

  // ---- the chip over the message box
  const newest = () => {
    const l = live().filter((r) => !r.origin);
    if (l.length) return l[l.length - 1].meta.note_id;
    return S.latest ? S.latest.note_id : "";
  };
  const target = () => (S.target === undefined ? newest() : S.target);
  const recOf = (id) => live().find((r) => r.meta.note_id === id);

  function retarget(id) {
    S.target = id;
    S.chip = false;
    renderChip();
    ctx.focusInput();
  }

  function renderChip() {
    const form = $("composer");
    let box = $("cmpchip");
    if (!active()) { if (box) box.remove(); return; }
    const t = target();
    const any = live().some((r) => !r.origin) || !!S.latest;
    if (!any && S.target === undefined) { if (box) box.remove(); return; }
    if (!box) {
      box = ctx.el("div", "cmpchipbox");
      box.id = "cmpchip";
      form.insertBefore(box, form.querySelector(".composer-row"));
    }
    box.replaceChildren();
    const chip = ctx.el("div", "replyto");
    const rec = t && recOf(t);
    const n = t && notes()[t];
    const open = ctx.el("button", "ghost cmpchip");
    open.type = "button";
    open.setAttribute("aria-haspopup", "menu");
    open.setAttribute("aria-expanded", String(S.chip));
    const lab = ctx.el("span", "t");
    if (t) {
      const b = ctx.el("b", "", rec ? shortOf(rec.node.raw) : "a note");
      lab.append("Replying to: ", b, n && n.chat_id ? " · opens its chat" : " · new chat");
    } else lab.append("No note: new chat with the Companion’s full context");
    open.append(lab, ctx.el("span", "", "▾"));
    open.querySelector("span:last-child").setAttribute("aria-hidden", "true");
    open.onclick = (e) => { e.stopPropagation(); S.chip = !S.chip; renderChip(); };
    chip.append(open);
    if (t) {
      const x = ctx.el("button", "ghost cmpclear", "✕");
      x.type = "button";
      x.setAttribute("aria-label", "Clear: start a fresh chat");
      x.onclick = () => { S.target = null; S.chip = false; renderChip(); };
      chip.append(x);
    }
    box.append(chip);
    if (S.chip) {
      const menu = ctx.el("div", "qpanel cmpmenu");
      menu.setAttribute("role", "menu");
      menu.addEventListener("keydown", (e) => { if (e.key === "Escape") { e.stopPropagation(); S.chip = false; renderChip(); } });
      const recsNow = live().filter((r) => !r.origin).reverse();
      for (const r of recsNow) {
        const id = r.meta.note_id;
        const m = ctx.el("button", "ghost");
        m.type = "button";
        m.setAttribute("role", "menuitem");
        const st = notes()[id];
        m.append((t === id ? "✓ " : "") + shortOf(r.node.raw) + " ", ctx.el("small", "", "· " + day(r.at, false) + (st && st.chat_id ? " · continued" : "")));
        m.onclick = () => retarget(id);
        menu.append(m);
      }
      const none = ctx.el("button", "ghost none", "No note: fresh chat with full context");
      none.type = "button";
      none.setAttribute("role", "menuitem");
      none.onclick = () => { S.target = null; S.chip = false; renderChip(); };
      menu.append(none);
      box.append(menu);
      const first = menu.querySelector("button");
      if (first) first.focus({ preventScroll: true });
    }
  }

  // send takes the message box's text: it forks (or reopens) the chat of the
  // chosen note, or starts a fresh one, and sends there. Nothing is sent to
  // the Companion's own chat, which holds only notes.
  async function send(ev) {
    ev.preventDefault();
    const input = $("input");
    const text = input.value.trim();
    if (!text || S.sending) return;
    S.sending = true;
    const t = target();
    try {
      const r = t
        ? await ctx.api("POST", "/api/companion/reply", { note_id: t, backend: S.backend })
        : await ctx.api("POST", "/api/companion/fresh", { backend: S.backend });
      ctx.clearInput();
      const chat = await ctx.openChat(r.backend || S.backend, r.session_id);
      // The message is that chat's now: its own composer shows and retries it,
      // so the Companion is free again before the answer comes.
      S.sending = false;
      S.target = undefined;
      load(S.version);
      ctx.deliver(chat, text);
    } catch (e) {
      S.sending = false;
      ctx.banner("Could not start the chat: " + e.message, true);
    }
  }

  // ---- the header: sub line, menu button, forked chat's link back
  function scanFork() {
    const sub = $("cmpsub");
    if (!sub) return;
    if (active()) return;
    const f = $("log").querySelector(".fork[data-origin]");
    if (!f) { sub.hidden = true; return; }
    const v = ctx.view();
    sub.replaceChildren("Continued from a ");
    const a = ctx.el("a", "", "Companion note");
    a.href = ctx.chatHash(v ? v.backend : S.backend, ID);
    sub.append(a, " · " + day(Number(f.dataset.at), false));
    sub.hidden = false;
  }

  function sync() {
    if (!ctx) return;
    const on = active();
    const sub = $("cmpsub");
    const btnEl = $("cmpbtn");
    if (btnEl) btnEl.hidden = !on;
    document.querySelector(".bar").classList.toggle("cmpbar", on);
    $("composer").classList.toggle("cmp", on);
    if (on && !S.was) { S.target = undefined; S.chip = false; load(S.version); observe(true); }
    if (!on && S.was) { observe(false); closeMenu(); const b = $("cmpchip"); if (b) b.remove(); if ($("input").placeholder === "Reply (new chat)") $("input").placeholder = "Message Talaria"; const h = $("cmphint"); if (h) h.remove(); }
    S.was = on;
    if (on) {
      $("input").placeholder = "Reply (new chat)";
      if (!$("cmphint")) {
        const h = ctx.el("span", "", "This feed holds only notes. Replies continue in their own chat.");
        h.id = "cmphint";
        $("composer").querySelector(".hint").prepend(h);
      }
      if (sub && S.st) {
        const n = S.st.watching || 0;
        sub.textContent = "Watching " + n + " thread" + (n === 1 ? "" : "s") + " · up to " + ((S.st.settings && S.st.settings.daily_cap) || 0) + " notes a day";
        sub.hidden = false;
      }
      renderChip();
      if (S.menu) renderMenu();
      emptyCheck();
    } else if (sub) {
      sub.hidden = true;
      scanFork();
    }
  }

  // ---- the empty feed
  let obs = null;
  function observe(on) {
    if (obs) { obs.disconnect(); obs = null; }
    if (!on) return;
    obs = new MutationObserver(() => emptyCheck());
    obs.observe($("log"), { childList: true });
  }

  function emptyCheck() {
    if (!active()) return;
    const log = $("log");
    const v = ctx.view();
    const has = log.querySelector(".msg");
    let w = log.querySelector(".cmpwelcome");
    if (has || !v || !v.loaded || log.querySelector(".loading")) { if (w) w.remove(); return; }
    if (w) return;
    w = ctx.el("div", "welcome cmpwelcome");
    const box = ctx.el("div", "box");
    const ic = sparkle("big");
    const sug = ctx.el("div", "sugg");
    for (const t of ["What are you tracking?", "Remind me Friday about the lease", "Stop telling me about sports"]) {
      sug.append(btn(t === "Stop telling me about sports" ? "Stop telling me about…" : t === "Remind me Friday about the lease" ? "Remind me Friday" : t, "", () => { ctx.setInput(t); ctx.focusInput(); }));
    }
    box.append(ic, ctx.el("b", "", "No notes yet"),
      ctx.el("p", "", "The Companion writes here when something from your chats is worth a nudge: a release date, an order, a deadline. You can also ask it things."), sug);
    w.append(box);
    log.append(w);
  }

  // ---- the header menu
  const panel = () => $("cmppanel");
  function closeMenu() {
    S.menu = false;
    if (panel()) panel().hidden = true;
    if ($("cmpscrim")) $("cmpscrim").hidden = true;
    if ($("cmpbtn")) { $("cmpbtn").setAttribute("aria-expanded", "false"); $("cmpbtn").classList.remove("on"); }
  }
  function openMenu() {
    S.menu = true;
    $("cmpbtn").setAttribute("aria-expanded", "true");
    $("cmpbtn").classList.add("on");
    panel().hidden = false;
    $("cmpscrim").hidden = false;
    renderMenu();
    load(S.version);
  }

  async function change(body) {
    try {
      const st = await ctx.api("POST", "/api/companion/settings", Object.assign({ backend: S.backend }, body));
      S.st = Object.assign({}, S.st, st);
      S.latest = S.st.latest || S.latest;
      renderAll();
    } catch (e) {
      ctx.banner("Couldn't save. " + e.message, true);
    }
  }

  function chips(list, onRemove) {
    const box = ctx.el("div", "cchips");
    for (const x of list) {
      const c = ctx.el("span", "cchip", x);
      const b = ctx.el("button", "", "✕");
      b.type = "button";
      b.setAttribute("aria-label", "Remove " + x);
      b.onclick = () => onRemove(x);
      c.append(b);
      box.append(c);
    }
    return box;
  }

  function sec(title, count) {
    const s = ctx.el("div", "qsec");
    const h = ctx.el("h3", "", title);
    if (count !== undefined) h.append(" ", ctx.el("span", "cnt", String(count)));
    s.append(h);
    return s;
  }

  // Settings, Companion exists only for a Hermes that says it accepts every key the section saves
  // (settings.writable): one that can read the new fields but not write them keeps the header panel.
  const WRITES = ["enabled", "digest_time", "min_gap_hours", "sources", "user_name", "github_user", "covered_add", "covered_remove"];
  function writesSettings(st) {
    const s = st && st.settings;
    return !!(s && s.sources && Array.isArray(s.writable) && WRITES.every((k) => s.writable.includes(k)));
  }

  function renderMenu() {
    const p = panel();
    if (!p || !S.st) return;
    const st = S.st;
    const moved = writesSettings(st);
    const keep = p.querySelector("input[type=text]");
    const draft = keep ? keep.value : "";
    p.replaceChildren();
    p.append(ctx.el("div", "grab"));
    const head = ctx.el("div", "qhead");
    const x = I().button("close", "Close");
    x.type = "button";
    x.onclick = closeMenu;
    head.append(ctx.el("h2", "", "Companion"), x);
    p.append(head, ctx.el("p", "qnote", moved ? "What it is following for you. Its other settings are in Settings, Companion. You can also just ask it in the chat." : "What it is watching and how often it speaks. You can also just ask it in the chat."));
    const threads = sec("Open threads", (st.threads || []).length);
    for (const t of st.threads || []) {
      const r = ctx.el("div", "qrow" + (t.muted ? " off" : ""));
      const g = ctx.el("div", "grow");
      g.append(ctx.el("b", "", t.title), ctx.el("small", "", t.sub || ""));
      r.append(g, btn(t.muted ? "Unmute" : "Mute", "", () => change({ thread_mute: { id: t.id, muted: !t.muted } })));
      threads.append(r);
    }
    // Hermes that reports settings.sources has them in Settings, Companion; an older one keeps them here.
    let legacy = [];
    if (!moved) {
  const ints = sec("Interests", (st.interests || []).length);
      ints.append(chips(st.interests || [], (v) => change({ interest_remove: v })));
      const set = sec("Settings");
      const cap = ctx.el("div", "qrow");
      const g1 = ctx.el("div", "grow");
      g1.append(ctx.el("b", "", "Notes per day"), ctx.el("small", "", (st.sent_today || 0) + " of " + ((st.settings || {}).daily_cap || 0) + " extra notes today; the morning digest doesn't count"));
      const sel = ctx.el("select");
      sel.setAttribute("aria-label", "Notes per day");
      const caps = Array.from(new Set([1, 2, 3, 5, (st.settings || {}).daily_cap].filter(Boolean))).sort((a, b) => a - b);
      for (const n of caps) {
        const o = ctx.el("option", "", String(n));
        o.value = String(n);
        sel.append(o);
      }
      sel.value = String((st.settings || {}).daily_cap || 3);
      sel.onchange = () => change({ daily_cap: Number(sel.value) });
      cap.append(g1, sel);
      const hrs = ctx.el("div", "qrow hrs");
      const g2 = ctx.el("div", "grow");
      g2.append(ctx.el("b", "", "Active hours"), ctx.el("small", "", (st.settings || {}).timezone || ""));
      const hour = (h) => String(h).padStart(2, "0") + ":00";
      const mk = (label, h, key) => {
        const i = ctx.el("input");
        i.type = "time";
        i.step = "3600";
        i.value = hour(h);
        i.setAttribute("aria-label", label);
        i.onchange = () => { const n = parseInt(i.value, 10); if (!isNaN(n)) change({ [key]: n }); };
        return i;
      };
      hrs.append(g2, mk("From", (st.settings || {}).active_start_hour, "active_start_hour"), mk("Until", (st.settings || {}).active_end_hour, "active_end_hour"));
      const qh = ctx.el("div", "qrow");
      const g3 = ctx.el("div", "grow");
      g3.append(ctx.el("b", "", "Quiet topics"));
      qh.append(g3);
      const add = ctx.el("div", "qrow");
      const inp = ctx.el("input");
      inp.type = "text";
      inp.placeholder = "Add a topic to leave alone";
      inp.setAttribute("aria-label", "Quiet topic to add");
      inp.value = draft;
      const go = () => { const v = inp.value.trim(); if (v) { inp.value = ""; change({ quiet_add: v }); } };
      inp.onkeydown = (e) => { if (e.key === "Enter") { e.preventDefault(); go(); } };
      add.append(inp, btn("Add", "", go));
      set.append(cap, hrs, qh, chips(st.quiet || [], (v) => change({ quiet_remove: v })), add);
      legacy = [ints, set];
    }
    const foot = ctx.el("div", "qfoot");
    foot.append(ctx.el("span", "grow", "Or ask: “what are you tracking?”"),
      btn("Ask", "", () => { closeMenu(); ctx.setInput("What are you tracking?"); ctx.focusInput(); }));
    p.append(threads, ...legacy, foot);
  }

  function setup(c) {
    ctx = c;
    $("cmpbtn").onclick = () => { if (S.menu) closeMenu(); else openMenu(); };
    $("cmpscrim").onclick = closeMenu;
    panel().addEventListener("keydown", (e) => { if (e.key === "Escape") { e.stopPropagation(); closeMenu(); $("cmpbtn").focus({ preventScroll: true }); } });
    document.addEventListener("click", (e) => {
      const path = e.composedPath();
      if (S.menu && !path.includes(panel()) && !e.target.closest("#cmpbtn")) closeMenu();
      if (S.chip && !path.includes($("cmpchip") || document.body.firstChild)) { S.chip = false; renderChip(); }
    });
    load(null);
  }

  // meta is the companion object of a row's display_metadata (an object or a
  // JSON string of one), or null.
  function meta(md) {
    if (typeof md === "string") { try { md = JSON.parse(md); } catch (_) { return null; } }
    const c = md && typeof md === "object" ? md.companion : null;
    if (!c || typeof c !== "object" || !c.note_id) return null;
    return Object.assign({}, c, { origin_session: md.origin_session || c.origin_session });
  }

  return { setup, meta, supported: () => S.supported, settingsReady: () => !!(S.supported && writesSettings(S.st)), backend: () => S.backend, note, listed, line, sync, send, active, isCompanion, refresh: () => load(S.version) };
})();
