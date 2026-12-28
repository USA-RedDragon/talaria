"use strict";
// One tracker per mounted chat panel. Keys are opaque: only a contiguous
// run starting at the server's first unread reply can advance the marker.
window.HubReadMarker = (() => {
  const client = crypto.randomUUID ? crypto.randomUUID() : String(Date.now()) + Math.random();
  const panels = new Set();
  let focused;
  function focus(panel) {
    if (focused === panel) return;
    focused?.pause();
    focused = panel;
    panel?.check();
  }
  function marker({api, backend, session, subagent, log, shown, rows, open}) {
    const url = "/api/sessions/" + encodeURIComponent(backend) + "/" + encodeURIComponent(session) + "/read" +
      (subagent ? "?subagent=" + encodeURIComponent(subagent) : "");
    let generation = 0, active = false, saving = false, frame = 0, mark, pending = [];
    let events, lastFrame = 0, reading;
    const since = new Map();
    function pause() {
      cancelAnimationFrame(frame);
      frame = lastFrame = 0;
      since.clear();
    }
    function start(withWindow = false) {
      stop();
      active = true;
      panels.add(panel);
      focus(panel);
      events = new AbortController();
      const opts = { signal: events.signal };
      const select = e => {
        if (e.target.closest?.(".mc, .main") === log.closest?.(".mc, .main")) focus(panel);
      };
      for (const name of ["pointerdown", "wheel", "focusin"]) {
        document.addEventListener(name, select, {...opts, capture: true, passive: true});
      }
      for (const name of ["blur", "pagehide"]) window.addEventListener(name, pause, opts);
      for (const name of ["focus", "pageshow"]) window.addEventListener(name, check, opts);
      document.addEventListener("visibilitychange", () => document.hidden ? pause() : check(), opts);
      return refresh(withWindow ? "1" : "");
    }
    function visible(node, bounds) {
      if (!node?.isConnected) return false;
      const r = node.getBoundingClientRect();
      const x = (r.left + r.right) / 2;
      if (!r.width || !r.height || r.bottom < Math.max(0, bounds.top) + 10 ||
          r.bottom > Math.min(innerHeight, bounds.bottom)) return false;
      // Includes clipping by an outer Activity scroller, the phone drawer,
      // dialogs and the floating Jump button, not just the log's viewport.
      const hit = document.elementFromPoint(x, r.bottom - 2);
      // The transparent ::before bridge to this reply's hover controls
      // crosses the bottom border. A button or any other overlay still blocks.
      return node.contains(hit) || (hit === node.nextElementSibling && !!hit?.classList.contains("acts"));
    }
    function check() {
      if (!active || !mark || focused !== panel) return;
      const list = mark.next_key ? rows(mark.next_key) : [];
      const start = list.findIndex(r => r.key === mark.next_key);
      pending = start < 0 ? [] : list.slice(start);
      if (since.size) {
        const bounds = log.getBoundingClientRect();
        if (!pending.length || !visible(pending[0].node, bounds)) pause();
      }
      if (pending.length && !frame && !saving) frame = requestAnimationFrame(sample);
    }
    function sample(now) {
      frame = 0;
      // A suspended animation clock (locked screen, sleeping computer) is
      // not evidence the message stayed in view, even if focus survived.
      // On Linux performance.now() can stop during sleep. Use wall time
      // only to detect a break; the dwell itself uses the animation clock.
      const wall = Date.now();
      if (Math.abs(wall - lastFrame) > 250) since.clear();
      lastFrame = wall;
      if (document.hidden || !document.hasFocus() || !log.isConnected) return pause();
      const bounds = log.getBoundingClientRect();
      const visibleKeys = new Set();
      let key;
      for (const row of pending) {
        if (!shown() || !visible(row.node, bounds)) break;
        visibleKeys.add(row.key);
        if (!since.has(row.key)) since.set(row.key, now);
        if (now - since.get(row.key) >= 1000) key = row.key;
      }
      for (const k of since.keys()) if (!visibleKeys.has(k)) since.delete(k);
      if (key) save(key);
      else if (pending.length) frame = requestAnimationFrame(sample);
    }
    async function save(key) {
      const g = generation;
      saving = true;
      try {
        const result = await api("PUT", url, {key, client_id: client});
        if (g !== generation) return;
        mark = result;
        marker.sidebar?.(result);
      } catch (_) { /* Retry only after another dwell. */ }
      finally {
        if (g === generation) { saving = false; since.clear(); check(); }
      }
    }
    async function refresh(window = "") {
      if (!active) return;
      const g = ++generation;
      reading?.abort();
      const request = reading = new AbortController();
      saving = false;
      try {
        const result = await api("GET", window ? url + (subagent ? "&" : "?") + "window=" + window : url, undefined, {signal: request.signal});
        if (g !== generation) return;
        const initial = !mark;
        const {window: _, ...state} = result;
        mark = state;
        if (initial) await open(window === "1" ? result : state);
        check();
        if (g === generation) return result;
      } catch (_) { /* Offline: do not advance an unknown position. */ }
      finally { if (reading === request) reading = null; }
    }
    function stop() {
      active = false;
      panels.delete(panel);
      if (focused === panel) focus([...panels].at(-1));
      generation++;
      reading?.abort();
      reading = null;
      events?.abort();
      pause();
      mark = null;
      pending = [];
    }
    async function changed(d) {
      if (d.backend_id !== backend || d.session_id !== session || (d.subagent_id || "") !== (subagent || "")) return;
      if (d.client_id === client || (mark?.seen_at && d.seen_at && d.seen_at < mark.seen_at)) return;
      generation++;
      reading?.abort();
      reading = null;
      saving = false;
      pause();
      const initial = !mark;
      mark = d;
      // Once open, the new cursor governs future reads, not this visit's line.
      if (initial) await open(mark);
      check();
    }
    const panel = {start, stop, check, refresh, changed, pause, reconnect: () => { if (!reading && !saving) refresh(); }};
    return panel;
  }
  marker.changed = d => {
    if (!d) return;
    marker.sidebar?.(d);
    for (const p of panels) p.changed(d);
  };
  marker.reconnect = () => { for (const p of panels) p.reconnect(); };
  return marker;
})();

