"use strict";
// HubLeftovers is the Leftovers page (#/leftovers): the files and folders
// agents of every chat created and kept, biggest first, with its link in
// the sidebar. It is the only place they show; a chat never shows them.
// Nothing is deleted without the user's choice, and every delete asks
// first. Who made an item shows as the subagent's task name, never its ID.
// Text from Hermes is only ever set with textContent.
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

  function withText(it) {
    const c = String(it.command || "").trim();
    if (!c) return it.tool || "";
    const r = Array.from(c);
    return r.length <= 80 ? c : r.slice(0, 80).join("") + "…";
  }

  function icon(name) { return window.HubIcons.icon(name); }

  // facts is the line under a path: size, by, with, created (card) or
  // size, chat, age, by, machine (page).
  function facts(el, it, list) {
    const f = el("div", "lo-facts");
    const fact = (label, value, tag) => {
      if (!value) return;
      const s = el("span", "");
      s.append(label + " ", value && typeof value === "object" ? value : el(tag || "b", "", value));
      f.append(s);
    };
    fact("size", size(it.size));
    if (list) {
      let chat = it.chat_title || "Untitled chat";
      if (ctx && ctx.chatHash && it.session_id) {
        const a = el("a", "", chat);
        a.href = ctx.chatHash(it.backend_id, it.session_id);
        chat = a;
      }
      fact("chat", chat);
      fact("age", age(it.time).replace(/ ago$/, ""));
    }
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

    function badge() {
      const n = (data.items || []).length;
      nav.hidden = !n && !shown;
      count.textContent = n ? size(data.total_size) : "";
      nav.classList.toggle("on", shown);
    }

    async function refresh() {
      try {
        data = await ctx.api("GET", "/api/leftovers");
        loaded = true;
      } catch (_) {
        return;
      }
      badge();
      if (shown) draw();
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
      await refresh();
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

    function draw() {
      const el = ctx.el;
      const scroll = root.querySelector(".sched-scroll");
      const top = scroll ? scroll.scrollTop : 0;
      root.replaceChildren();
      const s = el("div", "sched-scroll");
      const w = el("div", "sched-wrap");
      const items = data.items || [];
      for (const [b, msg] of Object.entries(data.errors || {})) w.append(el("p", "sched-err", b + ": " + msg));
      const list = el("div", "lo-panel");
      const head = el("div", "lo-ph");
      head.append(el("h1", "", "Leftovers"));
      const tot = el("span", "lo-total");
      if (items.length) tot.append(el("b", "", size(data.total_size)), " in " + (items.length === 1 ? "1 item" : items.length + " items") + " · biggest first");
      else if (loaded) tot.textContent = "0 B in 0 items";
      head.append(tot);
      list.append(head);
      if (!items.length) {
        const e = el("div", "lo-empty");
        if (!loaded) e.append(el("p", "", "Loading…"));
        else {
          e.append(icon("checkcircle"), el("p", "big", "No leftovers"),
            el("p", "", "Nothing that an agent created is still on disk. Items appear here when an agent keeps or hands over a file or folder."));
        }
        list.append(e);
      } else {
        for (const it of items) {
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
            d.onclick = () => { confirmFor = k; draw(); };
            if (it.user === "keep") side.append(el("span", "lo-kept", "Kept"));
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
          list.append(r);
        }
      }
      w.append(list);
      s.append(w);
      root.append(s);
      s.scrollTop = top;
    }

    return { show, hide, refresh, soon };
  }

  function setup(c) {
    ctx = c;
    if (document.getElementById("leftovers")) page = Page();
    return page;
  }

  return { setup, size, age, byLabel, key };
})();
