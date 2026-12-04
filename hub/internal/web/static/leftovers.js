"use strict";
// HubLeftovers is the Leftovers page (#/leftovers): the files and folders
// agents of every chat created and kept, biggest first, with its link in
// the sidebar. It is the only place they show; a chat never shows them.
// Nothing is deleted without the user's choice, and every delete asks
// first. Who made an item shows as the subagent's task name, never its ID.
// Rows are grouped by chat; each group's "Tidy up" asks that chat's agent to
// review its leftovers (POST /api/leftovers/<backend>/tidy) and reports what
// it deleted and kept. A chat that runs a turn is not an error: the hub
// queues the review for the turn's end. Text from Hermes is only ever set
// with textContent.
//
// setup(ctx) gives it the page's api(method, path, body), el and
// chatHash(backend, session). size, age and byLabel are pure, for the node
// test.
window.HubLeftovers = (() => {
  const KB = 1024, MB = KB * 1024, GB = MB * 1024;
  const byLen = 28;
  let ctx = null;
  let page = null;

  function size(b) {
    b = Math.max(0, Number(b) || 0);
    if (b >= GB) return (b / GB).toFixed(1) + " GB";
    if (b >= MB) return Math.round(b / MB) + " MB";
    if (b >= KB) return Math.round(b / KB) + " KB";
    return b + " B";
  }

  // age is how long ago a Unix time in seconds was, from now (ms).
  function age(sec, now) {
    const t = Number(sec) || 0;
    if (t <= 0) return "";
    const s = Math.max(0, (now === undefined ? Date.now() : now) / 1000 - t);
    if (s < 60) return "just now";
    if (s < 3600) return Math.round(s / 60) + " min ago";
    if (s < 86400) return Math.round(s / 3600) + " h ago";
    return Math.round(s / 86400) + " d ago";
  }

  const idLike = /^(?:sa-|subagent[-_]|\d{8}_\d{6}_)[\w-]*$/i;

  // byLabel is who made an item, for "by:": the subagent's task name cut
  // to byLen characters with an ellipsis, or "" for the chat's own agent.
  // An ID is never shown.
  function byLabel(it) {
    const name = String((it && it.by_name) || "").split(/\s+/).filter(Boolean).join(" ");
    if (!name || idLike.test(name) || (it && name === it.by)) return "";
    const r = Array.from(name);
    return r.length <= byLen ? name : r.slice(0, byLen).join("").trim() + "…";
  }

  const key = (it) => (it.backend_id || "") + "\n" + it.chat + "\n" + it.path;
  const gkey = (it) => (it.backend_id || "") + "\n" + it.chat;
  const plural = (n) => (n === 1 ? "1 item" : n + " items");

  // groups splits the items by chat, the biggest chat first. A chat whose
  // Tidy up is on screen stays listed with no items left.
  function groups(items, tidy) {
    const by = new Map();
    for (const it of items) {
      let g = by.get(gkey(it));
      if (!g) {
        g = { key: gkey(it), backend: it.backend_id, chat: it.chat, sid: it.session_id, title: it.chat_title || "Untitled chat", machine: it.machine, items: [], size: 0 };
        by.set(g.key, g);
      }
      g.items.push(it);
      g.size += it.size || 0;
    }
    for (const [k, t] of tidy) {
      if (!by.has(k)) by.set(k, { key: k, backend: t.backend, chat: t.chat, sid: t.sid, title: t.title, machine: t.machine, items: [], size: 0 });
    }
    return [...by.values()].sort((a, b) => b.size - a.size || a.title.localeCompare(b.title));
  }

  function withText(it) {
    const c = String(it.command || "").trim();
    if (!c) return it.tool || "";
    const r = Array.from(c);
    return r.length <= 80 ? c : r.slice(0, 80).join("") + "…";
  }

  function icon(name) { return window.HubIcons.icon(name); }

  // facts is the line under a path: size, by, with, created (card) or
  // size, age, by, with, machine (page; the group header names the chat).
  function facts(el, it, list) {
    const f = el("div", "lo-facts");
    const fact = (label, value, tag) => {
      if (!value) return;
      const s = el("span", "");
      s.append(label + " ", value && typeof value === "object" ? value : el(tag || "b", "", value));
      f.append(s);
    };
    fact("size", size(it.size));
    if (list) fact("age", age(it.time).replace(/ ago$/, ""));
    const by = byLabel(it);
    if (by) {
      const b = el("b", "lo-by", by);
      if (by !== it.by_name) b.title = it.by_name;
      fact("by:", b);
    }
    fact("with", withText(it), "code");
    if (!list) fact("created", age(it.time));
    if (list) fact("on", it.machine);
    return f;
  }

  function post(path, body) {
    return ctx.api("POST", path, body);
  }

  // Page is the Leftovers page and its sidebar link.
  function Page() {
    const root = document.getElementById("leftovers");
    const nav = document.getElementById("leftnav");
    const count = document.getElementById("leftsize");
    let data = { items: [], total_size: 0 };
    let shown = false;
    let loaded = false;
    let confirmFor = "";
    let errs = new Map();
    let timer = 0;
    // tidy is where each chat's Tidy up is, by group key: phase queued
    // (waits for the chat's turn), busy (the agent reviews), done or error.
    const tidy = new Map();

    function badge() {
      const n = (data.items || []).length;
      nav.hidden = !n && !shown;
      count.textContent = n ? size(data.total_size) : "";
      nav.classList.toggle("on", shown);
    }

    // pushed takes the leftovers as the hub pushes them over the page stream;
    // a page that has them reads them only after its own change.
    let pushedOnce = false;
    function pushed(d) {
      if (!d || !Array.isArray(d.items)) return;
      pushedOnce = true;
      data = d;
      loaded = true;
      badge();
      if (shown) draw();
    }

    async function refresh() {
      try {
        data = await ctx.api("GET", "/api/leftovers");
        loaded = true;
      } catch (_) {
        return false;
      }
      badge();
      if (shown) draw();
      return true;
    }

    function soon() {
      clearTimeout(timer);
      timer = setTimeout(refresh, 300);
    }

    async function show() {
      shown = true;
      root.hidden = false;
      badge();
      draw();
      if (!pushedOnce) await refresh();
    }

    function hide() {
      shown = false;
      confirmFor = "";
      root.hidden = true;
      badge();
    }

    async function del(it) {
      const k = key(it);
      errs.delete(k);
      try {
        await post("/api/leftovers/" + encodeURIComponent(it.backend_id) + "/delete", { chat: it.chat, path: it.path });
        data.items = data.items.filter((x) => key(x) !== k);
        data.total_size = data.items.reduce((a, x) => a + (x.size || 0), 0);
      } catch (e) {
        errs.set(k, "Not deleted: " + e.message);
      }
      confirmFor = "";
      draw();
      badge();
      await refresh();
    }

    async function keep(it) {
      const k = key(it);
      errs.delete(k);
      try {
        const r = await post("/api/leftovers/" + encodeURIComponent(it.backend_id) + "/keep", { chat: it.chat, paths: [it.path] });
        if (((r && r.kept) || []).includes(it.path)) {
          it.user = "keep";
          } else errs.set(k, "Not kept: it is gone or not this chat's");
      } catch (e) {
        errs.set(k, "Not kept: " + e.message);
      }
      draw();
    }


    const pollFirst = 700, pollEvery = 2000, pollSlow = 5000, pollFails = 5;

    // startTidy asks the group's chat to review its leftovers and follows
    // the review until its turn has ended.
    async function startTidy(g) {
      const old = tidy.get(g.key);
      if (old) clearTimeout(old.timer);
      const t = { phase: "busy", backend: g.backend, chat: g.chat, sid: g.sid, title: g.title, machine: g.machine,
        before: g.items.map((it) => it.path), n: g.items.length, at: 0, msg: "", timer: 0, fails: 0, since: Date.now() };
      tidy.set(g.key, t);
      draw();
      try {
        const r = await post("/api/leftovers/" + encodeURIComponent(g.backend) + "/tidy", { chat: g.chat });
        t.sid = (r && r.session_id) || t.sid;
        t.phase = r && r.state === "queued" ? "queued" : "busy";
      } catch (e) {
        fail(t, e.message);
        return;
      }
      draw();
      later(t, pollFirst);
    }

    function fail(t, msg) {
      clearTimeout(t.timer);
      t.phase = "error";
      t.msg = msg || "the hub did not answer";
      draw();
    }

    function later(t, ms) {
      clearTimeout(t.timer);
      t.timer = setTimeout(() => poll(t), ms);
    }

    async function poll(t) {
      if (tidy.get(gkey({ backend_id: t.backend, chat: t.chat })) !== t) return;
      let st;
      try {
        st = await ctx.api("GET", "/api/leftovers/" + encodeURIComponent(t.backend) + "/tidy?session=" + encodeURIComponent(t.sid));
      } catch (e) {
        if (++t.fails >= pollFails) fail(t, e.message);
        else later(t, pollEvery);
        return;
      }
      t.fails = 0;
      const state = (st && st.state) || "idle";
      if (state === "failed") return fail(t, (st && st.message) || "the chat did not take the review");
      if (state === "queued" || state === "running") {
        const phase = state === "queued" ? "queued" : "busy";
        if (phase !== t.phase) {
          t.phase = phase;
          draw();
        }
        later(t, Date.now() - t.since > 120000 ? pollSlow : pollEvery);
        return;
      }
      // The turn ended: what is left is what the agent kept.
      if (!(await refresh())) return fail(t, "could not read what changed. Reload the page");
      const left = new Set((data.items || []).filter((it) => gkey(it) === gkey({ backend_id: t.backend, chat: t.chat })).map((it) => it.path));
      t.kept = new Set(t.before.filter((p) => left.has(p)));
      t.deleted = t.before.length - t.kept.size;
      t.phase = "done";
      t.at = Date.now();
      draw();
    }

    function status(el, t, retry) {
      const s = el("div", "gstat");
      s.setAttribute("role", "status");
      switch (t.phase) {
      case "busy":
        s.append("The agent is going through " + plural(t.n) + "…");
        break;
      case "queued":
        s.append("The chat is working. The review starts when its turn ends.");
        break;
      case "done":
        s.classList.add("done");
        s.append("✓ Deleted " + t.deleted + ", kept " + t.kept.size + " · " + (age(t.at / 1000) || "just now"));
        break;
      case "error": {
        s.classList.add("err");
        s.append("Can’t tidy: " + t.msg + " ");
        const r = el("button", "", "Retry");
        r.type = "button";
        r.onclick = retry;
        s.append(r);
        break;
      }
      default:
        return null;
      }
      return s;
    }

    function tidyButton(el, g, t) {
      const b = el("button", "tidy");
      b.type = "button";
      b.title = "Ask this chat’s agent to review its leftovers now";
      if (t && (t.phase === "busy" || t.phase === "queued")) {
        b.disabled = true;
        b.setAttribute("aria-busy", "true");
        b.append(el("span", "spin"), t.phase === "busy" ? "Reviewing…" : "Queued — runs when the chat is free");
        return b;
      }
      b.append(icon("tidy"), "Tidy up");
      b.disabled = !g.items.length;
      b.onclick = () => startTidy(g);
      return b;
    }

    function draw() {
      const el = ctx.el;
      const scroll = root.querySelector(".sched-scroll");
      const top = scroll ? scroll.scrollTop : 0;
      root.replaceChildren();
      const s = el("div", "sched-scroll");
      const w = el("div", "sched-wrap");
      const items = data.items || [];
      for (const [b, msg] of Object.entries(data.errors || {})) w.append(el("p", "sched-err", b + ": " + msg));
      const head = el("div", "lo-ph lo-top");
      head.append(el("h1", "", "Leftovers"));
      const tot = el("span", "lo-total");
      if (items.length) tot.append(el("b", "", size(data.total_size)), " in " + plural(items.length) + " · biggest first");
      else if (loaded) tot.textContent = "0 B in 0 items";
      head.append(tot);
      w.append(head);
      const gs = groups(items, tidy);
      if (!gs.length) {
        const list = el("div", "lo-panel");
        const e = el("div", "lo-empty");
        if (!loaded) e.append(el("p", "", "Loading…"));
        else {
          e.append(icon("checkcircle"), el("p", "big", "No leftovers"),
            el("p", "", "Nothing that an agent created is still on disk. Items appear here when an agent keeps or hands over a file or folder."));
        }
        list.append(e);
        w.append(list);
      }
      for (const g of gs) {
        const t = tidy.get(g.key);
        const lock = !!t && (t.phase === "busy" || t.phase === "queued");
        const box = el("section", "lo-group");
        const h = el("div", "lo-gh");
        const gt = el("div", "gt");
        let name = g.title;
        if (ctx.chatHash && g.sid) {
          name = el("a", "", g.title);
          name.href = ctx.chatHash(g.backend, g.sid);
        }
        gt.append(name, el("span", "sub", plural(g.items.length) + " · " + size(g.size)));
        h.append(gt, tidyButton(el, g, t));
        const st = t && status(el, t, () => startTidy(g));
        if (st) h.append(st);
        box.append(h);
        for (const it of g.items) {
          const k = key(it);
          const r = el("div", "lo-row");
          r.append(el("div", "lo-path", it.path));
          r.append(facts(el, it, true));
          if (errs.has(k)) r.append(el("div", "lo-err", errs.get(k)));
          const side = el("div", "lo-side");
          if (confirmFor === k) {
            const c = el("div", "lo-confirm");
            c.append(el("span", "", "Delete " + size(it.size) + " from disk?"));
            const y = el("button", "danger", "Delete");
            y.type = "button";
            y.onclick = () => { y.disabled = true; del(it); };
            const n = el("button", "", "Cancel");
            n.type = "button";
            n.onclick = () => { confirmFor = ""; draw(); };
            c.append(y, n);
            side.append(c);
          } else {
            const d = el("button", "danger", "Delete");
            d.type = "button";
            d.setAttribute("aria-label", "Delete " + it.path);
            d.disabled = lock;
            d.onclick = () => { confirmFor = k; draw(); };
            if (it.kept || it.user === "keep" || (t && t.kept && t.kept.has(it.path))) {
              const kd = el("span", "lo-kept", "Kept");
              if (it.kept === "agent" && it.decision && it.decision.reason) kd.title = it.decision.reason;
              side.append(kd);
            }
            else {
              const kb = el("button", "", "Keep");
              kb.type = "button";
              kb.setAttribute("aria-label", "Keep " + it.path);
              kb.onclick = () => { kb.disabled = true; keep(it); };
              side.append(kb);
            }
            side.append(d);
          }
          r.append(side);
          box.append(r);
        }
        w.append(box);
      }
      const note = el("p", "lo-note", "Tidy up asks that chat’s agent to review its leftovers now and delete or keep each one. Items you kept stay kept.");
      if (items.length) w.append(note);
      s.append(w);
      root.append(s);
      s.scrollTop = top;
    }

    return { show, hide, refresh, soon, pushed };
  }

  function setup(c) {
    ctx = c;
    if (document.getElementById("leftovers")) page = Page();
    return page;
  }

  return { setup, size, age, byLabel, key };
})();
