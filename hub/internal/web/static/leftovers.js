"use strict";
// HubLeftovers shows the files and folders agents created that still
// exist: the end-of-task card a chat (and a subagent's steps, through the
// same ChatView) shows after a turn that left some the agent kept or
// handed over, and the Leftovers page (#/leftovers) of every chat, biggest
// first, with its link in the sidebar. Nothing is deleted without the
// user's choice, and every delete asks first. Who made an item shows as
// the subagent's task name, never its ID. Text from Hermes is only ever set
// with textContent.
//
// setup(ctx) gives it the page's api(method, path, body), el and
// chatHash(backend, session). size, age, byLabel, pending, forChat and
// forSubagent are pure, for the node test.
window.HubLeftovers = (() => {
  const KB = 1024, MB = KB * 1024, GB = MB * 1024;
  const byLen = 28;
  let ctx = null;
  // gone are the items applied on some card: other cards drop them.
  const gone = new Set();
  const cards = new Set();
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

  // pending are the items a card asks about: the agent handed them to the
  // user, and the user has not kept them yet. What the agent kept is only
  // in the Leftovers list.
  const pending = (items) => (items || []).filter((it) => it && it.decision && it.decision.action === "hand_over" &&
    !it.user && !gone.has(key(it)));
  // forChat are a chat's pending items; forSubagent only those subagent
  // sub made.
  const forChat = (items) => pending(items);
  const forSubagent = (items, sub) => pending(items).filter((it) => sub && it.by === sub);

  function withText(it) {
    const c = String(it.command || "").trim();
    if (!c) return it.tool || "";
    const r = Array.from(c);
    return r.length <= 80 ? c : r.slice(0, 80).join("") + "…";
  }

  // reasonText is the agent's reason with what it decided first.
  function reasonText(d) {
    const head = d.action === "hand_over" ? "Handed to you" : "Kept";
    const why = String(d.reason || "").trim();
    if (!why) return head + ".";
    return why.toLowerCase().startsWith(head.toLowerCase() + ":") ? why : head + ": " + why.charAt(0).toLowerCase() + why.slice(1);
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

  function changed() {
    for (const c of cards) c.prune();
    if (page) page.refresh();
  }

  // card is the end-of-task card of items (pending ones). Every button acts
  // at once; a delete asks first. o.onEmpty runs when another card or the
  // Leftovers list settled all of them.
  function card(items, o) {
    const el = (o && o.el) || ctx.el;
    const box = el("div", "approval leftovers");
    box.setAttribute("role", "group");
    let list = items.slice();
    let confirm = null;
    let busy = false;
    const errors = new Map();
    let deleted = 0, freed = 0, kept = 0;

    function draw() {
      box.replaceChildren();
      const head = el("div", "lo-head");
      head.append(icon("warn"));
      const t = el("div", "");
      const n = list.length;
      t.append(el("b", "", n === 1 ? "1 thing this task created still exists" : n + " things this task created still exist"));
      t.append(el("div", "lo-meta", size(list.reduce((a, x) => a + (x.size || 0), 0)) + " in total. Nothing is deleted until you choose."));
      head.append(t);
      box.append(head);
      const rows = el("div", "lo-items");
      const btn = (cls, label, fn, aria) => {
        const b = el("button", cls, label);
        b.type = "button";
        b.disabled = busy;
        if (aria) b.setAttribute("aria-label", aria);
        b.onclick = fn;
        return b;
      };
      for (const it of list) {
        const k = key(it);
        const r = el("div", "lo-it");
        r.append(el("div", "lo-path", it.path));
        r.append(facts(el, it, false));
        const d = it.decision || {};
        r.append(el("div", "lo-why" + (d.action === "hand_over" ? " ask" : ""), reasonText(d)));
        if (errors.has(k)) r.append(el("div", "lo-err", errors.get(k)));
        const pick = el("div", "lo-pick");
        if (confirm && confirm.length === 1 && key(confirm[0]) === k && list.length > 1) {
          pick.append(confirmBox(confirm, btn));
        } else {
          pick.append(btn("d", "Delete", () => { confirm = [it]; draw(); }, "Delete " + it.path),
            btn("", "Keep", () => act([], [it]), "Keep " + it.path));
        }
        r.append(pick);
        rows.append(r);
      }
      box.append(rows);
      const acts = el("div", "actions");
      if (confirm && (confirm.length > 1 || list.length === 1)) acts.append(confirmBox(confirm, btn));
      else if (list.length > 1) {
        acts.append(btn("danger", "Delete all", () => { confirm = list.slice(); draw(); }),
          btn("", "Keep all", () => act([], list.slice())));
      }
      box.append(acts);
      box.append(el("p", "rule", "Delete removes the path from disk. Keep leaves it in the Leftovers list."));
    }

    function confirmBox(dels, btn) {
      const c = el("div", "lo-confirm");
      c.append(el("span", "", "Delete " + (dels.length === 1 ? "1 item" : dels.length + " items") + " (" +
        size(dels.reduce((a, x) => a + (x.size || 0), 0)) + ") from disk?"));
      c.append(btn("danger", "Delete", () => act(dels, [])), btn("", "Cancel", () => { confirm = null; draw(); }));
      return c;
    }

    async function act(dels, keeps) {
      busy = true;
      confirm = null;
      draw();
      for (const it of dels) {
        try {
          await post("/api/leftovers/" + encodeURIComponent(it.backend_id) + "/delete", { chat: it.chat, path: it.path });
          deleted++;
          freed += it.size || 0;
          gone.add(key(it));
          errors.delete(key(it));
        } catch (e) {
          errors.set(key(it), "Not deleted: " + e.message);
        }
      }
      const groups = new Map();
      for (const it of keeps) {
        const g = it.backend_id + "\n" + it.chat;
        if (!groups.has(g)) groups.set(g, []);
        groups.get(g).push(it);
      }
      for (const group of groups.values()) {
        try {
          const r = await post("/api/leftovers/" + encodeURIComponent(group[0].backend_id) + "/keep",
            { chat: group[0].chat, paths: group.map((x) => x.path) });
          const ok = new Set((r && r.kept) || []);
          for (const it of group) {
            if (ok.has(it.path)) { kept++; gone.add(key(it)); errors.delete(key(it)); } else errors.set(key(it), "Not kept: it is gone or not this chat's");
          }
        } catch (e) {
          for (const it of group) errors.set(key(it), "Not kept: " + e.message);
        }
      }
      busy = false;
      list = list.filter((x) => !gone.has(key(x)));
      if (list.length) draw();
      else collapse();
      changed();
    }

    function collapse() {
      cards.delete(view);
      const words = [];
      if (deleted) words.push("deleted " + deleted + " (" + size(freed) + ")");
      if (kept) words.push("kept " + kept);
      box.className = "approval leftovers settled-lo";
      box.replaceChildren(icon("checkcircle"), el("span", "", words.length ? "Leftovers: " + words.join(", ") + "." : "Leftovers: nothing left to decide."));
    }

    const view = {
      node: box,
      prune() {
        if (busy) return;
        const left = list.filter((x) => !gone.has(key(x)));
        if (left.length === list.length) return;
        list = left;
        if (list.length) draw();
        else {
          cards.delete(view);
          box.remove();
          if (o && o.onEmpty) o.onEmpty();
        }
      },
    };
    cards.add(view);
    draw();
    return view;
  }

  // check reads a chat's leftovers and has the view v draw the card;
  // sub limits it to what subagent sub made.
  async function check(v, backend, session, sub) {
    if (!ctx || !ctx.enabled() || (ctx.cards && !ctx.cards()) || !backend || !session) return;
    let r;
    try {
      r = await ctx.api("GET", "/api/leftovers/" + encodeURIComponent(backend) + "?session=" + encodeURIComponent(session));
    } catch (_) {
      return;
    }
    const items = (r.items || []).map((x) => Object.assign({ backend_id: backend }, x));
    v.leftovers(sub ? forSubagent(items, sub) : forChat(items));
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
        gone.add(k);
        data.items = data.items.filter((x) => key(x) !== k);
        data.total_size = data.items.reduce((a, x) => a + (x.size || 0), 0);
      } catch (e) {
        errs.set(k, "Not deleted: " + e.message);
      }
      confirmFor = "";
      draw();
      badge();
      for (const c of cards) c.prune();
      await refresh();
    }

    async function keep(it) {
      const k = key(it);
      errs.delete(k);
      try {
        const r = await post("/api/leftovers/" + encodeURIComponent(it.backend_id) + "/keep", { chat: it.chat, paths: [it.path] });
        if (((r && r.kept) || []).includes(it.path)) {
          it.user = "keep";
          gone.add(k);
        } else errs.set(k, "Not kept: it is gone or not this chat's");
      } catch (e) {
        errs.set(k, "Not kept: " + e.message);
      }
      draw();
      for (const c of cards) c.prune();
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

  return { setup, size, age, byLabel, pending, forChat, forSubagent, card, check, key };
})();
