"use strict";
// HubClaude shows the Claude accounts of a backend with the Claude
// Hermes plugin, and the ChatGPT plan that Hermes itself signs in to: the
// account and its usage on the line under a chat's
// title (for a chat on the Claude provider, the account the provider runs it on),
// a panel on the Usage page with each account's API credit estimate, the
// notice in a chat whose account lost its login, and the sign-in dialog. Only the backend's Claude admins see
// the sign-in controls; the hub refuses everyone else too. The sign-in
// link and code stay in the dialog: the code input is cleared as soon as it
// is sent, and neither is stored. ctx gives it the app's api and el
// helpers, the signed-in user (me) and redraw, which draws the status line
// again.
window.HubClaude = (ctx) => {
  const { api, el } = ctx;
  const apiProvider = "anthropic";
  const apiName = "Claude API";
  const poolProvider = "claude-pool";
  const chatgptProvider = "openai-codex";
  const creditsPrefix = "claude-api-";
  const creditsPoolProvider = "claude-credits";
  // cache maps a backend ID to { at, data } (data null: no plugin) while
  // a load runs or after it ended.
  const cache = new Map();
  const loading = new Map();
  // pools maps "backend\nsession" to { at, data, model } for chats on the
  // provider: the account the provider runs the chat's next turn on.
  const pools = new Map();
  const minute = 60000;
  const me = () => (ctx.me() || {});

  const base = (backend) => "/api/claude/" + encodeURIComponent(backend) + "/accounts";

  // describe names an account and says why it needs a sign-in, as the hub's
  // notifications do.
  function describe(label, email, reason) {
    return label + (email ? " (last signed in as " + email + ")" : "") +
      (reason === "first" ? " needs a sign-in: this is its first sign-in." : " needs a sign-in: the login expired or was revoked.");
  }

  // The hub pushes the accounts and the chat's pool over the page stream
  // (pushedAccounts, pushedPool): a page that has them never ages them.
  const fresh = (at) => Date.now() - at < minute || (ctx.pushed && ctx.pushed("claude.accounts"));

  function pushedAccounts(all) {
    if (!all || typeof all !== "object") return;
    for (const [b, data] of Object.entries(all)) cache.set(b, { at: Date.now(), data: data || null });
    ctx.redraw();
  }

  function pushedPool(m) {
    if (!m || !m.backend || !m.session) return;
    pools.set(m.backend + "\n" + m.session, { at: Date.now(), data: m.pool || null, model: m.model || "", pushed: true });
    ctx.redraw();
  }

  async function load(backend, force) {
    const c = cache.get(backend);
    if (!force && c && fresh(c.at)) return c.data;
    if (loading.has(backend)) return loading.get(backend);
    const p = (async () => {
      let data = null;
      try {
        data = await api("GET", base(backend) + "?usage=1");
      } catch (e) {
        if (!/no Claude accounts plugin/.test(e.message) && c) data = c.data;
      }
      cache.set(backend, { at: Date.now(), data });
      loading.delete(backend);
      return data;
    })();
    loading.set(backend, p);
    return p;
  }

  // poolAccount stands in for "the Claude provider" in a chat's status line: one
  // account-like object whose week is the provider's average, so the line shows
  // "Claude" and one week meter, not the account the chat runs on.
  function poolAccount(backend) {
    const c = cache.get(backend);
    const p = c && c.data && c.data.pool;
    if (!p || typeof p.used_percent !== "number") return null;
    const w = { kind: "weekly_all", label: "Current week", used_percent: p.used_percent };
    return { id: "", label: "Claude", provider: poolProvider, signed_in: true, pool: p, usage: { windows: [w] } };
  }

  function accountFor(backend, provider, session) {
    const c = cache.get(backend);
    if (!c || !c.data || !provider) return null;
    if (provider === poolProvider) {
      const p = pools.get(backend + "\n" + session);
      const id = p && p.data && p.data.account;
      return id ? (c.data.accounts || []).find((a) => a.id === id) || null : null;
    }
    return (c.data.accounts || []).find((a) => a.provider === provider) || null;
  }

  // provider reads which account the provider runs a chat's next turn on, at most
  // once a minute unless force. It answers null when that is unknown.
  async function pool(backend, session, model, force) {
    const key = backend + "\n" + session;
    const p = pools.get(key);
    if (!force && p && p.model === model && (p.loading || p.pushed || Date.now() - p.at < minute)) return p.loading || p.data;
    // The pool of the chat in view comes on the page stream; a pool not here
    // yet is waited for, not asked for.
    if (!force && ctx.pushing && ctx.pushing()) return p ? p.data : null;
    const entry = { at: Date.now(), data: p ? p.data : null, model };
    entry.loading = (async () => {
      try {
        entry.data = await api("GET", "/api/claude/" + encodeURIComponent(backend) + "/pool?session=" +
          encodeURIComponent(session) + "&model=" + encodeURIComponent(model || ""));
      } catch (_) { /* the next read tries again */ }
      entry.at = Date.now();
      entry.loading = null;
      return entry.data;
    })();
    pools.set(key, entry);
    return entry.loading;
  }

  // spelled is "caam, about $62 left" for an API credit account: its short
  // name, and the credit left when the plugin says it.
  function spelled(x) {
    const name = shortName(x.label || x.account || "");
    return name + (typeof x.left_usd === "number" ? (name ? ", " : "") + "about " + money(x.left_usd) + " left" : "");
  }

  // ranOn is "Ran on API credits (caam, about $62 left)" when the chat's most
  // recent call ran on API credits, else "". The hub sends it only for a chat
  // on the pool.
  function ranOn(backend, session) {
    const p = pools.get(backend + "\n" + session);
    const r = p && p.data && p.data.ran_on_credits;
    return r ? "Ran on API credits (" + spelled(r) + ")" : "";
  }

  // route is the line under the model picker: the account a chat on the
  // provider runs on, or what an API credit provider bills. Null for others.
  async function route(backend, session, provider, model) {
    if (provider === poolProvider) {
      const p = await pool(backend, session, model);
      if (!p) return null;
      if (p.fallback && !p.account) {
        return { parts: ["All accounts at their limit: the next turn runs on API credits (" + spelled(p.fallback) + ")."] };
      }
      if (!p.account) return { bad: true, parts: [p.message || "No Claude account can run this chat now."] };
      const tag = el("span", "tag", resetOf(p) ? "resets " + resetOf(p) : "");
      const ran = p.ran_on_credits ? ". " + ranOn(backend, session) + "." : "";
      return { parts: ["Runs on ", el("b", "", p.account), ...(resetOf(p) ? [" ", tag] : []),
        p.pinned ? "" : ", the soonest reset with room.", ran] };
    }
    if (provider === creditsPoolProvider) return { parts: ["Bills the API credits of whichever account has the most left."] };
    if (provider && provider.startsWith(creditsPrefix)) return { parts: ["Bills that account's monthly API credits."] };
    return null;
  }

  // at writes a reset time in the viewer's zone from the ISO time the hub
  // sends (day and zone name included), else the text the backend wrote.
  function at(iso, text, dayOnly) {
    const ms = Date.parse(iso || "");
    if (!window.HubTimes.valid(ms)) return text || "";
    return dayOnly ? window.HubTimes.resetDay(ms) : window.HubTimes.reset(ms);
  }
  const resetOf = (w) => at(w.resets_at, w.resets_text);

  // money is a dollar amount as the credits line shows it: whole dollars
  // from $10 up, cents below.
  const money = (v) => "$" + (v >= 10 ? Math.round(v).toString() : v.toFixed(2));
  const heldReasons = { rate_limit: "rate limit", credit: "out of credit", auth: "sign-in problem" };

  // creditsLine is an account's API credit estimate for the Usage page, with
  // what the credits pool spent through its key and, while the pool skips the
  // key, until when and why.
  function creditsLine(c) {
    let line;
    if (c.error || typeof c.spent_usd !== "number") {
      line = "API credits: no estimate" + (c.error ? " (" + c.error + ")" : "") + ".";
    } else {
      const when = at(c.resets_at, c.resets_text, true);
      const resets = when ? ", resets " + when : "";
      line = typeof c.left_usd === "number" && typeof c.monthly_usd === "number" ?
        "API credits: about " + money(c.left_usd) + " of " + money(c.monthly_usd) + " left" + resets + "." :
        "API credits: about " + money(c.spent_usd) + " spent this month" + resets + ".";
    }
    if (typeof c.pooled_spent_usd === "number" && c.pooled_spent_usd > 0) {
      line += " " + money(c.pooled_spent_usd) + " of it spent through the credits pool.";
    }
    const until = c.held_until ? Date.parse(c.held_until) : NaN;
    if (window.HubTimes.valid(until) && until > Date.now()) {
      line += " Held until " + at(c.held_until, c.held_text) + (heldReasons[c.held_reason] ? " (" + heldReasons[c.held_reason] + ")" : "") + ".";
    }
    return line;
  }

  const pct = (w) => Math.round(w.used_percent) + "%";
  // reported are the windows an account's CLI reports with a share used.
  // Some plans have no 5-hour window; it is left out, never shown empty.
  const reported = (u) => (u && u.windows || []).filter((w) => typeof w.used_percent === "number");
  const windowOf = (u, kind) => reported(u).find((w) => w.kind === kind);

  // parts returns the status line's spans for a chat: "Claude API" for the
  // API key route, and the account with its 5-hour and weekly use for a
  // subscription account.
  function parts(backend, info) {
    const provider = info.provider || "";
    if (provider === apiProvider) {
      const s = el("span", "claude", apiName);
      s.title = "Anthropic API with an API key";
      return [s];
    }
    if (!backend || !provider || !me().claude) return [];
    const c = cache.get(backend);
    if (!c || !fresh(c.at)) load(backend).then(() => ctx.redraw());
    const a = provider === poolProvider ? poolAccount(backend) : accountFor(backend, provider);
    if (!a) return [];
    const out = [];
    const name = el("span", "claude", a.label);
    name.title = a.email ? a.label + ": " + a.email : a.label;
    out.push(name);
    if (!a.signed_in) {
      out.push(el("span", "claude-off", "not signed in"));
      return out;
    }
    for (const [kind, short, long] of [["session", "5h", "5-hour session"], ["weekly_all", "Week", "Week"]]) {
      const w = windowOf(a.usage, kind);
      if (!w) continue;
      const sp = el("span", "claude-use" + (w.used_percent >= 80 ? " full" : ""),
        short + " " + pct(w) + (resetOf(w) ? " (resets " + resetOf(w) + ")" : ""));
      sp.title = long + ": " + pct(w) + " used" + (resetOf(w) ? ", resets " + resetOf(w) : "");
      out.push(sp);
    }
    return out;
  }

  // note fills the bar under the chat's title when the chat's account is
  // signed out.
  function note(box, backend, info) {
    box.replaceChildren();
    const a = accountFor(backend, info.provider || "");
    box.hidden = !a || a.signed_in;
    if (box.hidden) return;
    if (a.provider === chatgptProvider) {
      box.append(el("span", "", "Your ChatGPT sign-in ended. To sign in again, run "),
        el("code", "", "hermes auth add openai-codex --type oauth --no-browser"));
      return;
    }
    box.append(el("span", "", describe(a.label, a.last_email || a.email, a.last_email || a.email ? "expired" : "first") + " "));
    box.append(signInControl(backend, a.id, a.signed_in));
  }

  // afterReply reads the usage of the chat's account again, and for a chat
  // on the provider which account it is on.
  async function afterReply(backend, provider, session, model) {
    if (provider === poolProvider) {
      // The hub pushes the account and the usage after a turn.
      if (ctx.pushing && ctx.pushing()) return;
      await pool(backend, session, model, true);
      await load(backend, true);
      ctx.redraw();
      return;
    }
    const a = accountFor(backend, provider, session);
    if (!a) return;
    try {
      const u = await api("GET", base(backend) + "/" + encodeURIComponent(a.id) + "/usage?fresh=1");
      a.usage = u;
      ctx.redraw();
    } catch (_) { /* the next minute's load tries again */ }
  }

  function signInControl(backend, account, signedIn) {
    const c = cache.get(backend);
    if (!c || !c.data || !c.data.admin) {
      return el("span", "hint", "Ask a Claude admin of this server to sign it in.");
    }
    const b = el("button", "", signedIn ? "Sign in again" : "Sign in");
    b.type = "button";
    b.onclick = () => signIn(backend, account);
    return b;
  }

  // chatNotice is the note a chat gets when a turn failed because its
  // Claude account lost its login.
  function chatNotice(backend, p) {
    cache.delete(backend);
    const box = el("div", "note bad claude-notice");
    box.append(el("span", "", describe(p.label || p.account, p.email_hint, p.reason) + " "));
    load(backend, true).then(() => {
      box.append(signInControl(backend, p.account, false));
      ctx.redraw();
    });
    return box;
  }

  let dlg = null;
  let dlgBackend = "";

  // signIn runs the sign-in dialog of one account.
  async function signIn(backend, account) {
    if (!dlg) {
      dlg = el("dialog", "picker claude-dialog");
      dlg.setAttribute("aria-labelledby", "claude-dialog-title");
      document.body.append(dlg);
      dlg.addEventListener("close", () => { dlg.replaceChildren(); load(dlgBackend, true).then(() => ctx.redraw()); });
    }
    dlgBackend = backend;
    const path = base(backend) + "/" + encodeURIComponent(account) + "/signin";
    const head = el("h2", "", "Sign in to Claude");
    head.id = "claude-dialog-title";
    const body = el("div", "pbody");
    const foot = el("div", "pfoot");
    const close = el("button", "", "Close");
    close.type = "button";
    close.onclick = () => dlg.close();
    dlg.replaceChildren(head, body, foot);
    foot.append(close);
    body.append(el("p", "", "Starting the sign-in..."));
    if (!dlg.open) dlg.showModal();
    let si;
    try {
      si = await api("POST", path);
    } catch (e) {
      body.replaceChildren(el("p", "err", "Could not start the sign-in: " + e.message));
      return;
    }
    show(si);

    function show(s) {
      body.replaceChildren();
      foot.replaceChildren();
      body.append(el("p", "claude-who", describe(s.label || account, s.email_hint, s.reason)));
      if (s.state === "succeeded") {
        body.append(el("p", "ok", "Signed in" + (s.email ? " as " + s.email : "") + "."));
        foot.append(close);
        return;
      }
      if (s.state === "failed" || s.state === "cancelled" || s.state === "timed_out") {
        const why = s.state === "cancelled" ? "The sign-in was cancelled." : s.state === "timed_out" ?
          "The sign-in took too long and was stopped." : "The sign-in failed.";
        body.append(el("p", "err", why + (s.message ? " " + s.message : "")));
        const again = el("button", "primary", "Start again");
        again.type = "button";
        again.onclick = () => signIn(backend, account);
        foot.append(again, close);
        return;
      }
      if (s.message) body.append(el("p", "hint", s.message));
      const step1 = el("p", "", "1. Open this link and sign in to Claude with the account named above:");
      body.append(step1);
      if (typeof s.url === "string" && s.url.startsWith("https://")) {
        const a = el("a", "claude-link", "Open the Claude sign-in page");
        a.href = s.url;
        a.target = "_blank";
        a.rel = "noopener noreferrer";
        const line = el("p");
        line.append(a);
        body.append(line);
      } else {
        body.append(el("p", "err", "The agent has not shown the sign-in link yet. Close this and try again in a moment."));
      }
      body.append(el("p", "", "2. Copy the code the Claude page shows and paste it here:"));
      const input = el("input", "claude-code");
      input.type = "text";
      input.autocomplete = "off";
      input.spellcheck = false;
      input.setAttribute("autocapitalize", "off");
      input.setAttribute("aria-label", "Code from the Claude page");
      const status = el("p", "hint", "");
      status.setAttribute("aria-live", "polite");
      body.append(input, status);
      const send = el("button", "primary", "Send code");
      send.type = "button";
      const cancel = el("button", "danger", "Cancel sign-in");
      cancel.type = "button";
      send.onclick = async () => {
        const code = input.value.trim();
        input.value = "";
        if (!code) { status.textContent = "Paste the code first."; return; }
        send.disabled = cancel.disabled = true;
        status.textContent = "Checking the code...";
        try {
          show(await api("POST", path + "/code", { signin_id: s.id, code }));
        } catch (e) {
          status.textContent = e.message;
          send.disabled = cancel.disabled = false;
        }
      };
      cancel.onclick = async () => {
        send.disabled = cancel.disabled = true;
        try { show(await api("DELETE", path)); } catch (e) {
          status.textContent = "Could not cancel: " + e.message;
          send.disabled = cancel.disabled = false;
        }
      };
      foot.append(cancel, send, close);
      input.focus();
    }
  }

  // panel is the Usage page's "Subscription accounts" section of a
  // backend, or null when its Hermes has neither the Claude plugin
  // nor a ChatGPT plan.
  async function panel(backend) {
    const s = el("section", "usage-sec claude-panel");
    s.append(el("h2", "", "Subscription accounts"));
    let data;
    try {
      data = await api("GET", base(backend) + "?usage=1");
      cache.set(backend, { at: Date.now(), data });
    } catch (e) {
      if (/no Claude accounts plugin|not set up/.test(e.message)) return null;
      s.append(el("p", "err", "Could not read the subscription accounts: " + e.message));
      return s;
    }
    s.append(el("p", "mem-hint", "The Claude and ChatGPT subscription accounts the agent reports, with the share of each usage window used. " +
      "API credits are an estimate: the credit the plan includes each " +
      "month, less what the agent spent through the account's API key since the month started. Anthropic does not report the balance, " +
      "so use outside Talaria is not counted."));
    if (!(data.accounts || []).length) s.append(el("p", "none", "No accounts."));
    const cards = el("div", "claude-cards");
    const poolCard = data.pool ? poolSummary(data.pool, cards) : null;
    if (poolCard) s.append(poolCard, cards);
    else s.append(cards);
    if (data.credits) s.insertBefore(creditsSummary(data.credits, data.accounts || []), cards);
    for (const a of data.accounts || []) {
      const box = el("div", "claude-account");
      const top = el("div", "claude-top");
      top.append(el("strong", "", a.label));
      top.append(el("span", a.signed_in ? "ok" : "err", a.signed_in ? "Signed in" : "Not signed in"));
      box.append(top);
      const who = [];
      if (a.email) who.push((a.signed_in ? "" : "Last signed in as ") + a.email);
      if (a.plan) who.push(a.plan + " plan");
      if (who.length) box.append(el("p", "claude-meta", who.join(", ")));
      if (a.status_error) box.append(el("p", "err", a.status_error));
      const u = a.usage;
      // A person who cannot sign the account in is told why there is no
      // button, in place of the agent's advice to run claude and log in.
      if (!data.admin && !a.no_signin && !a.signed_in) box.append(el("p", "hint", "Only a Claude admin of this server can sign it in."));
      else if (u && u.unavailable) box.append(el("p", "hint", "Usage not available: " + u.unavailable));
      const rows = reported(u).map((w) => [w.label || w.kind, pct(w) + " used", resetOf(w) ? "resets " + resetOf(w) : ""]);
      if (rows.length) {
        const list = el("ul", "claude-windows");
        for (const r of rows) list.append(el("li", "", r.filter(Boolean).join(", ")));
        box.append(list);
      }
      for (const d of (u && u.details) || []) box.append(el("p", "hint", d));
      if (a.credits) {
        const line = el("p", "claude-meta", creditsLine(a.credits));
        line.title = "An estimate that counts only the agent's own use of this account's API key" +
          (a.credits.unpriced ? "; " + a.credits.unpriced + " calls had no known price and are not counted" : "");
        box.append(line);
      }
      if (data.admin && !a.no_signin) {
        const run = a.signin && (a.signin.state === "waiting_code" || a.signin.state === "starting" || a.signin.state === "verifying");
        const b = el("button", "", run ? "Continue sign-in" : a.signed_in ? "Sign in again" : "Sign in");
        b.type = "button";
        b.onclick = () => signIn(backend, a.id);
        box.append(b);
      }
      (data.pool && !a.no_signin && a.provider !== chatgptProvider ? cards : s).append(box);
    }
    return s;
  }

  const storeKey = "hub.claude.accounts";
  const accountsShown = () => { try { return localStorage.getItem(storeKey) === "open"; } catch (_) { return false; } };

  // shortName is an account's own name, "caam" for "Claude (caam)".
  function shortName(label) { return (/^Claude \((.+)\)$/.exec(label || "") || [])[1] || label; }

  // creditsSummary is the "Pooled API credits" block: the credit left across
  // the accounts' API keys, what was spent this month, and the key the next
  // call uses. An old plugin sends none of it and the block is not drawn.
  function creditsSummary(c, accounts) {
    const box = el("div", "claude-account claude-credits");
    const top = el("div", "claude-top");
    top.append(el("strong", "", "Pooled API credits"));
    if (typeof c.keys === "number") top.append(el("span", "claude-meta", "(" + c.keys + (c.keys === 1 ? " key)" : " keys)")));
    box.append(top);
    const keys = typeof c.keys === "number" ? " across " + c.keys + (c.keys === 1 ? " key" : " keys") : "";
    if (typeof c.total_left_usd === "number") {
      box.append(el("p", "claude-meta", "About " + money(c.total_left_usd) +
        (typeof c.total_monthly_usd === "number" ? " of " + money(c.total_monthly_usd) : "") + " left" + keys + "."));
    }
    if (typeof c.total_spent_usd === "number") {
      const pooled = typeof c.pooled_spent_usd === "number" && c.pooled_spent_usd > 0 ? " (" + money(c.pooled_spent_usd) + " through the pool)" : "";
      box.append(el("p", "claude-meta", "Spent this month: " + money(c.total_spent_usd) + pooled + "."));
    }
    if (c.next) {
      const a = accounts.find((x) => x.id === c.next);
      box.append(el("p", "claude-meta", "The next call uses " + shortName((a && a.label) || c.next_label || c.next) + "."));
    }
    if (c.message) box.append(el("p", "hint", c.message));
    return box;
  }

  // poolSummary is the card at the top of the section: the provider's week as
  // one number, with the per-account cards behind "Show accounts".
  function poolSummary(p, cards) {
    const box = el("div", "claude-account claude-pool");
    const top = el("div", "claude-top");
    top.append(el("strong", "", "Claude"), el("span", "claude-meta", "(" + p.accounts + (p.accounts === 1 ? " account)" : " accounts)")));
    box.append(top);
    if (typeof p.used_percent !== "number") {
      box.append(el("p", "hint", "No account's usage could be read (0 of " + p.accounts + " accounts read)."));
    } else {
      const used = Math.round(p.used_percent);
      const row = el("div", "claude-poolrow");
      const bar = el("span", "usage-bar");
      const fill = el("span", "fill");
      fill.style.width = Math.min(100, used) + "%";
      bar.append(fill);
      row.append(el("span", "", "Week: " + used + "% used"), bar);
      box.append(row);
      const room = Math.round(p.room_accounts * 10) / 10;
      box.append(el("p", "claude-meta", "About " + room.toFixed(1) + (room === 1 ? " account" : " accounts") + " of room left"));
      if (p.next_account) {
        box.append(el("p", "claude-meta", "Next room back: " + (at(p.next_at, p.next_text) || "unknown") + " (" + shortName(p.next_account) + " resets)"));
      }
      if (p.read < p.accounts) box.append(el("p", "hint", "(" + p.read + " of " + p.accounts + " accounts read)"));
    }
    const toggle = el("button", "claude-toggle");
    toggle.type = "button";
    const show = (open) => {
      cards.hidden = !open;
      toggle.textContent = open ? "Hide accounts" : "Show accounts";
      toggle.setAttribute("aria-expanded", String(open));
    };
    show(accountsShown());
    toggle.onclick = () => {
      const open = cards.hidden;
      show(open);
      try { localStorage.setItem(storeKey, open ? "open" : "closed"); } catch (_) { /* per-browser only */ }
    };
    box.append(toggle);
    return box;
  }

  return { pushedAccounts, pushedPool, reset: resetOf, ranOn, parts, note, afterReply, chatNotice, signIn, panel, apiName, apiProvider, chatgptProvider, route,
    poolNext: (backend, session) => accountFor(backend, poolProvider, session),
    account: (backend, provider, session, model) => {
      parts(backend, { provider });
      if (provider === poolProvider && session && me().claude) {
        const p = pools.get(backend + "\n" + session);
        // On the page stream the pool is pushed (pushedPool redraws): asking for
        // it here would answer at once with nothing and redraw, which asks again.
        const pushing = !!(ctx.pushing && ctx.pushing());
        if (!pushing && (!p || (!p.loading && !p.pushed && (p.model !== model || Date.now() - p.at >= minute)))) pool(backend, session, model).then(() => ctx.redraw());
      }
      return provider === poolProvider ? poolAccount(backend) : accountFor(backend, provider, session);
    } };
};
