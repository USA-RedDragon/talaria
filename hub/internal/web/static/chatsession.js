"use strict";
// HubChatSession is the chat controller of the page: one chat's live
// state (its stream, its snapshot and older rows, the messages the user
// sent and what became of them, its approvals and its cards' context) on
// top of the one chat view (chatview.js). The chat that fills the page
// (app.js) and a subagent in Activity (activity.js) are both a ChatSession;
// they differ in their ref, their transport and their host.
//
// define(P) gives the ChatSession class over the parts of the page that
// every session shares (P: el, api, t, toast, env() the chat view's env,
// splitAttachments, sameText, cards: the helpers tool cards use).
// new ChatSession(ref, transport, host): ref names the chat ({ backend,
// session, subagent }); transport is how it talks to the hub
// (sessionTransport, subagentTransport); host is the place it shows in:
// its log, ui, scroll, shown(c), and the hooks it calls (see app.js).
window.HubChatSession = (() => {
  // A snapshot renders its newest rows first: at least firstRows rows and
  // firstChars characters, in whole turns. The older rows follow in the
  // background, olderRows at a time.
  const firstRows = 30;
  const firstChars = 30000;
  const olderRows = 60;
  // windowBefore and windowAfter are the rows asked for each side of a row a chat opens at; pageRows
  // a later page. newGap is the space above New once placed.
  const windowBefore = 30;
  const windowAfter = 30;
  const pageRows = 50;
  const newGap = 65;
  const windowSkips = new Set(["message.delta", "message.interim", "message.complete", "reasoning.delta", "reasoning.available", "thinking.delta", "tool.generating", "tool.start", "tool.progress", "tool.complete"]);
  const olderChars = 60000;
  // olderIdle is how many screens above the reader older rows render in
  // idle time (all of them: a reader who scrolls up finds them ready, as
  // before, but no frame waits for them), olderBatch and olderBatchChars
  // the size of one batch.
  const olderIdle = Infinity;
  // earlierScreens is how near the top of the log a reader must be for the
  // next page of earlier rows to be fetched.
  const earlierScreens = 3;
  const olderBatch = 16;
  const olderBatchChars = 16000;

  // olderCut is where the rows to render next start: back from end until
  // they have rows rows and chars characters, then back to the user
  // message that starts the turn, so a turn and its tool cards render
  // together.
  function olderCut(msgs, end, rows, chars) {
    let i = end;
    let n = 0;
    let size = 0;
    while (i > 0 && (n < rows || size < chars)) {
      i--;
      n++;
      const m = msgs[i] || {};
      size += (typeof m.text === "string" ? m.text.length : 0) + (typeof m.content === "string" ? m.content.length : 0);
    }
    while (i > 0 && (msgs[i] || {}).role !== "user") i--;
    return i;
  }

  // partHeight guesses the height of rows before they are laid out, for
  // a part of older history the browser skips while it is out of view.
  function partHeight(rows) {
    let chars = 0;
    for (const m of rows) chars += (typeof m.text === "string" ? m.text.length : 0) + (typeof m.content === "string" ? m.content.length : 0);
    return Math.round(rows.length * 40 + chars * 0.3);
  }

  // later runs fn when the page is idle, soon in any case.
  const later = (fn) => (window.requestIdleCallback ? requestIdleCallback(fn, { timeout: 100 }) : setTimeout(fn, 16));

  // parkNodes is the most nodes one kept chat keeps: about its newest
  // screens, which put back in the page cost a frame, not tens.
  const parkNodes = 5000;
  // recallWait is how long a Stop waits for the hub's word on the steers it
  // withdraws before it leaves them as unread.
  const recallWait = 10000;

  // stepMs reads a subagent step's time. A step Hermes gave no time has
  // none (0): the hub sends year 1 for it.
  const stepMs = (ts) => {
    const v = typeof ts === "number" ? ts : Date.parse(ts) || 0;
    return v > 0 ? v : 0;
  };

  // steerLines are the lines of a stored user row that is a steer (the
  // steer marker around the user's words), or null for any other row.
  function steerLines(text) {
    const o = window.HubOrigin;
    const inner = o ? o.unwrapSteer(text) : text;
    if (inner === text) return null;
    return String(inner).split("\n").map((l) => l.trim());
  }

  const steerWords = { read: "read by the subagent", waits: "waits for its next step", missed: "the subagent ended before reading it" };
  // pendingCheck is how often a chat asks the hub whether the messages it
  // shows as waiting still wait; pendingAge how old one must be to count.
  const pendingCheck = 30000;
  const pendingAge = 5000;

  // rowPlace names where the reader is by the nearest message row the
  // server numbered, which a snapshot draws again under the same number.
  function rowPlace(log) {
    const at = window.HubChatView.probe(log);
    if (!at) return null;
    const rows = Array.from(log.querySelectorAll("[data-row]"));
    const before = rows.filter((r) => r === at.n || (r.compareDocumentPosition(at.n) & Node.DOCUMENT_POSITION_FOLLOWING));
    const r = before.length ? before[before.length - 1] : rows[0];
    if (!r) return null;
    return { row: r.dataset.row, off: r.getBoundingClientRect().top - log.getBoundingClientRect().top };
  }
  function rowTop(log, row) {
    const r = log.querySelector('[data-row="' + CSS.escape(row) + '"]');
    return r ? r.getBoundingClientRect().top - log.getBoundingClientRect().top : null;
  }
  const compactionWait = 10 * 60 * 1000;
  function define(P) {
    const { el, api, t, toast, splitAttachments, sameText } = P;

    class ChatSession extends window.HubChatView.ChatView {
      // ref names the chat ({ backend, session, subagent }); transport is how
      // it talks to the hub (sessionTransport, subagentTransport); host is the
      // place it shows in (its log, scroller, title, composer).
      constructor(ref, transport, host) {
        super(host.log, P.env(), { ui: host.ui, scroll: host.scroll, base: transport.base, shown: (c) => host.shown(c), cards: () => null });
        this.ref = ref;
        this.transport = transport;
        this.host = host;
        this.backend = ref.backend;
        this.session = ref.session;
        // loaded turns true with the first snapshot; until then the log
        // shows a loading state, not an empty chat.
        this.loaded = false;
        this.win = null;
        this.divKey = null;
        this.reset();
      }

      // markerStart and markerStop run the read marker of this chat (HubReadMarker, chatlist.js) for
      // the main chat and a subagent panel alike, for the lifetime of their stream.
      markerStart(place = true) {
        if (!this.marker && window.HubReadMarker) {
          this.marker = window.HubReadMarker({ api, base: this.base, backend: this.ref.backend, session: this.ref.session, subagent: this.ref.subagent,
            log: this.log, shown: () => this.shown(), rows: key => this.rowKeys(key),
            open: mark => this.opening && this.openAt(mark, this.opening) });
        }
        if (!this.marker) return;
        if (!place) return this.marker.start();
        // A snapshot or parked window can arrive before /read, and /read
        // before its history page. Give both one deadline for this visit.
        this.finishOpening();
        const visit = this.opening = new AbortController();
        this.log.classList.add("opening");
        const cancel = () => this.finishOpening();
        const opts = { signal: visit.signal, passive: true };
        for (const type of ["wheel", "touchmove", "pointerdown"]) this.log.addEventListener(type, cancel, opts);
        const panel = this.log.closest?.(".mc, .main");
        panel?.addEventListener("input", cancel, opts);
        panel?.addEventListener("keydown", e => {
          if (["PageUp", "PageDown", "Home", "End", "ArrowUp", "ArrowDown", " "].includes(e.key)) cancel();
        }, opts);
        this.openTimer = setTimeout(() => this.openAt(null, visit), 2500);
        this.marker.start(true);
      }

      finishOpening() {
        if (!this.opening) return;
        this.opening.abort();
        this.opening = null;
        clearTimeout(this.openTimer);
        this.log.classList.remove("opening");
      }

      markerStop() {
        this.finishOpening();
        clearTimeout(this.completedRead);
        this.completedRead = null;
        if (this.marker) this.marker.stop();
      }

      queueCompletedRead() {
        if (!this.marker || this.completedRead != null) return;
        this.completedRead = setTimeout(() => {
          this.completedRead = null;
          this.completedReply();
        }, 100);
      }

      // attachScroll points the panel's scroller at this chat: Jump to latest shows while rows below
      // the window are not loaded, and loads them.
      attachScroll() {
        this.scroll.below = () => this.hasAfter();
        this.scroll.onJump = () => this.latest();
      }

      // rowKeys is the ordered, contiguous {key,node} of the replies drawn, whose first and last are the
      // ends a read timer watches.
      rowKeys(next) {
        // A stream snapshot has row IDs but not /history keys. Only bind
        // the next key verified by /read; never manufacture a hash here.
        const id = next && next.split(".")[0];
        return Array.from(this.log.querySelectorAll(".msg.assistant"), node => ({
          key: node.dataset.key || (id && String(node.dataset.row) === id ? next : null), node
        })).filter(row => row.key);
      }

      hasAfter() { return !!(this.win && this.win.after); }

      dividerKey() { return this.divKey; }

      // setDivider puts the New line above the row with key (null takes it away), without scrolling.
      setDivider(key) {
        for (const n of Array.from(this.log.querySelectorAll(".new"))) n.remove();
        this.divKey = key || null;
        if (!key) return;
        const node = this.rowKeys(key).find(row => row.key === key)?.node;
        if (!node || !node.parentNode) return;
        const line = el("div", "new", "New");
        line.setAttribute("role", "separator");
        line.setAttribute("aria-label", "New messages");
        node.parentNode.insertBefore(line, node);
      }

      // historyUrl is a keyset page of the chat's rows (query: around, before or after, plus counts).
      historyUrl(query) {
        return this.base + "/history?" + query + (this.ref.subagent ? "&subagent=" + encodeURIComponent(this.ref.subagent) : "");
      }

      // loadWindow draws a page of rows in place of the log: the chat as it is around a row, with what
      // lies before and after it still to come.
      loadWindow(data, divider) {
        // A history page has no pending list. Keep the local submissions it
        // doesn't confirm, including their send callbacks and preview URLs.
        const rows = data.rows || [];
        const pending = this.unconfirmed(rows);
        this.keep = new Set(pending.flatMap(p => (p.atts || []).map(a => a.url)).filter(Boolean));
        this.reset();
        this.urls.push(...this.keep);
        this.keep = null;
        this.pending = pending;
        this.loaded = true;
        this.calls = new Map();
        this.filling = true;
        try {
          for (const m of rows) this.row(m);
        } finally {
          this.filling = false;
          this.at = 0;
        }
        this.turn = null;
        this.groupTools(null);
        if (!data.has_after) this.placeTail();
        this.win = { before: !!data.has_before, after: !!data.has_after, first: rows.length ? rows[0].key : "", last: rows.length ? rows[rows.length - 1].key : "" };
        if (data.has_before) this.earlier = { win: true, cursor: "", busy: false, done: false };
        this.attachScroll();
        this.setDivider(divider === undefined ? this.divKey : divider);
        if (this.shown()) this.scroll.refresh();
      }

      unconfirmed(rows) {
        return window.HubReconcile.carry(this.pending, { messages: rows })
          .filter(c => c.act === "again").map(c => c.p);
      }

      placeTail() {
        for (const p of this.pending) {
          this.add(p.bubble);
          if (p.label) p.bubble.after(p.label);
        }
        this.placeKept();
      }

      // A gateway with an unnumbered snapshot still supplies history keys.
      // Bind only a matching suffix, never a search for a repeated reply.
      bindTail(rows) {
        if (!this.unkeyedTail) return;
        const keys = new Map();
        for (let i = 1; i <= Math.min(rows.length, this.unkeyedTail.length); i++) {
          const m = this.unkeyedTail.at(-i), r = rows.at(-i);
          if (m.role !== r.role || (m.text ?? m.content) !== (r.text ?? r.content) || m.timestamp !== r.timestamp) break;
          keys.set(m, r);
        }
        for (const n of this.log.querySelectorAll(".msg.assistant")) {
          const row = keys.get(n.sourceRow);
          if (row?.key) {
            n.dataset.key = row.key;
            n.dataset.row = row.row_id;
          }
        }
      }

      // openAt opens the chat at New: a window around the first unread reply (mark.next_key), the line
      // above it. With no unread reply the chat opens as it always did, at its end.
      async openAt(mark, opening = this.opening = new AbortController()) {
        const key = mark && mark.next_key;
        // A new hub can include this exact window with the opening mark.
        // Older hubs, pushes and page boundaries still use /history.
        let data = key && mark.window?.key === key ? mark.window : null;
        if (key && !data) {
          try {
            data = await api("GET", this.historyUrl("around=" + encodeURIComponent(key) + "&before=" + windowBefore + "&after=" + windowAfter));
          } catch (err) {
            this.host.vreport.note("window:err");
          }
        }
        if (this.opening !== opening) return;
        this.finishOpening();
        if (!this.shown()) return;
        if (!Array.isArray(data?.rows) || !data.rows.length) {
          this.setDivider(null);
          if (this.hasAfter()) {
            // The end of a parked middle page isn't the end of the chat.
            // Keep local submissions for reconciliation with the fresh tail.
            this.log.replaceChildren();
            this.latest();
          }
          return;
        }
        // The live tail owns its pending prompts, answered cards and any
        // streaming reply. Never replace it with a rows-only history page
        // when the requested reply is already on screen.
        if (!data.has_after) this.bindTail(data.rows);
        if (!this.hasAfter() && !data.has_after && this.rowKeys(key).some(row => row.key === key)) {
          this.setDivider(key);
        } else {
          this.loadWindow(data, key);
        }
        const line = this.log.querySelector(".new");
        if (line && this.scroll.release) {
          this.host.vreport.excuse(3000, "restore");
          this.scroll.release();
          this.log.scrollTop += line.getBoundingClientRect().top - this.log.getBoundingClientRect().top - newGap;
          this.scroll.look(line);
          // With only a few new replies the browser clamps to the end.
          // Don't let Jump to latest cover the end of the last reply.
          if (!this.hasAfter() && this.log.scrollHeight - this.log.clientHeight - this.log.scrollTop < 1) this.scroll.pin();
        }
      }

      // fetchLater reads the next page of rows after the last one the window holds.
      async fetchLater() {
        const w = this.win;
        if (!w || !w.after || w.busy) return;
        w.busy = true;
        const gen = this.olderGen;
        try {
          const r = await api("GET", this.historyUrl("after=" + encodeURIComponent(w.last) + "&limit=" + pageRows));
          if (gen !== this.olderGen || w !== this.win || !this.shown() || !r || !Array.isArray(r.rows)) return;
          // The bottom of a partial page is not the bottom of the chat.
          // Keep the last visible row in place as the next page arrives.
          if (this.scroll.pinned() && this.scroll.release) this.scroll.release();
          this.filling = true;
          try {
            for (const m of r.rows) this.row(m);
          } finally {
            this.filling = false;
            this.at = 0;
          }
          this.turn = null;
          if (r.rows.length) w.last = r.rows[r.rows.length - 1].key;
          w.after = !!r.has_after && r.rows.length > 0;
          this.pending = this.unconfirmed(r.rows);
          if (!w.after) this.placeTail();
          if (this.divKey && !this.log.querySelector(".new")) this.setDivider(this.divKey);
          if (this.shown()) this.scroll.refresh();
          this.marker?.check();
        } catch (err) {
          this.host.vreport.note("later:err");
        } finally {
          w.busy = false;
        }
      }

      // latest goes to the newest message: out of a window, the stream's snapshot draws the whole end.
      latest() {
        if (!this.hasAfter()) return false;
        this.win = null;
        this.earlier = null;
        this.returningToTail = true;
        this.host.restream(this);
        if (this.host.onJump) this.host.onJump(this);
        return true;
      }

      // jumpToAsync opens a window around the message a search named, when it is outside the log.
      async jumpToAsync(j) {
        j = j || this.host.takeJump(this);
        if (!j) return;
        const at = j.key || j.row;
        let data = null;
        try {
          data = await api("GET", this.historyUrl("around=" + encodeURIComponent(at) + "&before=" + windowBefore + "&after=" + windowAfter));
        } catch (err) { data = null; }
        if (data && Array.isArray(data.rows) && data.rows.length) this.loadWindow(data);
        const n = Array.from(this.log.querySelectorAll(".msg")).find((x) => String(x.dataset.row) === String(j.row)) || null;
        if (!n) {
          this.add(el("div", "note", "The message you searched for is further back than this chat shows."));
          return;
        }
        this.landOn(n);
      }

      landOn(n) {
        n.scrollIntoView({ block: "center" });
        this.host.vreport.excuse(3000, "search");
        this.scroll.look();
        n.classList.add("flash");
        setTimeout(() => n.classList.remove("flash"), 2500);
      }

      // park takes the chat's log out of the page as it is, for unpark to
      // put back.
      park(nodes) {
        this.markerStop();
        this.releasePlace();
        const log = this.log;
        this.parkedView = this.host.keepTitle();
        const frag = document.createDocumentFragment();
        frag.append(...log.childNodes);
        // A long chat keeps its newest rows: the oldest parts go back to the
        // rows to render, as they were before they rendered. Out of the
        // page, their removal lays nothing out.
        const box = this.olderBox;
        while (nodes > parkNodes && box && box.parentNode === frag && box.firstChild && box.firstChild.olderMsgs) {
          const p = box.firstChild;
          nodes -= p.getElementsByTagName("*").length + 1;
          p.remove();
          this.older.push(...p.olderMsgs);
        }
        this.parked = frag;
        this.parkedNodes = nodes;
      }

      // unpark shows a parked chat again, at its newest message.
      unpark() {
        this.host.vreport.note("unpark");
        const p = this.parkedView;
        this.log.replaceChildren(this.parked);
        this.parked = null;
        this.parkedView = null;
        this.host.putTitle(p);
        this.setRunning(this.running);
        if (this.running) this.host.activity.running(true);
        this.host.drawInfo(this.info);
        // A chat opens at its newest message, as one drawn afresh does.
        this.bottom();
        this.jumpTo();
        this.scroll.drawn();
        // Its rows have their buttons from before; the last row's may change.
        this.host.afterPaint(() => { if (this.shown()) this.host.decorate(); });
        this.topUp();
      }

      // drop is for a parked chat that is not kept.
      drop() {
        this.markerStop();
        this.parked = null;
        this.parkedView = null;
        this.older = [];
        for (const u of this.urls || []) URL.revokeObjectURL(u);
        this.urls = [];
        if (this.cards) this.cards.dispose();
        this.cards = null;
      }

      reset() {
        this.unkeyedTail = null;
        super.reset();
        this.older = [];
        this.olderBox = null;
        this.olderGen = (this.olderGen || 0) + 1;
        this.earlier = null;
        if (this.cards) this.cards.dispose();
        this.cards = window.HubApprovals.create({ el, api, base: this.base, words: t, banner: this.host.banner, add: (box, at) => this.ask(box, at),
          proc: (id) => (this.known ? this.known.proc(id) : "") });
        this.info = {};
        this.compactions = undefined;
      }

      // cardContext gives the chat's own cards what a subagent's do not have
      // (mainCtx).
      cardContext() { return this.mainCtx(); }

      // clearCmdLines takes away the "Running /skill..." lines of commands
      // that Hermes made into prompts: their turn is over.
      clearCmdLines() {
        for (const n of (this.cmdKeep || []).slice()) {
          if (n.endLine && n.classList && n.classList.contains("cmdline")) n.endLine();
        }
      }

      setRunning(on) {
        this.running = !!on;
        if (!on && this.afterTurn && this.afterTurn.length) this.afterTurn.splice(0).forEach((f) => f());
        this.host.subtitle(on ? t("working") : "");
        if (this.shown()) this.host.running(on);
      }

      // held marks a message the hub keeps until Hermes is back.
      held(p, id) {
        p.id = id;
        p.held = true;
        this.label(p, el("div", "queued", t("held")));
      }

      // heldEvent handles input.held: a message this page sent, or one sent
      // from somewhere else while Hermes is away.
      heldEvent(d) {
        let p = this.pending.find((x) => x.id === d.id);
        if (!p) {
          const typed = splitAttachments(d.text || "").text;
          p = this.pending.find((x) => !x.id && !x.admitted && sameText(x.text, typed));
        }
        if (!p) {
          this.userText(d.text || "", true);
          p = this.pending[this.pending.length - 1];
        }
        this.held(p, d.id);
      }

      sentEvent(d) {
        let p = this.pending.find((x) => x.id === d.id);
        if (!p) {
          const i = this.failed.findIndex((x) => x.id === d.id);
          if (i < 0) return;
          p = this.failed.splice(i, 1)[0];
          p.bubble.classList.remove("failed");
          p.bubble.classList.add("pending");
          this.pending.push(p);
        }
        p.held = false;
        p.sent = true;
        this.label(p, el("div", "queued", t("queued")));
      }

      notSentEvent(d) {
        const i = this.pending.findIndex((x) => x.id === d.id);
        const p = i >= 0 ? this.pending.splice(i, 1)[0] : null;
        const text = p ? p.text : (d.text || "");
        const box = el("div", "lost");
        box.append(el("div", "", t("notsent") + (d.message ? " " + d.message : "")));
        if (!p && text) box.append(el("div", "lost-text", text));
        if (text || (p && p.files && p.files.length)) {
          const b = el("button", "", t("again"));
          b.type = "button";
          b.onclick = () => this.resend(text, p, box);
          box.append(b);
        }
        if (!p) {
          this.add(box);
          return;
        }
        p.id = d.id;
        p.bubble.classList.remove("pending");
        p.bubble.classList.add("failed");
        this.label(p, box);
        this.failed.push(p);
      }

      // queued marks a sent message the backend has accepted but not started.
      // With an id (from a snapshot) it also offers Cancel.
      queued(bubble, id, text) {
        const p = this.pending.find((x) => x.bubble === bubble);
        if (!p || (p.label && !id)) return;
        if (id) {
          p.admitted = true;
          p.qid = id;
        }
        // Behind a running turn it waits for that turn's end; with none it is next in line.
        const label = el("div", "queued", id ? t(this.running ? "later" : "waiting") : t("queued"));
        if (id) {
          const c = el("button", "link", "Cancel");
          c.type = "button";
          c.onclick = () => this.inputAction(id, "cancel", c);
          label.append(" ", c);
        }
        if (this.running) label.append(" ", this.nowButton(p));
        this.label(p, label);
      }

      // steered marks a message Hermes hands to the running turn: the agent
      // reads it after its current step.
      steered(p) {
        p.steered = true;
        p.bubble.classList.remove("pending");
        const label = el("div", "queued", t("steered"));
        label.append(" ", this.nowButton(p));
        this.label(p, label);
      }

      // nowButton stops the running turn and runs p as the next turn.
      nowButton(p) {
        const b = el("button", "link", t("now"));
        b.type = "button";
        b.title = "Stop the running turn, then run this message next";
        b.onclick = () => this.stopAndSend(p, b);
        return b;
      }

      async stopAndSend(p, btn) {
        if (!p.id) return;
        btn.disabled = true;
        p.now = true;
        try {
          const r = await api("POST", this.base + "/inputs/" + encodeURIComponent(p.id) + "/now");
          if (r && r.id) p.id = r.id;
          p.steered = false;
          if (this.pending.includes(p)) {
            p.bubble.classList.add("pending");
            this.label(p, el("div", "queued", t("queued")));
          }
          toast("Stopping; your message is next");
        } catch (e) {
          p.now = false;
          this.host.banner("Could not stop and send: " + e.message, true);
          if (this.pending.includes(p)) this.unread(p);
        }
      }

      // transferEnded handles the end of a message Hermes handed to the
      // running turn: read, or dropped when the turn stopped first.
      transferEnded(d) {
        const i = this.pending.findIndex((x) => (x.id && (x.id === d.submission_id || x.id === d.admission_id)) || (x.adm && x.adm === d.admission_id));
        if (i < 0) return;
        const p = this.pending[i];
        if (this.recalled(p, d.outcome)) return;
        if (d.outcome === "steered") {
          this.settleRead(i);
          return;
        }
        // Stop and send now sends it again; a cancelled queued message is not a steer.
        if (p.now || !p.steered) return;
        this.unread(p);
      }

      // settleRead ends the wait of a steer the turn read: its bubble stays, its label goes.
      settleRead(i) {
        const p = this.pending.splice(i, 1)[0];
        p.bubble.classList.remove("pending");
        if (p.label) p.label.remove();
      }

      // inputRead handles input.read: the running turn took in an input Hermes handed to it, a steer
      // of the user's or a card (an agent message, a notice), before the turn ends.
      inputRead(d) {
        const ids = [d.submission_id, d.admission_id].filter(Boolean);
        if (!ids.length) return;
        const i = this.pending.findIndex((x) => x.steered && ((x.id && ids.includes(x.id)) || (x.adm && ids.includes(x.adm))));
        if (i >= 0) this.settleRead(i);
        else this.readCard(ids);
      }

      // unread marks a steer that no turn read, with Send again.
      unread(p) {
        const i = this.pending.indexOf(p);
        if (i >= 0) this.pending.splice(i, 1);
        const box = el("div", "lost");
        box.append(el("div", "", t("unread")));
        const b = el("button", "", t("again"));
        b.type = "button";
        b.onclick = () => this.resend(p.text, p, box);
        box.append(b);
        p.bubble.classList.add("failed");
        this.label(p, box);
        this.failed.push(p);
      }

      lost(id, text) {
        const box = el("div", "lost");
        box.append(el("div", "", t("lost")));
        if (text) box.append(el("div", "lost-text", text));
        const b = el("button", "", "Dismiss");
        b.type = "button";
        b.onclick = () => this.inputAction(id, "dismiss", b);
        box.append(b);
        this.add(box);
      }

      async inputAction(id, action, btn) {
        btn.disabled = true;
        try {
          await api("POST", this.base + "/inputs/" + encodeURIComponent(id) + "/" + action);
        } catch (e) {
          btn.disabled = false;
          this.host.banner((action === "cancel" ? "Could not cancel: " : "Could not dismiss: ") + e.message, true);
        }
      }

      // started shows the input a turn started with: this page's own message
      // when it sent it, else the message sent from another app.
      started(text, note, id, admission, start) {
        start = start || {};
        // A producer's input (note, such as cron) is named the way Hermes names it.
        const v = window.HubOrigin.classify({ text, display_kind: start.display_kind, display_text: start.display_text, authorship: start.authorship,
          submission_id: note ? JSON.stringify([note]) : id });
        // A card the stored row already shows (its submission ID) is not drawn again by the turn's start.
        if (id && this.subs && this.subs.has(id) && v.show === "card") return;
        if (v.show === "card" && this.startRepeatsCard(v, text)) return;
        if (this.originCard(v, text)) return;
        let i = id || admission ? this.pending.findIndex((x) => (x.id && (x.id === id || x.id === admission)) || (x.adm && x.adm === admission)) : 0;
        if (i < 0 && text) {
          const typed = splitAttachments(v.text != null ? v.text : text).text;
          // A stopped steer sent again starts under a new ID, maybe before the page learns it.
          // A start that names no submission is the page's own message when its words are.
          i = this.pending.findIndex((x) => (!x.id || x.now || (!id && !x.steered)) && sameText(x.text, typed));
        }
        const p = i >= 0 ? this.pending.splice(i, 1)[0] : null;
        if (p) {
          p.bubble.classList.remove("pending");
          if (p.label) p.label.remove();
          this.when(p.bubble, this.at);
        } else if (v.text && !(id && this.subs && this.subs.has(id))) {
          // A prompt a stored row already shows (its submission ID) is not drawn again.
          const b = this.userText(v.text);
          this.tagUser(b, "start", id);
          if (id) {
            (this.begun = this.begun || new Set()).add(id);
            if (this.subs) this.subs.add(id);
          }
        }
        this.afterCards(v);
      }

      // startRepeatsCard tells a turn's start that shows nothing new: Hermes sends a goal continuation's
      // start with no text (an older gateway) or with the text of the row that stored it, and the card
      // of that row, when it is the last thing drawn (no reply came after it), is the same input.
      startRepeatsCard(v, text) {
        const body = String(text || (v.notice && v.notice.result) || "").trim();
        if (!body) return true;
        const kids = this.log.children;
        for (let i = kids.length - 1; i >= 0; i--) {
          if (kids[i].classList.contains("when")) continue;
          return kids[i].dataset.ukey === "n:" + this.ui.hash(text);
        }
        return false;
      }

      // computerName is the name of the computer this chat runs its commands
      // on, when it is one of the user's: cards do not name it again.
      computerName() {
        return this.host.computerName(this);
      }

      // cardCtx is what the tool cards of this chat may use, wherever they
      // show: in the chat, or in a subagent's steps in Activity (subCtx). The
      // chat's own cards can also fetch a cut output and move a command to
      // the background (mainCtx); a subagent's calls are not the chat's rows.
      cardCtx() {
        if (!this.cctx) {
          const C = P.cards;
          this.cctx = { el, toast, highlight: C.highlight, diff: C.diff, page: (p) => this.publishedPage(p),
            image: (p) => C.image(this.base, p), zoom: C.zoom,
            seen: (id, thumb) => C.seen(this.base, id, thumb),
            fileCard: (o) => C.fileCard(this.base, o),
            here: () => this.computerName(),
            activity: { opens: (n, a) => this.host.activity.opens(n, a), open: (n, a, r) => this.host.activity.fromTool(n, a, r) } };
        }
        return this.cctx;
      }

      // subCtx is cardCtx without Show in Activity: the subagent's steps are
      // in Activity already.
      subCtx() {
        if (!this.sctx) this.sctx = Object.assign({}, this.cardCtx(), { activity: null });
        return this.sctx;
      }

      mainCtx() {
        if (!this.mctx) {
          this.mctx = Object.assign({}, this.cardCtx(), {
            more: (call, node, auto) => this.loadOutput(node || [...this.tools.values()].find((c) => c.call === call), auto),
            background: (key) => (this.canBackground ? this.backgroundActs(key) : null),
            question: () => this.cards.retire(),
          });
        }
        return this.mctx;
      }

      // loadOutput fetches the rest of a tool output that the snapshot cut, and
      // draws the card again with it.
      loadOutput(card, auto) { return loadOutput(card, this.transport, toast, auto); }

      // publishedPage is the card of a page the agent published. The reply
      // that names the same file shows no second card.
      publishedPage(p) {
        (this.published || (this.published = new Set())).add(p.path);
        return P.cards.pageCard(this.base, p);
      }

      // waitingNotes marks the memory cards that still run as waiting for the
      // user's approval while Hermes asks, and clears it when the question is
      // answered. Only a question that is about notes or memory marks them.
      waitingNotes(p, on) {
        if (on && !/memory|note/i.test(String(p.description || "") + " " + String(p.command || "") + " " + String(p.tool || p.tool_name || ""))) return;
        for (const card of this.tools.values()) {
          if (card.finished || (card.toolName !== "memory" && card.toolName !== "project_memory") || !!card.call.pending === on) continue;
          card.call.pending = on;
          card.view.update(card.call);
        }
      }

      // backgroundActs is the Run in background button of a running terminal
      // card: Hermes moves the command to its background commands and the
      // turn goes on.
      backgroundActs(id) {
        const acts = el("div", "acts");
        const b = el("button", "", "Run in background");
        b.type = "button";
        b.title = "Keep the command running in the background and let the chat go on";
        const back = () => {
          b.disabled = false;
          b.textContent = "Run in background";
        };
        b.onclick = async () => {
          b.disabled = true;
          try {
            await api("POST", this.base + "/tools/" + encodeURIComponent(id) + "/background");
          } catch (e) {
            back();
            if (e.status === 409) {
              // The turn has no running command: this card's command ended and its result never came.
              acts.replaceChildren(el("span", "note", "This command is no longer running. Talaria did not get its result."));
              return;
            }
            this.host.banner("Could not move the command to the background: " + e.message, true);
            return;
          }
          const card = this.tools.get(id);
          if (!card || card.finished) return;
          b.textContent = "Moving to the background";
          // The card's own tool.complete ends the wait; when it does not come, read the state.
          window.HubMoveBg.settle({
            wait: window.HubMoveBg.wait,
            finished: () => card.finished || !card.classList.contains("running"),
            command: card.call && card.call.args ? card.call.args.command : "",
            call: () => api("GET", this.base + "/tool-output?call=" + encodeURIComponent(id)),
            processes: () => api("GET", this.base + "/activity"),
            done: (result) => this.toolDone(card, { result }),
            moved: (p) => this.toolDone(card, { result: window.HubMoveBg.movedResult(p) }),
            back: () => {
              back();
              toast("The command did not move to the background. It may still be running.", { bad: true });
            },
          });
        };
        acts.append(b);
        return acts;
      }

      showInfo(p) {
        if (!p) return;
        if (p.model && this.info.model && p.model !== this.info.model) {
          // The old model's window is wrong for the new one; Hermes reports the new one on the next reply.
          delete this.info.context_length;
          if (this.info.usage) this.info.usage = { ...this.info.usage, context_max: undefined, context_used: undefined };
        }
        for (const k of ["model", "provider", "cwd", "reasoning_effort", "context_length"]) {
          if (p[k] !== undefined && p[k] !== null) this.info[k] = p[k];
        }
        if (p.usage && typeof p.usage === "object") {
          this.info.usage = p.usage;
          this.countCompactions(p.usage.compressions);
        }
        this.host.drawInfo(this.info);
      }

      // countCompactions notes a compaction that the usage counter shows and
      // no "compacted" status reported.
      countCompactions(n) {
        if (typeof n !== "number") return;
        if (typeof this.compactions === "number" && n > this.compactions) this.compacted();
        this.compactions = Math.max(n, this.compactions || 0);
      }

      // pickEvent shows what Hermes decided about a model pick that waited
      // for the end of a turn: a question to answer, or a pick it dropped.
      pickEvent(p) { this.host.pickEvent(p); }

      deleted() {
        this.dead = true;
        if (!this.shown()) return;
        this.host.deleted(this);
      }

      approval(p) { this.cards.offer(p); }

      prompts(list) { for (const p of list) if (p && !this.cards.has(p.prompt_id)) this.approval(p); }

      async fetchPrompts() {
        if (this.fetchingPrompts) return;
        this.fetchingPrompts = true;
        try {
          const r = await api("GET", this.base + "/prompts");
          if (this.shown() && this.loaded && this.cards) this.prompts((r && r.prompts) || []);
        } catch (_) {
          // The next chat list asks again.
        } finally {
          this.fetchingPrompts = false;
        }
      }

      settle(id, text) { this.cards.outcome(id, text); }

      // adopt gives x, the pending message that the snapshot shows, what the
      // page still holds of the one it is sending: its key, files and state,
      // and when it was sent, so that drawing it again does not restart the
      // time a snapshot that does not show it keeps it (HubReconcile.carry).
      adopt(x, c) {
        if (!c || !x) return;
        x.cid = c.cid;
        x.files = c.files;
        x.atts = c.atts;
        x.inflight = c.inflight;
        if (c.at) x.at = c.at;
      }

      // newHandoffs lists the compaction handoff rows of a snapshot that this
      // view has not drawn: Hermes stored a compaction since the view's last
      // snapshot.
      newHandoffs(s) {
        const out = [];
        for (const m of s.messages || []) {
          if (!m || m.role !== "user" || m.active === 0 || m.active === false) continue;
          const text = m.text != null ? m.text : (typeof m.content === "string" ? m.content : "");
          const v = window.HubOrigin.classify(m);
          if (v && v.notice && v.notice.kind === "compaction" && !this.handoffs.has(this.ui.hash(text))) out.push(text);
        }
        return out;
      }

      // continueAfterCompaction takes the snapshot that follows a compaction
      // without redrawing: the rows on screen stay as they are, one card tells
      // of the compaction, and the reader's place does not move. Hermes
      // rewrote the transcript, but what this view shows is what happened.
      continueAfterCompaction(s, fresh) {
        this.host.clearAway();
        if (fresh.length) {
          // The summary Hermes stored is the card: it takes the place of the bare note a status or the
          // usage counter drew for the same compaction.
          if (this.compactionNote) this.compactionNote.remove();
          this.compactionNote = null;
          for (const text of fresh) this.originCard1(window.HubOrigin.classify({ role: "user", text }), text);
          // A status or counter that tells of the same compaction after this adds nothing.
          this.compactedAt = Date.now();
          this.compactionNew = 0;
        } else if (!this.compactionNew) this.compacted();
        this.canBackground = !!s.tool_background;
        this.host.setTitle(s.title);
        this.setRunning(s.running);
        this.host.activity.running(s.running);
        this.showInfo(s.info || {});
        this.prompts(s.prompts || []);
        if (this.onLoad) this.onLoad();
        this.onLoad = null;
      }

      snapshot(s) {
        // A window that ends before the newest rows stays as it is: the stream's snapshot would put the
        // reader's place under rows they have not reached.
        if (this.hasAfter()) {
          this.canBackground = !!s.tool_background;
          this.host.setTitle(s.title);
          this.setRunning(s.running);
          this.host.activity.running(s.running);
          this.showInfo(s.info || {});
          return;
        }
        const fresh = this.loaded && this.log.children.length ? this.newHandoffs(s) : [];
        if (fresh.length || (this.loaded && this.log.children.length && this.compactionNew && Date.now() - this.compactionNew < compactionWait)) {
          this.continueAfterCompaction(s, fresh);
          return;
        }
        this.host.clearAway();
        // A scroll that waits for its frame decides whether the reader is at
        // the end.
        if (this.shown()) this.scroll.sync();
        const kept = window.HubReconcile.anchor(this.log, this.scroll.pinned(), rowPlace(this.log));
        this.host.vreport.note(kept ? "snap:kept" : "snap");
        const carried = window.HubReconcile.carry(this.pending, s);
        this.keep = new Set(carried.filter((c) => c.act === "again").flatMap((c) => (c.p.atts || []).map((a) => a.url)));
        this.reset();
        this.keep = null;
        this.loaded = true;
        // The reader's place comes back however the drawing ends: a step
        // that throws must not leave the log emptied at its top, where the
        // next scroll event reads as the reader going there (Firefox, a
        // parked chat's fresh snapshot: the reader thrown into older rows).
        try {
          this.canBackground = !!s.tool_background;
          this.host.setTitle(s.title);
          this.setRunning(s.running);
          this.host.activity.running(s.running);
          this.showInfo(s.info || {});
          // Stored tool rows carry no arguments; the assistant message that made the call has them.
          this.calls = new Map();
          this.filling = true;
          this.host.mark("rows");
          const msgs = s.messages || [];
          const cut = olderCut(msgs, msgs.length, firstRows, firstChars);
          if (msgs.some(m => m.role === "assistant" && !Number.isInteger(m.row_id))) this.unkeyedTail = msgs.slice(cut);
          this.older = msgs.slice(0, cut);
          this.markEarlier(msgs[0]);
          // A split snapshot sends its older rows next (snapshot.older).
          this.olderWait = Number.isInteger(s.older) && s.older > 0;
          this.afterOlder = undefined;
          try {
            for (let i = cut; i < msgs.length; i++) this.row(msgs[i]);
          } finally {
            this.filling = false;
            this.at = 0;
          }
          this.host.mark("rows-end");
          this.turn = null;
          const users = this.log.querySelectorAll(".msg.user");
          this.groupTools(s.running && users.length ? users[users.length - 1] : null);
          this.host.mark("grouped");
          this.agentWaiting = new Map();
          const mine = new Map();
          for (const c of carried) if (c.act === "adopt") mine.set(c.at, c.p);
          const read = window.HubReconcile.readSteers(s);
          const stored = window.HubReconcile.storedIds(s);
          (s.pending || []).forEach((p, i) => {
            if (p.status !== "lost" && stored.has(window.HubReconcile.idOf(p))) return;
            if (p.command) this.commandItem(p);
            else if (p.status === "lost") this.lost(p.id, p.text);
            else if (p.status === "steering") {
              // Hermes also hands a background result or another agent's message to the running turn; the
              // sender named in the input ID decides if it is the user's bubble or a card.
              const v = window.HubOrigin.classify(p);
              // A steer the turn read shows in its row, where the turn read it.
              if (p.read || read(v.text != null ? v.text : p.text, window.HubReconcile.idOf(p))) return;
              if (this.originCard(v, p.text, "steering", [window.HubReconcile.idOf(p), p.id])) return;
              const bubble = this.userText(v.text, true);
              this.afterCards(v, "steering", [window.HubReconcile.idOf(p), p.id]);
              const x = this.pending.find((y) => y.bubble === bubble);
              if (!x) return;
              x.id = window.HubReconcile.idOf(p);
              x.adm = p.id;
              this.adopt(x, mine.get(i));
              this.steered(x);
            } else if (!this.originCard(window.HubOrigin.classify(p), p.text, true, [window.HubReconcile.idOf(p), p.id])) {
              const bubble = this.userText(window.HubOrigin.classify(p).text, true);
              this.afterCards(window.HubOrigin.classify(p), true, [window.HubReconcile.idOf(p), p.id]);
              this.queued(bubble, p.id);
              const x = this.pending.find((y) => y.bubble === bubble);
              if (x) {
                x.id = window.HubReconcile.idOf(p);
                x.adm = p.id;
                this.adopt(x, mine.get(i));
              }
            }
          });
          for (const c of carried) {
            if (c.act !== "again") continue;
            // A command the hub holds is drawn from its own record, not as a message.
            if (c.p.command) { this.commandItem({ id: c.p.id, text: c.p.text, running: !!c.p.running }); continue; }
            const bubble = this.userText(c.p.text, true, c.p.atts);
            const x = this.pending.find((y) => y.bubble === bubble);
            if (!x) continue;
            this.adopt(x, c.p);
            x.id = c.p.id;
            x.adm = c.p.adm;
            // A steer the hub handed to the turn that still runs reads as
            // sent to it, not as a message still sending.
            if (c.p.steered && s.running) this.steered(x);
          }
          // The questions subagents asked that are over, which the hub kept.
          for (const q of s.questions || []) this.cards.restore(q);
          for (const p of s.prompts || []) this.approval(p);
          // A command's bubble and its progress or result line are the page's
          // own: the snapshot Hermes sends after the command does not hold them.
          this.placeKept();
          if (this.divKey) this.setDivider(this.divKey);
          this.marker?.check();
        } catch (err) {
          this.filling = false;
          this.host.vreport.note("snap:err");
          setTimeout(() => { throw err; }, 0);
        }
        if (this.olderWait && (kept !== null || this.host.restoring() || this.host.jumpFor(this))) {
          // The place to show may be in the rows still coming: show the end
          // and go to the place when they are here.
          this.afterOlder = kept;
          this.bottom();
          // A reader who was away from the end must not see the log at its end
          // for the moment the older rows take: hide it until they place the
          // reader, and say the page moved the view.
          if (kept !== null) this.holdPlace();
        } else this.placeReader(kept);
        if (this.onLoad) this.onLoad();
        this.onLoad = null;
      }

      // timedAnchors are the nodes that say when they happened: time lines, and rows with no time line
      // after them (a compaction notice, a goal card), which keep the stored row's time.
      timedAnchors() {
        return [...this.log.children].filter((x) => (x.classList.contains("when") && x.dataset.at) ||
          (x.dataset.rowAt && !(x.nextSibling && x.nextSibling.classList && x.nextSibling.classList.contains("when"))));
      }

      anchorAt(x) { return Number(x.dataset.at || x.dataset.rowAt); }

      // placeKept draws the page's own command bubbles and result lines again after a snapshot, each where
      // it was sent: Hermes keeps no row for a command, so the snapshot has none of them, and at the end of
      // the log they would sit below every message that came after, however long ago they were sent. A
      // node goes after the last timed line no later than its send time (the way ask() places a question
      // that is over); one sent after every line shown goes at the end. A bubble and its line keep their
      // order.
      placeKept() {
        let prev = null;
        // A command Hermes stored a row for is drawn from that row: the page's own copy of it (and of its
        // result line, which follows it) is dropped, or the command would show twice.
        const dup = this.storedCopy();
        let dropped = null;
        // The nodes this pass put back: a command sent after them goes below them, not between the
        // anchor line and them, which would reverse commands sent in a quick row.
        const placed = new Set();
        for (const n of this.cmdKeep || []) {
          if (n.isConnected) continue;
          if (dup(n)) { dropped = n.dataset.sentAt; n.remove(); continue; }
          if (dropped !== null && dropped === n.dataset.sentAt) continue;
          const at = Number(n.dataset && n.dataset.sentAt);
          if (!window.HubTimes.valid(at)) {
            this.add(n);
            prev = null;
            continue;
          }
          if (prev && prev.dataset.sentAt === n.dataset.sentAt && prev.parentNode === this.log) {
            this.putNode(n, prev.nextSibling);
            placed.add(n);
            prev = n;
            continue;
          }
          const lines = this.timedAnchors();
          const next = lines.find((x) => this.anchorAt(x) > at);
          if (next) {
            const before = lines.filter((x) => this.anchorAt(x) <= at).pop();
            let ref = before ? before.nextSibling : this.log.firstChild;
            while (ref && placed.has(ref)) ref = ref.nextSibling;
            this.putNode(n, ref);
          } else this.add(n);
          placed.add(n);
          prev = n;
        }
      }

      // storedCopy tells of a command bubble the page drew itself whether the log also draws it from the
      // row Hermes stored for it. The stored row may be hidden (innerText is empty): compare rawText.
      storedCopy() {
        const stored = [...this.log.querySelectorAll(".msg.user.command[data-stored]")];
        return (n) => n.classList.contains("command") && !n.dataset.stored && stored.some((b) => b.rawText.trim() === n.rawText.trim()
          && Math.abs(Number(b.dataset.stored) - Number(n.dataset.sentAt)) < 120000);
      }

      // dropStoredCopies takes away the page's own copy of each command (and its result line, which has
      // the same send time) that the log now also draws from its stored row: older rows a snapshot left
      // out at first (showOlder) can hold that row, after placeKept put the page's copy back.
      dropStoredCopies() {
        const dup = this.storedCopy();
        const gone = new Set();
        for (const n of this.cmdKeep || []) {
          if (!n.isConnected || !dup(n)) continue;
          for (const m of this.cmdKeep) if (m.dataset.sentAt === n.dataset.sentAt) gone.add(m);
        }
        if (!gone.size) return;
        for (const n of gone) n.remove();
        this.cmdKeep = this.cmdKeep.filter((n) => !gone.has(n));
      }

      // holdPlace hides the log while the page shows its end for the older
      // rows to come; releasePlace shows it again (at the latest after 2.5 s,
      // should the rows never come).
      holdPlace() {
        this.host.vreport.excuse(3000, "restore");
        this.log.classList.add("placing");
        clearTimeout(this.placeTimer);
        this.placeTimer = setTimeout(() => this.releasePlace(), 2500);
      }

      releasePlace() {
        clearTimeout(this.placeTimer);
        this.log.classList.remove("placing");
      }

      // placeReader puts the reader where the snapshot found them (kept), at the
      // message a search opened, or where a reload left them; else at the end.
      placeReader(kept) {
        this.releasePlace();
        if (kept !== null || this.host.restoring()) this.showOlder(() => true);
        if (window.HubReconcile.restore(this.log, kept, (p) => rowTop(this.log, p.row))) {
          // Back to where the reader was before the snapshot.
          this.host.vreport.excuse(1500, "restore");
          this.scroll.look();
        } else this.bottom();
        this.jumpTo();
        this.topUp();
        if (this.shown()) this.host.restoreView(this);
        if (this.shown()) this.scroll.drawn();
      }

      // olderRows takes the rows a split snapshot sent after its newest ones.
      olderRows(p) {
        if (!this.olderWait) return;
        this.olderWait = false;
        const idle = !this.older.length;
        this.older = (p.messages || []).concat(this.older);
        this.markEarlier((p.messages || [])[0]);
        if (this.afterOlder !== undefined) {
          const kept = this.afterOlder;
          this.afterOlder = undefined;
          this.placeReader(kept);
        } else if (idle) this.topUp();
      }

      // showOlder renders older history that the snapshot left out above
      // what the log shows, newest first, about olderRows rows in whole
      // turns at a time, until more says stop or the history is done. The
      // rows render apart from the live turn. The parts go in one box at the
      // top of the log, each in a box of its own that the browser skips while
      // it is out of view (content-visibility): the log is a flex column, and
      // Firefox lays out every message in it again on any change, and Chrome
      // all its children when one goes in at the top. A reader who is not at
      // the end keeps the same messages in view.
      showOlder(more, rows, chars) {
        if (!this.older.length) return;
        this.host.vreport.note(more ? "older+" : "older");
        // Judge a scroll that waits for its frame before the rows go in.
        // Judged after, the reader's place is taken in the rows just put above
        // them, and the log stays where those rows pushed it: a wheel or a
        // swipe up from the newest message threw the reader thousands of
        // pixels into older messages.
        if (this.shown()) this.scroll.sync();
        const frag = document.createDocumentFragment();
        const turn = this.turn;
        this.filling = true;
        try {
          do {
            const cut = olderCut(this.older, this.older.length, rows || olderRows, chars || olderChars);
            const part = this.older.slice(cut);
            this.older.length = cut;
            const chunk = el("div", "part");
            chunk.olderMsgs = part;
            chunk.style.containIntrinsicSize = "auto " + partHeight(part) + "px";
            this.sink = chunk;
            this.turn = null;
            for (const m of part) this.row(m);
            this.groupTools(null, chunk);
            frag.prepend(chunk);
          } while (this.older.length && more && more(frag));
        } finally {
          this.sink = null;
          this.filling = false;
          this.turn = turn;
          this.at = 0;
        }
        const log = this.log;
        if (!this.olderBox || this.olderBox.parentNode !== log) {
          this.olderBox = el("div", "older");
          log.insertBefore(this.olderBox, log.firstChild);
        }
        this.olderBox.insertBefore(frag, this.olderBox.firstChild);
        this.dropStoredCopies();
        this.marker?.check();
        if (this.divKey && !log.querySelector(".new")) this.setDivider(this.divKey);
        this.scroll.sync();
        if (this.shown()) this.host.decorate();
      }

      // markEarlier notes that the chat has rows before its first: Hermes
      // leaves the oldest ones out of a snapshot that would be too big and
      // flags its first row. They come from the hub a page at a time
      // (fetchEarlier), into the same timeline.
      markEarlier(first) {
        if (this.ref.subagent || !first || first.archived_truncated !== true) return;
        const before = Number.isInteger(first.row_id) ? first.row_id : first._row_id;
        if (Number.isInteger(before)) this.earlier = { before, cursor: "", busy: false, done: false };
      }

      // hasEarlier is whether rows before the ones the log holds are still
      // to be fetched.
      hasEarlier() { return !!this.earlier && !this.earlier.done; }

      // fetchEarlier reads the next page of rows before the oldest one,
      // when the reader is within earlierScreens screens of the top and
      // nothing older waits to render.
      async fetchEarlier() {
        const e = this.earlier;
        if (!e || e.done || e.busy || this.older.length || !this.shown() || this.log.hidden) return;
        if (this.log.scrollTop > earlierScreens * this.log.clientHeight) return;
        e.busy = true;
        const gen = this.olderGen;
        try {
          if (e.win) {
            const r = await api("GET", this.historyUrl("before=" + encodeURIComponent(this.win.first) + "&limit=" + pageRows));
            if (gen !== this.olderGen) return;
            e.done = !r || !r.has_before || !(r.rows && r.rows.length);
            if (r && r.rows && r.rows.length) {
              this.older = r.rows;
              this.win.first = r.rows[0].key;
            }
          } else {
            const r = await api("GET", this.base + "/earlier?before=" + e.before + (e.cursor ? "&cursor=" + encodeURIComponent(e.cursor) : ""));
            if (gen !== this.olderGen) return;
            e.cursor = r.cursor || "";
            e.done = !r.more;
            if (r.rows && r.rows.length) this.older = r.rows;
          }
        } catch (err) {
          // A page that did not come is tried again at the next scroll.
          if (gen === this.olderGen) this.host.vreport.note("earlier:err");
          return;
        } finally {
          if (gen === this.olderGen) e.busy = false;
        }
        this.topUp();
      }

      // topUp keeps older rows ready above the reader. Rows render in small
      // batches in idle time while the reader is within olderIdle screens
      // of the top of what the log shows; only a reader within a screen of
      // it gets a batch at once, in the next frame. History renders ahead of
      // the reader, not all of it: a long chat kept tens of thousands of
      // nodes in the page, and each change laid them out and styled them.
      topUp() {
        if (!this.older.length) { this.fetchEarlier(); return; }
        const log = this.log;
        if (log.scrollTop <= log.clientHeight) this.upNow();
        else this.upIdle();
      }

      upNow() {
        if (this.toppingUp) return;
        this.toppingUp = true;
        const gen = this.olderGen;
        requestAnimationFrame(() => {
          this.toppingUp = false;
          if (!this.shown() || gen !== this.olderGen || !this.older.length || this.log.hidden) return;
          if (this.log.scrollTop > this.log.clientHeight) { this.upIdle(); return; }
          this.showOlder(null, olderBatch, olderBatchChars);
          this.topUp();
        });
      }

      upIdle() {
        if (this.idling) return;
        this.idling = true;
        const gen = this.olderGen;
        const run = (dl) => {
          this.idling = false;
          if (!this.shown() || gen !== this.olderGen || !this.older.length || this.log.hidden) return;
          if (this.log.scrollTop > olderIdle * this.log.clientHeight) return;
          // Not under a finger (also before its first move) or a wheel: rows put above a log that the
          // reader moves are not made up for until the gesture ends.
          if (this.scroll.hearing() || this.scroll.held()) { setTimeout(() => this.upIdle(), 200); return; }
          // A frame is due: the next idle time.
          if (dl && !dl.didTimeout && dl.timeRemaining() < 6) { this.upIdle(); return; }
          this.showOlder(null, olderBatch, olderBatchChars);
          this.topUp();
        };
        if (typeof requestIdleCallback === "function") requestIdleCallback(run, { timeout: 300 });
        else setTimeout(run, 30);
      }

      // fillOlder renders the rest of the history in the background, a few
      // turns at a time: for a search of the page (Ctrl+F), which finds only
      // what the page holds.
      fillOlder() {
        const gen = this.olderGen;
        const step = () => {
          if (!this.shown() || gen !== this.olderGen || !this.older.length) return;
          this.showOlder();
          if (this.older.length) later(step);
          else this.host.mark("filled");
        };
        later(step);
      }

      // jumpTo scrolls to the message a search result opened the chat at.
      jumpTo() {
        const j = this.host.takeJump(this);
        if (!j) return;
        const sel = Number.isInteger(j.row) ? '[data-row="' + j.row + '"]' : "";
        if (sel && !this.log.querySelector(sel)) this.showOlder((frag) => !frag.querySelector(sel));
        const n = sel ? this.log.querySelector(sel) : null;
        if (!n) { this.jumpToAsync(j); return; }
        this.landOn(n);
      }

      event(kind, p, at) {
        p = p || {};
        this.at = window.HubTimes.valid(at) ? at : 0;
        this.dispatch(kind, p);
        this.at = 0;
        this.host.activity.event(kind, p);
      }

      // Live bubbles have no durable ID. Earlier replies can still be in
      // their dwell when a turn ends. Match every unread reply in order
      // against the completed tail; never search for text across a gap.
      async completedReply() {
        const nodes = Array.from(this.log.querySelectorAll(".msg.assistant"));
        const node = nodes.at(-1);
        const mark = await this.marker.refresh(node && !node.dataset.row ? "tail" : "");
        if (!mark?.next_key || !node || node.dataset.row || !this.shown() || !this.log.contains(node)) return;
        try {
          const page = mark.window?.key === mark.next_key ? mark.window :
            await api("GET", this.historyUrl("around=" + encodeURIComponent(mark.next_key) + "&before=0&after=" + pageRows));
          if (!page?.found || page.has_after || page.rows[0]?.key !== mark.next_key || !this.shown()) return;
          const replies = page.rows.filter(r => r.role === "assistant" && r.text);
          if (replies.length > nodes.length || replies.at(-1) !== page.rows.at(-1)) return;
          const tail = nodes.slice(-replies.length);
          for (const [i, row] of replies.entries()) {
            const n = tail[i];
            if (!this.log.contains(n) || n.raw !== row.text || !row.key ||
                (n.dataset.row && n.dataset.row !== String(row.row_id)) ||
                (n.dataset.key && n.dataset.key !== row.key)) return;
          }
          replies.forEach((row, i) => {
            tail[i].dataset.key = row.key;
            tail[i].dataset.row = row.row_id;
          });
          this.marker.check();
        } catch (_) { /* Never mark an unverified bubble read. */ }
      }

      dispatch(kind, p) {
        // The rows below a window are not drawn: they come with the page that reaches them.
        if (this.hasAfter() && windowSkips.has(kind)) {
          if (kind === "message.complete") { this.setRunning(false); this.host.replied(this); }
          return;
        }
        switch (kind) {
          case "snapshot": this.snapshot(p); break;
          case "snapshot.older": this.olderRows(p); break;
          case "backend.status": this.host.backendStatus(!!p.connected); break;
          case "message.start":
            // A message handed to the running turn can arrive while a reply
            // streams. The reply goes on after it, so a reply that is inside
            // an open fence stays one text: cut in two, its page block would
            // lose its opening fence and show as raw text.
            if (!(this.turn && this.turn.text && window.HubPageBlocks.open(this.turn.raw))) this.turn = null;
            this.setRunning(true);
            this.started(p.text, p.note, p.submission_id, p.admission_id, p);
            break;
          case "message.complete": {
            // The end of a message handed to the running turn, not of a turn.
            if (p.outcome && !p.status && p.admission_id) { this.transferEnded(p); break; }
            this.turnEnd(p);
            this.clearCmdLines();
            if (p.usage) this.showInfo({ usage: p.usage });
            this.host.replied(this);
            this.queueCompletedRead();
            this.setRunning(false);
            this.host.turnDone(this);
            break;
          }
          // A warning (level "warn", set by Hermes) goes to the page's top
          // bar, where the next status word does not erase it; a status
          // with no level is progress and stays in the status line.
          case "status.update":
            if (p.level === "warn" && p.text) { if (this.shown()) this.host.banner(p.text, true, "warn"); } else this.draw(kind, p);
            break;
          case "input.read": this.inputRead(p); break;
          case "session.info": this.showInfo(p); break;
          case "session.usage": this.showInfo({ usage: p.usage }); break;
          case "session.updated":
            if (typeof p.title === "string") this.host.setTitle(p.title);
            if (p.operation === "model" && p.model) this.showInfo({ model: p.model, provider: p.provider });
            this.pickEvent(p);
            if (p.operation === "delete") this.deleted();
            break;
          case "session.deleted": this.deleted(); break;
          case "input.held": this.heldEvent(p); break;
          case "input.sent": this.sentEvent(p); break;
          case "input.not_sent": this.notSentEvent(p); break;
          case "command.queued": this.commandQueued(p); break;
          case "command.started": this.commandStarted(p); break;
          case "command.done": this.commandDone(p); break;
          case "command.cancelled": this.commandGone(p.id); break;
          case "approval.request": case "clarify.request": this.approval(p); if (kind === "approval.request") this.waitingNotes(p, true); break;
          case "approval.settled": case "clarify.settled": this.cards.settled(p.prompt_id, p); this.waitingNotes(p, false); break;
          case "approval.outcome": this.cards.outcome(p.prompt_id, outcomeText(p)); break;
          case "approval.cancelled": this.cards.cancelled(p.request_ids); this.waitingNotes(p, false); break;
          case "prompt.lost": this.cards.lost(p.prompt_ids); this.waitingNotes(p, false); break;
          case "claude.signin": this.add(this.host.signin(this.backend, p)); break;
          case "subagent.step": this.step(p); break;
          case "subagent.state": this.stepState(p); break;
          case "subagent.reset": this.reset(); this.stepsDone(); this.host.wasReset(this); break;
          default: this.draw(kind, p); break;
        }
      }

      // A subagent's steps come on its own stream (subagentTransport):
      // subagent.step for each step, subagent.state for whether it runs, and
      // subagent.reset when the hub read its transcript again. A step is a
      // transcript row, drawn as the chat draws its stored rows; a call with
      // no result yet is a running card, as a live call is in the chat; the
      // calls a tool_call wraps are drawn as the chat draws them live. The
      // task, its context and the closing card are the host's (brief, end).
      steps() {
        if (!this.st) this.st = { open: new Map(), wrapped: new Set(), steers: [], rows: [], tools: [], any: false, ended: false, info: null, endNode: null };
        return this.st;
      }

      stepsDone() {
        const s = this.st;
        this.st = null;
        if (s) {
          this.steps().ended = s.ended;
          this.steps().info = s.info;
        }
        this.drawEnd();
      }

      step(e) {
        const s = this.steps();
        if (s.endNode) s.endNode.remove();
        s.any = true;
        this.at = stepMs(e.ts);
        switch (e.type) {
          case "goal": case "context": this.host.brief(this, e); break;
          case "row": this.stepRow(e); break;
          case "compaction": this.compacted(); break;
          case "steer": this.stepSteer(e); break;
        }
        this.at = 0;
        for (const [id, c] of s.open) {
          if (this.tools.has(id)) continue;
          this.at = c.at;
          this.draw("tool.start", { tool_id: id, name: c.name, args: c.args });
        }
        this.at = 0;
        if (s.endNode) this.log.append(s.endNode);
        this.foldSteps();
        this.drawSteers();
        this.host.stepped(this, e);
      }

      stepRow(e) {
        const r = e.row;
        const s = this.steps();
        if (r.role === "user") { this.stepUser(e); return; }
        if (r.role === "tool") {
          s.tools.push({ seq: e.seq, at: stepMs(e.ts) });
          if (r.tool_call_id) s.open.delete(r.tool_call_id);
          if (s.wrapped.has(r.tool_call_id)) {
            const oc = window.HubChatView.toolOutcome(r.display_metadata);
            this.draw("tool.complete", { tool_id: r.tool_call_id, name: r.name, args: null, result: r.content, is_error: oc.is_error === true, one: true,
              duration_s: typeof oc.duration_ms === "number" ? oc.duration_ms / 1000 : undefined, size: r.result_size,
              seen_images: window.HubChatView.seenOf(r.display_metadata) });
            return;
          }
          this.row(Object.assign({ row_id: e.seq }, r));
          return;
        }
        this.row(r);
        for (const c of r.tool_calls || []) {
          const fn = c.function || {};
          let args = fn.arguments;
          try { args = JSON.parse(args); } catch (_) { args = {}; }
          if (window.HubToolCard.wrapped(fn.name, args)) {
            s.wrapped.add(c.id);
            this.draw("tool.start", { tool_id: c.id, name: fn.name, args });
          } else {
            s.open.set(c.id, { name: fn.name, args, at: this.at });
          }
        }
      }

      // stepUser draws a stored user row as the chat draws it. A steer row
      // whose lines the panel already shows as the user's bubbles keeps
      // only the rest.
      stepUser(e) {
        const s = this.steps();
        let text = e.row.text || "";
        const lines = steerLines(text);
        if (lines) {
          let body = "\n" + lines.join("\n") + "\n";
          for (const x of s.steers) {
            if (x.used || !x.text) continue;
            const at = body.indexOf("\n" + x.text + "\n");
            if (at < 0) continue;
            x.used = true;
            body = body.slice(0, at) + body.slice(at + x.text.length + 1);
          }
          const left = body.split("\n").map((l) => l.trim()).filter(Boolean).join("\n");
          if (!left) return;
          if (left !== lines.filter(Boolean).join("\n")) text = left;
        }
        const before = this.log.lastElementChild;
        this.row(Object.assign({}, e.row, { text, display_kind: lines && text !== e.row.text ? "steer" : e.row.display_kind }));
        const nodes = [];
        for (let n = before ? before.nextElementSibling : this.log.firstElementChild; n; n = n.nextElementSibling) nodes.push(n);
        if (lines) s.rows.push({ text: lines.filter(Boolean).join("\n"), nodes, used: false });
      }

      // stepSteer is the hub's word that the user sent the subagent a
      // message: the bubble the panel drew when it sent it, or one of its
      // own. A stored steer row that came first with the same words goes.
      stepSteer(e) {
        const s = this.steps();
        const text = String(e.text || "").trim();
        const row = s.rows.find((r) => !r.used && r.text === text);
        if (row) {
          row.used = true;
          for (const n of row.nodes) n.remove();
        }
        let p = this.pending.find((x) => x.steer && !x.e && sameText(String(x.text).trim(), text));
        if (!p) {
          const bubble = this.userText(e.text || "", true);
          p = this.pending.find((x) => x.bubble === bubble);
          p.steer = true;
        }
        p.e = e;
        s.steers.push({ e, p, text, used: !!row });
      }

      // steerState says what became of a message to the subagent. Hermes
      // hands it over with the subagent's next tool result, so a result
      // after it means the subagent read it.
      steerState(e) {
        const s = this.steps();
        const at = stepMs(e.ts);
        if (s.tools.some((x) => (x.at ? x.at >= at : x.seq > e.seq))) return "read";
        return s.ended ? "missed" : "waits";
      }

      drawSteers() {
        const s = this.steps();
        for (const p of this.pending) {
          if (!p.steer) continue;
          const state = p.e ? this.steerState(p.e) : s.ended ? "missed" : "waits";
          p.bubble.classList.toggle("pending", state === "waits");
          const line = el("div", "queued");
          line.append(window.HubTimes.stamp(el("span", "ts"), (p.e && stepMs(p.e.ts)) || p.at || Date.now()), " · " + steerWords[state]);
          this.label(p, line);
        }
      }

      // foldSteps folds the finished calls into the chat's groups, as the
      // chat does at the end of a turn; while the subagent runs, its newest
      // calls stay cards, as in a chat's running turn.
      foldSteps() {
        let keep = null;
        if (!this.steps().ended) {
          for (let n = this.lastNode(); n && n.classList.contains("tool"); n = n.previousElementSibling) keep = n;
        }
        this.groupTools(keep);
      }

      // stepState takes the subagent's state from its stream.
      stepState(p) {
        this.setRunning(!!p.running);
        this.host.stated(this, p);
      }

      // ended says the subagent ended (info: what its Activity row knows, for
      // the closing card) or runs (null).
      ended(info) {
        const s = this.steps();
        if (!!info === s.ended && JSON.stringify(info || null) === JSON.stringify(s.info || null)) return;
        s.ended = !!info;
        s.info = info;
        this.drawEnd();
        this.foldSteps();
        this.drawSteers();
      }

      drawEnd() {
        const s = this.steps();
        if (s.endNode) s.endNode.remove();
        s.endNode = s.ended && s.info ? this.host.end(this, s.info) : null;
        if (!s.endNode) return;
        this.add(s.endNode);
      }

      // listen opens the chat's event stream (transport.stream) and draws
      // what it brings. fp names the transcript this page shows, while nothing
      // has changed it since the snapshot: a reconnect to a replica that
      // cannot resume from the event id then gets "snapshot.same" instead of
      // the whole chat. A chat that still shows messages of its own as sending
      // asks for the whole chat: the hub's word decides which of them still are.
      listen() {
        const H = this.host;
        let first = true;
        let fp = this.fp || "";
        let parked = this.parked && !this.win && !this.pending.length && !this.olderWait ? this.lastDrawnId : "";
        const s = this.transport.stream({
          message: (m) => {
            if (first) H.mark("event");
            let e;
            try { e = JSON.parse(m.data); } catch (_) { return; }
            if (e.kind === "hub.reconnect") { H.vreport.reconnected(); s.moving(); return; }
            // The hub's copy of a chat it is still fetching: a page that shows
            // the chat already would swap it for an older one.
            // Its prompts are current, though: the fresh copy may never come.
            if (e.provisional && this.loaded) { this.prompts((e.data && e.data.prompts) || []); return; }
            parked = "";
            if (e.kind === "snapshot.same") {
              this.lastDrawnId = m.lastEventId;
              return;
            }
            if (e.kind === "sessions.changed") { H.listChanged(); return; }
            if (e.kind === "activity.state") { if (H.activity && H.activity.pushed) H.activity.pushed(this, e.data); return; }
            if (e.kind === "sessions.list") { if (H.listPushed) H.listPushed(e.data); else H.listChanged(); return; }
            if (e.kind === "snapshot") fp = e.fp || "";
            else if (e.kind !== "snapshot.older" && e.kind !== "backend.status") fp = "";
            this.fp = fp;
            if (first) H.mark("parsed");
            (this.kinds = this.kinds || []).push(Math.round(Date.now() - this.openedAt) + ":" + e.kind + (e.provisional ? "*" : ""));
            if (this.kinds.length > 40) this.kinds.shift();
            this.lastDrawnId = "";
            this.event(e.kind, e.data, e.at);
            if (!e.provisional) this.lastDrawnId = m.lastEventId;
            if (e.kind === "snapshot" && this.shown()) H.painted();
            if (first) {
              first = false;
              H.mark("handled");
              requestAnimationFrame(() => setTimeout(() => H.mark("painted"), 0));
            }
          },
          lost: () => H.streamLost(),
          back: () => H.streamBack(),
          healthy: () => { H.streamHealthy(); this.checkPending(); },
          failed: () => H.streamFailed(),
        // The quiet note waits 10 s, the grace of netgate.js, so a short drop shows nothing.
        }, { showAfter: 10000, query: () => [
          parked ? "parked=" + encodeURIComponent(parked) : "",
          fp && !this.pending.length ? "fp=" + encodeURIComponent(fp) : "",
        ].filter(Boolean).join("&") });
        this.attachScroll();
        const seeking = this.host.jumpFor(this) || this.host.restoring();
        if (!seeking) this.markerStart(!this.returningToTail);
        this.returningToTail = false;
        const onScroll = () => {
          if (!this.win || !this.shown() || !this.scroll.hearing()) return;
          const l = this.log;
          if (l.scrollHeight - l.scrollTop <= l.clientHeight * 3) this.fetchLater();
          if (this.ref.subagent && this.hasEarlier()) this.topUp();
        };
        this.log.addEventListener("scroll", onScroll, { passive: true });
        // At a page edge another wheel turn may not emit a scroll event.
        const onWheel = e => { if (e.deltaY > 0) onScroll(); };
        this.log.addEventListener("wheel", onWheel, { passive: true });
        const tick = setInterval(() => { if (this.shown()) this.checkPending(); }, pendingCheck);
        return { moving: () => s.moving(), close: () => {
          this.log.removeEventListener("scroll", onScroll);
          this.log.removeEventListener("wheel", onWheel);
          this.markerStop();
          clearInterval(tick);
          s.close();
        } };
      }

      // checkPending asks the hub which inputs it still queues. A message
      // the page shows as waiting that the hub accepted and no longer queues
      // has started, or the turn read it, while the page did not see it: a
      // fresh snapshot settles it as a fresh load would show it. One that a
      // fresh snapshot shows as waiting again is no longer marked waiting.
      async checkPending() {
        const now = Date.now();
        const old = this.pending.filter((p) => p.id && !p.command && !p.inflight && !p.held && !p.retrying && now - (p.at || now) >= pendingAge);
        if (!old.length || this.checking || !this.loaded || this.dead || !this.transport.inputs) return;
        this.checking = true;
        try {
          const r = await this.transport.inputs();
          const known = new Set();
          for (const x of (r && r.pending) || []) {
            if (x.id) known.add(x.id);
            if (x.submission_id) known.add(x.submission_id);
          }
          const gone = old.filter((p) => this.pending.includes(p) && !known.has(p.id) && !(p.adm && known.has(p.adm)));
          if (!gone.length) return;
          this.resynced = this.resynced || new Set();
          const again = gone.filter((p) => this.resynced.has(p.id));
          for (const p of again) {
            this.pending = this.pending.filter((x) => x !== p);
            p.bubble.classList.remove("pending");
            if (p.label) p.label.remove();
            p.label = null;
          }
          const fresh = gone.filter((p) => !this.resynced.has(p.id));
          if (!fresh.length) return;
          for (const p of fresh) this.resynced.add(p.id);
          this.host.vreport.note("pending:resync");
          this.host.restream(this);
        } catch (_) {
          // The next check asks again.
        } finally {
          this.checking = false;
        }
      }

      // stop stops the running turn (a subagent: the subagent). The messages
      // the user sent that the model has not read come back into the
      // message box, in the order they were sent, after what it holds: a
      // queued one is withdrawn from the queue first, a steer is withdrawn
      // by the stop (the hub settles it cancelled). One the model read
      // stays where it is.
      async stop() {
        const H = this.host;
        const open = this.pending.filter((p) => !p.inflight && !p.held && !p.now && (p.steered || p.qid || p.steer));
        const back = new Map(open.map((p) => [p, "wait"]));
        let done = null;
        const settled = new Promise((r) => { done = r; });
        const check = () => { if ([...back.values()].every((v) => v !== "wait")) done(); };
        this.recall = { back, check };
        await Promise.all(open.filter((p) => p.qid && !p.steered && !p.steer).map(async (p) => {
          try {
            await api("POST", this.base + "/inputs/" + encodeURIComponent(p.qid) + "/cancel");
            back.set(p, "back");
          } catch (_) {
            // It started already: it stays as the turn's message.
            back.set(p, "kept");
          }
        }));
        let stopped = null;
        try {
          stopped = await this.transport.stop();
        } catch (e) {
          this.recall = null;
          // Activity says it for a subagent.
          if (this.ref.subagent) throw e;
          H.banner("Could not stop: " + e.message, true);
          return;
        }
        // The hub lists every input the Stop took back, from any client:
        // one the page shows is matched to its bubble (a message that waited
        // on a steer, or past the wait, is back all the same), the others
        // are added after them.
        const left = Array.isArray(stopped && stopped.withdrawn) ? stopped.withdrawn.slice() : [];
        const claim = (p) => {
          const i = left.findIndex((w) => (w.id && w.id === p.qid) || (w.submission_id && w.submission_id === p.id));
          if (i < 0) return false;
          left.splice(i, 1);
          return true;
        };
        // A subagent that stopped reads nothing more: what waits comes back.
        for (const p of open) if (p.steer && back.get(p) === "wait") back.set(p, p.e && this.steerState(p.e) === "read" ? "kept" : "back");
        const claimed = new Set();
        for (const p of open) if (claim(p)) {
          claimed.add(p);
          if (back.get(p) !== "back") back.set(p, "back");
        }
        check();
        await Promise.race([settled, new Promise((r) => setTimeout(r, recallWait))]);
        this.recall = null;
        const texts = [];
        // The texts the page took back by its own events with no id the hub
        // list matched: the same words in the list are those, not new ones.
        const own = [];
        const take = (p, listed) => {
          texts.push(String(p.text).trim());
          if (!listed) own.push(String(p.text).trim());
          this.pending = this.pending.filter((x) => x !== p);
          p.bubble.remove();
          if (p.label) p.label.remove();
          if (p.line) p.line.remove();
        };
        for (const p of open) {
          const v = back.get(p);
          if (v === "wait") {
            if (p.steered && this.pending.includes(p)) this.unread(p);
            continue;
          }
          if (v !== "back") continue;
          take(p, claimed.has(p));
        }
        // A message the page shows that is not among those it could take
        // back (still being sent) but the hub took back: back it goes too.
        for (const p of this.pending.slice()) if (!open.includes(p) && !p.command && claim(p)) take(p, true);
        // What is left was sent elsewhere, or is not on this page: a tab, a
        // device, Telegram, or a page that was reloaded. Each text comes back
        // once, after what the page returned; one the box already holds from
        // this Stop is not added again.
        for (const w of left) {
          const text = String(w.text || "").trim();
          if (!text) continue;
          const i = own.indexOf(text);
          if (i >= 0) {
            own.splice(i, 1);
            continue;
          }
          texts.push(text);
        }
        if (texts.length) H.recall(texts.join("\n\n"));
      }

      // commandItem draws a slash command the hub holds for the end of the
      // turn (or runs now) from its record: the received bubble and a line
      // that says what it waits for. It is a pending input, so Stop takes it
      // back into the message box as it does a queued message. One that is
      // drawn already stays as it is.
      commandItem(p) {
        this.sendingCommands?.get(p.id)?.(p.id);
        const known = this.pending.find((x) => x.command && x.id === p.id);
        if (known) {
          if (p.running) this.commandStarted(p);
          return known;
        }
        const cmd = window.HubCmd.parse(p.text);
        if (!cmd) return null;
        const bubble = this.userText(p.text, true);
        bubble.classList.remove("pending");
        bubble.classList.add("command");
        const line = this.add(el("div", "status cmdline", window.HubCmd.waiting(cmd)));
        return this.commandAdopt(p.id, p.text, cmd, bubble, line, !!p.running);
      }

      // commandAdopt makes the bubble and line of a command a pending input.
      commandAdopt(id, text, cmd, bubble, line, running) {
        let x = this.pending.find((y) => y.bubble === bubble);
        if (!x) {
          x = { bubble, label: null, text, at: Date.now() };
          this.pending.push(x);
        }
        x.id = id;
        x.qid = id;
        x.admitted = true;
        x.command = true;
        x.cmd = cmd;
        x.line = line;
        if (running) this.commandStarted({ id });
        return x;
      }

      // commandDeferred takes the answer "deferred" to a command this page
      // sent: the hub holds it. If a snapshot or an event drew it already,
      // this page's own copy goes.
      commandDeferred(id, text, cmd, bubble, line) {
        const known = this.pending.find((x) => x.command && x.id === id);
        if (known) {
          bubble.remove();
          line.remove();
          return;
        }
        line.textContent = window.HubCmd.waiting(cmd);
        this.commandAdopt(id, text, cmd, bubble, line, false);
      }

      // commandQueued handles command.queued: another device sent it, or a
      // snapshot did not have it yet. A command this page is sending waits
      // for its own answer.
      commandQueued(d) {
        if (!d || !d.id) return;
        const known = this.pending.find((x) => x.command && x.id === d.id);
        if (known) {
          // It ran and went back to the queue: it waits for the next end of a turn.
          if (known.tick) {
            clearInterval(known.tick);
            known.tick = 0;
            known.line.textContent = window.HubCmd.waiting(known.cmd);
          }
          return;
        }
        if (this.sentCmds && this.sentCmds.has(d.id)) return;
        this.commandItem({ id: d.id, text: d.text || "" });
      }

      commandStarted(d) {
        const x = this.pending.find((y) => y.command && y.id === d.id) || this.commandItem({ id: d.id, text: d.text || "" });
        if (!x || x.tick) return;
        x.t0 = Date.now();
        const paint = () => { if (x.line) x.line.textContent = window.HubCmd.running(x.cmd, Date.now() - x.t0); };
        paint();
        x.tick = setInterval(paint, 1000);
      }

      // commandDone shows the result of a command the hub ran when the turn
      // ended. The compaction itself is the card Hermes' transcript has.
      commandDone(d) {
        this.sendingCommands?.get(d.id)?.(d.id);
        const x = this.pending.find((y) => y.command && y.id === d.id);
        if (!x) return;
        clearInterval(x.tick);
        this.pending = this.pending.filter((y) => y !== x);
        x.line.className = "msg result";
        x.line.textContent = window.HubCmd.result(x.cmd, d.message);
        this.cmdKeep = (this.cmdKeep || []).concat([x.bubble, x.line]).slice(-10);
        this.bottom();
      }

      // commandGone drops a command that was taken back.
      commandGone(id) {
        this.sendingCommands?.get(id)?.(id);
        const x = this.pending.find((y) => y.command && y.id === id);
        if (!x) return;
        clearInterval(x.tick);
        this.pending = this.pending.filter((y) => y !== x);
        x.bubble.remove();
        if (x.line) x.line.remove();
      }

      // recalled settles a message the user's Stop waits for: true when
      // the stop takes care of it.
      recalled(p, outcome) {
        const r = this.recall;
        if (!r || !r.back.has(p)) return false;
        r.back.set(p, outcome === "steered" ? "kept" : "back");
        if (outcome === "steered") {
          this.pending = this.pending.filter((x) => x !== p);
          p.bubble.classList.remove("pending");
          if (p.label) p.label.remove();
        }
        r.check();
        return true;
      }

      // resend sends a message that was not sent again, as a new message.
      resend(text, p, box) {
        if (!this.shown()) return;
        box.remove();
        if (p) {
          p.bubble.remove();
          this.failed = this.failed.filter((x) => x !== p);
          if (p.files && p.files.length) this.host.attach(p.files);
        }
        this.host.resend(text);
      }

      // deliver sends text to chat as the user's message, as the message box
      // does, so it steers a running turn or queues. A page's text (page set)
      // leaves the message box and its files alone and throws when it fails.
      async deliver(text, files, extra, page) {
        const chat = this;
        const H = this.host;
        let steer = !!chat.running;
        const cmd = !page && this.transport.commands !== false ? window.HubCmd.parse(text) : null;
        const cid = window.HubSend.newID();
        if (cmd) (chat.sentCmds = chat.sentCmds || new Set()).add(cid);
        const shown = files.map((a) => ({ name: a.file.name || "attachment", image: a.image,
          url: a.url ? URL.createObjectURL(a.file) : "", pdf: a.pdf, pages: a.pages }));
        const bubble = chat.userText(text, true, files.length ? shown : undefined);
        const mine = chat.pending.find((x) => x.bubble === bubble);
        if (mine) {
          mine.files = files.map((a) => a.file);
          mine.atts = files.length ? shown : undefined;
          mine.cid = cid;
          mine.id = cid;
          mine.inflight = true;
          mine.steer = !!this.ref.subagent;
        }
        const item = () => chat.pending.find((x) => x.cid === cid);
        chat.bottom();
        if (!page) H.clearInput();
        // The command is on its way and shows in the log: the draft of it goes now,
        // so a reload does not bring it back into the box.
        if (cmd) H.sent(chat);
        // A command runs now, not in a queue: the bubble shows as received, and
        // a line says what is going on until the result replaces it.
        let line = null, tick = 0;
        const endLine = (result) => {
          clearInterval(tick);
          if (!line) return;
          if (result) {
            line.className = "msg result";
            line.textContent = result;
            // A snapshot may have cleared the log meanwhile: the line goes back where it was sent
            // (or is dropped for the stored row), not to the end below every later command.
            if (!line.isConnected) chat.placeKept();
          } else {
            // A removed line stays out: the snapshot draws the command's
            // lines again from cmdKeep, and this one is over.
            line.remove();
            chat.cmdKeep = (chat.cmdKeep || []).filter((n) => n !== line);
          }
          line = null;
        };
        if (cmd) {
          bubble.classList.remove("pending");
          bubble.classList.add("command");
          line = chat.add(el("div", "status cmdline", window.HubCmd.waiting(cmd)));
          // The end of a turn clears the line of a command that became one.
          if (!cmd.compress) line.endLine = endLine;
          if (mine) chat.pending = chat.pending.filter((x) => x !== mine);
          bubble.dataset.sentAt = line.dataset.sentAt = String(Date.now());
          chat.cmdKeep = (chat.cmdKeep || []).concat([bubble, line]).slice(-10);
          // Hermes compresses only between turns. The hub takes the command
          // at once: it runs it now, or holds it until the turn ends and
          // answers "deferred", whatever this page shows or does after.
          const waits = cmd.compress && steer;
          if (cmd.compress) steer = false;
          const t0 = Date.now();
          const paint = () => { if (line) line.textContent = window.HubCmd.running(cmd, Date.now() - t0); };
          if (!waits) {
            paint();
            tick = setInterval(paint, 1000);
          }
          chat.bottom();
        }
        let adopted = false;
        const adopt = (id) => {
          chat.sendingCommands.delete(cid);
          adopted = true;
          clearInterval(tick);
          chat.cmdKeep = (chat.cmdKeep || []).filter((n) => n !== bubble && n !== line);
          chat.commandDeferred(id, text, cmd, bubble, line);
          line = null;
        };
        if (cmd && mine) (chat.sendingCommands ??= new Map()).set(cid, adopt);
        let body = steer ? { text, steer: true, id: cid } : { text, id: cid };
        if (extra) Object.assign(body, extra);
        if (files.length) {
          body = new FormData();
          body.append("id", cid);
          body.append("text", text);
          if (steer) body.append("steer", "true");
          for (const a of files) {
            body.append("file", a.file, a.file.name || "attachment");
            if (a.pdf && a.range) body.append("pages", a.range);
          }
          H.sending(1);
        }
        try {
          const r = await window.HubSend.post(() => this.transport.send(body), {
            retry: () => {
              const p = item();
              if (!p || p.label) return;
              chat.label(p, el("div", "queued", "Not sent yet. Trying again."));
              p.retrying = true;
            },
          });
          if (cmd && mine) {
            if (adopted) return;
            if (r && r.status === "deferred") {
              adopt(r.id || cid);
            } else if (r && r.status === "unconfirmed") {
              // Hermes did not answer in time and may have run it: it is neither failed nor sent again.
              // The stored command row draws when Hermes wrote one.
              endLine(r.output || "Hermes did not answer in time. The command may still run.");
              if (r.id) (chat.sentCmds = chat.sentCmds || new Set()).add(r.id);
            } else if (r && r.status === "command") endLine(window.HubCmd.result(cmd, r.output));
            else if (r && r.notice) {
              // Hermes ran the command and stored the typed line with its notice as one row: it is a
              // command that also started a prompt (/goal resume), received and answered as any other,
              // not a message waiting in a queue. The prompt it started is hidden.
              endLine(window.HubCmd.result(cmd, r.notice));
              chat.pending = chat.pending.filter((x) => x !== mine);
              if (r.id) (chat.sentCmds = chat.sentCmds || new Set()).add(r.id);
            } else {
              // Hermes made a prompt of it: it goes on as a message.
              endLine();
              chat.cmdKeep = chat.cmdKeep.filter((n) => n !== bubble);
              bubble.classList.remove("command");
              bubble.classList.add("pending");
              chat.pending.push(mine);
              // The turn can start before this answer: its own bubble is then drawn already.
              if (r && r.id && chat.begun && chat.begun.delete(r.id)) {
                chat.pending = chat.pending.filter((x) => x !== mine);
                bubble.remove();
              }
            }
          }
          const p = item();
          if (p) {
            p.inflight = false;
            if (p.retrying && p.label) {
              p.label.remove();
              p.label = null;
            }
            p.retrying = false;
          }
          if (r && r.status === "held" && p) {
            if (!p.sent) chat.held(p, r.id);
          } else {
            if (p && r) p.id = r.id;
            if (r && r.status === "command" && p) {
              chat.pending = chat.pending.filter((x) => x !== p);
              p.bubble.classList.remove("pending");
              if (p.label) p.label.remove();
              if (cmd) endLine(window.HubCmd.result(cmd, r.output));
              else if (r.output) chat.add(el("div", "msg result", r.output));
            } else if (r && r.steered && p && p.steer) {
              this.drawSteers();
              toast("Sent. Read at its next step.", { ok: true });
            } else if (r && r.steered && p) {
              chat.steered(p);
              toast("Sent. Read after the current step.", { ok: true });
            } else if (p) {
              chat.queued(p.bubble);
              if (steer) toast("Queued for the end of the turn");
            }
          }
          H.sent(chat);
          if (r && r.notice && !cmd && chat.shown()) chat.add(el("div", "note", r.notice));
          for (const a of files) if (a.url) URL.revokeObjectURL(a.url);
        } catch (e) {
          if (adopted) return;
          endLine();
          if (cmd && mine) bubble.remove();
          const p = item();
          if (p) {
            p.bubble.remove();
            if (p.label) p.label.remove();
            chat.pending = chat.pending.filter((x) => x !== p);
          }
          for (const a of shown) if (a.url) URL.revokeObjectURL(a.url);
          if (page) throw e;
          if (chat.shown()) {
            H.restoreInput(text, files);
          } else {
            for (const a of files) if (a.url) URL.revokeObjectURL(a.url);
          }
          H.banner("Could not send: " + e.message + (e.mayBeSent ? ". It may have been delivered: look at the chat before you send it again." : ""), true);
        } finally {
          chat.sendingCommands?.delete(cid);
          endLine(null);
          H.sending(files.length ? -1 : 0);
        }
      }
    }
    return ChatSession;
  }

  // outcomeText says what became of an approval and where it got its answer,
  // as the hub's approval.outcome event tells it. An outcome the hub worked out
  // from the tool call has no choice, so it names no scope.
  function outcomeText(p) {
    const verbs = { once: "Allowed once", session: "Allowed for this chat", always: "Allowed always" };
    const head = !p.allowed ? "Denied" : verbs[p.choice] || "Allowed";
    const where = { hub: "in the hub", telegram: "in Telegram" }[p.via] ||
      (p.via === "device" ? "on " + (p.device || "a paired device") : "in another app");
    return head + " (" + where + ")";
  }

  // loadOutput fetches the rest of a tool output that a row cut, through
  // transport.output, and draws the card again with it.
  async function loadOutput(card, transport, toast, auto) {
    const cut = card && card.call.partial;
    if (!cut) return;
    // Both names, when the row has both: a subagent's rows are found by call.
    const q = [cut.row > 0 ? "row=" + cut.row : "", cut.call ? "call=" + encodeURIComponent(cut.call) : ""].filter(Boolean).join("&");
    try {
      const r = await transport.output(q);
      const full = r && r.content != null ? r.content : r && r.text;
      if (full == null || !card.call.partial) return;
      const o = window.HubToolCard.outcome(card.toolName, { result: full });
      card.result = full;
      card.call.partial = null;
      card.call.res = o.res;
      card.call.out = o.out;
      card.view.update(card.call);
    } catch (e) {
      if (e && e.status === 404 && card.call.partial) {
        // The chat no longer has this row (its transcript was replaced): say so
        // in the card, and stop asking for it.
        card.call.partial = null;
        card.call.out = (card.call.out || "") + "\n… This output is no longer available";
        card.view.update(card.call);
        return;
      }
      // A card the page opened again by itself (a redraw) must not raise a toast.
      if (!auto) toast("Could not load the output: " + e.message, { bad: true });
    }
  }

  // subagentTransport talks to a subagent of a chat: its own stream of
  // steps (subagent.step, subagent.state, subagent.reset), messages to it
  // (a steer), and the whole result of a call its step cut.
  function subagentTransport(api, backend, session, subagent) {
    const base = "/api/sessions/" + encodeURIComponent(backend) + "/" + encodeURIComponent(session);
    const sub = base + "/subagents/" + encodeURIComponent(subagent);
    return {
      base,
      subagent,
      stream: (h, o) => window.HubStream(sub + "/stream", h, o),
      // A message to a subagent is always handed to it at its next step.
      send: (body) => api("POST", sub + "/steer", { text: body.text }).then(() => ({ id: body.id, steered: true })),
      commands: false,
      output: (q) => api("GET", sub + "/tool-output?" + q),
      stop: () => api("POST", sub + "/stop"),
    };
  }

  // sessionTransport talks to a chat of its own: its events, its prompts
  // and the full text of a tool result the snapshot cut.
  function sessionTransport(api, backend, session) {
    const base = "/api/sessions/" + encodeURIComponent(backend) + "/" + encodeURIComponent(session);
    return {
      base,
      // push=0: the chat list and the chat's activity come on the page stream,
      // so this stream carries the chat alone.
      stream: (h, o) => window.HubStream(base + "/events", h, Object.assign({}, o, {
        query: () => [document.documentElement.classList.contains("pagechat") ? "" : "push=0", o && o.query ? o.query() : ""].filter(Boolean).join("&"),
      })),
      send: (body) => api("POST", base + "/prompt", body),
      output: (q) => api("GET", base + "/tool-output?" + q),
      stop: () => api("POST", base + "/interrupt"),
      inputs: () => api("GET", base + "/inputs"),
    };
  }

  return { define, sessionTransport, subagentTransport, loadOutput, outcomeText };
})();
