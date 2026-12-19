"use strict";
// HubActivity is the Activity sidebar: a chat's subagents (delegate_task)
// and its background commands and /bg prompts, with a live tail of each,
// and the token counts in the chat's top bar. Subagents come from the
// session's subagent.* events and from GET .../activity, which lists the
// running ones (subagent.list) and the background commands (process.list).
// /bg prompts come from background.start (sent by the hub) and
// background.complete. ctx gives it the app's api, el, showText (a dialog
// with a long text), drawn, chat(): the chat a subagent belongs to ({ env,
// base, backend, session, cards, here }) or null when no chat is open, and
// subagent(ref, host): a subagent's ChatSession (chatsession.js).
// The chat's to-do list (Hermes patch 0126, todo.js) is the Plan section above
// the subagents, a line above the message box, and, for a subagent, the list
// of its own in its row: from GET .../todos, from each todo.updated event and
// from the todo tool's own results.
// An open subagent row is the chat's own panel: a ChatSession on the
// subagent's stream (GET .../subagents/{id}/stream) and the chat's message
// box (composer.js), whose messages go to the subagent. Only these differ
// from the chat: the task and context cards at the top, the Done or Failed
// card at the end, Pause and Stop, the line under a message that says
// whether the subagent read it, and that a message is always a steer.
window.HubActivity = (ctx) => {
  const { api, el } = ctx;
  const $ = (id) => document.getElementById(id);
  const live = new Set(["run", "wait", "queued", "hold"]);
  const stateWord = { transcript: "Transcript", run: "Running", queued: "Starting", ok: "Done", bad: "Failed", hold: "Waiting", wait: "Needs you", stopped: "Stopped" };
  const tailMax = 200;
  // finishedPage is how many finished items the owner sends in a page (50 by default).
  const finishedPage = 50;
  const narrow = () => matchMedia("(max-width: 900px)").matches;

  // S is the activity of the open chat. It is cleared when another chat
  // opens; a fresh snapshot of the same chat keeps it, since the events
  // before a snapshot are not sent again.
  let S = fresh(null);
  function fresh(chat) {
    return { chat, subs: new Map(), bgs: new Map(), open: new Set(), paused: false, turn: null,
      usage: null, running: false, error: "", failingSince: 0, loaded: false, polled: 0, timer: 0, tick: 0, pushed: 0,
      // The finished subagents and commands the chat has (total), the opaque cursor of the page after the ones
      // loaded (next), and whether the user loaded a page past the first (paged: a fresh first page then keeps it).
      fin: { subagents: { total: 0, next: "", paged: false }, processes: { total: 0, next: "", paged: false } }, finBusy: false, moreBtn: null,
      approvals: new Map(), asked: new Set(), minis: new Map(), raw: new Set(), nodes: new Map(), heads: new Map(), sumKey: "", fed: 0,
      // The chat's list ({ items, rev }, null for none), how many events brought it, whether the
      // server cannot read lists, what is open (notes, a subagent's list, the folded done items), the
      // lists read of subagents and the Plan node as drawn.
      plan: null, planSeq: 0, todoOff: false, noteOpen: new Set(), subOpen: new Set(), planAll: false, subTodo: new Map(), planDrawn: null, stripKey: "" };
  }

  // k writes a token count: 812, 1.3k, 41k, 1.2M.
  function k(n) {
    if (typeof n !== "number" || !isFinite(n)) return "?";
    if (n >= 1e6) return +(n / 1e6).toFixed(1) + "M";
    if (n >= 1e4) return Math.round(n / 1000) + "k";
    if (n >= 1000) return +(n / 1000).toFixed(1) + "k";
    return String(Math.round(n));
  }

  // fmt writes an elapsed time in seconds: 41s, 1m 36s, 2h 5m.
  function fmt(s) {
    s = Math.max(0, Math.floor(s));
    if (s < 60) return s + "s";
    if (s < 3600) return Math.floor(s / 60) + "m " + String(s % 60).padStart(2, "0") + "s";
    return Math.floor(s / 3600) + "h " + Math.floor((s % 3600) / 60) + "m";
  }

  const toast = window.HubToast.show;

  function push(row, kind, text) {
    text = String(text || "").trim();
    if (!text) return;
    const last = row.tail[row.tail.length - 1];
    if (last && last[0] === kind && last[1] === text) return;
    row.tail.push([kind, text]);
    if (row.tail.length > tailMax) row.tail.splice(0, row.tail.length - tailMax);
  }

  const firstLine = (s) => String(s || "").split("\n").map((l) => l.trim()).find(Boolean) || "";

  // subState maps a subagent status (tools/delegate_tool.py) to a row state.
  function subState(status) {
    switch (status) {
      case "queued": case "spawn_requested": return "queued";
      case "running": case "": case undefined: case null: return "run";
      case "completed": case "complete": case "success": return "ok";
      case "interrupted": case "cancelled": return "stopped";
      // Ended its turn waiting on a background job; Hermes resumes it when the job exits (patch 0092).
      case "waiting": return "hold";
      default: return "bad";
    }
  }

  // endLine says how a listed subagent ended: its state word, with who stopped
  // it or why it failed when the list knows.
  function endLine(s, want) {
    if (s.stop_cause === "gateway_shutdown") return "Stopped by a restart";
    if (want === "bad" && s.failure_reason) return "Failed: " + String(s.failure_reason).replace(/_/g, " ");
    return stateWord[want];
  }

  // holdLine is the line of a subagent waiting on its background job: the
  // first command, cut short, and how many more there are.
  function holdLine(cmds) {
    const list = (cmds || []).map(firstLine).filter(Boolean);
    if (!list.length) return "Waiting on a background job";
    const c = list[0].length > 70 ? list[0].slice(0, 69).trimEnd() + "\u2026" : list[0];
    return "Waiting on " + c + (list.length > 1 ? " (+" + (list.length - 1) + " more)" : "");
  }

  function sub(id, p) {
    let r = S.subs.get(id);
    if (!r) {
      r = { id, kind: "sub", goal: "", model: "", state: "queued", startedAt: Date.now(), endedAt: 0, tools: 0,
        tin: null, tout: null, now: "", tool: null, missed: 0, tail: [], result: "", parentId: "", delegation: "", child: "", steer: true, todo: null };
      S.subs.set(id, r);
    }
    if (p) {
      if (r.state === "transcript") r.state = "queued";
      if (p.goal) r.goal = firstLine(p.goal);
      if (p.model) r.model = p.model;
      if (p.parent_id) r.parentId = p.parent_id;
      if (p.delegation_id) r.delegation = p.delegation_id;
      if (p.child_session_id) r.child = p.child_session_id;
      if (typeof p.tool_count === "number") r.tools = Math.max(r.tools, p.tool_count);
    }
    return r;
  }

  // event takes one session event. It returns true when the sidebar
  // should be drawn again.
  function event(kind, p) {
    p = p || {};
    if (kind.startsWith("subagent.")) { S.fed = Date.now(); return subEvent(kind, p); }
    switch (kind) {
      case "background.start": {
        if (!p.task_id) return false;
        const r = bg(p.task_id, "prompt");
        r.goal = r.goal || firstLine(p.text);
        r.text = p.text || r.text || "";
        if (typeof p.started_at === "number") r.startedAt = p.started_at * 1000;
        if (r.state !== "ok" && r.state !== "bad") r.state = "run";
        r.now = r.now || "Working in the background";
        return true;
      }
      case "background.complete": {
        if (!p.task_id) return false;
        const r = bg(p.task_id, "prompt");
        const text = String(p.text || "");
        const failed = /^error: /.test(text);
        r.state = failed ? "bad" : "ok";
        r.endedAt = Date.now();
        r.result = text;
        r.now = failed ? firstLine(text) : firstLine(text) || "Finished";
        if (!r.goal) r.goal = "Background prompt";
        tokensLater(r);
        return true;
      }
      case "snapshot":
        S.running = !!p.running;
        S.usage = (p.info && p.info.usage) || null;
        return true;
      case "message.start": S.running = true; return true;
      case "message.complete":
        S.running = false;
        if (p.hub_turn) S.turn = p.hub_turn;
        if (p.usage) S.usage = p.usage;
        return true;
      case "session.usage":
        if (p.hub_turn) S.turn = p.hub_turn;
        if (p.usage) S.usage = p.usage;
        return true;
      case "approval.request": return approval(p);
      case "approval.settled": case "clarify.settled": return settle(p.prompt_id);
      case "prompt.lost": {
        let any = false;
        for (const id of p.prompt_ids || []) any = settle(id) || any;
        return any;
      }
      case "approval.cancelled": {
        let any = false;
        for (const id of p.request_ids || []) any = settle(id) || any;
        return any;
      }
      case "tool.complete": return todoDone(p) || toolDone(p);
      case "todo.updated": return setPlan(p);
    }
    return false;
  }

  // setPlan takes a whole list, as a todo.updated event or a todo tool result
  // carries it. An event that comes while a read is out wins over the read.
  function setPlan(state) {
    if (!state || !Array.isArray(state.todos)) return false;
    S.planSeq++;
    S.todoOff = false;
    S.plan = { items: window.HubTodo.clean(state), rev: Number.isFinite(state.revision) ? state.revision : 0 };
    return true;
  }

  // todoDone follows the chat's own todo tool: a result that carries the list
  // sets it, any other reads it again at once.
  function todoDone(p) {
    if (p.name !== "todo" && p.name !== "todo_list") return false;
    if (setPlan(p.todo_state)) return true;
    setTimeout(async () => {
      const chat = S.chat;
      await loadPlan();
      if (chat === S.chat) draw();
    }, 300);
    return false;
  }

  // loadPlan reads the chat's stored list. An agent server that predates
  // stored lists answers "not supported": the chat shows no plan and is not asked again.
  async function loadPlan() {
    const chat = S.chat;
    if (!chat || S.todoOff) return;
    const since = S.planSeq;
    try {
      const got = await api("GET", chat.base + "/todos");
      if (chat !== S.chat) return;
      if (!got || !got.supported) { S.todoOff = true; S.plan = null; return; }
      if (S.planSeq !== since) return;
      S.plan = { items: window.HubTodo.clean(got), rev: Number.isFinite(got.revision) ? got.revision : 0 };
    } catch (_) { /* the plan stays as it was; the next poll reads it again */ }
  }

  // loadSubTodos reads the list of each subagent whose list is open, when it
  // changed since it was read.
  async function loadSubTodos() {
    const chat = S.chat;
    const want = [...S.subOpen].map((id) => S.subs.get(id)).filter((r) => r && r.todo && (!S.subTodo.has(r.id) || S.subTodo.get(r.id).rev < r.todo.revision));
    await Promise.all(want.map(async (r) => {
      try {
        const got = await api("GET", chat.base + "/todos?subagent=" + encodeURIComponent(r.id));
        if (chat !== S.chat) return;
        S.subTodo.set(r.id, { items: window.HubTodo.clean(got), rev: Number.isFinite(got.revision) ? got.revision : r.todo.revision });
      } catch (_) { /* tried again on the next poll */ }
    }));
  }

  function subEvent(kind, p) {
    if (!p.subagent_id) return false;
    const r = sub(p.subagent_id, p);
    const text = String(p.text || "").trim();
    switch (kind) {
      case "subagent.spawn_requested":
        if (!live.has(r.state)) return true;
        r.state = "queued";
        r.now = r.now || "Waiting to start";
        break;
      case "subagent.start":
        if (live.has(r.state)) r.state = r.state === "wait" ? "wait" : "run";
        r.now = r.now || "Started";
        break;
      case "subagent.thinking":
        if (text) { push(r, "think", text); r.now = text; r.tool = null; }
        if (r.state === "queued") r.state = "run";
        break;
      case "subagent.tool": {
        const P = window.HubToolCard.plain;
        const line = P((P(p.tool_name) || "tool") + "  " + (p.tool_preview || text));
        push(r, "t", line);
        if (/^todo(_list)?$/.test(p.tool_name || "")) soon();
        r.now = line;
        r.tool = { name: P(p.tool_name) || "tool", preview: P(p.tool_preview || text || ""), at: Date.now() };
        r.lastTool = p.tool_name || "";
        r.lastPreview = p.tool_preview || text;
        if (typeof p.tool_count !== "number") r.tools++;
        if (r.state === "queued") r.state = "run";
        break;
      }
      case "subagent.progress":
        if (text) {
          // A batched call arrives as plain progress text: shown as a sentence, like a tool.
          const clean = window.HubToolCard.plain(text);
          push(r, "k", clean);
          r.now = clean;
          r.tool = window.HubToolCard.batch(clean) ? { name: "tool_call", preview: clean, at: Date.now() } : null;
        }
        break;
      case "subagent.complete":
        // A subagent that waits on a job has not completed: Hermes resumes it.
        if (subState(p.status) === "hold") {
          if (live.has(r.state)) { r.state = "hold"; r.tool = null; }
          break;
        }
        r.state = subState(p.status || "completed");
        r.endedAt = Date.now();
        if (typeof p.duration_seconds === "number") r.startedAt = Math.min(r.startedAt, r.endedAt - p.duration_seconds * 1000);
        if (typeof p.input_tokens === "number") r.tin = p.input_tokens;
        if (typeof p.output_tokens === "number") r.tout = p.output_tokens;
        r.result = String(p.summary || p.text || "");
        for (const o of p.output_tail || []) push(r, o.is_error ? "e" : "t", (o.tool || "") + "  " + firstLine(o.preview));
        r.now = firstLine(r.result) || stateWord[r.state];
        r.tool = null;
        r.byMiss = false;
        r.final = true;
        for (const [id, a] of S.approvals) if (a.sub === r.id) S.approvals.delete(id);
        break;
    }
    return true;
  }

  function bg(id, kind) {
    let r = S.bgs.get(id);
    if (!r) {
      r = { id, kind, goal: "", state: "run", startedAt: Date.now(), endedAt: 0, now: "", tail: [], result: "",
        tin: null, tout: null, output: "", exit: null };
      S.bgs.set(id, r);
    }
    return r;
  }

  // toolDone adds a background command the moment the terminal tool
  // reports it started, before the next poll lists it.
  function toolDone(p) {
    if (p.name !== "terminal") return false;
    const res = parse(p.result);
    if (!res || typeof res.session_id !== "string" || !/^proc_/.test(res.session_id)) return false;
    const r = bg(res.session_id, "command");
    if (!r.goal && p.args && typeof p.args.command === "string") r.goal = firstLine(p.args.command);
    r.now = r.now || "Started";
    soon();
    return true;
  }

  function parse(v) {
    if (v && typeof v === "object") return v;
    if (typeof v !== "string" || v[0] !== "{") return null;
    try { return JSON.parse(v); } catch (_) { return null; }
  }

  // approval puts an approval in the row of the subagent that asked for
  // it. Hermes does not say which subagent asks, so the hub picks the one
  // whose last tool call names the command, or the only one running; with
  // neither, the approval shows in the chat only.
  function approval(p) {
    if (p.kind === "clarify" || !p.prompt_id) return false;
    const running = [...S.subs.values()].filter((r) => r.state === "run" || r.state === "wait");
    if (!running.length) return false;
    const cmd = String(p.command || "").trim();
    const head = cmd.slice(0, 60);
    let pick = head ? running.filter((r) => r.lastPreview && (r.lastPreview.includes(head) || head.includes(r.lastPreview.slice(0, 60)))) : [];
    if (pick.length !== 1) pick = running.length === 1 ? running : [];
    if (pick.length !== 1) return false;
    const r = pick[0];
    S.approvals.set(p.prompt_id, { sub: r.id, p });
    r.state = "wait";
    r.now = "Waiting for your approval" + (cmd ? ": " + firstLine(cmd) : "");
    push(r, "e", "Needs approval: " + (firstLine(cmd) || p.description || "a command"));
    S.open.add(r.id);
    return true;
  }

  function settle(id) {
    const a = S.approvals.get(id);
    if (!a) return false;
    S.approvals.delete(id);
    const r = S.subs.get(a.sub);
    if (r && r.state === "wait" && ![...S.approvals.values()].some((x) => x.sub === r.id)) r.state = "run";
    return true;
  }

  // merge takes a GET .../activity answer.
  // takePages notes the finished counts and cursors of a first page. A cursor the user already moved on from stays.
  function takePages(st) {
    for (const [kind, total, next] of [["subagents", st.subagents_total, st.subagents_next], ["processes", st.processes_total, st.processes_next]]) {
      const f = S.fin[kind];
      f.total = total || 0;
      if (!f.paged) f.next = next || "";
    }
  }

  // merge takes a GET .../activity answer, or with part a page of finished ones (activity/more): a page
  // lists some rows only, so it says nothing of the paused switch or of the rows it leaves out.
  function merge(st, part) {
    if (!part) { S.paused = !!st.paused; takePages(st); }
    const seen = new Set();
    for (const s of st.subagents || []) {
      seen.add(s.id);
      const r = sub(s.id, { goal: s.goal, model: s.model, parent_id: s.parent_id, child_session_id: s.child_session_id,
        tool_count: s.tool_count });
      // A start never moves later: a restart may hand the subagent to a Hermes that lists its own start.
      if (s.started_at) r.startedAt = Math.min(r.startedAt, s.started_at * 1000);
      r.steer = s.accepting_steer !== false;
      r.todo = window.HubTodo.brief(s.todo);
      r.missed = 0;
      // The status Hermes lists is the truth, a subagent.complete event too:
      // a subagent is finished when one of them says so, and not because it
      // is missing from one answer.
      const want = subState(s.status);
      if (want === "hold") {
        // Waiting is alive: it counts as running, shows what it waits on, and no miss or event ends it.
        r.byMiss = false;
        r.endedAt = 0;
        r.final = false;
        r.state = "hold";
        r.tool = null;
        r.now = holdLine(s.waiting_on);
        continue;
      }
      if (r.state === "hold" && (want === "run" || want === "queued")) {
        // It woke up: the job ended and Hermes resumed it.
        r.state = want;
        r.now = "";
      } else if (r.byMiss && (want === "run" || want === "queued")) {
        r.byMiss = false;
        r.endedAt = 0;
        r.state = want;
      } else if (live.has(r.state)) {
        if (want === "run" || want === "queued") {
          if (r.state !== "wait") r.state = want;
        } else {
          r.state = want;
          // A subagent the list gives as ended (stored data) says when and how it ended.
          r.endedAt = r.endedAt || (s.ended_at ? s.ended_at * 1000 : Date.now());
          r.tool = null;
          r.now = r.now || endLine(s, want);
        }
      }
      // The list names the last tool and what it was given. A page that missed the event has only this.
      const lastPreview = window.HubToolCard.plain(s.last_preview || "");
      if (!r.now && !r.tool && s.last_tool) r.tool = { name: s.last_tool, preview: lastPreview, at: 0 };
      else if (r.tool && !r.tool.preview && lastPreview && r.tool.name === s.last_tool) r.tool.preview = lastPreview;
    }
    // One answer without a subagent proves nothing. After two, verify() asks
    // Hermes whether it still runs before the row says it ended.
    for (const r of part ? [] : S.subs.values()) {
      if (!seen.has(r.id) && live.has(r.state) && Date.now() - r.startedAt > 5000) r.missed = (r.missed || 0) + 1;
    }
    const procs = new Set();
    for (const p of st.processes || []) {
      procs.add(p.id);
      const r = bg(p.id, "command");
      r.goal = firstLine(p.command) || r.goal;
      r.command = p.command;
      if (p.started_at) r.startedAt = p.started_at * 1000;
      r.output = p.output || "";
      const lines = r.output.split("\n").filter((l) => l.trim()).slice(-tailMax);
      r.tail = lines.map((l) => ["", l]);
      if (p.running) {
        r.state = "run";
        r.now = lines.length ? lines[lines.length - 1] : "Running";
      } else {
        r.exit = typeof p.exit_code === "number" ? p.exit_code : null;
        r.endedAt = p.exited_at ? p.exited_at * 1000 : (r.endedAt || Date.now());
        r.state = p.reason === "killed" ? "stopped" : r.exit === 0 ? "ok" : "bad";
        const how = p.reason === "killed" ? "Stopped" : r.exit === null ? "Ended" : "Exit " + r.exit;
        r.now = how + (lines.length ? " · " + lines[lines.length - 1] : "");
        if (r.state !== "ok") r.tail.push(["e", how]);
      }
    }
    for (const r of part ? [] : S.bgs.values()) {
      if (r.kind === "command" && !procs.has(r.id) && r.state === "run" && Date.now() - r.startedAt > 10000) {
        r.state = "ok";
        r.endedAt = r.endedAt || Date.now();
      }
    }
  }

  // pushed takes the chat's activity as the hub pushes it over the chat's
  // stream (activity.state): at once, and again after each change. The panel
  // then reads nothing itself but what the user opens.
  function pushed(d) {
    if (!S.chat || !d || !d.activity) return;
    clearTimeout(S.timer);
    S.timer = 0;
    S.pushed = Date.now();
    S.error = "";
    S.netErr = false;
    S.failingSince = 0;
    S.loaded = true;
    S.polled = Date.now();
    merge(d.activity);
    if (d.todos_ok && d.todos) {
      if (!d.todos.supported) { S.todoOff = true; S.plan = null; }
      else {
        const rev = Number.isFinite(d.todos.revision) ? d.todos.revision : 0;
        // A list an event brought since may be newer than the read.
        if (!S.plan || S.plan.rev <= rev) S.plan = { items: window.HubTodo.clean(d.todos), rev };
      }
    }
    const chat = S.chat;
    (async () => {
      await loadSubTodos();
      await verify();
      if (chat === S.chat) draw();
    })();
  }

  // poll reads the activity itself: on a page whose stream does not push it,
  // or for force (the user acted on a row).
  async function poll(force) {
    const chat = S.chat;
    if (!chat) return;
    clearTimeout(S.timer);
    S.timer = 0;
    if (S.pushed && force !== true) {
      // The hub pushes the activity: only what the user opened is read.
      await loadSubTodos();
      await verify();
      if (chat === S.chat) draw();
      return;
    }
    if (!document.hidden) {
      try {
        const st = await api("GET", chat.base + "/activity");
        if (chat !== S.chat) return;
        S.error = "";
        S.netErr = false;
        S.failingSince = 0;
        S.loaded = true;
        merge(st);
      } catch (e) {
        if (chat !== S.chat) return;
        // A backend that restarts answers again within seconds: keep showing the last good list
        // through a short gap, and say it failed only when it lasts.
        // A drop on this side is no error of the hub: the last good rows stay,
        // and the quiet note comes after the net grace (netgate.js).
        if (e.network) { S.netErr = true; S.polled = Date.now(); schedule(); draw(); return; }
        S.failingSince = S.failingSince || Date.now();
        if (!S.loaded || Date.now() - S.failingSince >= ACTIVITY_GAP_MS) S.error = e.message;
      }
      S.polled = Date.now();
      await loadPlan();
      if (chat !== S.chat) return;
      await loadSubTodos();
      await verify();
      if (chat !== S.chat) return;
      draw();
    }
    schedule();
  }

  const pollBackoff = window.HubBackoff({ base: 3000, max: 30000 });
  // How long a chat that opens waits for its stream to push the activity.
  const firstPush = 4000;
  // How long a failing poll keeps the last good activity on screen before it shows the error.
  const ACTIVITY_GAP_MS = 60000;
  // The quiet note shows when the drop outlasts the net grace, and goes when it ends.
  if (window.HubNet) window.HubNet.on((what) => {
    if (what !== "quiet") S.netErr = false;
    if (S.chat) { draw(); if (what !== "quiet") soon(); }
  });

  function schedule() {
    if (!S.chat) return;
    clearTimeout(S.timer);
    if (S.pushed) return;
    const busy = count() > 0 || S.running;
    let ms = busy || isOpen() ? 3000 : 20000;
    // The event feed carries subagent starts, steps and ends: while it has
    // spoken lately and no background command runs (a command's output
    // comes only from the list), the list is read less often.
    if (ms === 3000 && S.fed && Date.now() - S.fed < 15000 && ![...S.bgs.values()].some((r) => r.kind === "command" && live.has(r.state))) ms = 10000;
    if (window.HubNet && window.HubNet.down()) ms = Math.max(ms, window.HubNet.retryIn());
    if (S.error) ms = Math.max(ms, pollBackoff.next());
    else pollBackoff.reset();
    S.timer = setTimeout(poll, ms);
  }

  function soon() {
    if (!S.chat) return;
    // Before the first push of a chat that just opened, its own wait stands.
    if (!S.pushed && !S.loaded && S.timer) return;
    clearTimeout(S.timer);
    S.timer = setTimeout(poll, 400);
  }

  // verify asks the hub, which asks Hermes, about each running subagent the
  // list no longer shows. Only an answer that comes from Hermes and says it
  // does not run ends the row; no answer, or "runs", keeps it as it is.
  async function verify() {
    const chat = S.chat;
    const gone = [...S.subs.values()].filter((r) => live.has(r.state) && r.missed >= 2 && !r.verifying && Date.now() - (r.checkedAt || 0) > 8000);
    await Promise.all(gone.map(async (r) => {
      r.verifying = true;
      r.checkedAt = Date.now();
      try {
        const got = await api("GET", chat.base + "/subagents/" + encodeURIComponent(r.id) + "/events?after=999999999999999");
        if (chat !== S.chat) return;
        if (got.running) r.missed = 0;
        else if (got.live && live.has(r.state)) {
          r.state = "ok";
          r.byMiss = true;
          r.endedAt = r.endedAt || Date.now();
          r.tool = null;
          r.now = r.now || "Finished";
        }
      } catch (_) { /* no answer: the row stays as it is */ } finally {
        r.verifying = false;
      }
    }));
  }

  // outputOf is how a subagent's cards load the whole result of a call
  // its step cut.
  function outputOf(id) {
    const c = ctx.chat();
    if (!c || !window.HubChatSession) return null;
    return window.HubChatSession.subagentTransport(api, c.backend, c.session, id);
  }

  // panel is the chat panel of subagent r, kept across draws so it keeps
  // its place, what the reader opened and what they typed.
  function panel(r) {
    let m = S.minis.get(r.id);
    if (!m) {
      m = makePanel(r, false);
      S.minis.set(r.id, m);
    }
    m.r = r;
    m.session.ended(miniInfo(r).end || null);
    if (m.started) m.started.replaceChildren(...startedText(r));
    return m;
  }

  function miniInfo(r) {
    if (live.has(r.state) || r.state === "transcript") return { model: r.model };
    return { model: r.model, end: { state: r.state, durationS: r.endedAt && r.startedAt ? (r.endedAt - r.startedAt) / 1000 : 0,
      result: r.result, tin: r.tin, tout: r.tout, tokens: r.tin !== null || r.tout !== null ? k(r.tin) + " in · " + k(r.tout) + " out" : "",
      endedAt: r.endedAt } };
  }

  // makePanel builds a subagent's panel: the chat's log and jump button in
  // a box the height of the row (or of the steps dialog, full), and the
  // chat's message box under it.
  function makePanel(r, full) {
    const c = ctx.chat();
    const env = c.env;
    const box = el("div", "mc" + (full ? " full" : ""));
    const log = el("div", "log mc-log");
    log.setAttribute("role", "log");
    log.setAttribute("aria-label", "Subagent steps");
    log.tabIndex = 0;
    const jump = window.HubChatView.jumpButton(el, env.t);
    box.append(log, jump.hold);
    const ui = window.HubUIState(log);
    const scroll = window.HubChatView.scroller(log, jump.button, { ui, t: env.t });
    const m = { r, node: box, log, ui, scroll, full, stream: null, composer: null, form: null, started: null, top: 0, end: true };
    m.session = ctx.subagent({ backend: c.backend, session: c.session, subagent: r.id }, subHost(m, c));
    m.session.reset();
    m.session.loaded = true;
    m.session.openedAt = Date.now();
    if (!full) m.form = messageBox(m);
    note(m, "Loading the steps…");
    return m;
  }

  // note says something in a panel that has no steps.
  function note(m, text) {
    const old = m.log.querySelector(".mc-empty");
    if (old) old.remove();
    if (text && !m.session.steps().any) m.log.append(el("div", "note mc-empty", text));
  }

  const noop = () => {};

  // subHost is the place a subagent's ChatSession shows in: its panel.
  function subHost(m, c) {
    return {
      log: m.log, ui: m.ui, scroll: m.scroll, shown: () => m.node.isConnected,
      vreport: { note: noop, excuse: noop, reconnected: noop }, mark: noop,
      activity: { running: noop, event: noop, opens: () => false, fromTool: () => false },
      keepTitle: () => null, putTitle: noop, setTitle: noop, subtitle: noop,
      running: (on) => { if (m.composer) m.composer.setRunning(on); },
      decorate: noop, afterPaint: (fn) => requestAnimationFrame(fn), drawInfo: noop,
      banner: (text, bad) => { if (text) toast(text, { bad: !!bad }); },
      computerName: () => (c.here ? c.here() : ""),
      pickEvent: noop, deleted: noop, clearAway: noop, backendStatus: noop,
      restoring: () => false, jumpFor: () => false, takeJump: () => null, restoreView: noop,
      replied: noop, turnDone: noop, signin: () => null, listChanged: noop, painted: noop,
      streamLost: noop, streamBack: noop, streamHealthy: noop,
      restream: () => {
        if (!m.stream) return;
        m.stream.close();
        m.session.reset();
        m.session.fp = "";
        m.stream = m.session.listen();
      },
      wasReset: () => { m.started = null; },
      streamFailed: () => note(m, "Could not load the steps. Trying again."),
      clearInput: () => { if (m.input) { m.input.value = ""; m.composer.grow(); m.composer.update(); } },
      restoreInput: (text) => { if (m.input) { m.input.value = text; m.composer.grow(); m.composer.update(); } },
      sending: noop, sent: noop, attach: noop,
      recall: (text) => {
        if (!m.input) return;
        m.input.value = m.input.value.trim() ? m.input.value.replace(/\s+$/, "") + "\n\n" + text : text;
        m.composer.grow();
        m.composer.update();
      },
      resend: (text) => { if (m.input) { m.input.value = text; m.composer.update(); submit(m); } },
      brief: (session, e) => brief(m, session, e),
      end: (session, info) => endCard(info),
      stepped: (session, e) => {
        note(m, "");
        if (e.type === "goal" && e.text && !m.r.goal) {
          m.r.goal = firstLine(e.text);
          draw();
        }
      },
      stated: () => {
        if (!m.session.steps().any) note(m, live.has(m.r.state) ? "No steps yet." : "The agent kept no steps of this subagent.");
      },
    };
  }

  // briefLines is how many lines of the brief show before "Show all".
  const briefLines = 6;
  const briefChars = 360;

  // briefLong tells whether a brief needs the fold: more than briefLines
  // lines, or enough text to wrap past them on a narrow screen.
  const briefLong = (t) => t.split("\n").length > briefLines || t.length > briefChars;

  // briefCard is one of the subagent's first entries, the task it was given
  // ("Task") or the context that came with it ("Context"), in full as plain
  // text (line breaks kept, selectable), folded after briefLines lines with
  // Show all / Show less.
  function briefCard(text, head) {
    const b = el("div", "mc-brief");
    const body = el("div", "mc-brief-text", String(text).trim());
    b.append(el("div", "mc-brief-head", head || "Task"), body);
    if (briefLong(body.textContent)) {
      body.classList.add("clamped");
      const more = el("button", "mc-brief-more", "Show all");
      more.type = "button";
      more.setAttribute("aria-expanded", "false");
      more.setAttribute("aria-label", (head || "Task") + ": show all");
      more.onclick = () => {
        const open = body.classList.toggle("clamped") === false;
        more.textContent = open ? "Show less" : "Show all";
        more.setAttribute("aria-expanded", String(open));
        more.setAttribute("aria-label", (head || "Task") + ": " + (open ? "show less" : "show all"));
      };
      b.append(more);
    }
    return b;
  }

  const startedText = (r) => ["Started"].concat(r.model ? [" · " + r.model] : []);

  // brief draws the task (with the note that the subagent started) and the
  // context, which belongs under the task, before that note.
  function brief(m, session, e) {
    if (e.type === "goal") {
      if (e.text) session.add(briefCard(e.text));
      const n = el("div", "note");
      n.append(...startedText(m.r));
      m.started = n;
      session.add(n);
      return;
    }
    if (!String(e.text || "").trim()) return;
    const c = briefCard(e.text, "Context");
    if (m.started && m.started.parentNode === m.log) m.log.insertBefore(c, m.started);
    else session.add(c);
  }

  // endCard is the closing card of a subagent that ended: state ("ok",
  // "bad", "stopped"), how long it ran, its result and tokens.
  function endCard(info) {
    const T = window.HubTimes;
    const took = info.durationS > 0 ? T.span(info.durationS) : "";
    const head = info.state === "ok" ? "Done" + (took ? " in " + took : "")
      : info.state === "stopped" ? "Stopped" + (took ? " after " + took : "")
        : "Failed" + (took ? " after " + took : "");
    const lines = [];
    if (info.result) lines.push(cutText(info.result, 600));
    if (info.tokens) lines.push(info.tokens);
    const bad = info.state !== "ok";
    const n = el("div", "mc-end" + (bad ? " bad" : ""));
    const text = el("div");
    text.append(el("b", "", head));
    const body = lines.filter(Boolean).join("\n");
    if (body) text.append(el("p", "", body));
    n.append(window.HubIcons.icon(bad ? "alert" : "checkcircle"), text);
    return n;
  }

  const cutText = (s, n) => {
    const r = Array.from(String(s || "").trim());
    return r.length <= n ? r.join("") : r.slice(0, n).join("").trim() + "…";
  };

  // messageBox is the chat's message box (composer.js) for a subagent:
  // what the user sends goes to the subagent at its next step.
  function messageBox(m) {
    const form = el("form", "composer mc-composer");
    const pop = el("div", "pop");
    pop.setAttribute("role", "listbox");
    pop.hidden = true;
    const row = el("div", "composer-row");
    const taw = el("div", "taw");
    const input = el("textarea");
    input.rows = 1;
    input.value = "";
    input.placeholder = "Message this subagent";
    input.setAttribute("aria-label", "Message this subagent");
    input.maxLength = 16384;
    const send = window.HubIcons.button("send", "Send message", "primary ib send");
    send.type = "submit";
    taw.append(input);
    row.append(taw, send);
    const hint = el("div", "hint");
    const draft = el("span");
    hint.append(draft);
    hint.hidden = true;
    form.append(pop, row, hint);
    m.input = input;
    m.composer = window.HubComposer({ api, el, chat: () => m.session, nodes: { input, pop, note: draft, send }, steerOnly: true, drafts: false, suggest: false,
      canFiles: () => false, submit: () => submit(m), stop: noop, busy: () => false, hasFiles: () => false, prompts: () => false, managePrompts: noop });
    form.onsubmit = (e) => { e.preventDefault(); submit(m); };
    m.composer.setRunning(true);
    m.node.append(form);
    return form;
  }

  // submit sends what the box of panel m holds to the subagent.
  function submit(m) {
    const text = m.input.value.trim();
    if (!text) return;
    m.session.deliver(text, []).then(() => draw());
  }

  // follow keeps the stream of each open panel open, and closes the others.
  function follow() {
    const on = isOpen() && !document.hidden;
    for (const [id, m] of S.minis) {
      const want = on && S.open.has(id) && m.node.isConnected;
      if (want && !m.stream) m.stream = m.session.listen();
      else if (!want && m.stream) {
        m.stream.close();
        m.stream = null;
      }
    }
  }

  // dropPanels closes the streams and message boxes of the panels of S.
  function dropPanels() {
    for (const m of S.minis.values()) {
      if (m.stream) m.stream.close();
      m.stream = null;
      if (m.composer) m.composer.dispose();
    }
  }

  // tokensLater reads a finished /bg prompt's tokens from Hermes's records,
  // which have them a moment after it ends.
  function tokensLater(r, tries) {
    const chat = S.chat;
    if (!chat || r.tin !== null) return;
    tries = tries || 0;
    setTimeout(async () => {
      if (chat !== S.chat) return;
      try {
        const got = await api("GET", chat.base + "/background-tokens?task=" + encodeURIComponent(r.id));
        const t = got && got[r.id];
        if (t) {
          r.tin = (t.input || 0) + (t.cache_read || 0) + (t.cache_write || 0);
          r.tout = t.output || 0;
          draw();
          return;
        }
      } catch (_) { /* tried again below */ }
      if (tries < 2) tokensLater(r, tries + 1);
    }, 1500 * (tries + 1));
  }

  const isOpen = () => !$("app").classList.contains("act-closed");

  function count() {
    let n = 0;
    for (const r of S.subs.values()) if (live.has(r.state)) n++;
    for (const r of S.bgs.values()) if (live.has(r.state)) n++;
    return n;
  }

  // stays counts what a rewind of the open chat leaves running: its live
  // subagents, background commands and prompts, and the open items of its to-do
  // list (null when the chat has none or the list was not read).
  function stays() {
    let subagents = 0;
    let commands = 0;
    let prompts = 0;
    for (const r of S.subs.values()) if (live.has(r.state)) subagents++;
    for (const r of S.bgs.values()) {
      if (!live.has(r.state)) continue;
      if (r.kind === "command") commands++;
      else prompts++;
    }
    const items = S.plan ? S.plan.items : [];
    const open = items.filter((x) => x.status !== "completed" && x.status !== "cancelled").length;
    return { subagents, commands, prompts, todos: items.length ? { open, total: items.length } : null };
  }

  function setOpen(open, remember) {
    $("app").classList.toggle("act-closed", !open);
    $("actbtn").setAttribute("aria-expanded", String(open));
    if (remember) {
      try { localStorage.setItem("hub.activity", open ? "open" : "closed"); } catch (_) { /* storage off */ }
    }
    if (open) { draw(); soon(); }
  }

  function wantOpen() {
    if (narrow()) return false;
    try { return localStorage.getItem("hub.activity") !== "closed"; } catch (_) { return true; }
  }

  // show starts following chat (a Chat, or null for no chat).
  function show(chat) {
    clearTimeout(S.timer);
    clearInterval(S.tick);
    dropPanels();
    S = fresh(chat);
    $("actbtn").hidden = !chat;
    $("tok").hidden = true;
    $("todostrip").hidden = true;
    // The last chat's plan must not stay in a panel that is closed and not drawn again until it opens.
    const stale = $("plan");
    if (stale) stale.remove();
    if (!chat) {
      $("app").classList.add("act-closed", "act-none");
      return;
    }
    $("app").classList.remove("act-none");
    setOpen(wantOpen(), false);
    S.tick = setInterval(() => { if (!document.hidden && count()) tickRows(); }, 1000);
    draw();
    // The chat's stream pushes the activity within moments of opening; the
    // panel reads it itself only when no push came.
    clearTimeout(S.timer);
    S.timer = setTimeout(poll, firstPush);
  }

  // reveal opens the sidebar with the rows of ids open.
  function reveal(ids) {
    for (const id of ids) S.open.add(id);
    setOpen(true, false);
    draw();
    const first = ids.find((id) => document.querySelector('[data-act="' + CSS.escape(id) + '"]'));
    if (first) document.querySelector('[data-act="' + CSS.escape(first) + '"]').scrollIntoView({ block: "nearest" });
  }

  // fromTool opens the sidebar on the work a chat step started: the
  // subagents of a delegate_task, or a background command.
  function fromTool(name, args, result) {
    const res = window.HubToolCard.parse(result) || {};
    if (name === "terminal") {
      if (typeof res.session_id === "string" && /^proc_/.test(res.session_id)) {
        bg(res.session_id, "command");
        reveal([res.session_id]);
        soon();
        return true;
      }
      return false;
    }
    if (name !== "delegate_task") return false;
    if (args && args.action === "list") {
      setOpen(true, false);
      return true;
    }
    const ids = [];
    const targets = Array.isArray(res.subagent_ids) ? res.subagent_ids : [res.subagent_id || (args && args.subagent_id)];
    targets.forEach((id, i) => {
      if (typeof id !== "string" || !/^sa-[\w-]+$/.test(id)) return;
      ids.push(id);
      if (S.subs.has(id)) return;
      // Older pages may not be loaded. Open the transcript by ID without assuming a status or enabling controls.
      const goal = Array.isArray(res.goals) && res.goals[i];
      sub(id, { goal: typeof goal === "string" ? goal : "" }).state = "transcript";
    });
    if (!ids.length && res.delegation_id) {
      for (const r of S.subs.values()) if (r.delegation === res.delegation_id) ids.push(r.id);
    }
    if (!ids.length) {
      toast("Could not identify the subagent for this step.", { bad: true });
      return false;
    }
    reveal(ids);
    return true;
  }

  // steps says whether a chat step opens the sidebar.
  function opens(name, args) {
    return name === "delegate_task" || (name === "terminal" && !!(args && args.background));
  }

  async function act(fn, ok, bad, name) {
    try {
      await fn();
      if (ok) toast(ok, { ok: true, name });
      if (S.chat) { clearTimeout(S.timer); S.timer = setTimeout(() => poll(true), 400); }
    } catch (e) {
      toast((bad || "Could not do that") + ": " + e.message, { bad: true });
    }
  }

  // ago writes how long ago a step began: 8 s, 3 min, 2 h.
  function ago(s) {
    s = Math.floor(s);
    if (s < 1) return "";
    if (s < 60) return s + " s";
    if (s < 3600) return Math.round(s / 60) + " min";
    return Math.floor(s / 3600) + " h";
  }

  // nowLine is the line under a running subagent's row. A tool it runs is a
  // plain sentence with an icon and how long it has gone on; the line is a
  // button that opens the raw text Hermes sent, with a copy button. Anything
  // else is the subagent's own words.
  // lblNode is the words of a status line, with its command in monospace.
  function lblNode(line) {
    const n = el("span", "lbl");
    window.HubToolCard.drawTitle(el, n, { title: line.text, code: line.code });
    return n;
  }

  function nowLine(r) {
    if (!(r.kind === "sub" && r.tool && live.has(r.state) && r.state !== "wait" && r.state !== "hold")) return [el("div", "now", r.now || "")];
    const m = S.minis.get(r.id);
    const line = window.HubToolCard.statusLine(r.tool.name, r.tool.preview, m ? m.session.known || null : null);
    const raw = r.tool.preview; // what the tool was given (the command), never its name
    const open = S.raw.has(r.id);
    // With only the tool's name there is no raw text worth showing: no box to open.
    if (!r.tool.preview) {
      const d = el("div", "now2");
      d.append(window.HubIcons.icon(line.icon), lblNode(line));
      const w = r.tool.at ? ago((Date.now() - r.tool.at) / 1000) : "";
      if (w) d.append(el("span", "ago", w));
      return [d];
    }
    const b = el("button", "now2");
    b.type = "button";
    b.setAttribute("aria-expanded", String(open));
    b.title = "Show the raw text";
    const when = r.tool.at ? ago((Date.now() - r.tool.at) / 1000) : "";
    b.append(window.HubIcons.icon(line.icon), lblNode(line));
    if (when) b.append(el("span", "ago", when));
    const chev = window.HubIcons.icon("chev");
    chev.classList.add("chev");
    b.append(chev);
    const stop = (e) => e.stopPropagation();
    b.onclick = (e) => {
      e.stopPropagation();
      if (S.raw.has(r.id)) S.raw.delete(r.id); else S.raw.add(r.id);
      draw();
    };
    b.onkeydown = stop;
    const out = [b];
    if (open) {
      const box = el("div", "rawbox");
      const code = el("code", "", raw);
      const cp = window.HubIcons.button("copy", "Copy", "ghost ib");
      cp.onclick = async (e) => {
        e.stopPropagation();
        try {
          await navigator.clipboard.writeText(raw);
          toast("Copied");
        } catch (_) {
          toast("Could not copy: the browser did not allow it", { bad: true });
        }
      };
      cp.onkeydown = stop;
      box.onclick = stop;
      box.append(code, cp);
      out.push(box);
    }
    return out;
  }

  // rowKey says what a closed row shows apart from its clock: a row whose
  // key is the same as when it was drawn keeps its node. Open rows are drawn
  // again, since their body holds forms and a small chat.
  function rowKey(r, child) {
    let line = "";
    if (r.kind === "sub" && r.tool && live.has(r.state) && r.state !== "wait" && r.state !== "hold") {
      const m = S.minis.get(r.id);
      const l = window.HubToolCard.statusLine(r.tool.name, r.tool.preview, m ? m.session.known || null : null);
      line = l.icon + "|" + l.text + "|" + (r.tool.at && ago((Date.now() - r.tool.at) / 1000) ? 1 : 0) + "|" + S.raw.has(r.id) + "|" + r.tool.name + " " + r.tool.preview;
    }
    return JSON.stringify([child, r.id, r.kind, r.state, r.goal, r.startedAt, r.endedAt, r.model, r.tools, r.tin, r.tout, r.now, line,
      r.todo, S.subOpen.has(r.id), (S.subTodo.get(r.id) || {}).rev, subNotes(r.id)]);
  }

  // rowNode gives the node for row r: the one drawn before when nothing it
  // shows changed, else a new one.
  function rowNode(r, child) {
    if (S.open.has(r.id)) { S.nodes.delete(r.id); return row(r, child); }
    const key = rowKey(r, child);
    const old = S.nodes.get(r.id);
    if (old && old.r === r && old.key === key) return old.node;
    const node = row(r, child);
    S.nodes.set(r.id, { r, key, node });
    return node;
  }

  // tickRows moves the clocks of the running rows that are on show, and
  // nothing else: the second's tick does not build a row.
  function tickRows() {
    if (isOpen() && clocks()) draw();
  }
  function clocks() {
    let redraw = false;
    for (const [id, c] of S.nodes) {
      const r = c.r;
      if (r.endedAt || r.state === "transcript" || !c.node.isConnected) continue;
      const t = c.node.querySelector(".time");
      if (t) t.textContent = window.HubTimes.counter(Date.now() - r.startedAt);
      const a = c.node.querySelector(".now2 .ago");
      if (r.tool && r.tool.at && a) a.textContent = ago((Date.now() - r.tool.at) / 1000);
      else if (r.kind === "sub" && c.key !== rowKey(r, JSON.parse(c.key)[0])) redraw = true;
    }
    return redraw;
  }

  function row(r, child) {
    const box = el("div", "row" + (S.open.has(r.id) ? " open" : "") + (child ? " child" : ""));
    box.dataset.act = r.id;
    const head = el("div", "row-head");
    head.tabIndex = 0;
    head.setAttribute("role", "button");
    head.setAttribute("aria-expanded", String(S.open.has(r.id)));
    const end = r.endedAt || Date.now();
    const running = !r.endedAt;
    head.append(el("span", "state " + r.state), el("span", "goal", r.goal || (r.kind === "sub" ? "Subagent" : "Command")),
      el("span", "time", r.state === "transcript" ? "" : running ? window.HubTimes.counter(end - r.startedAt) : fmt((end - r.startedAt) / 1000)));
    const meta = el("div", "meta");
    const word = stateWord[r.state] || "Done";
    meta.append(el("span", "", word));
    // No clock time: the length is at the right of the row, and the chat's
    // messages carry their times.
    // A tool count only once there are tools; a command's monospace name
    // already says what it is.
    if (r.kind === "sub") {
      if (r.model) meta.append(el("span", "", r.model));
      if (r.tools > 0) meta.append(el("span", "", r.tools + (r.tools === 1 ? " tool" : " tools")));
    } else if (r.kind === "prompt") {
      meta.append(el("span", "", "Prompt"));
    }
    if (r.tin !== null || r.tout !== null) meta.append(el("span", "", k(r.tin) + " in · " + k(r.tout) + " out"));
    head.append(meta);
    // The line under the meta says what the row does now; one that only
    // repeats the state ("Running", "Done", "Finished") is left out.
    const plainNow = typeof r.now === "string" ? r.now.trim() : "";
    const repeats = !r.tool && (plainNow === word || ((r.state === "ok" || r.state === "done") && plainNow === "Finished"));
    if (!repeats) head.append(...nowLine(r));
    const flip = () => {
      if (S.open.has(r.id)) S.open.delete(r.id); else S.open.add(r.id);
      draw();
      if (S.open.has(r.id) && r.kind === "sub") soon();
    };
    // A click that ends a text selection is not a tap: it leaves the card as it is.
    head.onclick = () => {
      const sel = window.getSelection && window.getSelection();
      if (sel && !sel.isCollapsed && String(sel).trim()) return;
      flip();
    };
    head.onkeydown = (e) => { if (e.key === "Enter" || e.key === " ") { e.preventDefault(); flip(); } };
    box.append(head);
    if (r.kind === "sub" && r.todo) box.append(subPlan(r));
    if (S.open.has(r.id)) box.append(body(r));
    return box;
  }

  // The notes of a subagent's own list that are open: its keys in S.noteOpen start with "s:ID:".
  const subNotes = (id) => [...S.noteOpen].filter((k) => k.startsWith("s:" + id + ":"));

  // subPlan is a subagent's own list in its row: collapsed to its counts and
  // current item, open to the whole tree.
  function subPlan(r) {
    const expanded = S.subOpen.has(r.id);
    const mine = S.subTodo.get(r.id);
    const pre = "s:" + r.id + ":";
    return window.HubTodo.line(r.todo, { el, expanded, items: mine ? mine.items : null, names: window.HubPeer.names,
      open: { has: (id) => S.noteOpen.has(pre + id) },
      flip: (id) => { toggle(S.noteOpen, pre + id); draw(); },
      toggle: () => { toggle(S.subOpen, r.id); draw(); if (S.subOpen.has(r.id)) soon(); } });
  }

  function toggle(set, v) {
    if (set.has(v)) set.delete(v); else set.add(v);
  }

  // planNode is the Plan section: the node drawn before while nothing it
  // shows changed (the list, the names of the subagents it names, what is
  // open), else a new one. null when the chat has no list.
  function planNode() {
    if (!S.plan || !S.plan.items.length) return null;
    const items = S.plan.items;
    const names = items.map((i) => i.owner && window.HubTodo.ownerName(i.owner, window.HubPeer.names));
    const key = JSON.stringify([items, names, S.planAll, [...S.noteOpen].filter((k) => k.startsWith("p:"))]);
    if (S.planDrawn && S.planDrawn.key === key) return S.planDrawn.node;
    const node = window.HubTodo.plan(items, { el, names: window.HubPeer.names, all: S.planAll,
      open: { has: (id) => S.noteOpen.has("p:" + id) },
      flip: (id) => { toggle(S.noteOpen, "p:" + id); draw(); },
      flipAll: () => { S.planAll = !S.planAll; draw(); } });
    S.planDrawn = { key, node };
    return node;
  }

  // drawStrip paints the line above the message box: the item in progress, how far
  // the plan is and a tap that opens it. Nothing shows without a list, or when every item is done or cancelled.
  function drawStrip() {
    const b = $("todostrip");
    const info = S.chat && S.plan ? window.HubTodo.stripInfo(S.plan.items) : null;
    if (!info) { b.hidden = true; S.stripKey = ""; return; }
    const key = JSON.stringify(info);
    b.hidden = false;
    if (key === S.stripKey) return;
    S.stripKey = key;
    const bar = el("span", "pbar");
    const fill = el("i");
    fill.style.width = info.pct + "%";
    bar.append(fill);
    const chev = window.HubIcons.icon("chev");
    chev.classList.add("go");
    b.replaceChildren(window.HubTodo.icon(info.status), el("span", "cur", info.text), bar, el("span", "cnt", info.count), chev);
    b.title = "Open the plan in Activity";
    b.setAttribute("aria-label", "Plan: " + info.text + ", " + info.count + " done. Open the plan");
  }

  // revealPlan opens the sidebar on the Plan.
  function revealPlan() {
    if (!S.chat) return;
    setOpen(true, false);
    draw();
    const body = $("actbody");
    const plan = $("plan");
    // The Plan is the first thing in the panel, so opening at it is the top.
    if (plan) body.scrollTop = 0;
  }

  function body(r) {
    const chat = S.chat;
    const b = el("div", "row-body");
    for (const [id, a] of S.approvals) if (a.sub === r.id) b.append(approvalBox(id, a.p));
    if (r.result && !live.has(r.state) && r.kind !== "sub") b.append(el("div", "result", r.result));
    const running = live.has(r.state);
    if (r.kind === "sub") {
      const m = panel(r);
      m.form.hidden = !(running && r.steer);
      b.append(m.node);
    }
    const lines = r.kind === "sub" ? [] : r.tail;
    if (lines.length) {
      const tail = el("div", "tail");
      for (const [kind, text] of lines) {
        tail.append(el("div", "line" + (kind ? " " + kind : ""), kind === "think" ? "… " + text : kind === "t" ? "▸ " + text : text));
      }
      b.append(tail);
      requestAnimationFrame(() => { tail.scrollTop = tail.scrollHeight; });
    } else if (r.kind === "prompt" && live.has(r.state)) {
      b.append(el("div", "result muted", "The reply comes when it is done."));
    }
    const acts = el("div", "acts");
    if (r.kind === "sub" && running) {
      const p = el("button", "", S.paused ? "Resume" : "Pause");
      p.type = "button";
      p.title = S.paused ? "Let Talaria start new subagents again" : "Stop Talaria from starting new subagents on this backend. Running ones go on.";
      p.onclick = () => act(async () => {
        const got = await api("POST", chat.base + "/subagents-paused", { paused: !S.paused });
        S.paused = !!(got && got.paused);
        draw();
      }, S.paused ? "Subagents can start again." : "Paused. Running subagents go on.", S.paused ? "Could not resume" : "Could not pause");
      acts.append(p);
    }
    if (r.kind === "command" && (r.output || r.tail.length)) {
      const o = el("button", "", "Full output");
      o.type = "button";
      o.onclick = () => ctx.showText(r.command || r.goal, r.output || r.tail.map((l) => l[1]).join("\n"));
      acts.append(o);
    }
    if (r.kind === "sub" && !running) {
      const o = el("button", "", "Open full transcript");
      o.type = "button";
      o.onclick = () => fullSteps(r);
      acts.append(o);
    }
    if (r.kind === "prompt" && !running) {
      const o = el("button", "", "Open chat");
      o.type = "button";
      o.title = "Open the full transcript of this background prompt";
      o.onclick = () => { location.hash = "#/s/" + encodeURIComponent(chat.backend) + "/" + encodeURIComponent(r.id); };
      acts.append(o);
    }
    if (running && r.kind !== "prompt") {
      const stop = el("button", "danger-text", "Stop");
      stop.type = "button";
      stop.onclick = () => {
        stop.disabled = true;
        const path = r.kind === "sub" ? "/subagents/" : "/processes/";
        // A subagent stops through its panel, so its unread messages come back into its box.
        const m = r.kind === "sub" ? S.minis.get(r.id) : null;
        act(() => (m ? m.session.stop() : api("POST", chat.base + path + encodeURIComponent(r.id) + "/stop")), "Stopped", "Could not stop it")
          .finally(() => { stop.disabled = false; });
      };
      acts.append(stop);
    }
    if (acts.children.length) b.append(acts);
    return b;
  }

  // fullSteps shows every step of an ended subagent in a dialog, without
  // the height of the row.
  function fullSteps(r) {
    if (document.querySelector("dialog.steps")) return;
    const d = el("dialog", "picker steps");
    d.append(el("h2", "", r.goal || "Subagent"));
    const m = makePanel(r, true);
    m.session.ended(miniInfo(r).end || null);
    const body = el("div", "pbody");
    body.append(m.node);
    const foot = el("div", "pfoot");
    const shut = el("button", "primary", "Close");
    shut.type = "button";
    shut.onclick = () => d.close();
    foot.append(shut);
    d.append(body, foot);
    d.addEventListener("close", () => { if (m.stream) m.stream.close(); m.scroll.dispose(); d.remove(); });
    document.body.append(d);
    d.showModal();
    m.stream = m.session.listen();
  }

  function approvalBox(id, p) {
    const chat = S.chat;
    const c = el("div", "confirm");
    const what = firstLine(p.command) || p.description || "this";
    c.append(el("span", "", "Allow " + what + "?"));
    const src = p.grant_source ? String(p.grant_source) : "";
    const names = { once: "Allow once", session: src ? "Allow code from " + src + " in this chat" : "Allow in this chat", always: src ? "Always allow code from " + src : "Always allow", source: src ? "Allow code from " + src + " in this chat" : "Allow code from this source in this chat", device: "Allow on this computer", deny: "Deny" };
    const choices = Array.isArray(p.choices) && p.choices.length ? p.choices : ["once", "session", "always", "deny"];
    const btns = [];
    for (const ch of choices) {
      const btn = el("button", ch === "once" ? "primary" : ch === "deny" ? "danger-text" : "", names[ch] || ch);
      btn.type = "button";
      btn.onclick = () => {
        for (const x of btns) x.disabled = true;
        act(async () => {
          await api("POST", chat.base + "/prompts/" + encodeURIComponent(id) + "/answer", { choice: ch });
          settle(id);
          draw();
        }, ch === "deny" ? "Denied" : "Allowed", "Could not answer").finally(() => { for (const x of btns) x.disabled = false; });
      };
      btns.push(btn);
      c.append(btn);
    }
    return c;
  }

  function list(rows) {
    const byParent = new Map();
    const ids = new Set(rows.map((r) => r.id));
    for (const r of rows) {
      const p = r.parentId && ids.has(r.parentId) ? r.parentId : "";
      if (!byParent.has(p)) byParent.set(p, []);
      byParent.get(p).push(r);
    }
    for (const l of byParent.values()) l.sort((a, b) => a.startedAt - b.startedAt);
    return byParent;
  }

  // finTotal is how many finished subagents and commands the chat has, the ones not loaded yet too.
  function finTotal() { return S.fin.subagents.total + S.fin.processes.total; }

  // moreNode is the control at the end of the finished list that loads the next page: the panel's own "Show N
  // done" link (todo.js plan-fold), saying how many come. Nothing is read until it is pressed.
  function moreNode(done) {
    const left = (kind, loaded) => (S.fin[kind].next ? Math.max(0, S.fin[kind].total - loaded) : 0);
    const subs = done.filter((r) => r.kind === "sub").length, cmds = done.filter((r) => r.kind === "command").length;
    const n = Math.min(finishedPage, left("subagents", subs)) + Math.min(finishedPage, left("processes", cmds));
    if (!n) return null;
    if (!S.moreBtn) {
      S.moreBtn = el("button", "plan-fold");
      S.moreBtn.type = "button";
      S.moreBtn.onclick = () => loadMore();
    }
    S.moreBtn.textContent = "Show " + n + " more done";
    S.moreBtn.disabled = S.finBusy;
    return S.moreBtn;
  }

  // loadMore reads the page after the loaded ones of each list that has more, when the user asks.
  async function loadMore() {
    const chat = S.chat;
    if (!chat || S.finBusy) return;
    S.finBusy = true;
    draw();
    // The finished list runs newest first, so the older pages join below the rows, where the button was.
    const box = $("actbody"), was = box.scrollTop;
    try {
      for (const kind of ["subagents", "processes"]) {
        const f = S.fin[kind];
        if (!f.next) continue;
        const pg = await api("GET", chat.base + "/activity/more?kind=" + kind + "&after=" + encodeURIComponent(f.next));
        if (chat !== S.chat) return;
        merge({ subagents: pg.subagents || [], processes: pg.processes || [] }, true);
        f.paged = true;
        f.next = pg.next || "";
        f.total = pg.total || f.total;
      }
    } catch (e) {
      if (chat !== S.chat) return;
      // A cursor the owner refused (the list moved on a restart) starts over from the fresh first page's.
      if (!e.network) for (const f of Object.values(S.fin)) f.paged = false;
      toast("Could not load more: " + e.message);
    } finally {
      if (chat === S.chat) {
        S.finBusy = false;
        draw();
        box.scrollTop = was;
      }
    }
  }

  // section draws a titled list. The count is the rows of the section, the children of a subagent too, or the
  // chat's total when more is said to be (the finished ones come a page at a time).
  function section(body, title, rows, tree, total, newestFirst) {
    if (!rows.length) return;
    let h = S.heads.get(title);
    if (!h) { h = el("div", "sec", title); S.heads.set(title, h); }
    const count = Math.max(rows.length, total || 0);
    if (h.count !== count) { h.count = count; h.replaceChildren(title, el("span", "c", String(count))); }
    body.push(h);
    const add = (r, depth) => {
      body.push(rowNode(r, depth > 0));
      for (const c of (tree && tree.get(r.id)) || []) add(c, depth + 1);
    };
    const top = tree ? rows.filter((r) => !r.parentId || !rows.some((x) => x.id === r.parentId)) : rows;
    for (const r of top.sort((a, b) => (newestFirst ? b.startedAt - a.startedAt : a.startedAt - b.startedAt))) add(r, 0);
  }

  function totals(rows) {
    let i = 0, o = 0, known = false;
    for (const r of rows) {
      if (typeof r.tin === "number") { i += r.tin; known = true; }
      if (typeof r.tout === "number") { o += r.tout; known = true; }
    }
    return { i, o, known };
  }

  // tokenText says what the subagents used, and how many run and finished.
  // Tokens come when a subagent finishes: with none counted yet it leaves
  // them out and does not claim 0.
  function tokenText(t, running, finished) {
    const counts = running || finished ? running + " running, " + finished + " finished" : "";
    if (!t.known) return counts ? [counts] : [];
    const state = counts ? " · " + counts : "";
    return [el("b", "", k(t.i)), " in · ", el("b", "", k(t.o)), " out", running ? " so far" + state : ""];
  }

  // draw paints the top bar's count and tokens, and the sidebar.
  function draw() {
    if (!S.chat) return;
    drawTokens();
    drawStrip();
    if (ctx.drawn) ctx.drawn();
    const subs = [...S.subs.values()], bgs = [...S.bgs.values()];
    const liveSub = subs.filter((r) => live.has(r.state)).length, liveBg = bgs.filter((r) => live.has(r.state)).length;
    const n = liveSub + liveBg;
    const c = $("actcount");
    c.textContent = String(n);
    c.hidden = n === 0;
    $("actbtn").title = n ? n + " running beside this chat" : "Subagents and background work of this chat";
    if (!isOpen()) return;
    const rows = [...subs.filter((r) => r.state !== "transcript"), ...bgs];
    const sum = $("actsum");
    const finished = Math.max(rows.length - liveSub - liveBg, finTotal());
    const sumKey = JSON.stringify([finished, liveSub + liveBg, S.paused, S.error, S.netErr && window.HubNet.quiet(), totals(rows)]);
    if (sumKey !== S.sumKey) {
      S.sumKey = sumKey;
      sum.replaceChildren();
      // The line is the tokens of the subagents and /bg prompts; commands use none, so
      // a chat with only commands has no line to show.
      if (rows.some((r) => r.kind !== "command")) sum.append(...tokenText(totals(rows), liveSub + liveBg, finished));
      if (S.paused) sum.append(el("div", "warn", "New subagents are paused on this backend."));
      if (S.error) sum.append(el("div", "bad", "Could not load activity: " + S.error));
      else if (S.netErr && window.HubNet.quiet()) sum.append(el("div", "quiet", "Reconnecting\u2026"));
    }
    const body = $("actbody");
    const top = body.scrollTop;
    // A small chat loses its place when its row is drawn again: keep it.
    for (const m of S.minis.values()) {
      const n = m.log;
      if (n.isConnected) { m.top = n.scrollTop; m.end = m.scroll.pinned(); }
    }
    const focus = document.activeElement && body.contains(document.activeElement) && /^(INPUT|TEXTAREA)$/.test(document.activeElement.tagName)
      ? { row: document.activeElement.closest("[data-act]"), value: document.activeElement.value, pos: document.activeElement.selectionStart }
      : null;
    const out = [];
    for (const r of subs) if (r.state === "transcript") out.push(rowNode(r, false));
    const plan = planNode();
    if (plan) out.push(plan);
    // Subagents and background commands share one list, by start time: running first (oldest first), then finished (newest first).
    const now = rows.filter((r) => live.has(r.state));
    const tree = list(rows);
    // A child goes with its parent's section, so the tree stays whole.
    const all = new Map(rows.map((r) => [r.id, r]));
    const rootOf = (r) => { let x = r; const seen = new Set(); while (x.parentId && all.has(x.parentId) && !seen.has(x.id)) { seen.add(x.id); x = all.get(x.parentId); } return x; };
    const liveRoots = new Set(now.map((r) => rootOf(r).id));
    const nowRows = rows.filter((r) => liveRoots.has(rootOf(r).id));
    section(out, "Running", nowRows, tree);
    const done = rows.filter((r) => !liveRoots.has(rootOf(r).id));
    section(out, "Finished", done, tree, finTotal(), true);
    const more = moreNode(done);
    if (more) out.push(more);
    if (!out.length) {
      const text = "No subagents or background commands in this chat yet.";
      let e = S.heads.get(text);
      if (!e) { e = el("div", "empty", text); S.heads.set(text, e); }
      out.push(e);
    }
    // Put the nodes in place, moving only what is not where it belongs, so
    // a row that did not change is not touched.
    let at = body.firstChild;
    for (const n of out) {
      if (n === at) at = at.nextSibling;
      else body.insertBefore(n, at);
    }
    while (at) { const nx = at.nextSibling; body.removeChild(at); at = nx; }
    for (const id of [...S.nodes.keys()]) if (!out.includes(S.nodes.get(id).node)) S.nodes.delete(id);
    clocks();
    for (const m of S.minis.values()) {
      const n = m.log;
      if (n.isConnected) n.scrollTop = m.end ? n.scrollHeight : m.top;
    }
    follow();
    body.scrollTop = top;
    if (focus && focus.row) {
      const again = body.querySelector('[data-act="' + CSS.escape(focus.row.dataset.act) + '"] input, [data-act="' + CSS.escape(focus.row.dataset.act) + '"] textarea');
      if (again) { again.value = focus.value; again.focus(); try { again.setSelectionRange(focus.pos, focus.pos); } catch (_) { /* not text */ } }
    }
  }

  // drawTokens shows this turn's tokens and the chat's totals. On a phone
  // the parts in .long are hidden.
  function drawTokens() {
    const box = $("tok");
    const u = S.usage || (S.chat && S.chat.info && S.chat.info.usage) || null;
    const chatIn = u ? (u.prompt || u.input || 0) : 0;
    const chatOut = u ? (u.output || 0) : 0;
    if (!S.turn && !chatIn && !chatOut) { box.hidden = true; return; }
    box.hidden = false;
    const long = (text) => el("span", "long", text);
    const line = $("tokturn");
    line.replaceChildren();
    if (S.turn) {
      if (typeof S.turn.input === "number") line.append(el("b", "", k(S.turn.input)), " in · ");
      line.append(el("b", "", k(S.turn.output)), " out", long(S.running ? " this turn" : " last turn"));
    } else {
      line.append(el("b", "", k(chatIn)), " in · ", el("b", "", k(chatOut)), " out", long(" in this chat"));
    }
    const sub = $("toksub");
    sub.replaceChildren();
    const parts = [];
    if (S.turn && (chatIn || chatOut)) parts.push(["chat " + k(chatIn) + " in · " + k(chatOut) + " out", false]);
    if (u && typeof u.cache_hit_pct === "number") parts.push([u.cache_hit_pct + "% cached", true]);
    if (u && typeof u.avg_tps === "number" && u.avg_tps > 0) parts.push([Math.round(u.avg_tps) + " tok/s", false]);
    // A separator goes with the part after it, inside .long for a long
    // part, so a phone never shows one at the start.
    let any = false, short = false;
    for (const [text, isLong] of parts) {
      if (isLong) sub.append(long((any ? " · " : "") + text));
      else {
        if (short) sub.append(" · ");
        else if (any) sub.append(long(" · "));
        sub.append(text);
        short = true;
      }
      any = true;
    }
    sub.hidden = !parts.length;
  }

  function init() {
    $("actbtn").onclick = () => setOpen(!isOpen(), true);
    $("actclose").onclick = () => setOpen(false, true);
    $("todostrip").onclick = () => revealPlan();
    document.addEventListener("visibilitychange", () => { if (!document.hidden && S.chat) soon(); });
    show(null);
  }

  // background starts a /bg prompt from the message box.
  async function background(text) {
    const chat = S.chat;
    if (!chat) return;
    const got = await api("POST", chat.base + "/background", { text });
    if (chat !== S.chat || !got || !got.task_id) return;
    event("background.start", { task_id: got.task_id, text, started_at: Date.now() / 1000 });
    reveal([got.task_id]);
  }

  init();
  // view and restore keep the sidebar as it was across a reload.
  const view = () => ({ open: isOpen(), rows: [...S.open], top: $("actbody").scrollTop });
  function restore(v) {
    if (!v || !S.chat) return;
    for (const id of v.rows || []) S.open.add(id);
    setOpen(!!v.open, false);
    draw();
    $("actbody").scrollTop = v.top || 0;
  }

  // liveModels are the models of the chat's running subagents.
  const liveModels = () => S.chat ? [...S.subs.values()].filter((r) => live.has(r.state)).map((r) => r.model) : [];

  // goalOf is the goal of a subagent of the open chat by its id, "" when
  // the chat does not list it (any more).
  function goalOf(id) {
    if (!id || !S.chat) return "";
    const r = S.subs.get(id);
    return r && r.kind === "sub" && r.goal ? r.goal : "";
  }

  // goalIds lists the subagents that have a goal, to tell when the names changed.
  function goalIds() {
    return [...S.subs.values()].filter((r) => r.kind === "sub" && r.goal).map((r) => r.id);
  }

  return { pushed, panel: (r, full) => makePanel(r, full), stays, revealPlan, goalOf, goalIds, view, restore, show, event: (kind, p) => { if (S.chat && event(kind, p)) draw(); }, opens, fromTool, background, liveModels,
    running: (on) => { S.running = !!on; draw(); }, usage: (u) => { if (u) { S.usage = u; draw(); } } };
};