// HubChatList adds to the chat list what the hub keeps per user: pinned
// chats, unread replies and chats that wait on the user, with the marks and
// menu entries for them. It also runs the new chat menu: "+" starts a chat
// in the sandbox, the arrow next to it picks the sandbox or a computer.
// ctx: api, el, toast(text), banner(text, bad), refresh(), exportChat(b,
// s, title), computers(), newChat(), pickFolder(computer), me().
window.HubChatList = (ctx) => {
  const { api, el } = ctx;
  const $ = (id) => document.getElementById(id);
  const I = window.HubIcons;
  const base = (s) => "/api/sessions/" + encodeURIComponent(s.backend_id) + "/" + encodeURIComponent(s.id);
  const needsText = { approval: "Approval", question: "Question" };

  // mark is the dot before a chat's name: green while it runs, blue for a
  // reply the user has not seen.
  function mark(s) {
    const m = el("span", "mark" + (s.running ? " running" : s.unread ? " unread" : ""));
    if (s.running) m.title = "Working";
    else if (s.unread) m.title = "New reply";
    m.setAttribute("aria-hidden", "true");
    return m;
  }

  // tail is what follows a chat's name: a badge when it waits on the user,
  // and a pin when pinned.
  function tail(s) {
    const out = [];
    if (needsText[s.needs]) {
      const n = el("span", "needs", needsText[s.needs]);
      n.title = s.needs === "approval" ? "Waiting for your approval" : "A question needs your answer";
      out.push(n);
    }
    if (s.pinned) {
      const p = el("span", "pin");
      p.title = "Pinned";
      p.append(I.icon("pin"));
      out.push(p);
    }
    return out;
  }

  function label(s) {
    const bits = [];
    if (s.running) bits.push("working");
    else if (s.unread) bits.push("new reply");
    if (needsText[s.needs]) bits.push("waits for your " + (s.needs === "approval" ? "approval" : "answer"));
    if (s.pinned) bits.push("pinned");
    return bits.join(", ");
  }

  async function post(s, path, body, fail) {
    try {
      await api("POST", base(s) + path, body);
      ctx.refresh();
      return true;
    } catch (e) {
      ctx.banner(fail + e.message, true);
      return false;
    }
  }

  const pin = (s, on) => post(s, "/pin", { pinned: on }, on ? "Could not pin: " : "Could not unpin: ").then((ok) => {
    if (ok) { s.pinned = on; ctx.toast(on ? "Pinned" : "Unpinned"); }
  });

  // Only this explicit action can mark through a gap. The hub chooses the
  // current tail; a hand-set unread reminder never rewinds the row key.
  async function read(s, unread) {
    try {
      const result = await api("PUT", base(s) + "/read", { unread: !!unread });
      s.unread = !!result.unread;
      window.HubReadMarker.changed(result);
    } catch (e) {
      ctx.banner("Could not mark as " + (unread ? "unread: " : "read: ") + e.message, true);
    }
  }

  // menu returns the chat menu entries this module adds.
  function menu(s, close) {
    const b = (text, fn) => {
      const x = el("button", "", text);
      x.type = "button";
      x.setAttribute("role", "menuitem");
      x.onclick = (e) => { e.stopPropagation(); close(); fn(); };
      return x;
    };
    return {
      top: [
        b(s.pinned ? "Unpin" : "Pin to top", () => pin(s, !s.pinned)),
        b(s.unread ? "Mark as read" : "Mark as unread", () => { read(s, !s.unread).then(ctx.refresh); }),
      ],
      export: b("Export as Markdown", () => ctx.exportChat(s.backend_id, s.id, s.title)),
    };
  }

  // The new chat menu.
  const menuBox = $("newmenu");
  const chev = $("newchev");
  function closeNew() {
    menuBox.hidden = true;
    chev.setAttribute("aria-expanded", "false");
  }
  function openNew() {
    menuBox.replaceChildren();
    const add = (ico, name, desc, on, fn) => {
      const x = el("button");
      x.type = "button";
      x.setAttribute("role", "menuitem");
      x.disabled = !on;
      const t = el("span", "t");
      t.append(el("span", "", name), el("small", "", desc));
      x.append(I.icon(ico), t);
      x.onclick = (e) => { e.stopPropagation(); closeNew(); fn(); };
      menuBox.append(x);
    };
    add("box", "Sandbox", "No access to your files", true, () => ctx.newChat());
    for (const c of ctx.computers()) {
      add("monitor", c.name, c.online ? "Pick a folder next" : "Offline", c.online, () => ctx.pickFolder(c));
    }
    menuBox.hidden = false;
    chev.setAttribute("aria-expanded", "true");
    const first = menuBox.querySelector("button:not(:disabled)");
    if (first) first.focus();
  }
  chev.onclick = (e) => { e.stopPropagation(); if (menuBox.hidden) openNew(); else closeNew(); };
  menuBox.addEventListener("keydown", (e) => {
    const items = Array.from(menuBox.querySelectorAll("button:not(:disabled)"));
    const i = items.indexOf(document.activeElement);
    if (e.key === "ArrowDown" || e.key === "ArrowUp") {
      e.preventDefault();
      const n = items.length;
      if (n) items[(i + (e.key === "ArrowDown" ? 1 : n - 1) + n) % n].focus();
    } else if (e.key === "Escape") {
      e.preventDefault();
      e.stopPropagation();
      closeNew();
      chev.focus();
    }
  });
  document.addEventListener("click", (e) => { if (!menuBox.hidden && !e.composedPath().includes(menuBox)) closeNew(); });

  // showChevron shows the arrow only when the user has computers to pick.
  function showChevron(on) {
    chev.hidden = !on;
    $("split").classList.toggle("one", !on);
    $("newchat").title = on ? "New chat in the Sandbox (Ctrl+Shift+O)" : "New chat (Ctrl+Shift+O)";
  }

  return { mark, tail, label, menu, read, pin, showChevron, closeNew, newOpen: () => !menuBox.hidden };
};