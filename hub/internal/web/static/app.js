"use strict";
(() => {
  const $ = (id) => document.getElementById(id);
  const el = (tag, cls, text) => {
    const e = document.createElement(tag);
    if (cls) e.className = cls;
    if (text !== undefined && text !== null) e.textContent = text;
    return e;
  };
  // pageMode is the page chat of the Firefox extension (/pagechat, pagechat.js).
  const pageMode = document.documentElement.classList.contains("pagechat");
  let csrf = "";
  let stream = null;
  // pageStream is the one stream the page takes its state from (pagestream.js); null in the page chat.
  let pageStream = null;
  const pushing = () => !pageMode && (!pageStream || pageStream.pushing());
  let view = null;
  let me = {};
  // connectValue is the model menu line that opens Connect a model.
  const connectValue = "\u0000connect";
  let current = null;
  const words = { approval: "Approval needed: run this command", allow: "Allow", deny: "Deny",
    args: "Input", result: "Output", running: "Running", done: "Done", failed: "Failed",
    working: "Working", queued: "Queued: sent when the current turn ends", waiting: "Waiting to run", later: "Queued for the end of the turn", atend: "Arrives when this turn ends", newchat: "New chat", loading: "Loading\u2026",
    lost: "The agent restarted before it finished replying to this message. Messages sent after it wait until you dismiss it.",
    held: "The agent is restarting. Your message will send when it is back.", notsent: "Not sent.", again: "Send again",
    steered: "Sent to the running turn", now: "Stop and send now",
    unread: "The turn stopped before this message was read.",
    tobottom: "Jump to latest", newone: "1 new message", newmany: "%d new messages" };
  const t = (k) => words[k];

  async function api(method, path, body, meta) {
    // X-Hub-Build names the release this page runs, so the hub tells its pages apart.
    const opts = { method, headers: { "X-CSRF-Token": csrf, "X-Hub-Build": me.version || "" }, credentials: "same-origin", signal: meta?.signal };
    if (body instanceof FormData) {
      opts.body = body;
    } else if (body instanceof Blob) {
      // A file sent as it is, such as a skill to import.
      opts.headers["Content-Type"] = "application/octet-stream";
      opts.body = body;
    } else if (body !== undefined) {
      opts.headers["Content-Type"] = "application/json";
      opts.body = JSON.stringify(body);
    }
    const net = window.HubNet;
    // A drop on the user's side is not the hub's error: a read waits for the
    // shared probe (netgate.js), and no failure here is worded as one.
    const cut = () => Object.assign(new Error("Cannot reach Talaria. Check the connection."), { network: true });
    if (method === "GET" && !net.allow()) throw cut();
    let r;
    try {
      r = await fetch(path, opts);
    } catch (err) {
      if (opts.signal?.aborted) throw err;
      net.failed();
      throw cut();
    }
    net.answered();
    if (meta) meta.headers = r.headers;
    if (r.status === 401) {
      if (pageMode) page.signIn();
      else location.href = "/auth/login?next=" + encodeURIComponent(location.pathname + location.hash);
      throw new Error("login required");
    }
    if (!r.ok) {
      let msg = r.statusText, detail;
      try { const answer = await r.json(); msg = answer.error || msg; detail = answer.message; } catch (_) { /* not JSON */ }
      const err = new Error(msg);
      err.status = r.status;
      if (typeof detail === "string") err.detail = detail;
      throw err;
    }
    const json = (r.headers.get("Content-Type") || "").startsWith("application/json");
    return r.status === 200 || r.status === 201 || (r.status === 202 && json) ? r.json() : null;
  }

  // banner shows one line above the chat. A banner has an owner (key) that
  // alone may clear it again by itself with clearBanner, so a connection
  // that came back does not wipe a message about something else.
  let bannerKey = "";
  function banner(text, bad, key, quiet) {
    const b = $("banner");
    bannerKey = text ? key || "" : "";
    b.hidden = !text;
    b.replaceChildren();
    b.classList.toggle("bad", !!bad);
    b.classList.toggle("quiet", !!quiet);
    if (!text) return;
    const close = el("button", "close", "\u00d7");
    close.type = "button";
    close.title = "Dismiss";
    close.setAttribute("aria-label", "Dismiss");
    close.onclick = () => banner("");
    b.append(el("span", "", text), close);
  }

  function clearBanner(key) {
    if (bannerKey === key) banner("");
  }

  const toast = window.HubToast.show;

  function ago(iso) {
    const v = Date.parse(iso);
    // A time before 2001 is a missing one (zero or the epoch), never an age.
    if (!v || v < 978307200000) return "";
    const s = Math.max(0, (Date.now() - v) / 1000);
    if (s < 60) return "now";
    if (s < 3600) return Math.floor(s / 60) + "m";
    if (s < 86400) return Math.floor(s / 3600) + "h";
    return Math.floor(s / 86400) + "d";
  }

  const chatHash = (b, s) => "#/s/" + encodeURIComponent(b) + "/" + encodeURIComponent(s);

  // focusInput puts the caret in the message box. On a touch screen it
  // does nothing: focus raises the on-screen keyboard, and opening or
  // switching a chat must not do that. The user taps the box when they
  // want to type.
  function focusInput() {
    if (matchMedia("(pointer: coarse)").matches) return;
    $("input").focus({ preventScroll: true });
  }

  // With the on-screen keyboard open, a browser that does not honor
  // interactive-widget=resizes-content (iOS, and Chrome set to resize only the
  // visual viewport) keeps the layout viewport full height and lets a finger
  // pan the smaller visual viewport over it, which slides the header and the
  // log off screen above a blank area. While the viewport is shrunk the app is
  // glued to the visual viewport: its top follows the pan, its height is the
  // visual height, so a pan moves nothing on screen.
  if (window.visualViewport) {
    const vv = window.visualViewport;
    const root = document.documentElement;
    const fit = () => {
      const shrunk = window.innerHeight - vv.height > 1;
      root.classList.toggle("kbd", shrunk);
      root.style.setProperty("--vvh", shrunk ? vv.height + "px" : "");
      root.style.setProperty("--vvt", shrunk ? vv.offsetTop + "px" : "");
      if (shrunk && window.scrollY) window.scrollTo(0, 0);
    };
    vv.addEventListener("resize", fit);
    vv.addEventListener("scroll", fit);
  }

  function openSide(open) {
    $("side").classList.toggle("open", open);
    $("scrim").hidden = !open;
  }

  // Sidebar: every chat on every backend the user may use. Empty chats are
  // hidden unless open, archived chats unless asked for. Backend headings
  // show only when there is more than one. While a chat's menu is open the
  // list is not redrawn, so a refresh cannot throw away a half-typed name.
  let listing = false;
  const AWAY_NOTE = "Reconnecting to the agent. You can keep reading and typing.";
  let notice = "";
  // unhid is a chat just unarchived. Hermes lists archived and hidden
  // chats together, so one that stays in that list was hidden, not archived.
  let unhid = "";
  let lastList = null;
  let menuOpen = false;
  let worksLoaded = false;
  let showArchived = false;
  const listBackoff = window.HubBackoff();
  let listRetry = 0;
  // unreachableIDs reads the backends a list answer could not reach.
  const unreachableIDs = (h) => new Set((h || "").split(",").filter(Boolean).map(decodeURIComponent));
  // keepUnreachable is the new list, where a backend the hub could not
  // reach and sent no rows for keeps the rows the page had: a failed list
  // is never an empty one.
  function keepUnreachable(prev, got, down) {
    if (!down.size || !prev) return got;
    const sent = new Set(got.map((s) => s.backend_id));
    const have = new Set(got.map((s) => s.backend_id + "\n" + s.id));
    // A backend that sent no rows keeps all its chats; one that sent the hub's
    // copy of its newest page keeps the pinned chats that page lacks.
    return got.concat(prev.sessions.filter((s) => down.has(s.backend_id) &&
      (!sent.has(s.backend_id) || (s.pinned && !have.has(s.backend_id + "\n" + s.id)))));
  }
  // refreshListSoon is for the hub's word that the list changed: one fetch
  // for the changes of the next second.
  let listSoon = 0;
  function refreshListSoon() {
    if (listSoon || document.hidden) return;
    const at = Date.now();
    // (showChat sets current before view.)
    const want = current && !page ? current.b + "/" + current.s : "";
    // A list asked for since, with the same open chat in it, already has
    // what this one would bring.
    listSoon = setTimeout(() => { listSoon = 0; if (listStart < at || listAsk !== want) refreshList(); }, 1000);
  }

  // listAsk is the chat the list in flight was asked to include; listAgain
  // says a refresh came while it was out for a different one.
  const alsoNow = () => (view && !page && view.backend && view.session ? view.backend + "/" + view.session : "");
  let listAsk = "";
  let listStart = 0;
  let listAgain = false;
  async function refreshList() {
    // One list at a time. A refresh that comes while one is out asks for
    // nothing new unless the open chat changed since: that one waits for
    // the answer and then asks again for the new chat.
    if (listing) {
      if (alsoNow() !== listAsk) listAgain = true;
      return;
    }
    listing = true;
    listAsk = alsoNow();
    listStart = Date.now();
    const asked = Date.now();
    clearTimeout(listRetry);
    listRetry = 0;
    try {
      const meta = {};
      // The list holds the newest chats and the pinned ones; the chat that is
      // open (a search result, an old link) is asked for by name, so it is
      // listed whatever its age.
      const also = view && !page && view.backend && view.session ? "?also=" + encodeURIComponent(view.backend) + "/" + encodeURIComponent(view.session) : "";
      const [backends, got] = await Promise.all([api("GET", "/api/backends"), api("GET", "/api/sessions" + also, undefined, meta)]);
      const head = (h) => unreachableIDs(meta.headers && meta.headers.get(h));
      // Refreshing backends sent the hub's copy of their chats while the
      // fresh list is on its way, as during an agent restart: shown as
      // is, asked for again soon, and no banner unless that lasts.
      await applyList(backends, got, head("X-Talaria-Unreachable"), head("X-Talaria-Refreshing"), head("X-Talaria-Down"), asked, null);
    } catch (e) {
      if (e.network) {
        // A drop on this side: the chats shown stay, no red banner. The
        // quiet note comes from the net listener below after the grace.
        // The shared gate probes by itself and calls the listener below when it is back.
        listRetry = 0;
      } else if (e.message !== "login required") {
        banner("Could not load chats: " + e.message, true, "list");
        listRetry = setTimeout(refreshList, listBackoff.next());
        // The chats shown stay as they were; with none yet, say why.
        if (!lastList) $("sessions").replaceChildren(el("p", "none", "Cannot reach the agent. Retrying\u2026"));
      }
    } finally {
      listing = false;
      if (listAgain) {
        listAgain = false;
        refreshList();
      }
    }
  }

  // applyList takes a chat list: backends, the chats got (in a list answer, or
  // pushed over the chat stream), the backends the hub could not reach (down),
  // those whose rows are its copy while a fresh list comes (refreshing) and
  // those down for good (alarm); asked is when the list was asked for, and
  // pushedPlaces the places that came with a push (null: read them).
  async function applyList(backends, got, down, refreshing, alarm, asked, pushedPlaces) {
      // A backend whose rows are the hub's copy keeps the pinned chats the page had too.
      const sessions = keepUnreachable(lastList, got, new Set([...down, ...refreshing]));
      // Run chats of scheduled jobs are grouped by job: the answer that says
      // which job a run belongs to is in before the list is drawn.
      await jobRows.ensure(sessions);
      lastList = { backends, sessions };
      window.HubCompanion.listed(sessions);
      if (pushedPlaces) {
        for (const x of pushedPlaces) places.set(placeKey(x.backend_id, x.session_id), x.place);
        const p = view && !page && places.get(placeKey(view.backend, view.session));
        if (p && view.place !== undefined) showPlace(p);
      }
      if (down.size) {
        // One status, in the top bar. While the agent may be restarting it
        // is a quiet note; an error only once it is down.
        if (alarm.size) banner(sessions.length ? "Cannot reach the agent. Showing the chats from before; retrying." : "Cannot reach the agent. Retrying.", true, "away");
        else if (bannerKey !== "away" || !$("banner").classList.contains("bad")) banner(AWAY_NOTE, false, "away", true);
        listRetry = setTimeout(refreshList, listBackoff.next());
      } else {
        listBackoff.reset();
        clearBanner("away");
        clearBanner("list");
        if (refreshing.size) listRetry = setTimeout(refreshList, 2000);
      }
      // A chat the hub's fresh list does not have, opened before that list
      // was asked for, is gone from Hermes: say so, with a way out.
      if (!page && view && !down.size && !refreshing.size && view.openedAt < asked && !sessions.some(isCurrent) &&
        sessions.some((s) => s.backend_id === view.backend)) showGone();
      // A chat opened before the list came shows its title now.
      const open = view && !view.loaded && sessions.find(isCurrent);
      if (open && open.title) setTitle(open.title);
      if (unhid) {
        if (sessions.some((s) => s.id === unhid && s.archived)) banner("Talaria keeps this chat hidden, so it stays with the archived chats.");
        unhid = "";
      }
      if (!menuOpen || !document.querySelector("#sessions .menu")) drawList();
      const cur = view && view.loaded && !view.parked && sessions.find(isCurrent);
      if (cur && (cur.needs === "approval" || cur.needs === "question") && view.waitingCount() < (cur.waiting || 1)) view.fetchPrompts();
      if (me.computers && !pushedPlaces) loadPlaces(sessions);
      if (me.partners && !worksLoaded) { worksLoaded = true; worksWith.load(); }
  }

  // listPushed takes the chat list the hub pushed over the chat stream (on a
  // change: a new chat, a turn that starts or ends, a pin from another tab),
  // so the page asks for nothing. pushedAt says pushes come.
  let pushedAt = 0;

  async function listPushed(d) {
    if (!d || !Array.isArray(d.sessions) || !Array.isArray(d.backends)) return;
    pushedAt = Date.now();
    let got = d.sessions;
    // The open chat stays listed: a page asks for it by name (an old chat a
    // search opened), a push lists the newest and the pinned ones.
    const was = !page && view && lastList && lastList.sessions.find(isCurrent);
    if (was && !got.some(isCurrent)) got = got.concat([was]);
    // asked 0: a push never takes the open chat for a gone one.
    await applyList(d.backends, got, unreachableIDs(d.unreachable), unreachableIDs(d.refreshing), unreachableIDs(d.down), 0, d.places || []);

  }

  // One quiet note for a drop that outlasts the grace, and one refresh of
  // everything when the network is back (any answer, or the online event).
  window.HubNet.on((what) => {
    if (what === "quiet") {
      if (!bannerKey || bannerKey === "list") banner("Reconnecting. You can keep reading and typing.", false, "net", true);
    } else {
      clearBanner("net");
      listBackoff.reset();
      clearTimeout(listRetry);
      listRetry = 0;
      // A page stream opens again by itself and brings the list with it.
      if (!pushing()) refreshList();
    }
  });
  window.addEventListener("online", () => { if (!pushing()) setTimeout(refreshList, 0); });

  // Where chats run. places holds the place of each chat by backend and
  // session; computers are the user's paired computers.
  const places = new Map();
  let computers = [];
  const placeKey = (b, s) => b + "\n" + s;
  const placeOf = (s) => places.get(placeKey(s.backend_id, s.id));
  const base = (dir) => (dir || "").replace(/\/+$/, "").split("/").pop() || dir || "";

  // placeText is how a chat's place reads in the list and the header.
  function placeText(p, long) {
    if (!p) return "";
    const off = p.online ? "" : " (offline)";
    if (p.kind === "computer") {
      const where = (p.mine ? p.name : "another computer") + (p.dir ? (long ? ", in " : " \u00B7 ") + (long ? p.dir : base(p.dir)) : "");
      return (long ? "On " : "") + where + off;
    }
    if (p.kind === "sandbox") return (long ? "In the sandbox" : "Sandbox") + off;
    if (p.kind === "none") return long ? "Not on a computer" : "No computer";
    return "";
  }

  // diskWarn draws the early warning that a computer is almost out of disk
  // space in the page's banner, under its own key.
  const diskWarn = window.HubDiskWarn.create({ banner: (...a) => banner(...a), clearBanner: (k) => clearBanner(k), hidden: () => $("banner").hidden, owner: () => bannerKey });

  async function loadComputers() {
    let got = true;
    try {
      computers = await api("GET", "/api/computers");
    } catch (_) {
      computers = [];
      got = false;
    }
    chats.showChevron(computers.length > 0);
    // A read that failed says nothing about the disks: the warning stays as it was.
    if (got && me && me.disk_warn) diskWarn.update(computers, me.disk_warn);
  }

  let placing = false;
  async function loadPlaces(sessions) {
    if (placing) return;
    const shown = sessions.filter((s) => s.running || s.message_count > 0 || isCurrent(s) || s.archived);
    if (!shown.length) return;
    placing = true;
    try {
      const got = await api("POST", "/api/places", { sessions: shown.map((s) => ({ backend_id: s.backend_id, session_id: s.id })) });
      for (const x of got) places.set(placeKey(x.backend_id, x.session_id), x.place);
      if (!menuOpen || !document.querySelector("#sessions .menu")) drawList();
    } catch (_) {
      /* the list works without places */
    } finally {
      placing = false;
    }
  }

  const isCurrent = (s) => current && current.b === s.backend_id && current.s === s.id;

  // pinnedChats are the pinned chats in the order the user set; chats
  // pinned before pins had an order, and ties, go by recent activity.
  function pinnedChats() {
    if (!lastList) return [];
    return lastList.sessions.filter((s) => s.pinned && !s.archived && !window.HubCompanion.isCompanion(s)).sort((x, y) =>
      ((x.pin_pos || 0) - (y.pin_pos || 0)) || (Date.parse(y.updated_at) - Date.parse(x.updated_at)));
  }

  // listPress says a mouse button or a finger is down in the chat list. A
  // click is a press and a release on the same row, so the rows stay as
  // they are until the release: a list drawn in between sends the click to
  // the list, not to the chat, and the reader has to click again.
  let listPress = 0;
  let listPressed = false;
  let listDue = false;
  const listDown = () => {
    listPressed = true;
    clearTimeout(listPress);
    listPress = setTimeout(listUp, 5000);
  };
  // listUp is the release: the click has been sent by the time the redraw
  // that waited for it runs.
  function listUp() {
    if (!listPressed) return;
    listPressed = false;
    clearTimeout(listPress);
    if (listDue) setTimeout(() => { listDue = false; drawList(); }, 0);
  }

  document.addEventListener("pointerdown", (e) => {
    if (e.button === 0 && e.target.closest && e.target.closest("#sessions")) listDown();
  }, true);
  for (const up of ["pointerup", "pointercancel", "mouseup", "dragend"]) window.addEventListener(up, listUp, true);

  function drawList() {
    if (!lastList || pinOrder.defer()) return;
    if (listPressed) { listDue = true; return; }
    const { backends, sessions } = lastList;
    menuOpen = false;
    const nav = $("sessions");
    const held = document.activeElement;
    const heldRow = held && held.closest && nav.contains(held) ? held.closest(".item") : null;
    const heldKey = heldRow && heldRow.dataset.key;
    const heldMore = !!held && held.classList.contains("more");
    // The list is built aside: when it is what the page shows, the rows stay
    // (a hover, a press and the focus on one are not lost to a list that
    // came back the same, as it does every few seconds).
    const out = el("div");
    if (!backends.length) {
      nav.replaceChildren(el("p", "none", "No assistant is set up for you yet."));
      $("newchat").disabled = true;
      return;
    }
    $("newchat").disabled = false;
    const q = $("search").value.trim().toLowerCase();
    const match = (s) => !q || (s.title || t("newchat")).toLowerCase().includes(q);
    const shown = (s) => !window.HubCompanion.isCompanion(s) && (s.running || s.message_count > 0 || isCurrent(s));
    const order = (x, y) => (y.running - x.running) || (Date.parse(y.updated_at) - Date.parse(x.updated_at));
    const many = backends.length > 1;
    let found = 0;
    const pinned = pinnedChats().filter(match);
    // The Companion's own line sits above Pinned, a chat row of its own kind.
    const cmpLine = window.HubCompanion.line(q, !!current && current.s === "companion");
    if (cmpLine) out.append(...cmpLine);
    if (pinned.length) {
      const group = el("div", "group pinned");
      const h = el("div", "group-head");
      h.append(el("span", "grow", "Pinned"));
      h.title = q ? "Clear the search to reorder pins" : "Drag to reorder, or drag a chat here to pin it. On a touch screen, press and hold a chat first.";
      group.append(h);
      for (const s of pinned) group.append(chatItem(s, many));
      if (!q) pinOrder.enable(group);
      found += pinned.length;
      out.append(group);
    }
    for (const b of backends) {
      const group = el("div", "group recent");
      if (many || pinned.length) {
        const h = el("div", "group-head");
        h.append(el("span", "grow", many ? b.name : "Recent"));
        if (many) {
          const nb = window.HubIcons.button("plus", "New chat on " + b.name);
          nb.onclick = () => newChat(b.id);
          h.append(nb);
        }
        group.append(h);
      }
      const mine = sessions.filter((s) => s.backend_id === b.id && !s.archived && shown(s)).sort(order);
      // With the chats shown (the hub's copy), the top bar says it all.
      if (b.error && !mine.length) group.append(el("p", "err", "Unreachable: " + b.error));
      const hits = mine.filter((s) => match(s) && !s.pinned);
      found += hits.length;
      if (!mine.length && !b.error) group.append(el("p", "none", "No chats yet."));
      if (!hits.length && mine.length && !b.error && !many) continue;
      // The run chats of one scheduled job share a row; a search lists each.
      if (q) for (const s of hits) group.append(chatItem(s));
      else for (const e of jobRows.group(hits)) group.append(e.group ? jobRows.item(e.group, many) : chatItem(e.chat));
      if (!q) pinOrder.enable(group);
      out.append(group);
    }
    if (q && !found && !cmpLine) out.append(el("p", "none", "No chat titles match."));

    search.draw(out);
    const archived = sessions.filter((s) => s.archived).sort(order);
    if (archived.length) {
      const tg = el("button", "link archived-toggle", (showArchived ? "Hide" : "Show") + " archived chats (" + archived.length + ")");
      tg.type = "button";
      tg.onclick = () => { showArchived = !showArchived; drawList(); };
      out.append(tg);
      if (showArchived) {
        const group = el("div", "group archived");
        for (const s of archived.filter(match)) group.append(chatItem(s));
        out.append(group);
      }
    }
    // A search draws results whose handlers hold what the page learned
    // after the text, so only a list without one is kept as it is.
    const same = !q && sideTop === null && out.innerHTML === nav.innerHTML;
    if (!same) nav.replaceChildren(...out.childNodes);
    if (sideTop !== null) { nav.scrollTop = sideTop; sideTop = null; }
    if (heldKey && !same) refocus(heldKey, heldMore);
  }

  // refocus puts keyboard focus back on a row after the list was redrawn:
  // on its Options button when it was there, else on the chat.
  function refocus(key, onMore) {
    const row = Array.from(document.querySelectorAll("#sessions .item")).find((r) => r.dataset.key === key);
    const go = row && row.querySelector(".go");
    const more = row && row.querySelector(".more");
    if (!go) return;
    go.focus();
    if (onMore && more) more.focus();
  }

  function chatItem(s, many) {
    const row = el("div", "item" + (s.unread && !s.running ? " unread" : ""));
    row.dataset.key = s.backend_id + "\n" + s.id;
    if (isCurrent(s)) row.classList.add("active");
    const a = el("a", "go");
    a.href = chatHash(s.backend_id, s.id);
    if (!s.archived) a.draggable = false;
    a.append(chats.mark(s));
    const badge = s.activity > 0 ? el("span", "badge", String(s.activity)) : null;
    if (badge) badge.title = s.activity + " running beside this chat: subagents and background commands";
    const p = placeOf(s);
    let where = computers.length || (p && p.kind === "computer") ? placeText(p, false) : "";
    if (s.pinned && many && lastList) {
      const b = lastList.backends.find((x) => x.id === s.backend_id);
      if (b) where = b.name + (where ? " \u00B7 " + where : "");
    }
    const col = el("span", "col");
    col.append(el("span", "name", s.title || t("newchat")));
    if (where) col.append(el("span", "where" + (p && !p.online ? " off" : ""), where));
    a.append(col);
    if (badge) a.append(badge);
    const when = el("span", "when", ago(s.updated_at));
    if (when.textContent) when.title = new Date(s.updated_at).toLocaleString();
    a.append(when, ...chats.tail(s), ...worksWith.mark(s));
    const state = chats.label(s);
    a.setAttribute("aria-label", (s.title || t("newchat")) + (state ? ", " + state : ""));
    a.onclick = () => openSide(false);
    const more = window.HubIcons.button("more", "Chat options", "more");
    more.setAttribute("aria-label", "Options for " + (s.title || t("newchat")));
    more.setAttribute("aria-expanded", "false");
    more.setAttribute("aria-haspopup", "menu");
    more.onclick = () => chatMenu(row, s, more);
    row.append(a, more);
    return row;
  }

  function button(cls, text, onclick) {
    const b = el("button", cls, text);
    b.type = "button";
    b.onclick = onclick;
    return b;
  }

  // chatMenu opens the options of one chat right under it.
  function chatMenu(row, s, more) {
    const open = row.nextSibling && row.nextSibling.classList && row.nextSibling.classList.contains("menu");
    for (const m of document.querySelectorAll("#sessions .menu")) m.remove();
    for (const b of document.querySelectorAll("#sessions .more")) b.setAttribute("aria-expanded", "false");
    menuOpen = !open;
    if (open) { drawList(); return; }
    more.setAttribute("aria-expanded", "true");
    const menu = el("div", "menu");
    menu.setAttribute("role", "menu");
    const close = () => drawList();
    const extra = chats.menu(s, close);
    const sbase = "/api/sessions/" + encodeURIComponent(s.backend_id) + "/" + encodeURIComponent(s.id);
    const act = async (btns, path, body, failText, after) => {
      for (const b of btns) b.disabled = true;
      try {
        await api("POST", sbase + path, body);
        if (after) after();
        close();
        refreshList();
      } catch (e) {
        for (const b of btns) b.disabled = false;
        banner(failText + e.message, true);
      }
    };
    const rename = button("", "Rename", () => {
      const form = el("form", "rename");
      const input = el("input");
      input.value = s.title || "";
      input.maxLength = 100;
      input.setAttribute("aria-label", "New name");
      const save = button("primary", "Save");
      save.type = "submit";
      const cancel = button("", "Cancel", close);
      form.onsubmit = (ev) => {
        ev.preventDefault();
        const title = input.value.trim();
        if (!title) { input.focus(); return; }
        act([save, cancel], "/rename", { title }, "Could not rename: ", () => {
          s.title = title;
          if (isCurrent(s)) setTitle(title);
        });
      };
      input.onkeydown = (ev) => { if (ev.key === "Escape") { ev.stopPropagation(); close(); } };
      form.append(input, save, cancel);
      menu.replaceChildren(form);
      input.focus();
      input.select();
    });
    const archive = button("", s.archived ? "Unarchive" : "Archive", () =>
      act([archive], "/archive", { archived: !s.archived }, s.archived ? "Could not unarchive: " : "Could not archive: ",
        s.archived ? () => { unhid = s.id; } : null));
    const del = button("danger-text", "Delete", () => {
      const box = el("div", "confirm");
      box.append(el("p", "", "Delete this chat for good? This cannot be undone."));
      const yes = button("danger", "Delete");
      const no = button("", "Cancel", close);
      yes.onclick = () => act([yes, no], "/delete", undefined, "Could not delete: ", () => {
        if (isCurrent(s)) { notice = "Chat deleted."; location.hash = ""; }
      });
      box.append(yes, no);
      menu.replaceChildren(box);
      no.focus();
    });
    rename.setAttribute("role", "menuitem");
    archive.setAttribute("role", "menuitem");
    menu.append(...extra.top, ...(s.archived ? [] : pinOrder.items(s, close)), rename, ...worksWith.menuItems(s, close), extra.export, archive);
    const p = placeOf(s);
    if (computers.some((c) => c.backend_id === s.backend_id)) {
      menu.append(button("", "Move to computer...", () => { close(); picker.open({ move: s, place: p }); }));
    }
    if (p && p.kind === "computer" && p.mine && !p.inherited) {
      const rel = button("", "Stop using this computer", () => {
        const box = el("div", "confirm");
        box.append(el("p", "", "Stop using " + p.name + " for this chat? Talaria then cannot run commands or change files " +
          "for this chat anywhere, also not in the sandbox, until you move it to a computer again."));
        const yes = button("danger", "Stop using it");
        const no = button("", "Cancel", close);
        yes.onclick = () => act([yes, no], "/release", undefined, "Could not change this chat: ", () => {
          places.delete(placeKey(s.backend_id, s.id));
          if (isCurrent(s)) loadPlace();
        });
        box.append(yes, no);
        menu.replaceChildren(box);
        no.focus();
      });
      menu.append(rel);
    }
    menu.append(del);
    menu.addEventListener("keydown", (e) => {
      const items = Array.from(menu.querySelectorAll(":scope > button:not(:disabled)"));
      const i = items.indexOf(document.activeElement);
      if ((e.key === "ArrowDown" || e.key === "ArrowUp") && items.length && i >= 0) {
        e.preventDefault();
        items[(i + (e.key === "ArrowDown" ? 1 : items.length - 1)) % items.length].focus();
      } else if (e.key === "Escape") {
        e.preventDefault();
        e.stopPropagation();
        close();
        const again = document.querySelector('#sessions a.go[href="' + CSS.escape(chatHash(s.backend_id, s.id)) + '"]');
        if (again) again.parentNode.querySelector(".more").focus();
      }
    });
    row.after(menu);
    const first = menu.querySelector("button");
    if (first) first.focus();
  }

  async function newChat(backendID) {
    const btn = $("newchat");
    btn.disabled = true;
    try {
      const id = backendID || me.default_backend || (await api("GET", "/api/backends"))[0]?.id;
      if (!id) { banner("No assistant is set up for you yet.", true); return; }
      const s = await api("POST", "/api/sessions", { backend_id: id });
      openSide(false);
      location.hash = chatHash(id, s.id);
    } catch (e) {
      if (e.status === 409 && !page) {
        // Hermes has no model: the chat area says so, with the way out.
        location.hash = "";
        showWelcome();
        checkModels(true);
        return;
      }
      banner("Could not start a chat: " + e.message, true);
    } finally {
      btn.disabled = false;
    }
  }

  // checkModels shows the first-run card in the chat area while the
  // backend's Hermes has no model a chat can use, and the usual welcome
  // otherwise. A hub without the models routes keeps the welcome.
  let modelSeq = 0;
  async function checkModels(force) {
    const seq = ++modelSeq;
    const b = me.default_backend || (lastList && lastList.backends && lastList.backends[0] && lastList.backends[0].id) ||
      (await api("GET", "/api/backends").catch(() => []))[0]?.id;
    if (!b || seq !== modelSeq) return;
    let st;
    try {
      st = await api("GET", "/api/models/" + encodeURIComponent(b) + "/status");
    } catch (_) {
      if (!force) return;
      st = null;
    }
    if (seq !== modelSeq || view || page || gone || $("welcome").hidden) return;
    const box = $("welcome");
    box.classList.remove("first-run");
    $("modelbar")?.remove();
    if (!st || st.ready) {
      box.replaceChildren(el("p", "", "Pick a chat, or start a new one."));
      return;
    }
    box.classList.add("first-run");
    const bar = modelsUI.firstRun(box, Object.assign({ backend: b }, st), () => checkModels(true));
    bar.id = "modelbar";
    box.after(bar);
  }

  // modelsChanged follows a connected model or a new default: the model
  // menu asks Hermes for fresh lists, and the chat area checks again.
  async function modelsChanged() {
    if (!view) {
      checkModels(true);
      return;
    }
    const chat = view;
    try {
      const m = await api("GET", chat.base + "/models?refresh=1");
      if (chat !== view) return;
      settings.models = m;
      settings.fill();
    } catch (_) { settings.models = null; }
  }

  // showPlace shows where the open chat runs, and a note when its
  // computer is offline or it is on none.
  function showPlace(p) {
    const chat = view;
    if (!chat) return;
    chat.place = p && p.kind ? p : null;
    const line = $("place");
    const note = $("placenote");
    const input = $("input");
    line.hidden = !chat.place || chat.place.kind === "server";
    line.textContent = placeText(chat.place, true);
    line.classList.toggle("off", !!chat.place && !chat.place.online);
    line.title = computers.some((c) => c.backend_id === chat.backend) ? "Change where this chat runs" : "";
    const pl = chat.place;
    $("filesbtn").hidden = !me.files || !pl || !((pl.kind === "computer" && pl.mine) || pl.kind === "sandbox");
    note.replaceChildren();
    note.hidden = true;
    input.placeholder = page ? (chat.running ? "Steer the reply" : "Ask about this window") : "Message Talaria";
    if (chat.place && chat.place.kind === "computer" && !chat.place.online) {
      const name = chat.place.mine ? chat.place.name : "The computer";
      note.append(el("span", "", name + " is offline. Talaria cannot run commands or change files there until it is back, " +
        "so messages you send now will fail. Nothing waits for it."));
      input.placeholder = name + " is offline";
      note.hidden = false;
    } else if (chat.place && chat.place.kind === "sandbox" && !chat.place.online) {
      note.append(el("span", "", "The sandbox is not running right now. Talaria cannot run commands for this chat until it is back."));
      input.placeholder = "The sandbox is not running";
      note.hidden = false;
    } else if (chat.place && chat.place.kind === "none") {
      note.append(el("span", "", "This chat is not on a computer, so Talaria cannot run commands or change files for it."));
      input.placeholder = "Not on a computer";
      note.hidden = false;
    }
    if (!note.hidden && computers.some((c) => c.backend_id === chat.backend)) {
      note.append(button("", "Move to computer...", () => picker.open({ move: { backend_id: chat.backend, id: chat.session }, place: chat.place })));
    }
    drawInfo(chat.info);
  }

  async function loadPlace() {
    const chat = view;
    if (!chat || !me.computers) return;
    try {
      const p = await api("GET", chat.base + "/place");
      if (chat !== view) return;
      places.set(placeKey(chat.backend, chat.session), p);
      showPlace(p);
    } catch (_) {
      if (chat === view && chat.place === undefined) showPlace(null);
    }
  }

  function closeStream() {
    if (stream) stream.close();
    stream = null;
  }

  // Chat view state for one session.
  // The log stays at its end while the reader is at the end, and on the
  // same message while the reader is above it (HubStick). Only the reader's
  // own scrolling moves between the two; a reply that grows, a composer
  // that grows, a panel, a banner or the window's size do not.
  const ui = window.HubUIState($("log"));
  // stickProbe finds the first message in view, through the boxes that
  // hold older messages, and how far below the top of the log it starts.
  const stickProbe = (l) => window.HubChatView.probe(l);
  // The log and its jump button keep the reader's place through the one
  // chat view's scroller (chatview.js), as a subagent's steps do.
  const stick = window.HubChatView.scroller($("log"), $("tobottom"), {
    ui, t, page: true, probe: stickProbe,
    changed: () => vreport.changed(),
    // A chat that is still loading has no latest to jump to.
    hide: () => !!(view && !view.loaded),
    pill: () => vreport.note("pill"),
  });
  // For tests that drive the page: true once the log has taken in its size.
  window.HubLogSettled = stick.settled;

  // Older rows render as the reader nears them (Chat.topUp), and all of
  // them for a search of the page: the browser finds only what the page
  // holds, and its find bar opens after this key.
  // Only the reader's own scroll toward the top renders older rows: a top
  // the page caused (a log emptied and drawn again) is not the reader
  // reading up, and rows rendered above it strand the reader there.
  $("log").addEventListener("scroll", () => { if (view && (view.older.length || view.hasEarlier()) && stick.hearing()) view.topUp(); }, { passive: true });
  document.addEventListener("keydown", (e) => {
    const k = (e.key || "").toLowerCase();
    if (view && view.older.length && (((e.ctrlKey || e.metaKey) && !e.altKey && (k === "f" || k === "g")) || e.key === "F3")) view.fillOlder();
  }, { capture: true, passive: true });

  // vreport tells the hub when the chat shown leaves its newest message and
  // the reader did nothing in it, at any time, at most once every 30 s. A
  // reader who lands on older messages after a switch or a restart should
  // never see that.
  const vreport = window.HubViewReport({ view: () => view, stick, log: $("log"), csrf: () => csrf, probe: stickProbe });
  // perf times opens, switches and scrolls in this browser for the hub's
  // log (HubPerfWatch). lastPick is when the reader last picked a chat.
  const perf = window.HubPerfWatch ? window.HubPerfWatch({ post: (b) => vreport.send(b), log: $("log") })
    : { wrap: (n, f) => f, open() {}, painted() {} };
  let lastPick = -1;
  let opens = 0;
  document.addEventListener("click", (e) => { if (e.target.closest && e.target.closest("#sessions a, #search, .item")) lastPick = e.timeStamp || performance.now(); }, { capture: true, passive: true });
  // Alt+J, or a long press on the chat's title, sends the hub the log's
  // last minute of moves at once, for a jump the page did not catch. Only
  // sizes, places and the page's own call sites; never the chat's text.
  // The toast shows at once, not when the hub answers: a large report
  // can take a while to go.
  const captureView = () => {
    toast("Sent what just happened. Thanks.", { ok: true });
    vreport.capture((ok) => { if (!ok) toast("Could not send it.", { bad: true }); });
  };
  document.addEventListener("keydown", (e) => {
    if (e.altKey && !e.ctrlKey && !e.metaKey && !e.shiftKey && (e.code === "KeyJ" || (e.key || "").toLowerCase() === "j")) {
      e.preventDefault();
      captureView();
    }
  }, true);
  {
    const title = document.querySelector(".bar .title");
    let press = 0;
    let at = null;
    let fired = false;
    const stop = () => { clearTimeout(press); press = 0; };
    title.addEventListener("touchstart", (e) => {
      stop();
      fired = false;
      const p = e.touches && e.touches[0];
      at = p ? [p.clientX, p.clientY] : null;
      press = setTimeout(() => { press = 0; fired = true; if (navigator.vibrate) navigator.vibrate(30); captureView(); }, 800);
    }, { passive: true });
    title.addEventListener("touchmove", (e) => {
      const p = e.touches && e.touches[0];
      if (!p || !at || Math.abs(p.clientX - at[0]) > 10 || Math.abs(p.clientY - at[1]) > 10) stop();
    }, { passive: true });
    title.addEventListener("touchend", stop, { passive: true });
    title.addEventListener("touchcancel", stop, { passive: true });
    title.addEventListener("contextmenu", (e) => { if (fired || press) e.preventDefault(); });
  }


  // ready keeps the chats opened last in this page, most recent last, with
  // their log as it was (Chat.park), so going back to one shows it at once;
  // its stream then sends only what changed since (snapshot.same when
  // nothing did). Bounded by readyMax chats and readyNodes nodes, dropped
  // on logout.
  const ready = new Map();
  const readyMax = 8;
  const readyNodes = 150000;
  const readyKey = (b, s) => b + "\n" + s;
  function parkView() {
    const v = view;
    if (!v || pageMode || !v.loaded || v.dead || v.parked) return;
    const nodes = v.log.getElementsByTagName("*").length;
    v.park(nodes);
    const key = readyKey(v.backend, v.session);
    ready.delete(key);
    ready.set(key, v);
    let total = 0;
    for (const c of ready.values()) total += c.parkedNodes;
    for (const [k, c] of ready) {
      if (ready.size <= readyMax && total <= readyNodes) break;
      ready.delete(k);
      total -= c.parkedNodes;
      c.drop();
    }
  }
  function takeReady(b, s) {
    const key = readyKey(b, s);
    const c = ready.get(key);
    if (c) ready.delete(key);
    return c || null;
  }
  function dropReady() {
    for (const c of ready.values()) c.drop();
    ready.clear();
  }

  // A chat that fills the page is a ChatSession (chatsession.js) shown in
  // the page's log, with the page's title, composer, banner and Activity.
  const ChatSession = window.HubChatSession.define({ el, api, t, toast, env: () => chatEnv(),
    splitAttachments: (...a) => splitAttachments(...a), sameText: (...a) => sameText(...a),
    cards: { highlight: (...a) => highlightBash(...a), diff: (...a) => diffView(...a), zoom: (...a) => openImage(...a),
      image: (base, p) => (mediaPath(p) && imagePath(p) ? mediaURL(base, p) : ""),
      seen: (base, id, thumb) => seenURL(base, id, thumb), fileCard: (base, o) => fileCard(base, o), pageCard: (base, p) => pageCard(base, p) } });
  const pageHost = {
    log: $("log"), ui, scroll: stick, shown: (c) => view === c, vreport, mark: (step) => mark(step),
    activity: { running: (on) => activity.running(on), event: (k, p) => activity.event(k, p), pushed: (c, d) => { if (view === c) activity.pushed(d); },
      opens: (n, a) => activity.opens(n, a), fromTool: (n, a, r) => activity.fromTool(n, a, r) },
    keepTitle: () => ({ title: $("title").textContent, doc: document.title }),
    putTitle: (p) => { $("title").textContent = p.title; document.title = p.doc; },
    setTitle: (title) => setTitle(title),
    subtitle: (text) => { $("subtitle").textContent = text; },
    running: (on) => {
      composer.setRunning(on);
      msgActs.decorate();
      if (page) page.running(on);
    },
    decorate: () => msgActs.decorate(),
    afterPaint: (fn) => afterPaint(fn),
    drawInfo: (info) => drawInfo(info),
    banner: (...a) => banner(...a),
    computerName: (c) => {
      const p = placeOf({ backend_id: c.backend, id: c.session });
      return p && p.kind === "computer" && p.mine ? p.name || "" : "";
    },
    // pickEvent shows what Hermes decided about a model pick that waited
    // for the end of a turn: a question to answer, or a pick it dropped.
    pickEvent: (p) => {
      const ask = window.HubModelPick.ask(p);
      if (ask) {
        settings.askConfirm(ask.message, ask.token, ask.provider, ask.model);
        return;
      }
      // Any other word on a model pick (applied, deferred, refused) ends
      // the question: the pick it was about is answered or replaced.
      if (p && p.operation === "model") settings.askEnded();
      const text = window.HubModelPick.refusal(p);
      if (text) {
        settings.note(text, true);
        settings.fill();
      }
    },
    deleted: () => {
      notice = "This chat was deleted.";
      closeStream();
      location.hash = "";
    },
    clearAway: () => { if (!$("banner").classList.contains("bad")) clearBanner("away"); },
    backendStatus: (connected) => {
      if (connected) clearBanner("away");
      else if (bannerKey !== "away" || !$("banner").classList.contains("bad")) banner(AWAY_NOTE, false, "away", true);
    },
    restoring: () => !!window.HubRestore.state(),
    jumpFor: (c) => !!(jump && jump.b === c.backend && jump.s === c.session),
    takeJump: (c) => {
      const j = jump;
      if (!j || j.b !== c.backend || j.s !== c.session) return null;
      jump = null;
      return j;
    },
    restoreView: (c) => restoreView(c),
    replied: (c) => claude.afterReply(c.backend, c.info.provider, c.session, c.info.model || (c.info.usage || {}).model || ""),
    turnDone: (c) => {
      if (me.leftovers) leftPage.soon();
      // The hub pushes the list with the turn's end; a hub that does not
      // push within a few seconds is asked.
      const since = Date.now();
      setTimeout(() => {
        if (view === c && pushedAt <= since) refreshList();
      }, 5000);
    },
    signin: (b, p) => claude.chatNotice(b, p),
    listChanged: () => refreshListSoon(),
    listPushed: (d) => listPushed(d),
    painted: chatPainted,
    streamLost: () => banner("Connection lost. Reconnecting.", false, "stream", true),
    streamBack: () => clearBanner("stream"),
    streamHealthy: () => { vreport.reconnected(); if (!pushing()) updates.check(); },
    // restream opens the chat's stream again from a fresh snapshot.
    restream: (c) => {
      if (view !== c) return;
      closeStream();
      c.fp = "";
      stream = c.listen();
    },
    streamFailed: async () => {
      try { await api("GET", "/api/me"); } catch (_) { return; }
      banner("Could not open this chat. Reconnecting.", true, "stream");
    },
    clearInput: () => { $("input").value = ""; grow(); },
    restoreInput: (text, files) => { $("input").value = text; attachments.restore(files); },
    sending: (d) => { sending += d; composer.update(); },
    sent: (c) => composer.sent(c),
    attach: (files) => attachments.add(files),
    // recall puts the words of messages a Stop took back after what the box holds.
    recall: (text) => {
      const input = $("input");
      input.value = input.value.trim() ? input.value.replace(/\s+$/, "") + "\n\n" + text : text;
      grow();
      composer.update();
      composer.changed();
    },
    resend: (text) => { $("input").value = text; send({ preventDefault() {} }); },
  };

  class Chat extends ChatSession {
    constructor(backend, session) {
      super({ backend, session }, window.HubChatSession.sessionTransport(api, backend, session), pageHost);
    }
  }
  for (const n of ["snapshot", "olderRows", "showOlder", "unpark", "park", "event", "row"]) Chat.prototype[n] = perf.wrap(n, Chat.prototype[n]);

  const render = (node, raw, local, inc) => window.hubMarkdown.render(node, raw, local, inc);

  // MEDIA:<path> directives in a reply name files on the Hermes server or
  // the chat's computer for the user. This follows hub.MediaDirectives in the hub, which decides
  // what the media route serves; the page only shows what it finds.
  const mediaExts = new Set(("png jpg jpeg gif webp bmp tiff svg mp4 mov avi mkv webm 3gp mp3 m2a wav ogg opus m4a " +
    "flac pdf docx doc odt rtf txt md epub xlsx xls ods csv tsv json xml yaml yml kmz kml geojson gpx pptx ppt odp key " +
    "zip tar gz tgz bz2 xz 7z rar apk ipa html htm").split(" "));
  const baseName = (p) => p.replace(/\/+$/, "").split("/").pop() || p;
  const imageExts = new Set(["png", "jpg", "jpeg", "gif", "webp"]);
  const extOf = (p) => { const b = baseName(p); const i = b.lastIndexOf("."); return i >= 0 ? b.slice(i + 1).toLowerCase() : ""; };
  const imagePath = (p) => imageExts.has(extOf(p));
  const utf8 = new TextEncoder();

  // mediaPath says whether p is an absolute path the media route may serve.
  // A MEDIA directive needs a known extension; a link in a reply (any) does
  // not, because the hub serves any file the session offered.
  function mediaPath(p, any) {
    if (typeof p !== "string" || p.length < 2 || p[0] !== "/" || utf8.encode(p).length > 4096) return false;
    if (/[\x00-\x1f\x7f]/.test(p)) return false;
    if (p.slice(1).split("/").some((s) => s === "" || s === "." || s === "..")) return false;
    return any ? true : mediaExts.has(extOf(p));
  }

  // maskMedia blanks fenced code, inline code and quote lines, so examples
  // there are not directives. Inline code that is a whole directive, or the
  // quoted path of one, stays.
  function maskMedia(text) {
    const lines = text.split("\n");
    let fence = "";
    for (let i = 0; i < lines.length; i++) {
      const f = lines[i].match(/^[ \t]{0,3}(```|~~~)/);
      if (fence) {
        if (f && f[1] === fence) fence = "";
        lines[i] = " ".repeat(lines[i].length);
      } else if (f) {
        fence = f[1];
        lines[i] = " ".repeat(lines[i].length);
      } else if (/^[ \t]*>/.test(lines[i])) {
        lines[i] = " ".repeat(lines[i].length);
      }
    }
    const masked = lines.join("\n");
    return masked.replace(/`[^`\n]+`/g, (code, at) => {
      if (/MEDIA:[ \t]*$/i.test(masked.slice(Math.max(0, at - 20), at))) return code;
      if (/^MEDIA:/i.test(code.slice(1, -1).trim())) return code;
      return " ".repeat(code.length);
    });
  }

  // With inPlace, a directive naming an HTML page becomes a Markdown link on
  // its own line, which renders as that page's card where the directive
  // stood, so every page line of a reply has its own card; other files are
  // returned in paths.
  function mediaDirectives(text, inPlace) {
    if (!/MEDIA:/i.test(text)) return { paths: [], text };
    const scan = maskMedia(text);
    const tag = /[`"'*_]{0,3}MEDIA:[ \t]*(`[^`\n]+`|"[^"\n]+"|'[^'\n]+'|\/[^ \t\n\f\r`"'<>]+)/gi;
    const spans = [];
    const paths = [];
    let m;
    while ((m = tag.exec(scan))) {
      const pStart = m.index + m[0].length - m[1].length;
      let raw = text.slice(pStart, pStart + m[1].length);
      let p;
      if ("`\"'".includes(raw[0])) {
        p = raw.slice(1, -1).trim();
      } else {
        const glued = raw.search(/MEDIA:/i);
        if (glued > 0) {
          raw = raw.slice(0, glued);
          tag.lastIndex = pStart + glued;
        }
        raw = raw.replace(/[.,;:!?)\]}*_]+$/, "");
        p = raw;
      }
      if (!mediaPath(p)) continue;
      let end = pStart + raw.length;
      for (let n = 0; n < 3 && end < text.length && "`\"'*_".includes(text[end]); n++) end++;
      if (text[end] === "." && (end + 1 === text.length || text[end + 1] === " " || text[end + 1] === "\n")) end++;
      const here = inPlace && pagePath(p);
      spans.push([m.index, end, here ? "\n\n[page](<" + p + ">)\n\n" : ""]);
      if (!here && !paths.includes(p)) paths.push(p);
    }
    if (!spans.length) return { paths: [], text };
    let out = "";
    let last = 0;
    for (const [a, b, rep] of spans) {
      out += text.slice(last, a) + rep;
      last = b;
    }
    out += text.slice(last);
    return { paths, text: out.replace(/\n{3,}/g, "\n\n").trim() };
  }

  // hidePending cuts a directive still being typed at the end of a
  // streamed reply, so its path never flashes on screen.
  function hidePending(text) {
    const cut = text.search(/(?:[`"'*_]{0,3}MEDIA:[ \t]*(?:[`"'~/][^\n]*)?|(?<![A-Za-z0-9])[`"'*_]{0,3}M(?:E(?:D(?:I(?:A)?)?)?)?)$/i);
    return cut < 0 ? text : text.slice(0, cut);
  }

  // markdownMedia is the node for ![alt](/abs/path) or [label](/abs/path)
  // in a reply, which follows hub.MarkdownMedia: an image inline, a link
  // that downloads the file, a card for an HTML page. It is null for a
  // path the hub would not serve, which shows as its label.
  function markdownMedia(base, p, label, image) {
    if (!mediaPath(p, true)) return null;
    if (imagePath(p)) {
      const a = mediaImage(base, p);
      if (label) a.querySelector("img").alt = label;
      return a;
    }
    if (pagePath(p)) return pageCard(base, { path: p });
    return mediaFile(base, p, false, { link: true });
  }

  const mediaURL = (base, p) => base + "/media?path=" + encodeURIComponent(p);
  // seenURL is the copy Hermes kept of an image the model saw, by its id.
  const seenURL = (base, id, thumb) => (/^[0-9a-f]{64}$/.test(id) ? base + "/seen/" + id + (thumb ? "?size=thumb" : "") : "");

  // openImage shows an image full size over the page. A click anywhere or
  // Escape closes it; the link opens the original in a new tab.
  function openImage(src, name) {
    const prev = document.activeElement;
    const box = el("div", "lightbox");
    box.setAttribute("role", "dialog");
    box.setAttribute("aria-modal", "true");
    box.setAttribute("aria-label", name || "Image");
    box.tabIndex = -1;
    const img = el("img");
    img.src = src;
    img.alt = name || "";
    const bar = el("div", "lightbox-bar");
    const open = el("a", "", "Open original");
    open.href = src;
    open.target = "_blank";
    open.rel = "noopener";
    const shut = el("button", "", "Close");
    shut.type = "button";
    bar.append(el("span", "name", name || ""), open, shut);
    box.append(img, bar);
    // The viewer holds a history entry so Back closes it and nothing else.
    let entry = false;
    try { history.pushState({ lightbox: true }, "", location.href); entry = true; } catch (_) { /* no history entry */ }
    let done = false;
    const close = (fromBack) => {
      if (done) return;
      done = true;
      box.remove();
      document.removeEventListener("keydown", onKey, true);
      window.removeEventListener("popstate", onBack);
      if (entry && fromBack !== true && history.state && history.state.lightbox) history.back();
      // The thumbnail's chip may be gone by now: fall back to the message box.
      const back = prev && prev.isConnected && prev !== document.body ? prev : document.getElementById("input");
      if (back && back.focus) back.focus();
    };
    const onKey = (e) => { if (e.key === "Escape") { e.stopPropagation(); close(); } };
    const onBack = () => close(true);
    box.addEventListener("click", (e) => { if (e.target !== open) close(); });
    document.addEventListener("keydown", onKey, true);
    window.addEventListener("popstate", onBack);
    document.body.append(box);
    box.focus();
  }

  // zoomable makes a thumbnail open in the in-page viewer; a modified or
  // middle click keeps the browser's own behavior.
  function zoomable(node, src, name) {
    node.style.cursor = "zoom-in";
    node.addEventListener("click", (e) => {
      if (e.button !== 0 || e.ctrlKey || e.metaKey || e.shiftKey || e.altKey) return;
      e.preventDefault();
      openImage(typeof src === "function" ? src() : src, name);
    });
  }

  // mediaImage is a thumbnail of an image the agent named that opens
  // full size. It turns into the file's name when the hub cannot show it.
  function mediaImage(base, p, cls, fallback, seenId) {
    const a = el("a", cls || "media-img");
    // The copy Hermes kept of what the model saw is the first choice when the
    // row names one; the file the agent named is the second (old rows have only it).
    let kept = seenId ? seenURL(base, seenId) : "";
    a.href = kept || mediaURL(base, p);
    a.target = "_blank";
    a.rel = "noopener";
    a.title = baseName(p || "image");
    const img = el("img");
    img.alt = baseName(p || "image");
    img.loading = "lazy";
    img.src = a.href;
    img.onerror = () => {
      if (kept && p && mediaPath(p)) {
        kept = "";
        a.href = img.src = mediaURL(base, p);
      } else if (fallback && imagePath(fallback) && mediaPath(fallback) && fallback !== p) {
        const other = fallback;
        fallback = "";
        a.href = img.src = mediaURL(base, other);
      } else if (p && mediaPath(p)) a.replaceWith(mediaFile(base, p, true));
      else {
        const box = el("div", "att");
        box.append(el("span", "file", "image"));
        a.replaceWith(box);
      }
    };
    a.append(img);
    zoomable(a, () => a.href, baseName(p || "image"));
    return a;
  }

  // fileCtx is what a file card needs from the page: the chat it belongs
  // to (read from the media base), the routes' fetches and the composer.
  function fileCtx(base) {
    const m = base.match(/^\/api\/sessions\/([^/]+)\/([^/]+)$/);
    const dec = (x) => { try { return decodeURIComponent(x); } catch (_) { return x; } };
    const text = async (url, range) => {
      const r = await fetch(url, { credentials: "same-origin", headers: range ? { Range: range } : {} });
      if (!r.ok && r.status !== 206) throw new Error(String(r.status));
      const buf = await r.arrayBuffer();
      return new TextDecoder("utf-8", { fatal: false }).decode(buf.slice(0, 65536));
    };
    return {
      el, base, backend: m ? dec(m[1]) : "", session: m ? dec(m[2]) : "", origin: location.origin,
      api, range: text,
      preview: async (url) => {
        const r = await fetch(url, { credentials: "same-origin" });
        if (!r.ok) return null;
        const blob = await r.blob();
        return { src: URL.createObjectURL(blob), pages: parseInt(r.headers.get("X-Talaria-Pages") || "0", 10) || 0 };
      },
      draft: (t) => draftToComposer(t),
      copy: (t) => {
        const done = () => toast("Link copied");
        if (navigator.clipboard && navigator.clipboard.writeText) navigator.clipboard.writeText(t).then(done, () => toast("Could not copy the link", { bad: true }));
        else toast("Could not copy the link", { bad: true });
      },
      every: (fn, ms) => { const id = setInterval(fn, ms); return () => clearInterval(id); },
      observe: (node, fn) => {
        if (typeof IntersectionObserver !== "function") { fn(); return; }
        const io = new IntersectionObserver((ents) => { if (ents.some((e) => e.isIntersecting)) { io.disconnect(); fn(); } }, { rootMargin: "200px" });
        io.observe(node);
      },
      zoom: openImage,
      open: (u) => window.open(u, "_blank", "noopener"),
      highlight: (code, ext) => {
        const hl = window.hljs;
        if (!hl || code.length > 100000) return null;
        try {
          if (ext && hl.getLanguage(ext)) return hl.highlight(code, { language: ext, ignoreIllegals: true }).value;
          return hl.highlightAuto(code).value;
        } catch (_) { return null; }
      },
    };
  }

  // draftToComposer puts text in the message box of the open chat, after
  // what is already typed, for the user to edit and send.
  function draftToComposer(text) {
    if (!text || !view) return;
    const input = $("input");
    const had = input.value.replace(/\s+$/, "");
    if (had.includes(text)) { focusInput(); return; }
    input.value = had ? had + "\n\n" + text : text;
    grow();
    focusInput();
  }

  // fileCard is the card of a file the agent offered or linked, from the
  // Hermes server or the computer that runs the chat. offer is a send_file
  // file_offer ({ status } added) or { path, link: true } for a link.
  function fileCard(base, offer) {
    return window.HubFileCard.create(fileCtx(base), offer).node;
  }

  // mediaFile is the card of a file named by path, or a gone card.
  function mediaFile(base, p, gone, extra) {
    return fileCard(base, Object.assign({ path: p, name: baseName(p), status: gone ? "gone" : "", link: !!(extra && extra.link) }, extra));
  }

  // mediaRow shows the files a reply names: images inline, others as chips.
  function mediaRow(base, paths, cls) {
    const row = el("div", "media" + (cls ? " " + cls : ""));
    for (const p of paths) row.append(imagePath(p) ? mediaImage(base, p) : pagePath(p) ? pageCard(base, { path: p }) : mediaFile(base, p));
    return row;
  }

  // Pages are interactive HTML the agent writes in a reply as a fenced
  // block with the info string "page", or as an HTML file it names with
  // MEDIA. This follows hub.PageBlocks in the hub, which decides what the
  // page route serves; a page block's id is the start of its SHA-256.
  const pagePath = (p) => mediaPath(p) && (extOf(p) === "html" || extOf(p) === "htm");

  async function pageId(html) {
    const d = await crypto.subtle.digest("SHA-256", utf8.encode(html));
    return Array.from(new Uint8Array(d).slice(0, 16), (b) => b.toString(16).padStart(2, "0")).join("");
  }

  const entities = { amp: "&", lt: "<", gt: ">", quot: "\"", apos: "'", nbsp: " " };
  function pageTitle(html) {
    const m = html.slice(0, 65536).match(/<title[^>]*>([\s\S]*?)<\/title>/i);
    if (!m) return "";
    const t = m[1].replace(/&(#x[0-9a-f]+|#[0-9]+|[a-z]+);/gi, (all, e) => {
      if (e[0] === "#") {
        const n = e[1] === "x" || e[1] === "X" ? parseInt(e.slice(2), 16) : parseInt(e.slice(1), 10);
        return n > 0 && n <= 0x10ffff && (n < 0xd800 || n > 0xdfff) ? String.fromCodePoint(n) : all;
      }
      return entities[e.toLowerCase()] ?? all;
    }).replace(/\s+/g, " ").trim();
    return t.length > 120 ? t.slice(0, 119) + "…" : t;
  }

  const pageHash = (b, s, ref) => "#/page/" + encodeURIComponent(b) + "/" + encodeURIComponent(s) + "/" + encodeURIComponent(ref);
  // Titles and HTML of the pages the chat's cards show, by ref (a page id
  // or the path of an HTML file).
  const pageInfo = new Map();

  // pageCard shows a page of a reply with its title and an Open button.
  // page is { html } for a page block or { path } for an HTML file.
  function pageCard(base, page) {
    const card = el("div", "page-card");
    const name = el("span", "name", page.html !== undefined ? pageTitle(page.html) || "Page" : page.title || baseName(page.path));
    const kind = el("span", "kind", "Page");
    const open = el("button", "primary", "Open");
    open.type = "button";
    open.disabled = true;
    const text = el("span", "text");
    text.append(name, kind);
    card.append(text, open);
    const ready = (ref) => {
      pageInfo.set(ref, { title: name.textContent, html: page.html, path: page.path });
      open.disabled = false;
      open.onclick = () => {
        if (!view) return;
        pagesView.openedHere = true;
        location.hash = pageHash(view.backend, view.session, ref);
      };
    };
    if (page.path) {
      ready(page.path);
      // A device that is busy with other reads (429) or has not answered yet (503) is asked again a few
      // times before the card says the file is gone: a card drawn right after a publish asks while the
      // device is reading other files.
      const probe = (tries) => api("GET", base + "/page-info?path=" + encodeURIComponent(page.path)).then((r) => {
        if (r && r.title) { name.textContent = r.title; pageInfo.get(page.path).title = r.title; }
      }, (e) => {
        // No answer is not a gone file: ask again when the network is back.
        if (e && e.network) { window.HubNet.whenBack(() => probe(0)); return; }
        if (tries < 4 && e && (e.status === 429 || e.status === 503)) {
          setTimeout(() => probe(tries + 1), 1000 * (tries + 1));
          return;
        }
        card.classList.add("gone");
        kind.textContent = "Gone";
        card.title = "This file is gone, or the computer that has it is offline.";
        open.disabled = true;
      });
      probe(0);
    } else if (window.crypto && crypto.subtle) {
      pageId(page.html).then(ready, () => { kind.textContent = "Cannot open"; });
    } else {
      kind.textContent = "Open the hub over HTTPS to see pages";
    }
    return card;
  }

  // pagesView shows one page of the open chat over the chat, in a frame
  // sandboxed into an opaque origin of its own (allow-same-origin is not
  // set), so it cannot reach the hub or other pages. The page talks back
  // only over the MessagePort sent on its first load; a later load means the
  // frame left the page, so the port closes. Leaving the page drops the frame,
  // so opening the page again starts it afresh.
  const pageSandbox = "allow-scripts allow-forms allow-modals allow-popups";
  const maxPageText = 200000;
  const pagesView = {
    cur: null,
    openedHere: false,

    open(chat, ref) {
      const c = this.cur;
      if (c && c.chat === chat && c.ref === ref) {
        c.box.hidden = false;
        return;
      }
      this.destroy();
      const info = pageInfo.get(ref) || {};
      const file = ref.startsWith("/");
      const box = el("div", "pageview");
      box.setAttribute("role", "dialog");
      box.setAttribute("aria-modal", "true");
      const bar = el("div", "pageview-bar");
      const back = el("button", "", "Back");
      back.type = "button";
      const title = el("span", "name", info.title || (file ? baseName(ref) : "Page"));
      box.setAttribute("aria-label", title.textContent);
      const status = el("span", "status");
      status.setAttribute("aria-live", "polite");
      const save = el("a", "", "Download");
      save.rel = "noopener";
      save.download = (file ? baseName(ref) : (info.title || "page").replace(/[^\w .-]+/g, "").trim().slice(0, 60) || "page") + (file ? "" : ".html");
      if (file) save.href = mediaURL(chat.base, ref) + "&download=1";
      else if (info.html !== undefined) save.href = URL.createObjectURL(new Blob([info.html], { type: "application/octet-stream" }));
      else save.hidden = true;
      const reload = el("button", "", "Reload");
      reload.type = "button";
      bar.append(back, title, status, reload, save);
      const frame = el("iframe");
      frame.setAttribute("sandbox", pageSandbox);
      frame.referrerPolicy = "no-referrer";
      frame.title = title.textContent;
      const src = chat.base + "/page?" + (file ? "path=" : "id=") + encodeURIComponent(ref);
      const note = el("div", "pageview-note");
      note.hidden = true;
      note.setAttribute("role", "status");
      box.append(bar, note, frame);
      const cur = { chat, ref, box, frame, port: null, blob: save.href.startsWith("blob:") ? save.href : "", status, note, timer: 0 };
      const sender = () => window.HubPageSend.sender({
        title: () => (pageInfo.get(ref) || {}).title || title.textContent,
        deliver: (text) => {
          if (view !== chat) throw new Error("The chat is not open");
          return chat.deliver(text, [], undefined, true);
        },
        state: (st) => this.sendState(cur, st),
        reply: (id, r) => { if (id && cur.port) cur.port.postMessage({ type: "result", id, ok: r.ok, error: r.error || "" }); },
      });
      cur.sender = sender();
      cur.act = window.HubPageSend.activation({
        win: window,
        active: () => !!navigator.userActivation && navigator.userActivation.isActive,
        // showPicker on a text input whose list is not in the document ends
        // the activation in Chrome and Firefox and shows nothing. Date and
        // color inputs would open their picker; do not use them.
        consume: () => {
          const i = document.createElement("input");
          i.setAttribute("list", "hub-no-such-list");
          try { i.showPicker(); } catch (_) { /* not active, or not supported: take() refuses */ }
        },
        later: (f, ms) => setTimeout(f, ms),
        cancel: (id) => clearTimeout(id),
      });
      cur.act.settle();
      this.cur = cur;
      let loads = 0;
      frame.addEventListener("load", () => {
        loads++;
        if (cur.port) { cur.port.close(); cur.port = null; }
        if (loads > 1) {
          this.say(cur, "The page left; its buttons no longer reach the chat. Reload to start it again.", 0);
          return;
        }
        const ch = new MessageChannel();
        ch.port1.onmessage = (e) => this.message(cur, e.data);
        cur.port = ch.port1;
        frame.contentWindow.postMessage({ type: "hermes-page:init" }, "*", [ch.port2]);
      });
      back.onclick = () => this.back();
      reload.onclick = () => { loads = 0; this.say(cur, ""); cur.sender = sender(); frame.src = src; };
      box.addEventListener("keydown", (e) => { if (e.key === "Escape") { e.stopPropagation(); this.back(); } });
      frame.src = src;
      document.body.append(box);
      back.focus();
    },

    // message handles what the page sends over its port.
    // A hidden page is ignored, so it cannot add text to the message box or
    // the clipboard while the user works in the chat.
    message(cur, d) {
      if (cur !== this.cur || !cur.port || cur.box.hidden || !d || typeof d !== "object") return;
      const text = typeof d.text === "string" && d.text.length <= maxPageText ? d.text : null;
      // A send or draft is taken only right after the user's own click or key
      // press in the frame: fresh(cur) reads the hub's own activation.
      if (d.type === "send" && text !== null) this.fresh(cur).then((ok) => cur.sender.send(typeof d.id === "number" ? d.id : 0, text, ok));
      else if (d.type === "draft" && text !== null) this.draft(cur, d.id, text);
      else if (d.type === "copy" && text !== null) this.copy(cur, text);
      else if (d.type === "copied") this.say(cur, "Copied", 2000);
      else if (d.type === "send" || d.type === "draft" || d.type === "copy") this.say(cur, "The page sent too much text.", 4000);
    },

    toComposer(cur, text) {
      if (!text.trim() || view !== cur.chat) return;
      const input = $("input");
      const had = input.value.replace(/\s+$/, "");
      input.value = had ? had + "\n\n" + text : text;
      this.back();
      grow();
      focusInput();
      banner("The page put text in the message box. Edit it, then send it.");
    },

    // fresh answers true once per click or key press of the user in the
    // page's frame (see HubPageSend.activation).
    fresh(cur) {
      return cur.act.take();
    },

    // draft puts a page's text in the message box, with the same rule as a
    // send; a refused draft shows the error the way a refused send does.
    async draft(cur, id, text) {
      const reply = (r) => { if (id && cur.port) cur.port.postMessage({ type: "result", id, ok: r.ok, error: r.error || "" }); };
      if (!(await this.fresh(cur))) {
        this.sendState(cur, { failed: new Error(window.HubPageSend.noClick), text });
        reply({ ok: false, error: window.HubPageSend.noClick });
        return;
      }
      if (cur !== this.cur) return;
      this.toComposer(cur, text);
      reply({ ok: true });
    },

    // sendState shows the result of a page's send in a line under the bar:
    // the page stays open and usable. A failure offers Retry and Copy.
    sendState(cur, st) {
      const n = cur.note;
      clearTimeout(cur.noteTimer);
      n.replaceChildren();
      n.classList.toggle("bad", !!st.failed);
      n.hidden = false;
      if (st.sending) {
        n.append("Sending to the chat\u2026");
      } else if (st.sent) {
        n.append("Sent to the chat");
      } else {
        n.append("Could not send: " + st.failed.message);
        const copy = el("button", "", "Copy");
        copy.type = "button";
        copy.onclick = () => this.copy(cur, st.text);
        if (st.retry) {
          const retry = el("button", "", "Retry");
          retry.type = "button";
          retry.onclick = () => st.retry();
          n.append(retry);
        }
        n.append(copy);
      }
    },

    async copy(cur, text) {
      try {
        await navigator.clipboard.writeText(text);
        this.say(cur, "Copied", 2000);
      } catch (_) {
        copyBox(text);
      }
    },

    say(cur, text, ms) {
      clearTimeout(cur.timer);
      cur.status.textContent = text;
      if (ms) cur.timer = setTimeout(() => { cur.status.textContent = ""; }, ms);
    },

    back() {
      const c = this.cur;
      if (!c) return;
      if (this.openedHere && /^#\/page\//.test(location.hash)) {
        this.openedHere = false;
        history.back();
      } else {
        location.replace(chatHash(c.chat.backend, c.chat.session));
      }
    },

    // hide leaves the page for good: the frame goes out of the document. A
    // frame that is only hidden keeps its own process alive, and on Android
    // Chrome its stale touch area can cover the chat and swallow every tap.
    // Back, the Close button and any other exit end here through route.
    hide() {
      this.destroy();
    },

    destroy() {
      const c = this.cur;
      this.cur = null;
      if (!c) return;
      clearTimeout(c.timer);
      if (c.port) c.port.close();
      c.act.off();
      if (c.blob) URL.revokeObjectURL(c.blob);
      c.box.remove();
    },
  };

  // showText shows a long text, such as a background command's output, in
  // a dialog.
  function showText(title, text) {
    if (document.querySelector("dialog.copybox")) return;
    const d = el("dialog", "picker copybox");
    d.append(el("h2", "", title || "Output"));
    const ta = el("textarea");
    ta.readOnly = true;
    ta.value = text;
    ta.setAttribute("aria-label", "Output");
    const body = el("div", "pbody");
    body.append(ta);
    const foot = el("div", "pfoot");
    const shut = el("button", "primary", "Close");
    shut.type = "button";
    shut.onclick = () => d.close();
    foot.append(shut);
    d.append(body, foot);
    d.addEventListener("close", () => d.remove());
    document.body.append(d);
    d.showModal();
    ta.scrollTop = ta.scrollHeight;
  }

  // copyBox shows text selected for the user to copy, when the browser
  // does not let the hub write the clipboard.
  function copyBox(text) {
    if (document.querySelector("dialog.copybox")) return;
    const d = el("dialog", "picker copybox");
    d.append(el("h2", "", "Copy this text"), el("p", "intro", "The browser did not let the page copy it. Select it and copy it yourself."));
    const ta = el("textarea");
    ta.readOnly = true;
    ta.value = text;
    const body = el("div", "pbody");
    body.append(ta);
    const foot = el("div", "pfoot");
    const sel = el("button", "", "Select all");
    sel.type = "button";
    sel.onclick = () => { ta.focus(); ta.select(); };
    const shut = el("button", "primary", "Close");
    shut.type = "button";
    shut.onclick = () => d.close();
    foot.append(sel, shut);
    d.append(body, foot);
    d.addEventListener("close", () => d.remove());
    document.body.append(d);
    d.showModal();
    ta.focus();
    ta.select();
  }

  const splitAttachments = (text) => window.HubAttach.split(text);

  // attachmentRow shows a message's attachments: a thumbnail when the page
  // has the image or the hub can fetch it from Hermes, else the file's name.
  function attachmentRow(atts, base, seen) {
    const row = el("div", "atts");
    // The images Hermes gave the model keep a copy, in the order they were attached.
    let nth = 0;
    for (const a of atts) {
      const kept = a.image || (a.path && imagePath(a.path)) ? (seen || [])[nth++] : null;
      const fetched = !a.url && base && a.path && imagePath(a.path) && mediaPath(a.path);
      if (fetched) {
        row.append(mediaImage(base, a.path, "att image", a.fallback, kept && kept.id));
        continue;
      }
      if (!a.url && base && kept && seenURL(base, kept.id)) {
        row.append(mediaImage(base, a.path || "", "att image", "", kept.id));
        continue;
      }
      const box = el("div", "att" + (a.url ? " image" : ""));
      if (a.title) box.title = a.title;
      if (a.url) {
        const img = el("img");
        img.alt = a.name;
        img.src = a.url;
        box.append(img);
        zoomable(box, a.url, a.name);
      } else if (a.pdf || /\.pdf$/i.test(a.name)) {
        box.append(pdfIcon(), el("span", "name", a.name));
        if (a.pages) box.append(el("span", "size", pages(a.pages)));
      } else {
        box.append(el("span", "file", a.image ? "image" : "file"), el("span", "name", a.name));
      }
      row.append(box);
    }
    return row;
  }

  const pages = (n) => n + (n === 1 ? " page" : " pages");

  function pdfIcon() {
    const ns = "http://www.w3.org/2000/svg";
    const svg = document.createElementNS(ns, "svg");
    svg.setAttribute("viewBox", "0 0 24 24");
    svg.setAttribute("class", "pdf");
    svg.setAttribute("aria-label", "PDF");
    svg.setAttribute("role", "img");
    const path = document.createElementNS(ns, "path");
    path.setAttribute("d", "M6 2h8l6 6v14H6z M14 2v6h6");
    path.setAttribute("fill", "none");
    path.setAttribute("stroke", "currentColor");
    path.setAttribute("stroke-width", "1.6");
    path.setAttribute("stroke-linejoin", "round");
    const label = document.createElementNS(ns, "text");
    label.setAttribute("x", "13");
    label.setAttribute("y", "18");
    label.setAttribute("text-anchor", "middle");
    label.setAttribute("font-size", "6.5");
    label.setAttribute("font-weight", "700");
    label.setAttribute("fill", "currentColor");
    label.textContent = "PDF";
    svg.append(path, label);
    return svg;
  }

  const isPDF = (f) => f.type === "application/pdf" || /\.pdf$/i.test(f.name || "");

  // pdfPages guesses a PDF's page count from the /Count of its page tree,
  // or 0 when the tree is in a compressed object stream. The hub counts
  // the pages itself when the message is sent.
  async function pdfPages(f) {
    try {
      const text = new TextDecoder("latin1").decode(await f.arrayBuffer());
      let n = 0;
      let seen = 0;
      for (const m of text.matchAll(/\/Type\s*\/Pages\b/g)) {
        if (++seen > 1000) break;
        const before = text.slice(Math.max(0, m.index - 2000), m.index);
        const after = text.slice(m.index, m.index + 2000);
        const start = before.lastIndexOf("<<");
        const end = after.indexOf(">>");
        if (start < 0 || end < 0) continue;
        const c = (before.slice(start) + after.slice(0, end)).match(/\/Count\s+(\d+)/);
        if (c) n = Math.max(n, +c[1]);
      }
      return n;
    } catch (_) {
      return 0;
    }
  }

  const pageRange = /^\s*[1-9]\d{0,6}\s*(?:-\s*(?:[1-9]\d{0,6})?\s*)?$/;

  const imageTypes = ["image/png", "image/jpeg", "image/gif", "image/webp"];
  const limits = { count: 10, images: 10, image: 25 << 20, file: 32 << 20, total: 64 << 20 };

  // attachments are the files waiting in the composer.
  const attachments = {
    list: [],
    add(files) {
      for (const f of files) {
        const image = imageTypes.includes(f.type);
        const total = this.list.reduce((n, a) => n + a.file.size, 0) + f.size;
        let why = "";
        if (this.list.length >= limits.count) why = "Attach at most " + limits.count + " files to one message.";
        else if (!f.size) why = f.name + " is empty.";
        else if (image && f.size > limits.image) why = f.name + " is larger than 25 MB, the most Talaria takes for an image.";
        else if (!image && f.size > limits.file) why = f.name + " is larger than 32 MB, the most the hub takes for a file.";
        else if (total > limits.total) why = "The attachments add up to more than 64 MB.";
        if (why) { banner(why, true); break; }
        const a = { file: f, image, url: image ? URL.createObjectURL(f) : "", pdf: !image && isPDF(f), pages: 0, range: "" };
        this.list.push(a);
        if (a.pdf) pdfPages(f).then((n) => { a.pages = n; if (this.list.includes(a)) this.draw(); });
      }
      this.draw();
    },
    remove(a) {
      this.list = this.list.filter((x) => x !== a);
      if (a.url) URL.revokeObjectURL(a.url);
      this.draw();
    },
    clear() {
      for (const a of this.list) if (a.url) URL.revokeObjectURL(a.url);
      this.list = [];
      this.draw();
    },
    take() {
      const l = this.list;
      this.list = [];
      this.draw();
      return l;
    },
    restore(l) {
      this.list = l.concat(this.list);
      this.draw();
    },
    // rangeBox lets the user pick the pages of a PDF that the agent sees,
    // behind a disclosure. Empty means the hub picks.
    rangeBox(a) {
      const d = el("details", "range");
      d.open = !!a.range;
      const s = el("summary", "", a.range ? "pages " + a.range : "pages");
      s.title = "Choose which pages are sent to the agent";
      const input = el("input");
      input.type = "text";
      input.inputMode = "numeric";
      input.placeholder = "all";
      input.value = a.range;
      input.setAttribute("aria-label", "Pages of " + (a.file.name || "the PDF") + " to show, such as 3-10");
      input.onchange = () => {
        const v = input.value.replace(/\s+/g, "");
        if (v && !pageRange.test(v)) {
          banner("Pick pages as a number or a range such as 3-10.", true);
          input.value = a.range;
          return;
        }
        a.range = v;
        s.textContent = v ? "pages " + v : "pages";
      };
      d.append(s, input);
      return d;
    },
    draw() {
      const box = $("chips");
      box.replaceChildren();
      box.hidden = !this.list.length;
      for (const a of this.list) {
        const chip = el("div", "chip");
        // An image opens full size in the viewer; the thumbnail and the
        // name are one button, the x beside it only removes.
        const head = a.url ? el("button", "open") : chip;
        if (a.url) {
          head.type = "button";
          head.title = "View " + (a.file.name || "attachment");
          head.onclick = () => openImage(a.url, a.file.name || "attachment");
          const img = el("img");
          img.alt = "";
          img.src = a.url;
          head.append(img);
        } else if (a.pdf) {
          chip.append(pdfIcon());
        } else {
          chip.append(el("span", "file", "file"));
        }
        head.append(el("span", "name", a.file.name || "attachment"));
        if (a.url) chip.append(head);
        chip.append(el("span", "size", a.pdf && a.pages ? pages(a.pages) : size(a.file.size)));
        if (a.pdf) chip.append(this.rangeBox(a));
        const x = el("button", "", "\u00d7");
        x.type = "button";
        x.title = "Remove " + (a.file.name || "attachment");
        x.setAttribute("aria-label", x.title);
        x.onclick = () => this.remove(a);
        chip.append(x);
        box.append(chip);
      }
      composer.update();
    },
  };

  function setTitle(title) {
    $("title").textContent = title || t("newchat");
    document.title = (title || t("newchat")) + " - Talaria";
  }

  function highlightBash(code) {
    const hl = window.hljs;
    if (!hl || !hl.getLanguage("bash") || code.length > 100000) return null;
    try {
      return hl.highlight(code, { language: "bash", ignoreIllegals: true }).value;
    } catch (_) {
      return null;
    }
  }

  function parseResult(r) {
    if (r && typeof r === "object") return r;
    if (typeof r !== "string" || r[0] !== "{") return null;
    try { return JSON.parse(r); } catch (_) { return null; }
  }

  // diffView shows Hermes' inline edit diff. Hermes renders it for a
  // terminal, with ANSI colors and a header line; the colors are dropped
  // and each line is styled by its diff prefix instead.
  function diffView(text) {
    const pre = el("pre", "diff");
    const lines = String(text).split("\n");
    lines.forEach((raw, i) => {
      const colored = raw.includes("\x1b[");
      const line = raw.replace(/\x1b\[[0-9;]*[A-Za-z]/g, "");
      if (i === 0 && !colored) return;
      let cls = "";
      if (line.startsWith("@@")) cls = "hunk";
      else if (line.startsWith("+++") || line.startsWith("---")) cls = "file";
      else if (line.startsWith("+")) cls = "add";
      else if (line.startsWith("-")) cls = "del";
      else if (colored && i > 0 && !line.startsWith(" ")) cls = "file";
      pre.append(el("span", cls, line));
    });
    return pre;
  }

  function size(n) {
    const base = n % 1024 === 0 ? 1024 : 1000;
    if (n >= base * base) return +(n / (base * base)).toFixed(1) + "M";
    if (n >= base) return Math.round(n / base) + "K";
    return String(n);
  }

  function tokens(n) {
    if (n >= 1e6) return +(n / 1e6).toFixed(1) + "M";
    if (n >= 1000) return Math.round(n / 1000) + "k";
    return String(n);
  }

  // metric is one meter of the line under the title: a bar on wide
  // screens, a small ring on phones. It turns the warning color at 80%.
  function metric(cls, label, pct, text, longText, title) {
    const sp = el("span", "metric " + cls + (pct >= 80 ? " hi" : ""));
    sp.append(el("span", "lbl", label));
    const meter = el("span", "meter");
    meter.setAttribute("aria-hidden", "true");
    meter.style.setProperty("--p", String(pct));
    const fill = el("span");
    fill.style.width = pct + "%";
    meter.append(fill);
    sp.append(meter, text);
    if (longText) sp.append(el("span", "long", longText));
    if (title) sp.title = title;
    return sp;
  }

  // contextPart shows how much of the model's context window the chat
  // fills.
  function contextPart(info) {
    const u = info.usage || {};
    const max = u.context_max || info.context_length;
    if (!max) return null;
    const used = u.context_used;
    if (typeof used !== "number") {
      const sp = el("span", "metric ctx");
      sp.append(tokens(max), el("span", "long", " context"));
      sp.title = "The model's context window. It shows how full it is after the next reply.";
      return sp;
    }
    const pct = Math.min(100, Math.round((used / max) * 100));
    return metric("ctx", "ctx", pct, (u.context_estimated ? "~" : "") + tokens(used) + "/" + tokens(max), " context",
      pct + "% of the model's context window is in use" + (u.context_estimated ? " (estimated)" : "") +
      ". When it fills up, Talaria summarizes older messages to make room.");
  }

  // limitParts are the meters of the usage windows that the chat's Claude
  // account or ChatGPT plan reports.
  function limitParts(info, at) {
    const c = at || view;
    if (!c || !info.provider) return { name: null, parts: [] };
    if (info.provider === "openrouter") {
      openRouter.refresh(c.backend, redrawOpenRouter);
      const chip = openRouter.chip(c.backend, false);
      return { name: null, parts: chip ? [chip] : [] };
    }
    const a = claude.account(c.backend, info.provider, c.session, info.model || (info.usage || {}).model || "");
    if (!a) return { name: null, parts: [] };
    const out = [];
    if (a.signed_in) {
      for (const [kind, short, long] of [["session", "5h", "5-hour limit"], ["weekly_all", "week", "Weekly limit"]]) {
        const w = ((a.usage && a.usage.windows) || []).find((x) => x.kind === kind);
        if (!w || typeof w.used_percent !== "number") continue;
        const pct = Math.min(100, Math.round(w.used_percent));
        out.push(metric("lim", short, pct, pct + "%", "", long + ": " + pct + "% used" + (claude.reset(w) ? ", resets " + claude.reset(w) : "")));
      }
    }
    return { name: a, parts: out };
  }

  // drawInfo fills the line under the title: model or account, how much
  // of the context the chat uses, this turn's tokens (phones) and the
  // account's limits. It opens the model and thinking settings.
  function drawInfo(info) {
    syncView();
    const u = info.usage || {};
    const model = info.model || u.model;
    // A pick whose target is the model in use is answered.
    if (settings.ask && model && model === settings.ask.model) settings.ask = null;
    const line = $("infoline");
    line.replaceChildren();
    const lim = limitParts(info);
    const apiKey = view && info.provider === claude.apiProvider;
    const who = el("b", "who1");
    if (lim.name) {
      if (lim.name.provider !== claude.chatgptProvider && !/^Claude\b/.test(lim.name.label)) who.append(el("span", "long", "Claude "));
      who.append(lim.name.label);
      const next = info.provider === "claude-pool" && view ? claude.poolNext(view.backend, view.session) : null;
      if (next) who.append(" \u00b7 " + next.label.replace(/^Claude \((.+)\)$/, "$1"));
      who.title = (lim.name.email ? lim.name.label + ": " + lim.name.email : lim.name.label) + (model ? ", " + model : "");
    } else if (apiKey) {
      who.append(claude.apiName);
      who.title = "Anthropic API with an API key" + (model ? ", " + model : "");
    } else {
      who.append(model || (view && !view.loaded ? "\u2026" : "Chat settings"));
      who.title = model ? "Model: " + model : "";
    }
    line.append(who);
    if ((lim.name || apiKey) && model) {
      const m = el("span", "model", model);
      m.title = "Model";
      line.append(m);
    }
    if (lim.name && !lim.name.signed_in) line.append(el("span", "claude-off", "not signed in"));
    const ran = view && info.provider === "claude-pool" ? claude.ranOn(view.backend, view.session) : "";
    if (ran) {
      const r = el("span", "claude-use full", ran);
      r.title = "The chat's last call used the API credits of an account because every subscription account was at its limit";
      line.append(r);
    }
    const ctx = contextPart(info);
    if (ctx) line.append(ctx);
    const subs = el("span", "subs");
    subs.id = "subsline";
    line.append(subs);
    drawSubs();
    const mt = el("span", "mtok");
    mt.id = "mtok";
    line.append(mt, el("span", "break"));
    line.append(...lim.parts);
    line.append(el("span", "grow"));
    const asking = el("span", "asking", "Model switch needs your OK");
    asking.hidden = !settings.ask;
    line.append(asking);
    line.append(el("span", "who2", me.display || me.user || ""));
    $("qpbtn").hidden = !(view && me.agent);
    mirrorTokens();
    const p = view ? view.place : null;
    let cwd = info.cwd;
    if (p) cwd = p.kind === "server" ? info.cwd : "";
    else if (p === undefined && me.computers) cwd = "";
    const cl = $("cwdline");
    cl.hidden = !cwd;
    cl.textContent = cwd ? base(cwd) : "";
    cl.title = cwd ? "Working folder: " + cwd : "";
    if (view && !$("info").hidden) claude.note($("claudenote"), view.backend, info);
    settings.sync(info);
    if (page) {
      page.meters(view ? pageMeters(info) : []);
      if (view) page.rememberInfo(view.backend, info);
    }
  }

  // The page chat before its first message has no chat to ask, so its
  // model list, default model and context window come from the backend
  // (GET /api/backends/<id>/models). idle holds them, the model and thinking
  // level the user picked for the chat that the first message creates, and
  // the state of the load.
  // profiles are the backend's model profiles (none on a backend without
  // them), and profile the one the chat starts from: Default until the
  // user picks another.
  const idle = { backend: "", data: null, at: 0, loading: false, failed: false, pick: null, effort: "", profiles: null, profile: "" };
  const idleFresh = 5 * 60000;

  // idleBackend is the backend a new page chat runs on: that of the
  // computer that runs the extension, else the user's default.
  function idleBackend() {
    const c = computers.find((x) => x.id === page.device());
    return (c && c.backend_id) || me.default_backend || "";
  }

  async function idleLoad() {
    if (idle.loading) return;
    let backend = idleBackend();
    if (idle.data && idle.backend === backend && Date.now() - idle.at < idleFresh) return;
    idle.loading = true;
    try {
      if (!backend) backend = ((await api("GET", "/api/backends"))[0] || {}).id || "";
      if (!backend) return;
      const [data, ms] = await Promise.all([api("GET", "/api/backends/" + encodeURIComponent(backend) + "/models"),
        api("GET", "/api/backends/" + encodeURIComponent(backend) + "/model-settings").catch(() => null)]);
      if (idle.backend !== backend) { idle.pick = null; idle.effort = ""; idle.profile = ""; }
      const profiles = (ms && ms.profiles) || null;
      if (profiles && !profiles.some((x) => x.id === idle.profile)) idle.profile = (profiles.find((x) => x.source === "default") || profiles[0] || {}).id || "";
      Object.assign(idle, { backend, data, profiles, at: Date.now(), failed: false });
    } catch (_) {
      idle.failed = true;
      idle.at = Date.now() - idleFresh + 30000;
    } finally {
      idle.loading = false;
    }
    if (!view && page) pageIdle();
  }

  // idleOffers says whether the backend offers a model.
  function idleOffers(provider, model) {
    const ps = (idle.data && idle.data.providers) || [];
    return ps.some((p) => (!provider || p.id === provider) && p.models.some((m) => m.id === model));
  }

  // idleModel is the model the next page chat runs on: the user's pick,
  // else the model of the last page chat if the backend still offers it,
  // else the backend's default.
  function idleModel() {
    const d = idle.data;
    if (!d) return null;
    if (idle.pick && idleOffers(idle.pick.provider, idle.pick.model)) return idle.pick;
    const last = page.lastInfo();
    if (last && last.backend === idle.backend && idleOffers(last.provider, last.model)) return { provider: last.provider, model: last.model };
    return { provider: d.provider, model: d.model };
  }

  // idleContext is the context window of a model before a chat reports it:
  // the one the backend resolved for its default model, 1M for a model
  // whose ID says [1m], 200k for another Claude model, else what the last
  // page chat on that model showed.
  function idleContext(m) {
    const d = idle.data;
    if (m.model === d.model && m.provider === d.provider && d.context_length) return d.context_length;
    if (/\[1m\]$/.test(m.model)) return 1000000;
    if (/^claude-/.test(m.model)) return 200000;
    const last = page.lastInfo();
    return last && last.model === m.model ? last.context_length || 0 : 0;
  }

  // idleInfo is what a chat's info would be: the model, its window, no
  // tokens used.
  function idleInfo() {
    const m = idleModel();
    if (!m) return null;
    const max = idleContext(m);
    return { provider: m.provider, model: m.model, context_length: max, reasoning_effort: idle.effort,
      usage: { model: m.model, context_max: max, context_used: 0 } };
  }

  // pageIdle fills the page chat's meters and model chip before the chat
  // starts: the model, its context window, the account's limits and no
  // tokens. A chat has none yet.
  function pageIdle() {
    if (view) return;
    idleLoad();
    let info = idleInfo();
    if (!info) {
      const last = idle.failed ? page.lastInfo() : null;
      if (!last) { $("info").hidden = true; page.meters([]); return; }
      info = { provider: last.provider, model: last.model, context_length: last.context_length,
        usage: { model: last.model, context_max: last.context_length, context_used: 0 } };
      $("info").hidden = true;
      page.meters(pageMeters(info, { backend: last.backend, session: "" }), info);
      return;
    }
    $("info").hidden = false;
    settings.syncIdle(info);
    page.meters(pageMeters(info, { backend: idle.backend, session: "" }), info);
  }

  // drawSubs shows the chat's running subagents in the line under the
  // title, by model: "subagents: Haiku ×6".
  function drawSubs() {
    const sp = $("subsline");
    if (!sp) return;
    renamePeers();
    let models = [];
    try { models = activity.liveModels(); } catch (_) { /* before Activity starts */ }
    const counts = new Map();
    for (const m of models) {
      const name = shortModel(m);
      counts.set(name, (counts.get(name) || 0) + 1);
    }
    const parts = [...counts].map(([name, n]) => name + " \u00D7" + n);
    sp.hidden = !parts.length;
    sp.textContent = parts.length ? "subagents: " + parts.join(", ") : "";
    sp.title = parts.length ? "Subagents running now, by model" : "";
  }

  // shortModel names a model in a few letters: Haiku for claude-haiku-5-5.
  function shortModel(id) {
    const m = /^claude-([a-z]+)-/.exec(id || "");
    if (m) return m[1][0].toUpperCase() + m[1].slice(1);
    return id || "model";
  }

  // pageMeters are the page chat's meter row: the context window, the
  // Claude account's windows, and the tokens of the chat.
  function pageMeters(info, at) {
    const out = [];
    const u = info.usage || {};
    const max = u.context_max || info.context_length;
    if (max && typeof u.context_used === "number") {
      const pct = Math.min(100, Math.round((u.context_used / max) * 100));
      out.push(metric("ctx", "", pct, (u.context_estimated ? "~" : "") + tokens(u.context_used) + " / " + tokens(max) + " tokens", "",
        pct + "% of the model's context window is in use" + (u.context_estimated ? " (estimated)" : "") +
        ". When it fills up, Talaria summarizes older messages to make room."));
    } else if (max) {
      out.push(contextPart(info));
    }
    out.push(...limitParts(info, at).parts);
    const tin = u.prompt || u.input || 0;
    const tout = u.output || 0;
    const io = el("span", "metric io", "In " + tokens(tin) + " \u00B7 Out " + tokens(tout));
    io.title = "Tokens this chat has sent to the model (in) and received (out)";
    out.push(io);
    return out;
  }

  // mirrorTokens copies this turn's tokens from the top bar into the line
  // under the title, where phones show them.
  function mirrorTokens() {
    const mt = $("mtok");
    if (!mt) return;
    const tok = $("tok");
    const turn = $("tokturn");
    const txt = tok.hidden ? "" : turn.textContent.replace(/ (this|last) turn$| in this chat$/, "");
    mt.textContent = txt;
    mt.hidden = !txt;
    if (txt) mt.title = "This turn: " + txt;
  }
  new MutationObserver(mirrorTokens).observe($("tok"), { childList: true, subtree: true, characterData: true, attributes: true });

  const effortNames = { "": "Default", none: "Off", minimal: "Minimal", low: "Low", medium: "Medium",
    high: "High", xhigh: "Extra high", max: "Max", ultra: "Ultra" };

  // settings is the model and thinking level panel that opens from the
  // line under the title. It loads the model list when first opened.
  const settings = {
    models: null,
    subagents: null,
    info: {},
    note(text, bad) {
      const n = $("settings-note");
      n.replaceChildren(text || "");
      n.classList.toggle("bad", !!bad);
      // The question stays under the picker until it is answered: closing
      // the panel or a note about something else does not end it.
      if (!text && this.ask) n.append(this.askBox());
    },
    // ask is the model pick's pending confirmation, the one record the
    // "needs your OK" tag and the question under the picker both draw
    // from. The hub keeps it and says when it ends (modelask.go).
    ask: null,
    setAsk(ask) {
      this.ask = ask;
      const tag = $("infoline").querySelector(".asking");
      if (tag) tag.hidden = !ask;
      this.note("");
    },
    // askEnded ends the pending confirmation when the model changed or a
    // later pick settled it.
    askEnded() {
      if (this.ask) this.setAsk(null);
    },
    reset() {
      this.busy = false;
      this.models = null;
      this.subagents = null;
      this.subSeq++;
      $("subagents-row").hidden = true;
      $("subagents-line").hidden = true;
      this.fillProfile();
      this.info = {};
      this.ask = null;
      $("info").open = this.wantOpen();
      this.note("");
    },
    // wantOpen is the reader's last choice for the bar, the same in every
    // chat; closed until they open it. Nothing else opens it.
    wantOpen() {
      try { return localStorage.getItem("hub.info") === "open"; } catch (_) { return false; }
    },
    remember(open) {
      try { localStorage.setItem("hub.info", open ? "open" : "closed"); } catch (_) { /* per-browser only */ }
    },
    sync(info) {
      this.info = info;
      if ($("info").open) this.fill();
    },
    // syncIdle is sync for a page chat that has not started: the backend's
    // models stand in for the chat's own list.
    syncIdle(info) {
      this.models = idle.data;
      $("subagents-row").hidden = true;
      $("subagents-line").hidden = true;
      this.sync(info);
      this.fillProfile();
    },
    async load() {
      const chat = view;
      if (!chat) {
        if (idle.data) this.syncIdle(idleInfo());
        else this.note(idle.failed ? "Could not load the model list." : "Loading models...", idle.failed);
        return;
      }
      this.fill();
      if (!this.subagents) this.loadSubagents();
      if (this.models) return;
      this.note("Loading models...");
      try {
        const m = await api("GET", chat.base + "/models");
        if (chat !== view) return;
        this.models = m;
        this.note("");
        this.fill();
      } catch (e) {
        if (chat === view) this.note("Could not load the model list: " + e.message, true);
      }
    },
    current() {
      const providers = (this.models && this.models.providers) || [];
      const model = this.info.model || (this.models && this.models.model) || "";
      const provider = this.info.provider || (this.models && this.models.provider) || "";
      for (const p of providers) {
        for (const m of p.models) if (m.id === model && (!provider || p.id === provider)) return { p, m };
      }
      return { p: null, m: null, model, provider };
    },
    fill() {
      const sel = $("model");
      const eff = $("effort");
      const cur = this.current();
      if (document.activeElement !== sel) {
        sel.replaceChildren();
        const providers = (this.models && this.models.providers) || [];
        if (!cur.m && cur.model) {
          const o = el("option", "", cur.model);
          o.value = (cur.provider || "") + "\n" + cur.model;
          sel.append(o);
        }
        // Providers with the same group share one heading, as the Claude
        // API credit providers do.
        const group = (p) => p.group || p.name;
        const many = new Set(providers.map(group)).size > 1;
        const heads = new Map();
        for (const p of providers) {
          let parent = sel;
          if (many) {
            parent = heads.get(group(p));
            if (!parent) {
              parent = el("optgroup");
              parent.label = group(p);
              heads.set(group(p), parent);
              sel.append(parent);
            }
          }
          for (const m of p.models) {
            const o = el("option", "", m.label || m.id);
            o.value = p.id + "\n" + m.id;
            if (cur.m === m) o.selected = true;
            parent.append(o);
          }
        }
        const menuBackend = view ? view.backend : idle.backend;
        if ((me.models_admin_backends || []).includes(menuBackend) && providers.length) {
          // Admins get one more line at the menu's foot.
          sel.append(document.createElement("hr"));
          const o = el("option", "connect", "Connect another model");
          o.value = connectValue;
          sel.append(o);
        }
        sel.disabled = !providers.length || this.busy;
      }
      this.route(cur.p ? cur.p.id : cur.provider, cur.m ? cur.m.id : cur.model);
      const reasoning = !cur.m || cur.m.reasoning;
      $("effort-row").hidden = !reasoning;
      if (document.activeElement !== eff) {
        eff.replaceChildren();
        const value = this.info.reasoning_effort || "";
        const efforts = ["", ...((this.models && this.models.efforts) || Object.keys(effortNames).filter((k) => k))];
        if (!efforts.includes(value)) efforts.push(value);
        for (const v of efforts) {
          if (v === "none" && cur.m && !cur.m.can_disable_reasoning && value !== "none") continue;
          const o = el("option", "", effortNames[v] || v);
          o.value = v;
          if (v === value) o.selected = true;
          eff.append(o);
        }
      }
      this.changed();
    },
    // loadSubagents reads the chat's Subagents choice. A backend without
    // the subagent-routes plugin answers 404, and the picker stays hidden.
    subSeq: 0,
    async loadSubagents() {
      const chat = view;
      const seq = ++this.subSeq;
      try {
        const s = await api("GET", chat.base + "/subagents");
        if (chat !== view || seq !== this.subSeq) return;
        this.subagents = s;
      } catch (_) {
        if (chat !== view || seq !== this.subSeq) return;
        this.subagents = null;
      }
      this.fillSubagents();
    },
    fillSubagents() {
      const s = this.subagents;
      const sel = $("subagents");
      $("subagents-row").hidden = !s;
      if (!s) { $("subagents-line").hidden = true; return; }
      if (document.activeElement !== sel) {
        sel.replaceChildren();
        const heads = new Map();
        for (const c of s.choices || []) {
          let parent = sel;
          // The routes outside the chat's profile follow a line.
          if (c.sep) sel.append(document.createElement("hr"));
          if (c.group) {
            parent = heads.get(c.group);
            if (!parent) {
              parent = el("optgroup");
              parent.label = c.group;
              heads.set(c.group, parent);
              sel.append(parent);
            }
          }
          const o = el("option", "", c.label);
          o.value = c.id;
          if (c.id === s.choice) o.selected = true;
          parent.append(o);
        }
      }
      this.subLine(sel.value || s.choice);
      this.fillProfile();
      this.changed();
    },
    // profileList is the profiles the Profile picker offers: the chat's,
    // from its Subagents answer, or for a page chat before its first
    // message the backend's. With fewer than two there is no picker.
    profileList() {
      if (!view) return idle.profiles || [];
      const s = this.subagents;
      if (!s || !s.profile) return [];
      // A fenced chat keeps its profile: it is the only one offered.
      return s.profile_locked ? [s.profile] : s.profiles || [];
    },
    profileID() {
      if (!view) return idle.profile;
      return this.subagents && this.subagents.profile ? this.subagents.profile.id : "";
    },
    multi() {
      return ((view ? this.subagents && this.subagents.profiles : idle.profiles) || []).length > 1;
    },
    fillProfile() {
      const sel = $("profile");
      const list = this.multi() ? this.profileList() : [];
      $("profile-row").hidden = !list.length;
      if (!list.length || document.activeElement === sel) return;
      sel.replaceChildren(...list.map((p) => { const o = el("option", "", p.name); o.value = p.id; return o; }));
      sel.value = this.profileID();
      sel.disabled = list.length < 2;
    },
    // profileSettings are the settings of the profile the chat follows.
    profileSettings() {
      if (!view) {
        const p = (idle.profiles || []).find((x) => x.id === idle.profile);
        return (p && p.settings) || {};
      }
      return (this.subagents && this.subagents.profile_settings) || {};
    },
    // modelLabel names a provider's model as the Model picker does.
    modelLabel(provider, model) {
      for (const p of (this.models && this.models.providers) || []) {
        if (p.id !== provider && provider) continue;
        const m = p.models.find((x) => x.id === model);
        if (m) return m.label || m.id;
      }
      return model;
    },
    // changed shows "Changed for this chat" under a picker whose value
    // differs from the profile's, with the way back. Only with two or more
    // profiles, and only in a chat: a page chat before its first message
    // takes the profile's settings when the profile is picked.
    changed() {
      const lines = { model: null, effort: null, subagents: null };
      const s = this.subagents;
      if (view && this.multi()) {
        const ps = this.profileSettings();
        const cur = this.current();
        const model = cur.m ? cur.m.id : cur.model;
        const provider = cur.p ? cur.p.id : cur.provider;
        if (ps.main && ps.main.model && (ps.main.model !== model || (ps.main.provider && provider && ps.main.provider !== provider))) {
          lines.model = [this.modelLabel(ps.main.provider, ps.main.model), () => this.pickModel("", [ps.main.provider, ps.main.model])];
        }
        const eff = this.info.reasoning_effort || "";
        if (typeof ps.reasoning_effort === "string" && !$("effort-row").hidden && ps.reasoning_effort !== eff) {
          lines.effort = [effortNames[ps.reasoning_effort] || ps.reasoning_effort, () => this.setEffort(ps.reasoning_effort)];
        }
        if (s && s.choice_profile && s.choice !== s.choice_profile) {
          const c = (s.choices || []).find((x) => x.id === s.choice_profile);
          lines.subagents = [c ? c.label : s.choice_profile, () => this.pickSubagents(s.choice_profile)];
        }
      }
      for (const [k, v] of Object.entries(lines)) {
        const p = $(k + "-chg");
        p.hidden = !v;
        p.replaceChildren();
        if (!v) continue;
        p.append(el("span", "tag", "Changed for this chat"), " Profile: " + v[0] + " ");
        const b = el("button", "link", "Use profile setting");
        b.type = "button";
        b.onclick = v[1];
        p.append(b);
      }
    },
    // setEffort sets the chat's thinking level as the Thinking picker does.
    setEffort(v) {
      const eff = $("effort");
      if (![...eff.options].some((o) => o.value === v)) {
        const o = el("option", "", effortNames[v] || v);
        o.value = v;
        eff.append(o);
      }
      eff.value = v;
      return this.pickEffort();
    },
    // pickProfile follows the Profile picker. In a chat it tells the plugin
    // and then sets the chat's model and thinking to the profile's; before
    // a page chat's first message it sets the picks the chat starts with.
    async pickProfile() {
      const id = $("profile").value;
      const chat = view;
      if (!chat) {
        idle.profile = id;
        const ps = this.profileSettings();
        idle.pick = ps.main && ps.main.model ? { provider: ps.main.provider || "", model: ps.main.model } : null;
        idle.effort = typeof ps.reasoning_effort === "string" ? ps.reasoning_effort : "";
        this.note("The next chat starts from this profile.");
        pageIdle();
        return;
      }
      if (!this.subagents) return;
      const seq = ++this.subSeq;
      let s;
      try {
        s = await api("PUT", chat.base + "/subagents", { profile: id });
      } catch (e) {
        if (chat === view && seq === this.subSeq) { this.note("Could not change the profile: " + e.message, true); this.fillProfile(); }
        return;
      }
      if (chat !== view || seq !== this.subSeq) return;
      this.subagents = s;
      this.fillSubagents();
      const ps = s.profile_settings || {};
      const cur = this.current();
      if (ps.main && ps.main.model && ps.main.model !== (cur.m ? cur.m.id : cur.model)) await this.pickModel("", [ps.main.provider, ps.main.model]);
      if (chat !== view) return;
      if (typeof ps.reasoning_effort === "string" && ps.reasoning_effort !== (this.info.reasoning_effort || "")) await this.setEffort(ps.reasoning_effort);
      if (chat === view) this.note("Profile set to " + ((s.profile && s.profile.name) || id) + ".");
    },
    // subLine says under the pickers what the Subagents choice means.
    subLine(id) {
      const line = $("subagents-line");
      const c = ((this.subagents && this.subagents.choices) || []).find((x) => x.id === id);
      line.hidden = !c;
      line.replaceChildren();
      if (!c) return;
      const at = c.em ? c.line.indexOf(c.em) : -1;
      if (at < 0) line.append(c.line);
      else line.append(c.line.slice(0, at), el("b", "", c.em), c.line.slice(at + c.em.length));
    },
    async pickSubagents(picked) {
      const chat = view;
      const choice = picked || $("subagents").value;
      if (!chat || !this.subagents) return;
      this.subLine(choice);
      const seq = ++this.subSeq;
      try {
        const s = await api("PUT", chat.base + "/subagents", { choice });
        if (chat !== view || seq !== this.subSeq) return;
        this.subagents = s;
        this.note("Subagents set. It applies from the next subagent.");
      } catch (e) {
        if (chat !== view || seq !== this.subSeq) return;
        this.note("Could not change subagents: " + e.message, true);
      }
      this.fillSubagents();
    },
    // route fills the line under the model picker: which account a chat on
    // the Claude provider runs on, or what an API credit provider bills.
    // Only the newest call writes the line: a provider lookup that started
    // before a model change can end after it.
    routeSeq: 0,
    async route(provider, model) {
      this.lastRoute = [provider, model];
      const chat = view;
      const line = $("model-route");
      const seq = ++this.routeSeq;
      if (!chat || !me.claude) { line.hidden = true; return; }
      const r = await claude.route(chat.backend, chat.session, provider, model);
      if (chat !== view || seq !== this.routeSeq) return;
      line.hidden = !r;
      line.classList.toggle("bad", !!(r && r.bad));
      line.replaceChildren(...(r ? r.parts.filter((x) => x !== "") : []));
    },
    // askConfirm shows the question Hermes put to a model pick, with the
    // buttons that answer it, in the settings note.
    askConfirm(message, token, provider, model) {
      this.setAsk({ message, token, provider, model });
    },
    askBox() {
      const { message, token, provider, model } = this.ask;
      const box = el("span", "confirm");
      box.append(message || "This model needs a confirmation.", " ");
      const yes = button("primary", "Use it anyway", () => this.pickModel(token, [provider, model]));
      const no = button("", "Cancel", () => { this.setAsk(null); this.fill(); });
      box.append(yes, " ", no);
      return box;
    },
    async pickModel(confirm, picked) {
      const chat = view;
      if (!picked && $("model").value === connectValue) {
        this.fill();
        modelsUI.open(chat ? chat.backend : "");
        return;
      }
      const [provider, model] = picked || $("model").value.split("\n");
      if (!chat && page && model && idle.data) {
        idle.pick = { provider, model };
        this.note("The next chat uses this model.");
        pageIdle();
        return;
      }
      if (!chat || !model || this.busy) return;
      this.busy = true;
      $("model").disabled = true;
      this.note("Switching model...");
      try {
        // One request id per pick: the hub sends the pick again under it while Hermes
        // restarts, and Hermes answers the repeat with the first one's result.
        const request_id = (crypto.randomUUID ? crypto.randomUUID() : String(Date.now()) + Math.random());
        const r = await api("POST", chat.base + "/model", { provider, model, confirm: confirm || "", request_id });
        if (chat !== view) return;
        if (r.status === "confirm") {
          this.askConfirm(r.message, r.confirm, provider, model);
          return;
        }
        this.setAsk(null);
        if (r.status === "deferred") this.note("The new model starts when the current reply is done.");
        else if (r.status === "unchanged") this.note("That model is already in use.");
        else {
          this.note("Model changed.");
          chat.showInfo({ model, provider });
        }
      } catch (e) {
        if (chat !== view) return;
        this.note("Could not switch the model: " + e.message, true);
      } finally {
        if (chat === view) {
          this.busy = false;
          $("model").disabled = false;
          this.fill();
        }
      }
    },
    async pickEffort() {
      const chat = view;
      const effort = $("effort").value;
      if (!chat && page && idle.data) {
        idle.effort = effort;
        this.note("The next chat uses this thinking level.");
        pageIdle();
        return;
      }
      if (!chat) return;
      try {
        await api("POST", chat.base + "/reasoning", { effort });
        if (chat !== view) return;
        chat.info.reasoning_effort = effort;
        this.note("Thinking set to " + (effortNames[effort] || effort) + ". It applies from the next reply.");
        this.changed();
      } catch (e) {
        if (chat !== view) return;
        this.note("Could not change thinking: " + e.message, true);
        this.fill();
      }
    },
  };

  // gone is true while the welcome shows that the chat in the address no
  // longer exists.
  let gone = false;
  function showGone() {
    if (view) view.dead = true;
    showWelcome();
    gone = true;
    $("welcome").classList.remove("first-run");
    $("modelbar")?.remove();
    const back = el("a", "", "Back to your chats");
    back.href = "#";
    $("welcome").replaceChildren(el("p", "", "This chat no longer exists. "), back);
  }

  function showWelcome() {
    gone = false;
    parkView();
    pagesView.destroy();
    memory.hide();
    usage.hide();
    scheduled.hide();
    if (leftPage) leftPage.hide();
    files.close();
    $("filesbtn").hidden = true;
    quickPanel(false);
    $("qpbtn").hidden = true;
    closeStream();
    attachments.clear();
    view = null;
    activity.show(null);
    current = null;
    $("welcome").hidden = false;
    $("log").hidden = true;
    $("composer").hidden = true;
    $("exportbtn").hidden = true;
    composer.open(null);
    if (!page) checkModels(false);
    $("info").hidden = true;
    $("place").hidden = true;
    $("placenote").hidden = true;
    $("claudenote").hidden = true;
    settings.reset();
    $("title").textContent = "Talaria";
    $("subtitle").textContent = "";
    document.title = "Talaria";
    banner(notice);
    notice = "";
    if (page) {
      $("welcome").hidden = true;
      $("composer").hidden = false;
      page.shown();
      pageIdle();
    }
  }

  // mark records a step of opening a chat as a performance mark
  // ("talaria:open", "talaria:painted"), to time it in the browser's tools.
  function mark(step) {
    try {
      if (step === "open") performance.clearMarks();
      performance.mark("talaria:" + step);
    } catch (_) { /* no User Timing */ }
  }

  // loadingRows is the log of a chat whose snapshot has not come yet: a
  // few grey bars where its newest messages will be.
  function loadingRows() {
    const box = el("div", "loading");
    box.setAttribute("role", "status");
    box.setAttribute("aria-label", t("loading"));
    for (const w of ["mine", "", "", "mine", ""]) box.append(el("div", "bar" + (w ? " " + w : "")));
    return box;
  }

  function showChat(backend, session) {
    mark("open");
    {
      const t = performance.now();
      const picked = lastPick >= 0 && t - lastPick < 1000;
      const kind = !opens++ && !view && t < 10000 ? "load" : ready.has(readyKey(backend, session)) ? "back" : "open";
      perf.open(kind, backend, session, kind === "load" ? 0 : picked ? lastPick : t);
      lastPick = -1;
    }
    parkView();
    pagesView.destroy();
    memory.hide();
    usage.hide();
    scheduled.hide();
    if (leftPage) leftPage.hide();
    files.close();
    $("filesbtn").hidden = true;
    quickPanel(false);
    $("qpbtn").hidden = true;
    closeStream();
    attachments.clear();
    current = { b: backend, s: session };
    $("welcome").hidden = true;
    $("modelbar")?.remove();
    $("log").hidden = false;
    $("composer").hidden = false;
    // The chosen chat's title and a loading state until its snapshot
    // comes, never the empty New chat state.
    const listed = lastList && lastList.sessions.find((x) => x.backend_id === backend && x.id === session);
    setTitle(listed ? listed.title : "");
    // A chat the list lacks (an old one a search result opens) is asked for
    // by name, so it is listed and not taken for a gone one.
    if (!listed) refreshListSoon();
    if (!listed) {
      // The list or the chat brings the title, at once when the hub has a
      // copy; say it is loading only when neither came for a while.
      $("title").textContent = "";
      document.title = "Talaria";
      const opened = current;
      setTimeout(() => { if (current === opened && view && !view.loaded && !$("title").textContent) $("title").textContent = t("loading"); }, 2000);
    }
    $("subtitle").textContent = "";
    banner("");
    settings.reset();
    stick.clearUnseen();
    stick.reset();
    const kept = takeReady(backend, session);
    view = kept || new Chat(backend, session);
    view.openedAt = Date.now();
    if (!kept) view.log.append(loadingRows());
    // Give the transcript the first free connection, as a reload does.
    stream = view.listen();
    msgActs.reset();
    composer.open(view);
    composer.setRunning(false);
    $("exportbtn").hidden = false;
    activity.show(view);
    $("place").hidden = true;
    $("placenote").hidden = true;
    $("claudenote").hidden = true;
    $("input").placeholder = "Message Talaria";
    drawInfo({});
    $("info").hidden = false;
    const known = places.get(placeKey(backend, session));
    if (known) showPlace(known);
    // The chat's place arrives on the page stream (place).
    if (!pushing()) loadPlace();
    // A chat kept from before shows at once, as the reader left it.
    if (kept) {
      kept.unpark();
      mark("painted-kept");
      chatPainted();
    }
    focusInput();
    if (page) {
      page.remember(backend, session);
      page.shown();
    }
  }

  // Reading a draft and warming the tools panel can take both connections
  // a switch frees. Start them only after this visit's first frame, even
  // when that frame came from the parked chat rather than the stream.
  function chatPainted() {
    perf.painted();
    const visit = current;
    if (!visit || visit.painted) return;
    visit.painted = true;
    afterPaint(() => {
      if (visit !== current || !view) return;
      composer.loadDraft(view);
      if (me.agent) warmQuickPanel(view);
    });
  }

  // showMemory opens the Memory page in place of the chat.
  function showMemory(rest) {
    parkView();
    pagesView.destroy();
    usage.hide();
    scheduled.hide();
    if (leftPage) leftPage.hide();
    files.close();
    $("filesbtn").hidden = true;
    quickPanel(false);
    $("qpbtn").hidden = true;
    closeStream();
    attachments.clear();
    view = null;
    activity.show(null);
    current = null;
    composer.open(null);
    for (const id of ["welcome", "log", "composer", "exportbtn", "info", "place", "placenote", "claudenote"]) $(id).hidden = true;
    settings.reset();
    $("title").textContent = "Memory";
    $("subtitle").textContent = "";
    document.title = "Memory - Talaria";
    banner("");
    memory.show(rest);
  }

  // showUsage opens the Usage page in place of the chat.
  function showUsage(rest) {
    parkView();
    pagesView.destroy();
    memory.hide();
    scheduled.hide();
    if (leftPage) leftPage.hide();
    files.close();
    closeStream();
    attachments.clear();
    view = null;
    activity.show(null);
    current = null;
    composer.open(null);
    for (const id of ["welcome", "log", "composer", "exportbtn", "info", "place", "placenote", "claudenote", "filesbtn"]) $(id).hidden = true;
    settings.reset();
    $("title").textContent = "Usage";
    $("subtitle").textContent = "";
    document.title = "Usage - Talaria";
    banner("");
    usage.show(rest);
  }

  // showScheduled opens the Scheduled page in place of the chat.
  function showScheduled(job) {
    parkView();
    pagesView.destroy();
    memory.hide();
    usage.hide();
    if (leftPage) leftPage.hide();
    files.close();
    closeStream();
    attachments.clear();
    view = null;
    activity.show(null);
    current = null;
    composer.open(null);
    for (const id of ["welcome", "log", "composer", "exportbtn", "info", "place", "placenote", "claudenote", "filesbtn"]) $(id).hidden = true;
    settings.reset();
    $("title").textContent = "Scheduled";
    $("subtitle").textContent = "";
    document.title = "Scheduled - Talaria";
    banner("");
    scheduled.show(job);
  }

  // showLeftovers opens the Leftovers page in place of the chat.
  function showLeftovers() {
    parkView();
    pagesView.destroy();
    memory.hide();
    usage.hide();
    scheduled.hide();
    files.close();
    closeStream();
    attachments.clear();
    view = null;
    activity.show(null);
    current = null;
    composer.open(null);
    for (const id of ["welcome", "log", "composer", "exportbtn", "info", "place", "placenote", "claudenote", "filesbtn"]) $(id).hidden = true;
    settings.reset();
    $("title").textContent = "Leftovers";
    $("subtitle").textContent = "";
    document.title = "Leftovers - Talaria";
    banner("");
    leftPage.show();
  }

  // fileRoute shows the one card a #/file/<backend>/<session>/<path> link
  // names, above its chat. The link works after sign-in: the media routes
  // need the user's session like every other call.
  const fileRoute = {
    box: null,
    show(backend, session, path) {
      this.hide();
      const base = "/api/sessions/" + encodeURIComponent(backend) + "/" + encodeURIComponent(session);
      const box = el("div", "file-route");
      const back = el("a", "back", "Back to the chat");
      back.href = chatHash(backend, session);
      const lead = el("div", "file-route-head", "A file from this chat");
      box.append(lead, fileCard(base, { path, name: baseName(path), link: true }), back);
      $("log").before(box);
      this.box = box;
    },
    hide() {
      if (this.box) { this.box.remove(); this.box = null; }
    },
  };

  // route shows what the hash names. A page opens over its chat, and going
  // between a chat and its page keeps the chat as it is.
  let lastHash = "";
  function route() {
    const prev = lastHash;
    lastHash = location.hash;
    const m = location.hash.match(/^#\/s\/([^/]+)\/(.+)$/);
    const mem = location.hash.match(/^#\/memory(?:\/(.*))?$/);
    const pg = location.hash.match(/^#\/page\/([^/]+)\/([^/]+)\/(.+)$/);
    const fl = location.hash.match(/^#\/files\/([^/]+)\/([^/]+)$/);
    const fc = location.hash.match(/^#\/file\/([^/]+)\/([^/]+)\/(.+)$/);
    const us = location.hash.match(/^#\/usage(?:\/(.*))?$/);
    const sc = location.hash.match(/^#\/scheduled(?:\/([^/]+)\/([^/]+))?\/?$/);
    const lo = /^#\/leftovers\/?$/.test(location.hash);
    const passkeyLink = location.hash.startsWith("#passkeys?");
    if (!passkeyLink && prev.startsWith("#passkeys?")) prefs.close();
    const dec = (x) => { try { return decodeURIComponent(x); } catch (_) { return null; } };
    const same = (b, s) => view && view.backend === b && view.session === s;
    if (page) {
      const b = m && dec(m[1]), s = m && dec(m[2]);
      if (b !== null && s !== null && m) { if (!same(b, s)) showChat(b, s); } else showWelcome();
      refreshList();
      return;
    }
    if (!(fc && dec(fc[1]) !== null && dec(fc[2]) !== null && dec(fc[3]) !== null)) fileRoute.hide();
    if (fc && dec(fc[1]) !== null && dec(fc[2]) !== null && dec(fc[3]) !== null) {
      pagesView.hide();
      files.hide();
      const b = dec(fc[1]), s = dec(fc[2]);
      if (!same(b, s)) showChat(b, s);
      fileRoute.show(b, s, dec(fc[3]));
    } else if (fl && me.files && dec(fl[1]) !== null && dec(fl[2]) !== null) {
      const b = dec(fl[1]), s = dec(fl[2]);
      pagesView.hide();
      if (!same(b, s)) showChat(b, s);
      files.open(view, $("title").textContent);
    } else if (pg && dec(pg[1]) !== null && dec(pg[2]) !== null && dec(pg[3]) !== null) {
      files.hide();
      const b = dec(pg[1]), s = dec(pg[2]);
      if (!same(b, s)) showChat(b, s);
      pagesView.open(view, dec(pg[3]));
    } else {
      pagesView.openedHere = false;
      pagesView.hide();
      files.hide();
      const under = m && /^#\/(page|files|file)\//.test(prev) && same(decodeURIComponent(m[1]), decodeURIComponent(m[2]));
      if (m && !under) showChat(decodeURIComponent(m[1]), decodeURIComponent(m[2]));
      else if (!m && mem && me.memory) showMemory(mem[1] || "");
      else if (!m && us && me.usage) showUsage(us[1] || "");
      else if (!m && sc && me.scheduled) showScheduled(sc[1] && sc[2] ? [dec(sc[1]), dec(sc[2])] : null);
      else if (!m && lo && me.leftovers) showLeftovers();
      else if (passkeyLink && !pageMode) {
        showWelcome();
        const link = new URLSearchParams(location.hash.slice("#passkeys?".length));
        if (link.getAll("device").length === 1 && link.getAll("site").length === 1) prefs.openPasskeys(link.get("device"), link.get("site"));
      }
      else if (!m) showWelcome();
    }
    menuOpen = false;
    // The chat list (which chat is current) after the chat has painted:
    // its 150 rows took the first frame of a switch.
    // The list is read when the page has none, or the chat is not in it (an
    // old chat opened by name); otherwise the page stream keeps it current.
    afterPaint(() => { if (lastHash === location.hash) drawList(); if (!pushing() || !lastList || (current && !lastList.sessions.some(isCurrent))) refreshList(); });
  }

  // afterPaint runs fn once after the next frame is drawn, or in 100 ms
  // for a page that draws no frames (hidden).
  function afterPaint(fn) {
    let done = false;
    const run = () => { if (!done) { done = true; fn(); } };
    requestAnimationFrame(() => setTimeout(run, 0));
    setTimeout(run, 100);
  }

  async function send(ev, extra) {
    ev.preventDefault();
    const input = $("input");
    const text = input.value.trim();
    if ((!text && !attachments.list.length) || !view) return;
    // The Companion's chat holds only notes: a reply goes to a chat forked from one.
    if (window.HubCompanion.active()) return window.HubCompanion.send(ev);
    const chat = view;
    const bgCmd = text.match(/^\/(?:bg|background)(?:\s+([\s\S]*))?$/i);
    if (bgCmd && !attachments.list.length) {
      const prompt = (bgCmd[1] || "").trim();
      if (!prompt) { banner("Type the prompt after /bg, such as /bg summarize today's Renovate PRs.", false); return; }
      input.value = "";
      grow();
      composer.sent(chat);
      try {
        await activity.background(prompt);
      } catch (e) {
        if (chat === view) { input.value = text; grow(); }
        banner("Could not start the background prompt: " + e.message, true);
      }
      return;
    }
    await chat.deliver(text, attachments.take(), extra);
  }

  let sending = 0;

  // pageSend sends from the page chat: it starts the page chat on the
  // first message, then sends with the tabs the extension lets it read.
  let pageStarting = false;

  // applyIdlePicks sets the model and thinking level that the user picked
  // before the first message on the chat that message created. It is false
  // when it could not, and the chat then waits for the user.
  async function applyIdlePicks(chat) {
    const m = idleModel();
    const d = idle.data;
    try {
      if (m && d && idle.pick && (m.model !== d.model || m.provider !== d.provider)) {
        const r = await api("POST", chat.base + "/model", { provider: m.provider, model: m.model, confirm: "" });
        if (r.status === "confirm") {
          banner((r.message || "This model needs a confirmation.") + " Open the model settings to confirm it, then send again.", true);
          return false;
        }
        chat.showInfo({ model: m.model, provider: m.provider });
      }
      if (idle.effort) {
        await api("POST", chat.base + "/reasoning", { effort: idle.effort });
        chat.info.reasoning_effort = idle.effort;
      }
    } catch (e) {
      banner("Could not set the model for this chat: " + e.message, true);
      return false;
    }
    // The profile the user started it from, when there was a choice.
    if ((idle.profiles || []).length > 1 && idle.profile) {
      try {
        settings.subagents = await api("PUT", chat.base + "/subagents", { profile: idle.profile });
        if (chat === view) settings.fillSubagents();
      } catch (e) {
        banner("Could not set this chat's profile: " + e.message, true);
      }
    }
    idle.pick = null;
    idle.effort = "";
    idle.profile = ((idle.profiles || []).find((x) => x.source === "default") || {}).id || "";
    return true;
  }
  async function pageSend(ev) {
    ev.preventDefault();
    const input = $("input");
    const text = input.value.trim();
    if (!text || pageStarting) return;
    if (!view) {
      pageStarting = true;
      try {
        const pc = await api("POST", "/api/pagechats", { backend_id: idleBackend(), device_id: page.device() });
        history.replaceState(null, "", chatHash(pc.backend_id, pc.id));
        showChat(pc.backend_id, pc.id);
        const chat = view;
        await new Promise((resolve) => { chat.onLoad = resolve; setTimeout(resolve, 5000); });
        if (chat !== view) return;
        input.value = text;
        if (pc.browser_error) banner(pc.browser_error, false);
        refreshList();
        if (!(await applyIdlePicks(chat))) return;
      } catch (e) {
        banner("Could not start a page chat: " + e.message, true);
        return;
      } finally {
        pageStarting = false;
      }
    }
    let ctx = null;
    try {
      ctx = await page.context(view.session);
    } catch (e) {
      banner("Could not read the tabs: " + e.message, true);
      return;
    }
    await send(ev, ctx ? { page: ctx } : undefined);
  }

  function dropZone() {
    const form = $("composer");
    const hasFiles = (e) => e.dataTransfer && Array.from(e.dataTransfer.types || []).includes("Files");
    const main = document.querySelector(".main");
    main.addEventListener("dragover", (e) => {
      if (!hasFiles(e) || form.hidden) return;
      e.preventDefault();
      e.dataTransfer.dropEffect = "copy";
      form.classList.add("drop");
    });
    main.addEventListener("dragleave", (e) => {
      if (!main.contains(e.relatedTarget)) form.classList.remove("drop");
    });
    main.addEventListener("drop", (e) => {
      form.classList.remove("drop");
      if (!hasFiles(e) || form.hidden) return;
      e.preventDefault();
      attachments.add(Array.from(e.dataTransfer.files));
    });
    $("attach").onclick = () => $("files").click();
    $("files").onchange = () => {
      attachments.add(Array.from($("files").files));
      $("files").value = "";
    };
    $("input").addEventListener("paste", (e) => {
      const files = Array.from((e.clipboardData && e.clipboardData.files) || []);
      if (!files.length) return;
      if (e.clipboardData.types.includes("text/plain")) {
        if (files.every((f) => imageTypes.includes(f.type))) return;
      } else {
        e.preventDefault();
      }
      attachments.add(files);
    });
  }

  // sameText matches a message to an event's text, which another replica
  // may have cut short with "...".
  function sameText(text, evText) {
    if (text === evText) return true;
    return evText.endsWith("...") && text.startsWith(evText.slice(0, -3));
  }

  const grow = () => composer.grow();

  // picker chooses a computer and a folder on it, to start a chat there or
  // to move a chat there.
  const picker = {
    async open(opts) {
      this.opts = opts || {};
      this.dlg = $("picker");
      this.dlg.onclose = () => { this.dlg.replaceChildren(); };
      this.frame(this.opts.move ? "Move to a computer" : "New chat on a computer", [el("p", "status", "Loading your computers...")]);
      if (!this.dlg.open) this.dlg.showModal();
      await loadComputers();
      // Only computers that are online now: a chat cannot start on or move
      // to an offline one, so the picker does not offer it.
      this.all = computers.filter((c) => !this.opts.move || c.backend_id === this.opts.move.backend_id);
      this.list = this.all.filter((c) => c.online);
      const want = this.opts.computer && this.list.find((c) => c.id === this.opts.computer.id);
      if (want) this.folders(want, "");
      else if (this.list.length === 1 && this.all.length === 1) this.folders(this.list[0], "");
      else this.computers();
    },
    close() { if (this.dlg && this.dlg.open) this.dlg.close(); },
    intro() {
      const m = this.opts.move;
      if (!m) return "Talaria runs this chat's commands and file changes on the computer, in the folder you pick.";
      const p = this.opts.place;
      if (p && p.kind === "computer") {
        return "Talaria will run this chat's commands and file changes on the computer and in the folder you pick, " +
          "instead of " + (p.mine ? p.name : "the computer it uses now") + (p.dir ? ", " + p.dir : "") + ".";
      }
      return "Talaria will run this chat's commands and file changes on the computer and in the folder you pick. " +
        (p && p.kind === "server" ? "They then no longer run on the server." : "The chat then stops using the sandbox.");
    },
    frame(title, body, foot) {
      const h = el("h2", "", title);
      h.id = "picker-title";
      const b = el("div", "pbody");
      b.append(...body);
      const f = el("div", "pfoot");
      if (foot) f.append(...foot);
      f.append(button("", "Cancel", () => this.close()));
      this.dlg.replaceChildren(h, el("p", "intro", this.intro()), b, f);
    },
    computers() {
      const title = this.opts.move ? "Move to a computer" : "New chat on a computer";
      if (!this.all.length) {
        this.frame(title, [el("p", "", this.opts.move ? "None of your computers works with this chat's agent." :
          "You have no computers yet. To connect one, run talaria setup on it.")]);
        return;
      }
      const off = this.all.filter((c) => !c.online).map((c) => c.name);
      if (!this.list.length) {
        this.frame(title, [el("p", "status", (off.length === 1 ? off[0] + " is" : "All your computers are") +
          " offline. Turn one on and check that talaria runs on it.")]);
        return;
      }
      const body = [el("div", "label", "Pick a computer")];
      for (const c of this.list) {
        const b = button("choice on", "", () => this.folders(c, ""));
        b.append(el("span", "", c.name), el("span", "meta", "Online"));
        body.push(b);
      }
      if (off.length) body.push(el("p", "status", "Offline, so not shown: " + off.join(", ") + "."));
      this.frame(title, body);
    },
    // crumbs splits path into the steps from the computer root that holds it.
    crumbs(c, path) {
      const root = (c.roots || []).filter((r) => path === r || path.startsWith(r.replace(/\/$/, "") + "/"))
        .sort((x, y) => y.length - x.length)[0];
      const out = [];
      let acc = root || "/";
      out.push({ label: root ? (root === c.home ? "Home" : root) : "/", path: acc });
      for (const part of path.slice(acc.length).split("/").filter(Boolean)) {
        acc = acc.replace(/\/$/, "") + "/" + part;
        out.push({ label: part, path: acc });
      }
      return out;
    },
    async folders(c, path) {
      const title = (this.opts.move ? "Move to " : "New chat on ") + c.name;
      const pick = button("primary", this.opts.move ? "Move here" : "Start chat here");
      pick.disabled = true;
      const loading = el("p", "status", "Loading folders...");
      this.frame(title, [loading], [pick]);
      let f;
      try {
        f = await api("GET", "/api/computers/" + encodeURIComponent(c.id) + "/folders" + (path ? "?path=" + encodeURIComponent(path) : ""));
      } catch (e) {
        const body = [el("p", "err", "Could not open this folder: " + e.message)];
        if (path) body.push(button("", "Back to the start", () => this.folders(c, "")));
        if (this.list.length > 1) body.push(button("link", "Pick another computer", () => this.computers()));
        this.frame(title, body);
        return;
      }
      const body = [];
      if (this.list.length > 1) body.push(button("link", "Pick another computer", () => this.computers()));
      const recent = (c.recent || []).filter((d) => d !== f.path);
      if (recent.length && !path) {
        body.push(el("div", "label", "Recent folders"));
        const box = el("div", "recent");
        for (const d of recent) {
          const b = button("", base(d), () => this.folders(c, d));
          b.title = d;
          box.append(b);
        }
        body.push(box);
      }
      body.push(el("div", "label", "Folder"));
      const nav = el("nav", "crumbs");
      nav.setAttribute("aria-label", "Folder path");
      const steps = this.crumbs(c, f.path);
      steps.forEach((st, i) => {
        if (i) nav.append(el("span", "", "/"));
        if (i === steps.length - 1) nav.append(el("span", "here", st.label));
        else nav.append(button("", st.label, () => this.folders(c, st.path)));
      });
      body.push(nav);
      if (f.folders.length) {
        const ul = el("ul", "folders");
        for (const name of f.folders) {
          const li = el("li");
          li.append(button("", name, () => this.folders(c, f.path.replace(/\/$/, "") + "/" + name)));
          ul.append(li);
        }
        body.push(ul);
      } else {
        body.push(el("p", "none", "No folders in here."));
      }
      const chosen = el("span", "chosen", f.path);
      pick.disabled = false;
      pick.onclick = () => this.choose(c, f.path, pick, chosen);
      this.frame(title, body, [chosen, pick]);
    },
    async choose(c, dir, btn, note) {
      btn.disabled = true;
      note.textContent = this.opts.move ? "Moving..." : "Starting...";
      note.classList.remove("err");
      try {
        if (this.opts.move) {
          const s = this.opts.move;
          const p = await api("POST", "/api/sessions/" + encodeURIComponent(s.backend_id) + "/" + encodeURIComponent(s.id) + "/move",
            { device_id: c.id, dir });
          places.set(placeKey(s.backend_id, s.id), p);
          if (view && view.backend === s.backend_id && view.session === s.id) showPlace(p);
          this.close();
          drawList();
        } else {
          const s = await api("POST", "/api/sessions", { device_id: c.id, dir });
          places.set(placeKey(s.backend_id, s.id), s.place);
          this.close();
          openSide(false);
          location.hash = chatHash(s.backend_id, s.id);
        }
        loadComputers();
      } catch (e) {
        btn.disabled = false;
        note.textContent = (this.opts.move ? "Could not move the chat: " : "Could not start the chat: ") + e.message;
        note.classList.add("err");
      }
    },
  };

  // jump is the chat and message a search result opens.
  let jump = null;
  const search = window.HubSearch({ api, el, chatHash, redraw: () => drawList(), jump: (j) => {
    jump = j;
    if (view && view.backend === j.b && view.session === j.s) view.jumpTo();
  },
    closeSide: () => openSide(false) });
  // chatEnv is what the one chat view (chatview.js) draws with, in the
  // chat and in a subagent's steps in Activity.
  function chatEnv() {
    if (!chatEnv.env) {
      chatEnv.env = { el, toast, t, render,
        media: { directives: mediaDirectives, hidePending, markdownMedia, pageCard, mediaRow, attachmentRow, split: splitAttachments },
        agentCard: (v, box, id) => worksWith.decorate(box, id, v.backend, v.session) };
    }
    return chatEnv.env;
  }

  // A subagent's steps draw with the chat view of the chat it belongs to:
  // its page, its files and its cards' context.
  const activity = window.HubActivity({ api, el, showText, drawn: () => drawSubs(),
    chat: () => (view ? { env: chatEnv(), base: view.base, backend: view.backend, session: view.session, cards: view.subCtx(), here: () => view.computerName() } : null),
    subagent: (ref, host) => new ChatSession(ref, window.HubChatSession.subagentTransport(api, ref.backend, ref.session, ref.subagent), host) });
  // The names of the other end of an agent message: a subagent by its goal
  // (from the Activity list), a chat by its title (from the sidebar's list).
  window.HubPeer.names = {
    sub: (id) => activity.goalOf(id),
    chat: (ref) => {
      const l = lastList ? lastList.sessions : [];
      const q = String(ref || "").toLowerCase();
      const s = l.find((x) => x.id === ref) || (q && l.find((x) => (x.title || "").toLowerCase() === q));
      return s ? s.title || "" : "";
    },
  };
  let peersKey = "";
  // renamePeers draws the agent_send cards and the agent message cards of the
  // open chat again when the names they use changed (the Activity list came
  // after the cards).
  function renamePeers() {
    if (!view || !view.tools) return;
    const key = JSON.stringify([...activity.goalIds()]) + (lastList ? lastList.sessions.length : 0);
    if (key === peersKey) return;
    peersKey = key;
    for (const card of view.tools.values()) if (card.toolName === "agent_send" && card.call && card.call.done) card.view.update(card.call);
    for (const box of document.querySelectorAll("#msgs .notice[data-kind=agent], .notice[data-kind=agent]")) window.HubNotice.rename(box);
  }
  const claude = window.HubClaude({ api, el, me: () => me, pushing, pushed: (k) => !!pageStream && pageStream.has(k), redraw: (() => {
      // Redraws are gathered: a redraw that causes another is a draw every 50 ms, never a loop that holds the page.
      let t = 0;
      return () => {
        if (t) return;
        t = setTimeout(() => { t = 0; if (view) drawInfo(view.info); else if (page) pageIdle(); }, 50);
      };
    })() });
  const claudeCode = window.HubClaudeCode({ api, el });
  const openRouter = window.HubOpenRouter.create({ api, el, toast });
  function redrawOpenRouter(backend) {
    if (view?.backend === backend && view.info.provider === "openrouter") drawInfo(view.info);
  }
  const usage = window.HubUsage({ api, el, chatHash, defaultBackend: () => me.default_backend || "", hasClaude: () => !!me.claude,
    claudePanel: (b) => (me.claude ? claude.panel(b) : Promise.resolve(null)),
    claudeCodePanel: (range) => (me.claude_code ? claudeCode.panel(range) : null) });
  const files = window.HubFiles({ api, el, back: () => {
    if (view) location.hash = chatHash(view.backend, view.session);
    else history.back();
  } });

  const scheduled = window.HubScheduled({ api, el, chatHash, defaultBackend: () => me.default_backend || "" });
  const leftPage = window.HubLeftovers.setup({ api, el, chatHash, enabled: () => !!(me && me.leftovers) });
  const memory = window.HubMemory({ api, el, sessions: () => lastList, chatHash, closeSide: () => openSide(false),
    defaultBackend: () => me.default_backend || "" });
  const notices = window.HubNotify({ api, el, csrf: () => csrf, pushing,
    current: () => (view && view.backend && view.session ? { backend: view.backend, session: view.session } : null) });
  const composer = window.HubComposer({ api, el, chat: () => view,
    submit: () => (page ? pageSend({ preventDefault() {} }) : send({ preventDefault() {} })),
    stop: () => stopTurn(), editLast: () => msgActs.editLast(), busy: () => sending > 0, hasFiles: () => attachments.list.length > 0,
    prompts: () => !!(me && me.prompts), managePrompts: () => prefs.open("prompts", true),
    canFiles: (chat) => {
      const pl = chat && chat.place;
      return !!me.files && !!pl && ((pl.kind === "computer" && pl.mine) || pl.kind === "sandbox");
    } });
  window.HubTimes.press(document.body, toast);
  const msgActs = window.HubMsgActions({ api, el, chat: () => view, running: () => !!(view && view.running), stop: () => stopTurn(),
    reopen: (chat) => { if (chat === view) showChat(chat.backend, chat.session); }, toast, banner, stays: () => activity.stays(),
    open: (b, s) => { openSide(false); location.hash = chatHash(b, s); } });
  const chats = window.HubChatList({ api, el, toast, banner, refresh: () => refreshList(),
    exportChat: (b, s, title) => msgActs.exportChat(b, s, title), computers: () => computers,
    newChat: () => newChat(), pickFolder: (c) => { openSide(false); picker.open({ computer: c }); }, me: () => me });

  const jobRows = window.HubJobRows({ api, el, I: window.HubIcons, enabled: () => !!(me && me.scheduled), ago,
    isCurrent: (s) => isCurrent(s), hash: (s) => chatHash(s.backend_id, s.id), mark: (s) => chats.mark(s),
    opened: () => openSide(false), redraw: () => drawList() });

  const worksWith = window.HubWorksWith.create({ api, el, toast, banner, me: () => me,
    backends: () => (lastList ? lastList.backends : []), sessions: () => (lastList ? lastList.sessions : []),
    where: (s) => {
      const p = placeOf(s);
      if (!p) return "";
      if (p.kind === "computer") return (p.mine ? p.name : "another computer") + (p.dir ? ", " + p.dir : "");
      return p.kind === "sandbox" ? "sandbox" : "";
    },
    current: () => current, redraw: () => { if (!menuOpen || !document.querySelector("#sessions .menu")) drawList(); },
    phone: () => matchMedia("(max-width: 760px)").matches });

  const pinOrder = window.HubPinOrder({ api, el, toast, banner, pinned: pinnedChats, redraw: () => drawList(), refresh: () => refreshList(),
    nav: () => $("sessions"),
    find: (key) => (lastList ? lastList.sessions.find((s) => s.backend_id + "\n" + s.id === key) : null),
    unpin: (s) => { s.pinned = false; s.pin_pos = 0; drawList(); chats.pin(s, false); },
    onMoved: (s, byKeyboard) => { if (byKeyboard) refocus(s.backend_id + "\n" + s.id, true); } });

  const page = pageMode ? window.HubPageChat({ api, el, toast, banner, view: () => view,
    sessions: () => (lastList ? lastList.sessions : []), open: (b, s) => { location.hash = chatHash(b, s); },
    fresh: () => { history.replaceState(null, "", location.pathname); route(); }, hash: chatHash, ago,
    submit: () => pageSend({ preventDefault() {} }), idle: () => { if (!view) pageIdle(); } }) : null;

  const updates = window.HubUpdate({ api, pushing, version: () => me.version, flush: () => composer.flush(), save: saveView,
    busy: () => !!($("input").value.trim() || attachments.list.length || sending > 0 ||
      document.querySelector("dialog[open], #sessions .menu, .editbox, .lightbox") || composer.popOpen() || chats.newOpen()) });

  // saveView is what a reload for a new release keeps; restoreView puts it
  // back once the chat's history is on the page.
  let sideTop = null;
  // logAnchor is the first message in view and how far its top is below
  // the top of the conversation, counted without the action rows.
  const logItems = (log) => Array.from(log.children).filter((n) => !n.classList.contains("acts"));
  function logAnchor(log) {
    const top = log.getBoundingClientRect().top;
    const items = logItems(log);
    const i = items.findIndex((n) => n.getBoundingClientRect().bottom > top);
    return i < 0 ? null : { i, off: items[i].getBoundingClientRect().top - top };
  }

  function saveView() {
    const log = $("log");
    const input = $("input");
    const tab = document.querySelector("#settabs [aria-selected=\"true\"]");
    return {
      hash: location.hash,
      log: { top: log.scrollTop, pinned: stick.pinned(), anchor: logAnchor(log) },
      side: $("sessions").scrollTop,
      details: Array.from(log.querySelectorAll("details")).map((d) => d.open),
      act: view ? activity.view() : null,
      files: files.state(),
      settings: $("settings").open && tab ? tab.id.replace(/^settab-/, "") : "",
      focus: document.activeElement === input ? [input.selectionStart, input.selectionEnd] : null,
    };
  }

  function restoreView(chat) {
    const st = window.HubRestore.state();
    if (!st) return;
    window.HubRestore.done();
    if (lastList) $("sessions").scrollTop = st.side || 0;
    else sideTop = st.side || 0;
    if (chat) {
      const ds = chat.log.querySelectorAll("details");
      (st.details || []).forEach((open, i) => { if (ds[i]) ds[i].open = open; });
      const place = () => {
        if (!st.log || st.log.pinned) { chat.bottom(); return; }
        const a = st.log.anchor;
        const n = a && logItems(chat.log)[a.i];
        if (!n) chat.log.scrollTop = st.log.top;
        else chat.log.scrollTop += n.getBoundingClientRect().top - chat.log.getBoundingClientRect().top - a.off;
        // The reader's place from before the reload, not a view astray.
        vreport.excuse(3000, "restore");
        stick.release();
      };
      place();
      requestAnimationFrame(() => requestAnimationFrame(place));
      activity.restore(st.act);
      if (st.files) files.restore(st.files);
      if (st.focus) {
        const input = $("input");
        focusInput();
        try { input.setSelectionRange(st.focus[0], st.focus[1]); } catch (_) { /* text changed */ }
      }
    }
    if (st.settings) prefs.open(st.settings);
  }

  async function stopTurn() {
    if (!view) return;
    await view.stop();
  }

  const modelsUI = window.HubModels.create({ api, el, me: () => me, toast, openRouter,
    backend: () => (view && view.backend) || me.default_backend || (lastList && lastList.backends && lastList.backends[0] ? lastList.backends[0].id : ""),
    connected: () => modelsChanged(), startChat: () => newChat() });
  const agentUI = window.HubAgent.create({ api, el, me: () => me, refreshMe: async () => { await refreshMe(); },
    openSettings: (k) => prefs.open(k, true),
    // A change made in the sheet: the open chat's strip shows the new answer.
    subagentsChanged: (sbase, s) => { if (view && view.base === sbase) { settings.subagents = s; settings.fillSubagents(); } } });
  const companionPane = window.HubCompanionSettings.create({ api, el, backend: () => window.HubCompanion.backend(), changed: () => window.HubCompanion.refresh() });
  const prefs = window.HubSettings({ api, el, pushing, companion: { supported: () => window.HubCompanion.settingsReady(), pane: (b) => companionPane.pane(b) }, me: () => me, computers: () => computers, notices, logout, refreshMe, models: modelsUI, agent: agentUI, profiles: window.HubProfiles.create({ api, el, me: () => me, openHostRule: (backend, pair) => prefs.openHostRule(backend, pair) }),
    closeSide: () => openSide(false), promptsChanged: () => composer.promptsChanged() });

  // quickPanel opens or closes the chat's panel of tools, skills,
  // connections and safety. A narrow window gets it as a sheet from the
  // bottom; Esc or a click outside closes it.
  let qpFor = "";
  // warmQuickPanel has the hub read the panel's lists after the chat paints,
  // so the panel shows them at once when it is opened.
  let qpWarm = "";
  function warmQuickPanel(v) {
    const k = v.backend + "/" + v.session;
    if (qpWarm === k) return;
    qpWarm = k;
    const b = "/api/agent/" + encodeURIComponent(v.backend);
    api("GET", b + "/summary").catch(() => {});
    api("GET", "/api/sessions/" + encodeURIComponent(v.backend) + "/" + encodeURIComponent(v.session) + "/yolo").catch(() => {});
  }
  function quickPanel(on) {
    const box = $("qpanel");
    if (!box) return;
    const open = !!on && !!view;
    box.hidden = !open;
    $("qpscrim").hidden = !open;
    $("qpbtn").setAttribute("aria-expanded", String(open));
    $("qpbtn").classList.toggle("on", open);
    if (!open) {
      if (qpFor) $("qpbtn").focus({ preventScroll: true });
      qpFor = "";
      return;
    }
    qpFor = view.backend + "/" + view.session;
    agentUI.quick(box, { backend: view.backend, session: view.session }, () => quickPanel(false)).then(() => {
      box.querySelector("input, button:not(.ib)")?.focus({ preventScroll: true });
    });
  }

  // refreshMe reads /api/me again: a new password gives this browser a new session and CSRF token.
  async function refreshMe() {
    me = await api("GET", "/api/me");
    csrf = me.csrf;
  }

  async function logout() {
    dropReady();
    await notices.logout();
    try { await api("POST", "/auth/logout"); } catch (_) { /* ignore */ }
    closeStream();
    if (me.logout_url) { location.href = me.logout_url; return; }
    const page = el("main", "page");
    const a = el("a", "", "Log in again");
    a.href = "/auth/login";
    page.append(el("h1", "", "Logged out"), a);
    document.body.replaceChildren(page);
  }

  // showSearch opens the chat list and puts the cursor in its search box.
  function showSearch() {
    openSide(true);
    $("search").focus();
    $("search").select();
  }

  drawList = perf.wrap("drawList", drawList);
  // The chat in view is the page stream's view: it follows each route.
  const routeBase = route;
  route = function () { const r = routeBase.apply(this, arguments); syncView(); window.HubCompanion.sync(); return r; };
  if (window.hubMarkdown) window.hubMarkdown.render = perf.wrap("markdown", window.hubMarkdown.render);
  if (window.hljs) window.hljs.highlight = perf.wrap("highlight", window.hljs.highlight);

  // syncView tells the page stream which chat the page shows, and the chat's
  // model when the chat runs on the Claude pool (the account of its next turn).
  function syncView() {
    if (!pageStream) return;
    const c = !page && current ? current : null;
    const same = c && view && view.backend === c.b && view.session === c.s;
    const info = same ? view.info || {} : {};
    const model = info.provider === "claude-pool" ? info.model || (info.usage || {}).model || "" : "";
    pageStream.setView(c ? c.b : "", c ? c.s : "", model);
  }

  // startPageStream opens the page's one stream and routes each push to the
  // part of the page that shows it.
  function startPageStream(readAll) {
    const feeds = [];
    if (me.scheduled) feeds.push("scheduled", "scheduled.chats");
    if (me.leftovers) feeds.push("leftovers");
    if (me.memory) feeds.push("memory");
    if (me.computers) feeds.push("computers");
    if (me.devices) feeds.push("devices");
    if (me.claude) feeds.push("claude");
    const here = (d) => d && view && view.backend === d.backend && view.session === d.session;
    const markers = window.HubReadMarker;
    markers.sidebar = (d) => {
      if (!lastList || d.subagent_id) return;
      const s = lastList.sessions.find(s => s.backend_id === d.backend_id && s.id === d.session_id);
      if (s && !!s.unread !== !!d.unread) {
        s.unread = !!d.unread;
        drawList();
      }
    };
    pageStream = window.HubPageStream({ feeds, build: () => me.version || "" }, {
      hello: (d) => { updates.seen(d && d.version); markers.reconnect(); },
      "read.changed": markers.changed,
      "sessions.list": (d) => listPushed(d),
      scheduled: (d) => scheduled.pushed(d),
      "scheduled.chats": (d) => { jobRows.pushed(d); if (lastList) drawList(); },
      leftovers: (d) => leftPage.pushed(d),
      memory: (d) => memory.pushed(d),
      computers: (d) => {
        computers = Array.isArray(d) ? d : [];
        chats.showChevron(computers.length > 0);
        if (lastList && (!menuOpen || !document.querySelector("#sessions .menu"))) drawList();
      },
      devices: (d) => prefs.pushedDevices(d),
      "claude.accounts": (d) => claude.pushedAccounts(d),
      "claude.pool": (d) => {
        if (!here(d)) return;
        claude.pushedPool(d);
        if (settings.lastRoute) settings.route(...settings.lastRoute);
      },
      place: (d) => {
        if (!here(d)) return;
        places.set(placeKey(d.backend, d.session), d.place);
        showPlace(d.place);
      },
      "activity.state": (d) => { if (view) activity.pushed(d); },
      // No stream for a minute: read once what the page shows.
      failed: () => { readAll(); updates.check(); },
    });
    syncView();
  }

  async function init() {
    try {
      me = await api("GET", "/api/me");
      csrf = me.csrf;
      $("who").textContent = me.display || me.user || "";
    } catch (_) { return; }
    vreport.loaded(me.version);
    window.HubCompanion.setup({ api, el, chatHash, view: () => view, openSide, redraw: () => drawList(), mark: (s) => chats.mark(s), ago, banner,
      focusInput: () => focusInput(), clearInput: () => { $("input").value = ""; grow(); composer.update(); },
      setInput: (text) => { $("input").value = text; grow(); composer.update(); },
      deliver: (chat, text) => chat.deliver(text, [], undefined),
      openChat: async (b, s) => {
        location.hash = chatHash(b, s);
        for (const end = Date.now() + 8000; Date.now() < end; await new Promise((r) => setTimeout(r, 40))) {
          if (view && view.backend === b && view.session === s && view.loaded) return view;
        }
        throw new Error("the chat did not open");
      } });
    $("menu").onclick = () => openSide(true);
    $("qpbtn").onclick = () => quickPanel($("qpanel").hidden);
    $("qpscrim").onclick = () => quickPanel(false);
    $("qpanel").addEventListener("keydown", (e) => { if (e.key === "Escape") { e.stopPropagation(); quickPanel(false); } });
    document.addEventListener("click", (e) => {
      const box = $("qpanel");
      // composedPath is fixed when the click starts, so a control the click
      // removed (Show more) still counts as inside the panel.
      const path = e.composedPath();
      if (!box.hidden && !path.includes(box) && !e.target.closest("#qpbtn")) quickPanel(false);
    });
    agentUI.updateBanner($("updbanner"));
    $("scrim").onclick = () => openSide(false);
    $("newchat").onclick = () => newChat();
    $("place").onclick = () => {
      if (!view || !computers.some((c) => c.backend_id === view.backend)) return;
      picker.open({ move: { backend_id: view.backend, id: view.session }, place: view.place });
    };
    $("composer").onsubmit = (e) => {
      e.preventDefault();
      if (composer.mode() === "stop") stopTurn();
      else if (page) pageSend(e);
      else send(e);
    };
    $("exportbtn").onclick = () => { if (view) msgActs.exportChat(view.backend, view.session, $("title").textContent); };
    if (!page) dropZone();
    $("search").oninput = () => { search.query($("search").value); drawList(); };
    $("search").onkeydown = (e) => {
      if (e.key !== "Escape") return;
      e.stopPropagation();
      if ($("search").value) { $("search").value = ""; search.query(""); drawList(); return; }
      openSide(false);
      $("search").blur();
      if (view) focusInput();
    };
    $("usagenav").hidden = !me.usage;
    $("filesbtn").onclick = () => {
      if (view) location.hash = "#/files/" + encodeURIComponent(view.backend) + "/" + encodeURIComponent(view.session);
    };
    $("infoline").addEventListener("click", () => settings.remember(!$("info").open));
    $("info").ontoggle = () => { if ($("info").open) settings.load(); };
    prefs.start();
    notices.start(!!me.notify);
    $("model").onchange = () => settings.pickModel();
    $("effort").onchange = () => settings.pickEffort();
    $("subagents").onchange = () => settings.pickSubagents();
    $("profile").onchange = () => settings.pickProfile();
    window.HubShortcuts({ search: showSearch, newChat: () => newChat(), stop: stopTurn, running: () => !!(view && view.running),
      hasChat: () => !!view, exportChat: () => $("exportbtn").click(), activity: () => $("actbtn").click(),
      closeMenus: () => {
        if (composer.popOpen()) { composer.closePop(); return true; }
        if (chats.newOpen()) { chats.closeNew(); return true; }
        if (document.querySelector("#sessions .menu")) { menuOpen = false; drawList(); return true; }
        if ($("side").classList.contains("open")) { openSide(false); return true; }
        return false;
      } });
    // A page with a chat stream open got every change pushed while it was hidden.
    // A page that comes back reads the list once (from the hub's memory): it
    // also finds the network again after a drop.
    // Everything that changes on its own reaches the page on its page stream
    // (pagestream.js); the page reads each list once only when it has no
    // stream (the page chat), or when its stream cannot open for a minute.
    const readAll = () => {
      refreshList();
      if (me.scheduled) scheduled.refresh();
      if (me.leftovers) leftPage.refresh();
      if (me.memory) memory.refresh();
      if (me.computers) loadComputers().then(() => { if (lastList) drawList(); });
      if (me.devices) prefs.refreshDevices();
    };
    // A computer's disk fills while the page is open: read the computers again every minute.
    if (me.computers && me.disk_warn) setInterval(() => { if (!document.hidden) loadComputers(); }, 60000);
    const refreshOpenRouter = () => {
      if (document.hidden) return;
      if (view?.info.provider === "openrouter") openRouter.refresh(view.backend, redrawOpenRouter);
      prefs.refreshModelBalance();
    };
    setInterval(refreshOpenRouter, 5000);
    document.addEventListener("visibilitychange", refreshOpenRouter);
    if (pageMode) {
      document.addEventListener("visibilitychange", () => { if (!document.hidden) refreshList(); });
      setInterval(() => { if (!document.hidden && !stream) refreshList(); }, 60000);
    }
    window.onhashchange = route;
    if (pageMode) {
      if (me.scheduled) scheduled.refresh();
      if (me.leftovers) leftPage.refresh();
      if (me.memory) memory.refresh();
      if (me.computers) loadComputers().then(() => { if (lastList) drawList(); });
    }
    if (page) {
      page.start();
      await refreshList();
      const last = page.last();
      if (!location.hash && last && lastList && lastList.sessions.some((s) => s.backend_id === last.b && s.id === last.s && s.page)) {
        history.replaceState(null, "", chatHash(last.b, last.s));
      }
    }
    route();
    // After the route: the stream opens with the chat the page shows, once.
    if (!pageMode) startPageStream(readAll);
    if (!view) setTimeout(() => restoreView(null), 300);
  }

  init();
})();
