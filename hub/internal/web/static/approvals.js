"use strict";
// HubApprovals keeps the cards of the approvals and questions a chat waits
// on. Every pending prompt gets a card of its own with its own buttons, and
// a card says only what the page knows: "Sent" once the hub took the answer
// to Hermes, a settled state when Hermes says the prompt is over, and "Not
// answered" when Hermes dropped it (a restart) with no answer to it.
window.HubApprovals = (() => {
  // Back from the Authentik sign-in of a passkey card, the page opens the chat the card is in.
  try {
    const back = JSON.parse(sessionStorage.getItem("talaria-passkey-resume") || "null");
    if (back && typeof back.hash === "string" && /^#\/s\/[^\s]*$/.test(back.hash) && (!location.hash || location.hash === "#/")) location.hash = back.hash;
  } catch (e) { /* no storage */ }
  const closedWords = "The agent closed this, or restarted, before an answer arrived. Nothing was sent from this page.";

  // outcomeOf reads the text of an outcome ("Allowed once (in the hub)",
  // "Denied (in Telegram)", "Answered", or why a card was closed) into
  // { allowed, head, where, closed }.
  function outcomeOf(text) {
    const m = /^(Allowed once|Allowed for this chat|Allowed for this scheduled job|Allowed always|Allowed|Denied) \((.+)\)$/.exec(String(text || ""));
    if (m) return { allowed: m[1] !== "Denied", head: m[1], where: m[2] };
    if (text === "Answered") return { allowed: null, head: "Answered" };
    return { allowed: null, closed: true, head: "Not answered" };
  }

  // model is the card of an approval that is over, as HubToolCard draws it
  // (the approval renderer of cards/agents.js calls this): the outcome, the
  // action, who asked and why on three lines; every part of the approval
  // when it is open.
  function model(rec) {
    const p = rec.prompt || {};
    const lg = p.login_grant && typeof p.login_grant === "object" ? p.login_grant : null;
    const pkg = p.passkey_grant && typeof p.passkey_grant === "object" ? p.passkey_grant : null;
    const out = { icon: "lock", title: "Approval:", blocks: [], lines: [], idle: !rec.closed && rec.allowed === null };
    out.status = rec.head;
    if (rec.allowed === true) out.tone = "ok";
    if (rec.allowed === false) {
      out.tone = "bad";
      out.bad = true;
    }
    const line = (x) => String(x || "").split("\n").map((t) => t.trim()).find(Boolean) || "";
    // A plugin's description may carry the script it asks to run after "Script:".
    const split = p.description ? /^([\s\S]*?)\s*\bScript:\s*([\s\S]+)$/.exec(p.description) : null;
    const words = line(split ? split[1] : p.description);
    const command = p.command && !/^<[\w.-]+>/.test(p.command) ? p.command : "";
    const asTool = toolCall(p.command);
    const shown = asTool ? "" : p.command || (split ? split[2] : "");
    if (rec.closed) {
      out.lines.push({ parts: closedWords, dim: true, closed: true });
    } else {
      const head = [];
      if (asTool) head.push(...asTool);
      else if (command) {
        const k = command.search(/\s/);
        if (k > 0) head.push(command.slice(0, k) + " ", { code: command.slice(k + 1).trim() });
        else head.push({ code: command });
      } else if (words) head.push(words);
      else if (lg && lg.host) head.push("Sign in with the saved login on ", { code: String(lg.host) });
      else if (pkg && pkg.rp_id) head.push("Sign in with the Talaria passkey on ", { code: String(pkg.rp_id) });
      if (p.subagent) head.push(" ", { chip: "Subagent" }, " " + p.subagent);
      if (head.length) out.lines.push({ parts: head, closed: true });
      const why = p.rule ? p.rule + (p.reason ? ": " + line(p.reason) : "") : command ? words : "";
      const dim = [];
      if (why) dim.push(why);
      if (p.grant_source && Array.isArray(p.choices) && (p.choices.includes("source") || p.choices.includes("session"))) dim.push("source " + p.grant_source);
      // Where it was answered; the time is the message's, not the card's.
      if (rec.where) dim.push(rec.where);
      if (dim.length) out.lines.push({ parts: dim.join(" \u00b7 "), dim: true, closed: true });
    }
    const rows = [];
    if (p.subagent) rows.push({ k: "Asked by", v: [{ chip: "Subagent" }, " " + p.subagent] });
    if (p.rule) rows.push({ k: "Rule", v: p.rule });
    if (lg && lg.host) rows.push({ k: "Site", v: [{ code: String(lg.host) }] });
    if (lg && lg.device_name) rows.push({ k: "Computer", v: String(lg.device_name) });
    if (pkg) {
      rows.push({ k: "Site", v: [{ code: String(pkg.rp_id) }] });
      if (pkg.device_name) rows.push({ k: "Computer", v: String(pkg.device_name) });
    }
    const reason = String(p.reason || "").split("\n").map((t) => t.trim()).filter(Boolean).join(" ");
    if (reason) rows.push({ k: "Why", v: reason });
    else if (words && !p.rule) rows.push({ k: "Action", v: words });
    if (p.grant_source && Array.isArray(p.choices) && (p.choices.includes("source") || p.choices.includes("session"))) rows.push({ k: "Source", v: p.grant_source });
    if (rec.where) rows.push({ k: "Answered", v: rec.where.charAt(0).toUpperCase() + rec.where.slice(1) });
    if (rows.length) out.blocks.push({ kind: "kv", rows });
    if (shown) out.blocks.push({ label: "Command", text: shown });
    return out;
  }

  // approvalButtons are the buttons of an approval, one per choice it offers, Deny last. A card that names
  // a code source says the chat and always grants cover that source.
  function approvalButtons(choices, p, button) {
    const src = p.grant_source ? String(p.grant_source) : "";
    const names = {
      once: "Allow once",
      session: src ? "Allow code from " + src + " in this chat" : "Allow in this chat",
      always: src ? "Always allow code from " + src : "Always allow",
      source: src ? "Allow code from " + src + " in this chat" : "Allow code from this source in this chat",
      deny: "Deny",
    };
    const ordered = [...choices.filter((x) => x !== "deny"), ...choices.filter((x) => x === "deny")];
    return ordered.map((c) => button(c === "deny" ? "danger" : c === "once" ? "primary" : "", names[c] || c, { choice: c }));
  }

  // create makes the cards of one chat. deps:
  //   el(tag, cls, text), api(method, path, body), base (the chat's API path),
  //   words(key) for the fixed texts, banner(text, bad), add(node) to put a
  //   card in the chat, setTimeout/clearTimeout, ackMs (how long an answer
  //   may wait for Hermes to confirm it before the card offers a retry).
  // savedLogins says how many logins Firefox keeps for the site. It never shows a name.
  function savedLogins(n) {
    if (n === 1) return "1 saved login";
    if (n === 0) return "No saved login";
    if (Number.isInteger(n) && n > 1) return n + " saved logins";
    return "Not known";
  }

  // fillNote says, only when it is so, why the sign-in will not work: with
  // more than one saved login for a site Firefox fills in none of them.
  function fillNote(n) {
    if (n === 0) return "Firefox has nothing to fill in here, so this sign-in will not work.";
    if (Number.isInteger(n) && n > 1) return "Firefox fills in nothing when a site has more than one saved login, so this sign-in will not work.";
    return "";
  }

  // toolCall reads the command of an approval for a tool other than the
  // terminal, "<tool> {json}", as words: "Stop npm run dev" for a
  // process_manage kill. proc(id) names a background command the chat
  // started. It returns parts ({ code } for commands), or null for any other
  // command.
  const pmWords = { kill: "Stop", write: "Send input to", submit: "Send input to", close: "Close the input of", wait: "Wait for",
    poll: "Check", log: "Read the output of", handoff: "Hand off" };
  function toolCall(cmd, proc) {
    const m = /^<([\w.-]+)>\s*(\{[\s\S]*\})\s*$/.exec(String(cmd || ""));
    if (!m) return null;
    let args;
    try { args = JSON.parse(m[2]); } catch (_) { return null; }
    if (!args || typeof args !== "object") return null;
    const tool = m[1];
    if (tool === "process_manage") {
      const act = String(args.action || "");
      if (act === "list") return ["List the background commands"];
      const id = String(args.session_id || args.process_id || "");
      const name = id && proc ? proc(id) : "";
      const verb = pmWords[act] || "Manage";
      return name ? [verb + " ", { code: name }] : [verb + " a background command"];
    }
    const pairs = Object.entries(args).filter(([, v]) => ["string", "number", "boolean"].includes(typeof v)).map(([k, v]) => k + ": " + v).join(", ");
    const words = "Use " + tool.replace(/[_-]+/g, " ");
    return pairs ? [words + " ", { code: pairs.length > 160 ? pairs.slice(0, 160) + "…" : pairs }] : [words];
  }

  // toolCallNode draws toolCall's parts.
  function toolCallNode(el, parts) {
    const d = el("div", "toolcall");
    for (const p of parts) d.append(typeof p === "string" ? p : el("code", "", p.code));
    return d;
  }

  function create(deps) {
    const { el, api, base, words, banner, add } = deps;
    const setT = deps.setTimeout || setTimeout;
    const clearT = deps.clearTimeout || clearTimeout;
    const ackMs = deps.ackMs || 15000;
    const cards = new Map();

    const done = (card) => card.state === "settled";
    const Q = deps.question || window.HubQuestion;
    const clock = deps.clock || ((ms) => (window.HubTimes ? window.HubTimes.clock(ms) : ""));

    // answerOf is the answer a card sent, as clarify.respond takes it: the
    // text the page knows when Hermes says nothing of the answer.
    function sentRecord(card) {
      const b = card.body || {};
      const picks = Array.isArray(b.picks) ? b.picks : [];
      const text = typeof b.text === "string" ? b.text.trim() : "";
      const data = { prompt_id: card.id, outcome: b.skip ? "skipped" : "answered", answered_at: Date.now() / 1000, answered_via: "hub" };
      const all = text ? [...picks, text] : picks;
      data.answer = card.prompt && card.prompt.multi_select ? JSON.stringify(all) : all[0] || "";
      return data;
    }

    // closeQuestion turns a question's card into the card of the answered
    // question: the question, the choices, the answer checked and when and where
    // it came, from what Hermes said when it settled (data), else from what
    // the page sent. note replaces the status line.
    function closeQuestion(card, data, note) {
      if (card.timer) clearT(card.timer);
      card.timer = null;
      card.state = "settled";
      const rec = Q.fromSettled(data, card.prompt);
      const shown = Q.view({ el, clock, note, toast }, rec || { questions: [], outcome: "" });
      replace(card, shown);
      card.note = null;
    }

    const toast = (text, o) => banner(text, !!(o && o.bad));

    // replace puts a card's answered form in its box, which stays where it is in the chat.
    function replace(card, shown) {
      card.box.className = "settled";
      card.box.replaceChildren(shown);
    }

    // finish turns the card of an approval that is over into the card of its
    // outcome: the answer, the action, who asked and why. text is what the
    // page knows of it.
    function finish(id, text) {
      const card = cards.get(id);
      if (!card) return;
      if (card.timer) clearT(card.timer);
      card.timer = null;
      card.state = "settled";
      const rec = Object.assign({ prompt: card.prompt, at: Date.now() }, outcomeOf(text));
      const shown = window.HubToolCard.create({ el, toast }, { name: "approval", args: { rec, clock }, res: null, out: "", done: true, failed: false, startedAt: 0, endedAt: 0, mem: window.HubToolCard.memory() }).node;
      replace(card, shown);
      card.note = null;
    }

    // note shows a line under the buttons, such as why an answer was not
    // taken. An empty text removes it.
    function note(card, text, bad) {
      if (card.note) card.note.remove();
      card.note = null;
      if (!text) return;
      card.note = el("div", bad ? "sendnote bad" : "sendnote", text);
      card.box.append(card.note);
    }

    // passkeyCard draws the passkey approval as the approved mockup shows it,
    // one screen at a time: the choices; then the verify screen, where a
    // fresh Authentik sign-in (within five minutes) makes the approval
    // verified and a stale one offers to sign in again or to approve
    // unverified. Nothing is sent until Approve, Approve without
    // verification or Deny.
    function passkeyCard(c) {
      const { box, title, pkBody, actions, buttons, locked, pkg, computer, choices, button, send, note, id } = c;
      void box;
      const resumeKey = "talaria-passkey-resume";
      const site = String(pkg.rp_name || pkg.rp_id || "");
      const names = { once: "Once", session: pkg.job_id ? "This scheduled job" : "This chat", device: "Always for this site" };
      const jobs = "Scheduled jobs on this computer sign in to this site without asking you until you revoke access.";
      const subs = { once: "One sign-in only.", session: pkg.job_id ? "Only for this scheduled job." : "Only for requests from this chat.", device: jobs };
      const known = !!computer;
      const facts = (rows) => {
        const dl = el("dl", "parts");
        for (const [k, v] of rows) dl.append(el("dt", "", k), el("dd", "", v));
        return dl;
      };
      const account = [["Site", String(pkg.origin || "")], ["Account", String(pkg.account || "—")]];
      const plain = (label, cls, fn) => {
        const b = el("button", cls, label);
        b.type = "button";
        b.onclick = fn;
        buttons.push(b);
        return b;
      };
      const screen = (heading, body, list, cls) => {
        buttons.length = 0;
        title.textContent = heading;
        pkBody.replaceChildren(...body);
        actions.className = "actions" + (cls ? " " + cls : "");
        actions.replaceChildren(...list);
        note(cards.get(id), "");
      };
      const choose = () => {
        const list = [];
        for (const ch of choices) {
          if (ch === "deny") continue;
          const b = plain(names[ch] || ch, "", () => verify(ch, false));
          if (subs[ch]) b.append(el("small", "", subs[ch]));
          if (!known) { locked.add(b); b.disabled = true; }
          list.push(b);
        }
        if (choices.includes("deny")) list.push(button("danger", "Deny", { choice: "deny" }));
        screen("Let Talaria sign in to " + site + "?",
          [facts([...account, ["Computer", computer || "A computer this hub does not know"]]),
            el("p", "", "Sites that use " + site + " may then be able to sign you in.")],
          list, "pkchoices");
        if (!known) note(cards.get(id), "This computer is not one of yours in this hub, so a passkey cannot be allowed here.", true);
      };
      // verify is the verify screen of a choice; lapsed says the sign-in
      // ran out while the card waited for Approve.
      const verify = async (choice, lapsed) => {
        let v = null;
        try { v = await api("GET", "/api/passkey-verification"); } catch (e) { v = null; }
        const fresh = !!(v && v.fresh);
        const body = [facts([...account, ["Permission", names[choice] || choice]])];
        if (choice === "device") body.push(el("p", "", jobs));
        if (fresh) {
          body.push(el("p", "", "Signed in with Authentik at " + new Date((v.signed_in_at || 0) * 1000).toLocaleString() + "."));
          const p = el("p", "");
          p.append(el("strong", "", "Sign-ins on this approval tell the site you verified it."));
          body.push(p);
          screen("Confirm your approval", body, [
            plain("Cancel", "", choose),
            plain("Approve", "primary", async () => {
              // The sign-in may have lapsed while the card waited.
              let again = null;
              try { again = await api("GET", "/api/passkey-verification"); } catch (e) { again = null; }
              if (again && again.fresh) send({ choice });
              else verify(choice, true);
            }),
          ]);
          return;
        }
        body.push(el("p", "", (lapsed ? "Your verification expired. " : "") + "Sign in with Authentik again, then approve within five minutes."));
        body.push(el("p", "", "Without a fresh sign-in, the approval is unverified. Sites that require verification may refuse to sign you in."));
        screen("Verify this approval", body, [
          plain("Sign in with Authentik", "primary", () => {
            try { sessionStorage.setItem(resumeKey, JSON.stringify({ id, choice, hash: location.hash })); } catch (e) { /* no storage: the card opens at the choices */ }
            location.href = "/auth/login?fresh=1&next=" + encodeURIComponent(location.pathname + location.search);
          }),
          plain("Approve without verification", "", () => send({ choice, unverified: true })),
          plain("Cancel", "", choose),
        ], "pkchoices");
      };
      // Back from the Authentik sign-in, the card opens on the verify screen of the choice.
      let resume = null;
      try { resume = JSON.parse(sessionStorage.getItem(resumeKey) || "null"); } catch (e) { resume = null; }
      if (resume && resume.id === id && choices.includes(resume.choice)) {
        try { sessionStorage.removeItem(resumeKey); } catch (e) { /* nothing to remove */ }
        verify(resume.choice, false);
      } else {
        choose();
      }
    }

    function offer(p) {
      const id = p && p.prompt_id;
      if (!id || cards.has(id)) return;
      const box = el("div", "approval");
      const clarify = p.kind === "clarify";
      // A sign-in card (the agent asks to sign in with the saved login on a site) is drawn from the fields the hub
      // checked, never from the agent's text.
      const lg = !clarify && p.login_grant && typeof p.login_grant === "object" ? p.login_grant : null;
      const pkg = !clarify && p.passkey_grant && typeof p.passkey_grant === "object" ? p.passkey_grant : null;
      const computer = lg ? lg.device_name || "" : pkg ? pkg.device_name || "" : "";
      let method = "";
      let pkBody = null;
      const title = el("b", "", clarify ? "Question" : lg ? "Sign in with the saved login on " + String(lg.host || "") + "?" :
        pkg ? "Let Talaria sign in to " + String(pkg.rp_name || pkg.rp_id || "") + "?" : words("approval"));
      if (pkg) {
        // The mockup's brand row, then its heading.
        box.classList.add("passkey");
        title.className = "pktitle";
        const brand = el("div", "pkbrand");
        const svg = document.createElementNS("http://www.w3.org/2000/svg", "svg");
        svg.setAttribute("viewBox", "0 0 24 24");
        svg.setAttribute("aria-hidden", "true");
        const circle = document.createElementNS("http://www.w3.org/2000/svg", "circle");
        circle.setAttribute("cx", "8"); circle.setAttribute("cy", "8"); circle.setAttribute("r", "5");
        const path = document.createElementNS("http://www.w3.org/2000/svg", "path");
        path.setAttribute("d", "M12 12l9 9m-3-3 3-3m-6 0 3-3");
        svg.append(circle, path);
        brand.append(svg, el("span", "", "Passkey permission"));
        box.append(brand);
      }
      box.append(title);
      // A smart approval card comes in parts (Hermes sends rule, reason, the subagent's goal and the source as
      // fields of their own): who asks, then Rule, Why and Source as a list, then the command. A Hermes that
      // sends only the description gets the one-sentence card below.
      const buttons = [];
      const parted = !lg && !pkg && !clarify && (p.rule || p.reason);
      if (lg) {
        const list = el("dl", "parts");
        list.append(el("dt", "", "Site"), el("dd", "", String(lg.host || "")));
        list.append(el("dt", "", "Computer"), el("dd", "", computer || "A computer this hub does not know"));
        list.append(el("dt", "", "Saved logins"), el("dd", "", savedLogins(lg.saved_logins)));
        const posts = Array.isArray(lg.post_hosts) ? lg.post_hosts.filter((h) => typeof h === "string" && h) : [];
        if (posts.length) list.append(el("dt", "", "Also sends the login to"), el("dd", "", posts.join(", ")));
        box.append(list);
        const note = fillNote(lg.saved_logins);
        if (note) box.append(el("div", "fillnote", note));
        if (lg.existing === "device") box.append(el("div", "", "This computer already allows sign-in here. Pick a method to change it."));
        const methods = Array.isArray(lg.methods) ? lg.methods : [];
        if (methods.length) {
          const pick = el("div", "picks");
          pick.append(el("div", "", "Sign-in method"));
          const group = "method-" + id;
          for (const [value, label] of [["", "No preference"], ...methods.map((m) => [m, m])]) {
            const row = el("label", "pick");
            const r = el("input");
            r.type = "radio";
            r.name = group;
            r.value = value;
            r.checked = value === "";
            r.onchange = () => { method = value; };
            buttons.push(r);
            row.append(r, el("span", "", label));
            pick.append(row);
          }
          box.append(pick);
        }
      } else if (pkg) {
        // The passkey card is drawn step by step below, as the approved mockup shows it.
        pkBody = el("div", "pkbody");
        box.append(pkBody);
      } else if (parted) {
        if (p.subagent) {
          const by = el("div", "by");
          const goal = el("span", "goal", p.subagent);
          goal.title = p.subagent;
          by.append(el("span", "chip", "Subagent"), goal);
          box.append(by);
        }
        const list = el("dl", "parts");
        if (p.rule) list.append(el("dt", "", "Rule"), el("dd", "rulename", p.rule));
        // The reason's lines (a ledger write adds its entry and the source of the approval it claims) are one block
        // each: the page collapses a newline in a block.
        const why = String(p.reason || "").split("\n").filter((x) => x.trim());
        if (why.length) {
          const dd = el("dd", "why");
          for (const line of why) dd.append(el("div", "", line));
          list.append(el("dt", "", "Why"), dd);
        }
        if (p.grant_source && Array.isArray(p.choices) && (p.choices.includes("source") || p.choices.includes("session"))) list.append(el("dt", "", "Source"), el("dd", "", p.grant_source));
        box.append(list);
        const tc = toolCall(p.command, deps.proc);
        if (tc) box.append(toolCallNode(el, tc));
        else if (p.command) box.append(el("pre", "", p.command));
      } else {
        // A plugin's description may carry the script it asks to run after "Script:"; that goes in a code box of its
        // own, not in the sentence. The command of a plugin rule is "<tool> (plugin approval rule)", which is
        // internal: the description already says it, and without one the card says it in words.
        const rule = p.command ? /^<([\w.-]+)> \(plugin approval rule\)$/.exec(p.command) : null;
        const split = p.description ? /^([\s\S]*?)\s*\bScript:\s*([\s\S]+)$/.exec(p.description) : null;
        // A description of several lines (a ledger write names the entry, the note and where the approval came
        // from) is one block per line: the page collapses a newline in a block.
        const sentence = split ? split[1] : p.description;
        for (const line of sentence ? String(sentence).split("\n") : []) if (line.trim()) box.append(el("div", "", line));
        if (split) box.append(el("pre", "", split[2]));
        const tc = rule ? null : toolCall(p.command, deps.proc);
        if (tc) box.append(toolCallNode(el, tc));
        else if (p.command && !rule) box.append(el("pre", "", p.command));
        if (rule && !p.description) box.append(el("div", "rule", "An approval rule requires approval before the " + rule[1].replace(/_/g, " ") + " tool runs."));
        if (p.subagent && !parted && !clarify) box.append(el("div", "who", "Asked by a subagent: " + p.subagent));
      }
      if (clarify && p.subagent) {
        const by = el("div", "by");
        const goal = el("span", "goal", p.subagent);
        goal.title = p.subagent;
        by.append(el("span", "chip", "Subagent"), goal);
        box.append(by);
      }
      if (p.question) box.append(el("div", clarify ? "q" : "", clarify ? Q.plain(p.question, p.subagent) : p.question));
      const actions = el("div", "actions");
      const card = { id, box, actions, buttons, state: "open", timer: null, note: null, body: null, clarify, prompt: p };
      cards.set(id, card);
      const locked = new Set();
      const enable = (on) => { for (const b of buttons) b.disabled = !on || locked.has(b); };

      const send = async (body) => {
        card.body = body;
        card.state = "sending";
        enable(false);
        note(card, "");
        try {
          await api("POST", base + "/prompts/" + encodeURIComponent(id) + "/answer", body);
        } catch (e) {
          if (done(card)) return;
          // A 404 is the hub's word that it does not hold the prompt, not the
          // gateway's that it is over: the card stays open and says so. Only an
          // event from the gateway (settled, lost, an outcome) closes it.
          card.state = "open";
          enable(true);
          note(card, "Not delivered: " + ((e && e.message) || "the hub did not answer") + ". Press a button to try again.", true);
          banner("Could not answer: " + ((e && e.message) || "the hub did not answer"), true);
          return;
        }
        if (done(card)) return;
        // The hub answers 202 once Hermes took the answer. The card is settled only when Hermes says so.
        card.state = "sent";
        note(card, "Sent. Waiting for the agent to confirm.");
        card.timer = setT(() => {
          card.timer = null;
          if (card.state !== "sent") return;
          card.state = "open";
          enable(true);
          note(card, "The agent has not confirmed this answer. Press a button to send it again.", true);
        }, ackMs);
      };

      const button = (cls, text, body) => {
        const b = el("button", cls, text);
        b.type = "button";
        b.onclick = () => send(typeof body === "function" ? body() : body);
        buttons.push(b);
        return b;
      };
      const given = Array.isArray(p.choices) ? p.choices : [];
      const choices = clarify || given.length ? given : lg || pkg ? ["once", "session", "device", "deny"] : ["once", "session", "always", "deny"];
      if (lg) {
        // The method goes with the allowing choices only; a denied sign-in has none.
        const allow = (c) => () => (method ? { choice: c, method } : { choice: c });
        const known = !!computer;
        const once = button("primary", "Allow once", allow("once"));
        const chat = button("", lg.job_id ? "Allow for this scheduled job" : "Allow in this chat", allow("session"));
        const dev = button("", "Allow on " + (computer || "this computer"), allow("device"));
        if (!known) { locked.add(once); locked.add(chat); locked.add(dev); once.disabled = chat.disabled = dev.disabled = true; }
        if (!choices.includes("once")) once.hidden = true;
        if (!choices.includes("session")) chat.hidden = true;
        if (!choices.includes("device")) dev.hidden = true;
        actions.append(once, chat, dev, button("danger", words("deny"), { choice: "deny" }));
        if (!known) box.append(el("div", "sendnote bad", "This computer is not one of yours in this hub, so a sign-in cannot be allowed here."));
      } else if (pkg) {
        passkeyCard({ box, title, pkBody, actions, buttons, locked, pkg, computer, choices, button, send, note, id });
      } else if (!clarify) {
        actions.append(...approvalButtons(choices, p, button));
        if (p.scope) box.append(el("div", "who", "This chat and Always cover: " + p.scope));
        if (p.always_exempt) box.append(el("div", "who", "No Always: " + p.always_exempt));
      } else {
        // Every question has an Other row to type an answer in, whatever the
        // agent offered: the only input of a question with no choices and, for
        // a multi-select question, an answer that goes with the picks.
        const input = el("input", "answer");
        input.type = "text";
        input.placeholder = choices.length ? "Or type your own answer" : "Type your answer";
        input.setAttribute("aria-label", Q.OTHER);
        buttons.push(input);
        const picks = [];
        let sendBtn = null;
        if (p.multi_select) {
          const list = el("div", "picks");
          for (const c of choices) {
            const row = el("label", "pick");
            const cb = el("input");
            cb.type = "checkbox";
            cb.value = c;
            picks.push(cb);
            buttons.push(cb);
            row.append(cb, el("span", "", c));
            list.append(row);
          }
          box.append(list);
        } else if (choices.length) {
          const list = el("div", "choices");
          for (const c of choices) {
            const b = button("choice", c, { picks: [c] });
            list.append(b);
          }
          box.append(list);
        }
        const typed = el("div", "typed");
        typed.append(el("div", "otherlabel", Q.OTHER));
        const field = el("div", "otherfield");
        field.append(input);
        if (p.multi_select) {
          // Send takes the picks and the typed text together.
          sendBtn = button("primary sendpicks", "Send", () => {
            const body = { picks: picks.filter((b) => b.checked).map((b) => b.value) };
            if (input.value.trim()) body.text = input.value;
            return body;
          });
        } else {
          sendBtn = button(choices.length ? "" : "primary", "Answer", () => ({ text: input.value }));
        }
        field.append(sendBtn);
        input.onkeydown = (e) => { if (e.key === "Enter" && input.value.trim()) { e.preventDefault(); sendBtn.click(); } };
        typed.append(field);
        box.append(typed);
        actions.append(button("ghost", "Skip", { skip: true }));
      }
      box.append(actions);
      add(box);
    }

    // settled is Hermes's approval.settled: the prompt is over. The hub's
    // outcome event that follows says how, when the hub knows.
    function settled(id, data) {
      const card = cards.get(id);
      if (!card || done(card)) return;
      if (card.clarify) {
        // What Hermes says of the answer; an older Hermes says nothing, and
        // the card then shows what this page sent, or that it was closed.
        const sent = card.state === "sent" || card.state === "sending";
        if (data && data.outcome) closeQuestion(card, data);
        else if (sent && card.body) closeQuestion(card, sentRecord(card));
        else closeQuestion(card, { outcome: "lost" }, "Closed by the agent, no answer was seen here");
        return;
      }
      finish(id, card.state === "sent" || card.state === "sending" ? "Answered" : "Closed by the agent, no answer was seen here");
    }

    // outcome is the hub's approval.outcome: what became of the approval.
    function outcome(id, text) {
      const card = cards.get(id);
      if (!card) return;
      const lg = card.prompt && card.prompt.login_grant;
      finish(id, lg && lg.job_id ? String(text).replace("Allowed for this chat", "Allowed for this scheduled job") : text);
    }

    // lost is the hub's word that Hermes no longer holds these prompts and
    // nobody answered them: a restart or a drop. They get no answer.
    function lost(ids) {
      for (const id of ids || []) {
        const card = cards.get(id);
        if (card && !done(card) && card.clarify) closeQuestion(card, { outcome: "lost" });
        else if (card && !done(card)) finish(id, "Closed: this is no longer open. It was answered elsewhere, or the agent restarted and dropped it. Nothing was sent from this page.");
      }
    }

    function cancelled(ids) {
      for (const id of ids || []) {
        const card = cards.get(id);
        if (card && card.clarify && !done(card)) closeQuestion(card, { outcome: "cancelled" });
        else finish(id, "Cancelled");
      }
    }

    // restore shows the card of a question that was over before this page drew
    // the chat (a subagent's, which the hub kept): data is its clarify.settled
    // record.
    function restore(data) {
      const rec = Q.fromSettled(data);
      if (!rec || cards.has("done:" + rec.id)) return;
      const box = Q.view({ el, clock }, rec);
      cards.set("done:" + rec.id, { id: rec.id, box, state: "settled", clarify: true, prompt: data, restored: true });
      add(box, rec.at || Number(data.at) || 0);
    }

    // retire takes away the cards of the chat's own questions that are over:
    // the call that asked them ended, and its stored result draws one card for
    // all of its questions, as it does after a reload.
    function retire() {
      for (const [id, card] of [...cards]) {
        if (!card.clarify || !done(card) || card.restored || (card.prompt && card.prompt.subagent)) continue;
        card.box.remove();
        cards.delete(id);
      }
    }

    function dispose() {
      for (const card of cards.values()) if (card.timer) clearT(card.timer);
      cards.clear();
    }

    return { offer, settled, outcome, lost, cancelled, restore, retire, dispose, has: (id) => cards.has(id), card: (id) => cards.get(id) };
  }
  return { create, model, outcomeOf, toolCall, savedLogins, fillNote };
})();
