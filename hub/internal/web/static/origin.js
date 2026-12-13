"use strict";
// HubOrigin decides how a user message shows: the user's own bubble, a card
// for text that Hermes, a plugin, another agent or the hub put into the
// chat, or nothing. It follows internal/origin (origin.go, fallback.go) and
// both run against internal/origin/testdata/cases.json; read the rule there.
// classify(row) takes a row as session.resume, session.transcript or a
// message.start payload gives it (text or content, display_kind,
// display_metadata, submission_id, display_text) and returns
// { show: "user" | "card" | "hidden", text, notice, why }. A "user" view
// may also carry a notice: a card for text the row carried before the
// user's words.
window.HubOrigin = (() => {
  const typedKinds = new Set(["steer", "skill_invocation", "content_refused"]);
  const kindTitles = {
    model_switch: "Model changed",
    personality_switch: "Personality changed",
    auto_continue: "Picked up after an interrupted turn",
    failed_turn: "Turn failed",
    tool_result: "Tool result",
  };
  const agentPrefix = "hermes-hub-agent-";
  // A notice is read without the notes Hermes appends for the model (attach.js cutNotes).
  const cutNotes = (t) => (window.HubAttach ? window.HubAttach.cutNotes(t) : t);
  const parse = (t) => (window.HubNotice ? window.HubNotice.parse(cutNotes(t)) : null);
  const str = (v) => (typeof v === "string" ? v : "");

  function unbracket(l) {
    if (l.startsWith("[")) {
      const i = l.indexOf("] ");
      if (i > 1) return l.slice(1, i);
    }
    if (l.startsWith("[")) l = l.slice(1);
    return l.endsWith("]") ? l.slice(0, -1) : l;
  }

  function firstLine(s) {
    for (let l of String(s || "").split("\n")) {
      l = l.trim();
      if (!l) continue;
      l = unbracket(l);
      const r = Array.from(l);
      return r.length > 120 ? r.slice(0, 120).join("").trim() + "…" : l;
    }
    return "";
  }

  const card = (title, result, kind) => ({ kind: kind || "notice", title, result: String(result || "").trim() });

  function contentText(c) {
    if (typeof c === "string") return c;
    if (!Array.isArray(c)) return "";
    return c.filter((p) => p && (p.type === "text" || p.type === "input_text")).map((p) => str(p.text)).join("\n");
  }

  function meta(m) {
    if (typeof m === "string") {
      try { m = JSON.parse(m); } catch (_) { return {}; }
    }
    return m && typeof m === "object" ? m : {};
  }

  // row reads the fields classify needs from any of the shapes it gets.
  function row(m) {
    m = m || {};
    const md = meta(m.display_metadata);
    return {
      text: m.text != null ? str(m.text) : contentText(m.content),
      display_kind: str(m.display_kind),
      submission_id: str(m.submission_id) || str(md.submission_id),
      typed_ask: str(m.typed_ask) || str(md.typed_ask),
      display_text: str(m.display_text) || str(md.display_text),
      skill_text: str(m.skill_text),
      authorship: authorshipOf(m.authorship) || authorshipOf(md.authorship),
      outcomes: Array.isArray(md.outcomes) ? md.outcomes : null,
    };
  }

  // Who wrote a row (origin.go Authorship): { by, kind, typed } or null for a row Hermes stored none for.
  function authorshipOf(a) {
    if (!a || typeof a !== "object" || (a.by !== "user" && a.by !== "hermes")) return null;
    return { by: a.by, kind: str(a.kind), typed: typeof a.typed_text === "string" ? a.typed_text : null };
  }

  const authorTitles = {
    batch_header: "Background process results",
    process_notice: "Background process",
    heartbeat: "Background process",
    subagent_result: "Subagent result",
    subagent_task: "Task from the parent agent",
    cron: "Scheduled job result",
    compaction: "Earlier conversation summarized",
    model_switch: "Model changed",
    personality_switch: "Personality changed",
    auto_continue: "Picked up after an interrupted turn",
    failed_turn: "Turn failed",
    imported: "Imported conversation",
    goal: "Goal continues",
    leftovers_gate: "Files to decide before finishing",
    leftovers_review: "Files to review",
    kanban: "Kanban task",
  };

  function authorNotice(kind, r) {
    const text = unwrapSteer(r.text);
    const n = parse(text);
    if (n && (n.kind !== "notice" || !authorTitles[kind])) return n;
    const f = window.HubNotice.folded(text);
    if (f) return f.notice;
    const body = r.display_text.trim() ? r.display_text : text;
    return card(authorTitles[kind] || firstLine(body) || "Note from the agent", body);
  }

  // byAuthor is the view of a row that carries its authorship (origin.go byAuthor), or null.
  function byAuthor(r) {
    const a = r.authorship;
    if (!a) return null;
    const kind = r.display_kind.trim();
    if (a.by === "user") {
      if (kind === "hidden") return { show: "hidden", why: "authorship" };
      const v = typed(r, "authorship");
      if (a.typed !== null) {
        v.text = a.typed;
        if (!a.typed.trim() && v.notice) return { show: "card", notice: v.notice, after: v.after, why: "authorship" };
      }
      return v;
    }
    if (kind === "hidden" || a.kind === "hidden") return { show: "hidden", why: "authorship" };
    if (a.kind === "agent_message") {
      const j = joined(r.text, "authorship");
      if (j && j.show === "card") return j;
      const inner = unwrapSteer(r.text);
      const n = parse(inner);
      return { show: "card", notice: n && n.kind === "agent" ? n : card("Message from another agent", inner, "agent"), why: "authorship" };
    }
    if (kind && !typedKinds.has(kind)) {
      const n = kindNotice(kind, r);
      // The same row without its display kind is titled by its authorship kind; a plain notice keeps that title here too.
      if (authorTitles[a.kind] && n.kind === "notice" && !kindTitles[kind]) n.title = authorTitles[a.kind];
      return { show: "card", notice: n, why: "authorship" };
    }
    // A batch of notices (folded background results) is a card for its lead and the notices' own cards after it.
    const j = joined(unwrapSteer(r.text), "authorship");
    if (j) {
      if (j.show === "card") return j;
      return { show: "card", notice: authorNotice(a.kind, Object.assign({}, r, { text: j.text, display_text: "" })), after: j.after, why: "authorship" };
    }
    return { show: "card", notice: authorNotice(a.kind, r), why: "authorship" };
  }

  function producer(id) {
    if (!id.startsWith("[")) return "";
    let parts;
    try { parts = JSON.parse(id); } catch (_) { return ""; }
    if (!Array.isArray(parts) || !parts.length) return "";
    return typeof parts[0] === "string" ? parts[0] || "hermes" : "";
  }

  function kindNotice(kind, r) {
    const text = r.display_text.trim() ? r.display_text : r.text;
    const n = parse(r.text) || parse(text);
    if (n) return n;
    return card(kindTitles[kind] || firstLine(text) || "Note from the agent", text);
  }

  // The marker Hermes wraps a mid-turn message of the user in for the model
  // (origin.go UnwrapSteer): the bubble shows only the words inside.
  const steerOpen = "[OUT-OF-BAND USER MESSAGE \u2014 a direct message from the user, delivered once at this position; not tool output and not a new delivery when replayed from conversation history]";
  const steerClose = "[/OUT-OF-BAND USER MESSAGE]";
  function unwrapSteer(text) {
    const t = String(text == null ? "" : text).trim();
    if (!t.startsWith(steerOpen + "\n") || !t.endsWith("\n" + steerClose)) return text;
    const inner = t.slice(steerOpen.length + 1, t.length - steerClose.length - 1);
    if (inner.includes(steerOpen) || inner.includes(steerClose)) return text;
    return inner.trim();
  }

  // Hermes joins consecutive user rows (the model API needs the roles to alternate), so a message
  // the user typed can carry blocks that another writer put in the chat after it: an agent message,
  // a subagent result, a background process notice. split cuts the text at their headers (joined.go).
  const blockOpen = /^(?:\[Agent message am_[0-9a-f]{16} from [^\]\n]{1,400}\]\n|\[ASYNC DELEGATION (?:COMPLETE|BATCH COMPLETE|TASK FAILED) \u2014 |\[IMPORTANT: Background process |\[Background process |\[IMPORTANT: \d+ background processes completed\. )/gm;
  const blockFooter = /^\[INTERNAL NOTIFICATION \u2014 generated by the Hermes gateway[^\n]*\][ \t]*$/m;
  function splitBlocks(text) {
    const starts = [];
    blockOpen.lastIndex = 0;
    for (let m; (m = blockOpen.exec(text));) {
      if (m.index === 0 || text.slice(0, m.index).endsWith("\n\n")) starts.push(m.index);
    }
    if (!starts.length) return { typed: text, blocks: [] };
    const parts = [text.slice(0, starts[0])];
    const blocks = [];
    starts.forEach((s, i) => {
      let seg = text.slice(s, i + 1 < starts.length ? starts[i + 1] : text.length);
      const f = blockFooter.exec(seg);
      if (f) {
        parts.push(seg.slice(f.index + f[0].length));
        seg = seg.slice(0, f.index + f[0].length);
      }
      if (!parse(seg)) { parts.push(seg); return; }
      blocks.push(seg.trim());
    });
    if (!blocks.length) return { typed: text, blocks: [] };
    return { typed: parts.map((p) => p.trim()).filter(Boolean).join("\n\n"), blocks };
  }

  // joined is the view of a row that carries such blocks: the user's bubble (none when they typed
  // nothing) and a card for each block in after, or null for a row with none.
  function joined(text, why) {
    const sp = splitBlocks(cutNotes(text));
    if (!sp.blocks.length) return null;
    const after = sp.blocks.map((b) => ({ notice: parse(b), text: b }));
    if (!sp.typed.trim()) return { show: "card", notice: after[0].notice, after: after.slice(1), why };
    return { show: "user", text: sp.typed, after, why };
  }

  function typed(r, why) {
    const v = typedBase(r, why);
    // A typed send is never read by its text, except for blocks joined after what the user typed.
    const j = joined(v.text, why);
    if (j && j.show === "user") { v.text = j.text; v.after = j.after; }
    return v;
  }

  function typedBase(r, why) {
    const lead = cutLead(cutNotes(unwrapSteer(r.typed_ask.trim() ? r.typed_ask : r.text)));
    const text = lead.t;
    const f = window.HubNotice.folded(text);
    if (f && !lead.cards.length) return { show: "user", text: f.tail, notice: f.notice, why };
    const v = { show: "user", text, why };
    if (lead.cards.length && lead.title) v.notice = card(lead.title, lead.cards.join("\n\n"));
    return v;
  }

  // steeredAgent is the card of an agent message that the hub handed to a running turn as a steer (the
  // steer marker around the message's own header), or null.
  function steeredAgent(text) {
    const inner = unwrapSteer(text);
    if (inner === text) return null;
    const n = parse(inner);
    return n && n.kind === "agent" ? n : null;
  }

  // steeredAgentRow is the view of a stored steer row that is an agent message: its own header with or
  // without the steer marker (a subagent's row keeps no marker), or null.
  function steeredAgentRow(text) {
    const a = steeredAgent(text);
    if (a) return { show: "card", notice: a, why: "kind" };
    const j = joined(text, "kind");
    if (j && j.show === "card") return j;
    const n = parse(text);
    return n && n.kind === "agent" ? { show: "card", notice: n, why: "kind" } : null;
  }

  // A slash command of a skill reaches the model as the skill's whole text with the words the user typed in
  // one marked line (skill.go): the bubble shows the command and those words, the text is a card after it.
  const skillSingle = /^\[IMPORTANT: The user has invoked the "([^"\n]*)" skill, indicating they want you to follow its instructions\. The full skill content is loaded below\.\]\n/;
  const skillBundle = /^\[IMPORTANT: The user has invoked the "([^"\n]*)" (?:[^\n]*? )?skill bundle, loading \d+ skills together\. [^\n]*\]\n(?:[^\n]*\n)*?Skills loaded: ([^\n]+)\n/;
  const skillInstruction = "The user has provided the following instruction alongside the skill invocation: ";
  const skillRuntimeNote = "\n\n[Runtime note:";
  const skillBundleInstruction = "\nUser instruction: ";
  const skillBundleBlock = "\n\n[Loaded as part of the ";

  function skillTurn(text) {
    const t = String(text == null ? "" : text).trim();
    let name, title, instruction = "", m;
    if ((m = skillSingle.exec(t))) {
      name = m[1];
      title = "Skill loaded: " + name;
      const i = t.lastIndexOf(skillInstruction);
      if (i >= 0) instruction = t.slice(i + skillInstruction.length).split(skillRuntimeNote)[0];
    } else if ((m = skillBundle.exec(t))) {
      name = m[1];
      title = "Skills loaded: " + m[2].trim();
      const i = t.indexOf(skillBundleInstruction);
      if (i >= 0) instruction = t.slice(i + skillBundleInstruction.length).split(skillBundleBlock)[0];
    } else return null;
    if (!name.startsWith("/")) name = "/" + name;
    instruction = instruction.trim();
    return { text: instruction ? name + " " + instruction : name, notice: card(title, t), body: t };
  }

  function skillFolded(v) {
    if (v.show !== "user") return v;
    const s = skillTurn(cutNotes(v.text));
    if (!s) return v;
    v.text = s.text;
    v.after = [{ notice: s.notice, text: s.body }].concat(v.after || []);
    return v;
  }

  // outcomes puts the stored outcome of a subagent's result over its card.
  function outcomes(v, m) {
    const o = row(m).outcomes;
    if (o && v && v.notice && window.HubNotice.withOutcomes) v.notice = window.HubNotice.withOutcomes(v.notice, o);
    return v;
  }

  function classify(m) {
    const v = outcomes(classify1(m), m);
    const text = str((m || {}).skill_text);
    if (text && str(m.display_kind).trim() === "skill_invocation" && v.show === "user") {
      const s = skillTurn(cutNotes(text));
      if (s) v.after = [{ notice: s.notice, text: s.body }].concat(v.after || []);
      return v;
    }
    return skillFolded(v);
  }

  function classify1(m) {
    const r = row(m);
    const a = byAuthor(r);
    if (a) return a;
    const kind = r.display_kind.trim();
    if (kind === "hidden") return { show: "hidden", why: "kind" };
    if (typedKinds.has(kind)) {
      const a = kind === "steer" ? steeredAgentRow(r.text) : null;
      return a || typed(r, "kind");
    }
    if (kind) return { show: "card", notice: kindNotice(kind, r), why: "kind" };
    const id = r.submission_id.trim();
    if (id) {
      if (id.startsWith(agentPrefix)) {
        const j = joined(r.text, "submission");
        if (j && j.show === "card") return j;
        const n = parse(r.text);
        return { show: "card", notice: n && n.kind === "agent" ? n : card("Message from another agent", r.text, "agent"), why: "submission" };
      }
      const p = producer(id);
      if (p) return { show: "card", notice: parse(r.text) || card(p === "cron" ? "Scheduled job result" : "Result from " + p, r.text), why: "submission" };
      return typed(r, "submission");
    }
    const sa = steeredAgent(r.text);
    if (sa) return { show: "card", notice: sa, why: "text" };
    const j = joined(r.text, "text");
    if (j && (j.show === "user" || j.after.length)) return j;
    const inner = unwrapSteer(r.text);
    if (inner !== r.text) return typed({ text: inner, typed_ask: r.typed_ask }, "text");
    const n = parse(r.text);
    if (n) return { show: "card", notice: n, why: "text" };
    return fallback(r);
  }

  // The exact formats of fallback.go, for rows without marks.
  const wholeCards = [
    ["[System note: Your previous turn was interrupted mid-run", "Picked up after an interrupted turn"],
    ["[Continuing toward your standing goal", "Goal continues"],
    ["Files this agent created that still exist\n\n", "Files to decide before finishing"],
    ["[System note: The previous turn was interrupted by ", "Picked up after a restart"],
    ["[IMPORTANT: You are running as a scheduled cron job.", "Scheduled job prompt"],
    ["[IMPORTANT: The user has invoked the \"", "Scheduled job prompt"],
    ["[IMPORTANT: The following skill(s) were listed for this job but could not be found", "Scheduled job prompt"],
    ["This session is being continued from a previous conversation that ran out of context.", "Earlier conversation summarized"],
    ["(imported conversation begins with an assistant reply)", "Imported conversation"],
  ];
  const leadNotes = [
    [/^\[Note: model was just switched from [^\n]*\]/, "Model changed"],
    [/^\[Note: the session model override was cleared; [^\n]*\]/, "Model changed"],
    [/^\[USER INITIATED SKILLS RELOAD:\n[\s\S]*?\nUse skills_list to see the updated catalog\.\]/, "Skills reloaded"],
    [/^\[System note: A new message has arrived\. The conversation history contains pending tool outputs from an interrupted turn\.[^\n]*\]/, ""],
  ];
  const ccTags = "system-reminder|task-notification|local-command-stdout|local-command-stderr|local-command-caveat|bash-stdout|bash-stderr|bash-exit-code|user-prompt-submit-hook";
  const ccBlock = new RegExp("^<(" + ccTags + ")>[\\s\\S]*?</(?:" + ccTags + ")>[ \\t]*\\n?", "gm");
  const ccCommand = /^(?:<command-message>[^\n]*<\/command-message>\n?)?<command-name>(\/?[^<\n]*)<\/command-name>(?:\n?<command-message>[^\n]*<\/command-message>)?(?:\n?<command-args>([\s\S]*?)<\/command-args>)?/gm;
  const ccBash = /^<bash-input>([\s\S]*?)<\/bash-input>/gm;
  const ccInterrupted = /^\[Request interrupted by user[^\]\n]*\][ \t]*\n?/gm;
  const ccCaveat = /^Caveat: The messages below were generated by the user while running local commands\.[^\n]*\n?/gm;
  const ccTaskSummary = /<summary>([^<\n]*)<\/summary>/;
  const ccQuiet = new Set(["system-reminder", "local-command-caveat", "user-prompt-submit-hook"]);

  function cutClaudeCode(t) {
    if (!t.includes("<") && !t.includes("[Request interrupted by user") && !t.includes("Caveat: ")) return { t, cards: [], title: "", cut: false };
    const before = t;
    const cards = [];
    let title = "";
    const add = (s, tt) => {
      s = s.trim();
      if (!s) return;
      cards.push(s);
      if (!title) title = tt;
    };
    t = t.replace(ccBlock, (b, tag) => {
      if (ccQuiet.has(tag)) return "";
      if (tag === "task-notification") {
        const m = ccTaskSummary.exec(b);
        add(b, m ? firstLine(m[1]) : "Background task notice");
      } else add(b, "Command output");
      return "";
    });
    t = t.replace(ccCommand, (b, name, args) => {
      name = (name || "").trim();
      if (name && !name.startsWith("/")) name = "/" + name;
      args = (args || "").trim();
      return args ? name + " " + args : name;
    });
    t = t.replace(ccBash, "! $1");
    t = t.replace(ccInterrupted, (b) => {
      add(b, "Interrupted");
      return "";
    });
    t = t.replace(ccCaveat, "");
    if (t === before) return { t, cards: [], title: "", cut: false };
    return { t: t.replace(/\n{3,}/g, "\n\n").trim(), cards, title, cut: true };
  }

  // cutLead takes the lead notes off the start of a message (cutLead in fallback.go).
  function cutLead(t) {
    const cards = [];
    let title = "";
    for (let changed = true; changed;) {
      changed = false;
      for (const [re, tt] of leadNotes) {
        const m = re.exec(t);
        if (!m) continue;
        if (tt) {
          cards.push(m[0]);
          if (!title) title = tt;
        }
        t = t.slice(m[0].length).replace(/^[ \t\r\n]+/, "");
        changed = true;
      }
    }
    return { t, cards, title };
  }

  function fallback(r) {
    const orig = cutNotes(r.text);
    let t = orig.trim();
    if (t.startsWith("[System:")) return { show: "hidden", why: "text" };
    for (const [prefix, title] of wholeCards) {
      if (t.startsWith(prefix)) return { show: "card", notice: card(title, t), why: "text" };
    }
    const lead = cutLead(t);
    t = lead.t;
    let cards = lead.cards;
    let title = lead.title;
    const cc = cutClaudeCode(t);
    t = cc.t;
    cards = cards.concat(cc.cards);
    if (!title) title = cc.title;
    if (!cards.length && !cc.cut && t === orig.trim()) return { show: "user", text: orig, why: "typed" };
    const n = cards.length ? card(title, cards.join("\n\n")) : null;
    if (!t) return n ? { show: "card", notice: n, why: "text" } : { show: "hidden", why: "text" };
    const v = { show: "user", text: t, why: "text" };
    if (n) v.notice = n;
    return v;
  }

  // line is a card as one line of text, as notice.Notice.Line gives it.
  function line(n) {
    const meta = (n.meta || []).slice(0, 2);
    return n.kind === "agent" || !meta.length ? n.title : n.title + " (" + meta.join(", ") + ")";
  }

  return { classify, row, meta, line, unwrapSteer };
})();
