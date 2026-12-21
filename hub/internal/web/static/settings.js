"use strict";
// HubSettings builds the Settings dialog: a tab each for the person's
// computers, notifications, Telegram, Claude accounts, saved prompts and
// account. ctx gives it the app's api and el helpers, the /api/me answer,
// the computers with their online state, the notification panel, a way to
// log out and promptsChanged(), which it calls after a prompt changes.
window.HubSettings = (ctx) => {
  const { api, el } = ctx;
  const dlg = document.getElementById("settings");
  const tabsBox = document.getElementById("settabs");
  const gear = document.getElementById("gearbtn");
  const gearDot = document.getElementById("geardot");
  const devBox = document.getElementById("devices");
  const back = document.getElementById("setback");
  const title = document.getElementById("settings-title");
  const phone = matchMedia("(max-width: 700px)");
  const people = window.HubUsers({ api, el, me: ctx.me });
  const account = window.HubAccount({ api, el, logout: ctx.logout, refreshMe: ctx.refreshMe });
  const agent = ctx.agent;
  const tabs = [
    ["computers", "Computers", (me) => me.devices],
    ["models", "Models", (me) => !!ctx.models && (!!me.models_admin || readOnlyModels)],
    ["agent", "Agent", (me) => !!me.agent_admin && !!agent],
    ["tools", "Skills and tools", (me) => !!me.agent_admin && !!agent],
    ["shared", "Skills", (me) => !me.agent_admin && !!agent && !!me.skill_shares && (me.skill_share_backends || []).length > 0],
    ["profiles", "Profiles", (me) => !!ctx.profiles && (me.model_settings_backends || []).length > 0],
    ["routes", "Subagent routes", (me) => !!ctx.profiles && (me.model_settings_backends || []).some((id) => (me.models_admin_backends || []).includes(id))],
    ["notifications", "Notifications", (me) => me.notify],
    ["companion", "Companion", () => !!ctx.companion && ctx.companion.supported()],
    ["telegram", "Telegram", (me) => !!me.telegram_steps || !!me.telegram_admin],
    ["diagnostics", "Diagnostics", (me) => !!me.agent_admin && !!agent],
    ["backup", "Backup", (me) => !!me.admin && !!me.agent_admin && !!agent],
    ["claude", "Claude accounts", (me) => me.claude],
    ["prompts", "Prompts", (me) => me.prompts],
    ["users", "Users", (me) => me.admin],
    ["account", "Account", () => true],
  ];
  let models = null;
  let readOnlyModels = false;
  // modelsPane is Settings > Models, made when first shown.
  const modelsPane = () => models || (models = ctx.models.settings(document.getElementById("set-models")));
  let tab = "";
  let list = [];
  let loaded = false;
  let open = {};
  let editing = "";
  let confirming = "";
  let busy = false;
  let note = "";
  // grants are the sign-in grants of each open computer by device id: {state, data, msg}.
  const grants = {};
  // passkeys are each open computer's passkey grants and activity: {state, data, msg}.
  const passkeys = {};
  // pkConfirm is the passkey grant whose Revoke asks first: {id, rp, origin}.
  let pkConfirm = null;
  // pkActivity is the site whose activity panel is open: {id, rp}. pkNote says how an open-window request ended.
  let pkActivity = null;
  let pkNote = null;
  // inPane is true on a phone while a section shows instead of the list.
  let inPane = false;

  const shownTabs = () => tabs.filter(([, , on]) => on(ctx.me()));
  const review = () => list.filter((d) => d.addr_changed_at).length;

  function when(iso) {
    const v = Date.parse(iso || "");
    return v ? new Date(v).toLocaleString() : "";
  }

  function button(cls, text, fn) {
    const b = el("button", cls, text);
    b.type = "button";
    b.disabled = busy;
    b.onclick = fn;
    return b;
  }

  function drawTabs() {
    const hadFocus = tabsBox.contains(document.activeElement);
    tabsBox.replaceChildren();
    for (const [k, label] of shownTabs()) {
      const b = el("button", "", "");
      b.type = "button";
      b.id = "settab-" + k;
      b.setAttribute("role", "tab");
      b.setAttribute("aria-controls", "set-" + k);
      b.setAttribute("aria-selected", String(k === tab));
      b.tabIndex = k === tab ? 0 : -1;
      b.append(el("span", "", label));
      if (k === "computers" && review()) {
        const w = el("span", "warn");
        w.title = review() + " to review";
        w.setAttribute("aria-label", review() + " to review");
        b.append(w);
      }
      b.onclick = () => { inPane = true; show(k); };
      tabsBox.append(b);
      if (hadFocus && k === tab) b.focus();
      if (k === tab) requestAnimationFrame(() => b.scrollIntoView({ block: "nearest", inline: "nearest" }));
    }
    for (const [k] of tabs) {
      const pane = document.getElementById("set-" + k);
      pane.hidden = k !== tab;
      pane.setAttribute("aria-labelledby", "settab-" + k);
    }
  }

  function drawGear() {
    const n = review();
    gearDot.hidden = !n;
    gear.setAttribute("aria-label", n ? "Settings, " + n + " computer" + (n === 1 ? "" : "s") + " to review" : "Settings");
  }

  // Tabs move with the arrow keys, Home and End, as a tab list does.
  tabsBox.addEventListener("keydown", (e) => {
    const keys = shownTabs().map(([k]) => k);
    const i = keys.indexOf(tab);
    const next = { ArrowRight: i + 1, ArrowDown: i + 1, ArrowLeft: i - 1, ArrowUp: i - 1, Home: 0, End: keys.length - 1 }[e.key];
    if (next === undefined || !keys.length) return;
    e.preventDefault();
    inPane = false;
    show(keys[(next + keys.length) % keys.length]);
    document.getElementById("settab-" + tab).focus();
  });

  // mode switches a phone between the list of sections and one section.
  function mode() {
    const mob = phone.matches;
    dlg.classList.toggle("m-list", mob && !inPane);
    dlg.classList.toggle("m-pane", mob && inPane);
    back.hidden = !(mob && inPane);
    const t = tabs.find(([k]) => k === tab);
    title.textContent = mob && inPane && t ? t[1] : "Settings";
  }

  function show(k, focus) {
    tab = k;
    drawTabs();
    mode();
    if (k === "computers") { if (ctx.pushing()) drawDevices(); else loadDevices(); }
    if (k === "notifications") ctx.notices.load();
    if (k === "telegram") drawTelegram();
    if (k === "claude") drawClaude();
    if (k === "prompts") { drawPrompts(); loadPrompts(); }
    if (k === "users") people.load();
    if (k === "models") modelsPane().load(focus);
    if (k === "profiles") ctx.profiles.profilesPane(document.getElementById("set-profiles"));
    if (k === "routes") ctx.profiles.routesPane(document.getElementById("set-routes"));
    if (k === "companion") ctx.companion.pane(document.getElementById("set-companion"));
    if (k === "agent") agent.agentPane(document.getElementById("set-agent"));
    if (k === "tools") agent.toolsPane(document.getElementById("set-tools"));
    if (k === "shared") agent.sharedPane(document.getElementById("set-shared"));
    if (k === "diagnostics") agent.diagnosticsPane(document.getElementById("set-diagnostics"));
    if (k === "backup") agent.backupPane(document.getElementById("set-backup"));
    if (k === "account") drawAccount();
  }

  // pushed takes the computers as the hub pushes them over the page stream.
  // A dialog that is open keeps what it shows; it reads the list when drawn.
  function pushedDevices(d) {
    if (!Array.isArray(d)) return;
    list = d;
    loaded = true;
    note = "";
    drawGear();
    if (dlg.open && tab === "computers") drawDevices();
  }

  async function loadDevices() {
    if (!ctx.me().devices) return;
    try {
      list = await api("GET", "/api/devices");
      loaded = true;
      note = "";
    } catch (e) {
      note = "Could not load your computers: " + e.message;
    }
    drawGear();
    if (dlg.open) {
      drawTabs();
      drawDevices();
    }
  }

  // closeText says how a computer's latest connection to Hermes ended.
  function closeText(c) {
    const who = { device: "The computer", backend: "The agent", hub: "The hub" }[c.by] || "Something";
    return "Disconnected " + when(c.at) + ". " + who + " closed the connection" +
      (c.reason ? ": " + c.reason : "") + " (code " + c.code + ").";
  }

  function drawDevices() {
    const was = devBox.contains(document.activeElement) ? document.activeElement.getAttribute("aria-controls") : null;
    devBox.replaceChildren();
    if (note) devBox.append(el("p", "err", note));
    if (!loaded) return;
    if (!list.length) {
      devBox.append(el("p", "none", "No computers are connected."));
      return;
    }
    const online = new Map(ctx.computers().map((c) => [c.id, c.online]));
    const many = new Set(list.map((d) => d.backend_id)).size > 1;
    const rows = el("div", "set-rows");
    for (const d of list) rows.append(deviceRow(d, d.kind === "sandbox" ? d.online : online.get(d.id), many));
    devBox.append(rows);
    if (was) rows.querySelector('[aria-controls="' + CSS.escape(was) + '"]')?.focus();
  }

  function deviceRow(d, on, many) {
    const row = el("div", "set-row");
    const head = el("button", "set-rowhead", "");
    head.type = "button";
    head.setAttribute("aria-expanded", String(!!open[d.id]));
    head.setAttribute("aria-controls", "dev-" + d.id);
    const st = el("span", "st " + (on === true ? "on" : on === false ? "off" : "unknown"));
    st.setAttribute("aria-hidden", "true");
    const top = el("span", "set-top");
    top.append(st, el("span", "nm", d.name));
    if (d.addr_changed_at) top.append(el("span", "pill", "New address"));
    const meta = el("span", "meta");
    if (on === true) meta.append(el("span", "", "Online"));
    else if (on === false) meta.append(el("span", "", "Offline"));
    if (d.kind === "sandbox") meta.append(el("span", "", "Sandbox"));
    else if (!d.paired) meta.append(el("span", "", "Waiting for the computer to finish connecting"));
    else if (!d.last_seen_at) meta.append(el("span", "", "Not used yet"));
    else meta.append(el("span", "", "Last used " + when(d.last_seen_at) + (d.last_addr ? " from " + d.last_addr : "")));
    if (many) meta.append(el("span", "", "Works with " + d.backend_name));
    head.append(top, meta);
    head.onclick = () => {
      open[d.id] = !open[d.id];
      if (open[d.id]) loadGrants(d);
      if (!open[d.id] && editing === d.id) editing = "";
      drawDevices();
    };
    row.append(head);
    if (open[d.id]) row.append(deviceDetail(d));
    return row;
  }

  function deviceDetail(d) {
    const box = el("div", "set-detail");
    box.id = "dev-" + d.id;
    if (d.kind === "sandbox") {
      box.append(el("p", "hint", "Where Talaria runs commands for chats that are not on one of your computers. It is set up by the owner."));
      return box;
    }
    if (d.addr_changed_at) {
      const a = el("div", "set-alert");
      a.append(el("span", "", "Connected from a new address on " + when(d.addr_changed_at) +
        (d.prev_addr ? ". Before that it used " + d.prev_addr + "." : ".") + " If that was not you, remove this computer."));
      const acts = el("div", "acts");
      acts.append(button("", "That was me", () => act(d, "dismiss-address")),
        button("danger-text", "Remove", () => { confirming = d.id; drawDevices(); }));
      a.append(acts);
      box.append(a);
    }
    const dl = el("dl", "kv");
    const add = (k, v) => { if (v) dl.append(el("dt", "", k), el("dd", "", v)); };
    add("Computer name", d.hostname);
    add("System", [d.os, d.arch].filter(Boolean).join(" "));
    add("Client", d.client_version ? "talaria " + d.client_version : "");
    add("Connected", when(d.created_at));
    add("Last used", when(d.last_seen_at));
    add("Address", d.last_addr);
    add("Works with", d.backend_name);
    box.append(dl);
    if (d.last_close) box.append(el("p", "hint", closeText(d.last_close)));
    if (d.paired) box.append(grantsSection(d));
    if (d.paired) box.append(passkeySection(d));
    box.append(editing === d.id ? renameForm(d) : confirming === d.id ? removeConfirm(d) : rowActs(d));
    return box;
  }

  // loadGrants reads what the computer allows to sign in with a saved login. The computer answers it, so an
  // offline computer or an older talaria says so instead of an empty list.
  async function loadGrants(d) {
    if (d.kind === "sandbox" || !d.paired) return;
    grants[d.id] = { state: "loading" };
    loadPasskeys(d.id);
    try {
      grants[d.id] = { state: "ok", data: await api("GET", "/api/computers/" + encodeURIComponent(d.id) + "/login-grants") };
    } catch (e) {
      const st = e && e.status;
      grants[d.id] = { state: st === 409 ? "offline" : st === 501 ? "old" : "error", msg: (e && e.message) || "" };
    }
    if (dlg.open) drawDevices();
  }

  async function revokeGrant(d, host, postHost) {
    busy = true;
    try {
      await api("DELETE", "/api/computers/" + encodeURIComponent(d.id) + "/login-grants/" + encodeURIComponent(host) + (postHost ? "?post_host=" + encodeURIComponent(postHost) : ""));
    } catch (e) {
      note = "Could not take back the sign-in on " + (postHost || host) + ": " + e.message;
    }
    busy = false;
    await loadGrants(d);
  }

  function ago(sec) {
    return sec ? new Date(sec * 1000).toLocaleString() : "";
  }

  // grantsSection lists the sites where the agent may sign in with the browser's saved login on this computer.
  function grantsSection(d) {
    const sec = el("div", "set-grants");
    sec.append(el("h3", "", "Sign-in on saved logins"));
    const g = grants[d.id];
    if (!g || g.state === "loading") {
      sec.append(el("p", "hint", "Loading..."));
      return sec;
    }
    if (g.state === "offline") {
      sec.append(el("p", "hint", "Computer is offline"));
      return sec;
    }
    if (g.state === "old") {
      sec.append(el("p", "hint", "This computer's talaria is too old to keep sign-in grants. Update talaria on it."));
      return sec;
    }
    if (g.state === "error") {
      sec.append(el("p", "err", "Could not load the sign-in list" + (g.msg ? ": " + g.msg : "")));
      return sec;
    }
    const items = g.data.grants || [];
    const config = g.data.config_hosts || [];
    if (!items.length && !config.length) {
      sec.append(el("p", "hint", "No site is allowed. When the agent asks to sign in with a saved login, the card in the chat lets you allow it."));
      return sec;
    }
    const rows = el("div", "set-rows");
    for (const x of items) {
      const row = el("div", "set-row set-grant");
      const top = el("span", "set-top");
      top.append(el("span", "nm", x.host), el("span", "pill", { once: "Once", session: "This chat", job: "This scheduled job" }[x.scope] || "Always on this computer"));
      const meta = el("span", "meta");
      if (x.method) meta.append(el("span", "", "Method: " + x.method));
      const allowed = el("span", "", "allowed " + ago(x.granted_at) + " in ");
      if (x.session_id && d.backend_id) {
        const a = el("a", "", x.chat_title || "a chat");
        a.href = "#/s/" + encodeURIComponent(d.backend_id) + "/" + encodeURIComponent(x.session_id);
        allowed.append(a);
      } else {
        allowed.append(x.chat_title || "a chat");
      }
      meta.append(allowed, el("span", "", x.last_used ? "last used " + ago(x.last_used) : "never used"));
      const acts = el("div", "acts");
      acts.append(button("danger-text", "Revoke", () => revokeGrant(d, x.host)));
      row.append(top, meta, acts);
      rows.append(row);
      // The other sites the login form sends the login to, each taken back on its own.
      const posts = [...(x.post_hosts || []).map((h) => [h, false]), ...(x.once_post_hosts || []).map((h) => [h, true])];
      for (const [h, once] of posts) {
        const sub = el("div", "set-row set-grant set-postgrant");
        const line = el("span", "meta");
        line.append(el("span", "", "Also sends the login to "), el("span", "nm", h));
        if (once) line.append(el("span", "pill", "Next sign-in only"));
        const pacts = el("div", "acts");
        pacts.append(button("danger-text", "Revoke", () => revokeGrant(d, x.host, h)));
        sub.append(line, pacts);
        rows.append(sub);
      }
    }
    for (const c of config) {
      const row = el("div", "set-row set-grant");
      const top = el("span", "set-top");
      top.append(el("span", "nm", c.host));
      const meta = el("span", "meta");
      if (c.method) meta.append(el("span", "", "Method: " + c.method));
      meta.append(el("span", "", "set in this computer's config"));
      row.append(top, meta);
      rows.append(row);
    }
    sec.append(rows);
    return sec;
  }

  // loadPasskeys reads the passkey grants and activity of a computer.
  async function loadPasskeys(id) {
    passkeys[id] = { state: "loading" };
    try {
      passkeys[id] = { state: "ok", data: await api("GET", "/api/computers/" + encodeURIComponent(id) + "/passkey-grants") };
    } catch (e) {
      const st = e && e.status;
      passkeys[id] = { state: st === 409 ? "offline" : st === 501 ? "old" : "error", msg: (e && e.message) || "" };
    }
    if (dlg.open) drawDevices();
  }

  async function revokePasskey(d, rp, origin) {
    busy = true;
    try {
      await api("DELETE", "/api/computers/" + encodeURIComponent(d.id) + "/passkey-grants/" + encodeURIComponent(rp) + "?origin=" + encodeURIComponent(origin));
    } catch (e) {
      note = "Could not take back the passkey permission on " + rp + ": " + e.message;
    }
    busy = false;
    pkConfirm = null;
    await loadPasskeys(d.id);
  }

  // openPasskeyWindow asks the computer's extension to open its own Backups or Delete window; the hub never touches a key.
  async function openPasskeyWindow(d, s, window) {
    pkNote = null;
    try {
      const r = await api("POST", "/api/computers/" + encodeURIComponent(d.id) + "/passkey-grants/" + encodeURIComponent(s.rp) + "/open", { origin: s.origin, window });
      pkNote = r && r.opened ? { id: d.id, text: "Opened the " + (window === "delete" ? "Delete passkey" : "Backups") + " window on " + d.name + "." }
        : { id: d.id, bad: true, text: "The extension on " + d.name + " did not open it. Unlock passkeys there and try again." };
    } catch (e) {
      pkNote = { id: d.id, bad: true, text: "Could not ask " + d.name + ": " + ((e && e.message) || "no answer") };
    }
    drawDevices();
  }

  const SCOPES = { once: "Once", session: "This chat", job: "This scheduled job", device: "Always for this site" };

  // wrap puts the grants panel and the activity panel in one node.
  function wrap(...panels) {
    const box = el("div", "pkpanels");
    box.append(...panels);
    return box;
  }

  // passkeySection lists the sites whose WebAuthn prompts this computer's
  // Talaria passkey may answer and its passkey activity, as the approved
  // mockup's Settings, Revoke and Activity screens show them.
  function passkeySection(d) {
    const sec = el("div", "set-grants pk");
    const brand = (text) => {
      const h = el("h3", "pkbrand");
      const svg = document.createElementNS("http://www.w3.org/2000/svg", "svg");
      svg.setAttribute("viewBox", "0 0 24 24");
      svg.setAttribute("aria-hidden", "true");
      const circle = document.createElementNS("http://www.w3.org/2000/svg", "circle");
      circle.setAttribute("cx", "8"); circle.setAttribute("cy", "8"); circle.setAttribute("r", "5");
      const path = document.createElementNS("http://www.w3.org/2000/svg", "path");
      path.setAttribute("d", "M12 12l9 9m-3-3 3-3m-6 0 3-3");
      svg.append(circle, path);
      h.append(svg, el("span", "", text));
      return h;
    };
    sec.append(brand("Passkeys on this computer"));
    const g = passkeys[d.id];
    if (!g || g.state === "loading") {
      sec.append(el("p", "hint", "Loading..."));
      return wrap(sec);
    }
    if (g.state === "offline") {
      sec.append(el("p", "hint", "Computer is offline"));
      return wrap(sec);
    }
    if (g.state === "old") {
      sec.append(el("p", "hint", "This computer's talaria is too old to keep passkey grants. Update talaria on it."));
      return wrap(sec);
    }
    if (g.state === "error") {
      sec.append(el("p", "err", "Could not load the passkey list" + (g.msg ? ": " + g.msg : "")));
      return wrap(sec);
    }
    const kv = (rows) => {
      const dl = el("dl", "pkfacts");
      for (const [k, v] of rows) {
        const dd = el("dd", "");
        dd.append(v);
        dl.append(el("dt", "", k), dd);
      }
      return dl;
    };
    const grantsOf = g.data.grants || [];
    const creds = g.data.creds || [];
    // One card per site: its credential (account, backup) and what is allowed.
    const sites = new Map();
    for (const c of creds) sites.set(c.rp_id, { rp: c.rp_id, origin: c.origin, cred: c, grants: [] });
    for (const x of grantsOf) {
      if (!sites.has(x.rp_id)) sites.set(x.rp_id, { rp: x.rp_id, origin: x.origin, cred: null, grants: [] });
      sites.get(x.rp_id).grants.push(x);
    }
    const accountOf = (s) => (s.cred && s.cred.account) || (s.grants.find((x) => x.account) || {}).account || "";
    if (pkConfirm && pkConfirm.id === d.id) {
      const x = pkConfirm;
      sec.append(el("h4", "", "Revoke permission?"));
      sec.append(kv([["Site", x.origin], ...(x.account ? [["Account", x.account]] : [])]));
      sec.append(el("p", "", "Talaria can no longer use this permission, including for scheduled jobs. Your passkey stays on this computer."));
      sec.append(el("p", "", "Existing site sessions stay signed in."));
      const acts = el("div", "acts");
      acts.append(button("", "Cancel", () => { pkConfirm = null; drawDevices(); }), button("danger-text", "Revoke", () => revokePasskey(d, x.rp, x.origin)));
      sec.append(acts);
      return wrap(sec);
    }
    if (pkNote && pkNote.id === d.id) sec.append(el("p", pkNote.bad ? "err" : "hint", pkNote.text));
    if (!sites.size) sec.append(el("h4", "", "No passkeys on this computer"));
    for (const s of sites.values()) {
      const card = el("div", "set-row set-grant");
      card.append(el("h4", "", (s.cred && s.cred.rp_name) || s.rp));
      const perm = el("span", "");
      if (!s.grants.length) perm.append("None");
      s.grants.forEach((x, i) => {
        const line = el("span", "pkperm", SCOPES[x.scope] || SCOPES.device);
        if (x.scope === "device") line.append(el("small", "", "Scheduled jobs sign in to this site without asking you."));
        if (i) perm.append(el("br"));
        perm.append(line);
      });
      const used = Math.max(0, ...s.grants.map((x) => x.last_used || 0));
      const rows = [["Site", s.origin]];
      // The friendly name heads the card; the host stays visible on the Site row.
      if (accountOf(s)) rows.push(["Account", accountOf(s)]);
      rows.push(["Permission", perm], ["Last used", used ? ago(used) : "Never"]);
      if (s.cred) {
        const backup = el("span", "");
        if (s.cred.last_backup) backup.append("Last backed up: " + ago(s.cred.last_backup));
        else backup.append(el("strong", "warn", "Not backed up"));
        rows.push(["Backup", backup]);
      }
      card.append(kv(rows));
      const acts = el("div", "acts");
      if (s.cred) acts.append(button("", "Backups", () => openPasskeyWindow(d, s, "backups")));
      acts.append(button("", "Activity", () => { pkActivity = { id: d.id, rp: s.rp }; drawDevices(); }));
      if (s.grants.length) acts.append(button("", "Revoke", () => { pkConfirm = { id: d.id, rp: s.rp, origin: s.origin, account: accountOf(s) }; drawDevices(); }));
      if (s.cred) acts.append(button("danger-text", "Delete passkey", () => openPasskeyWindow(d, s, "delete")));
      card.append(acts);
      sec.append(card);
    }
    if (!pkActivity || pkActivity.id !== d.id) return wrap(sec);
    const log = el("div", "set-grants pk");
    log.append(brand("Passkey activity"), el("h4", "", "Sign-in permissions"));
    const activity = (g.data.audit || []).filter((a) => a.site === pkActivity.rp);
    if (!activity.length) log.append(el("p", "", "No activity yet."));
    for (const a of activity.slice(0, 50)) {
      const ev = el("div", "event");
      ev.append(el("strong", "", a.result || ""), el("small", "", a.time ? new Date(a.time).toLocaleString() : ""), el("p", "", String(a.origin || (a.site ? "https://" + a.site : ""))));
      ev.append(el("span", "sub", [SCOPES[a.scope] || a.scope, "This computer", a.action || "Sign-in"].filter(Boolean).join(" \u00b7 ")));
      ev.append(el("p", "", "Approval ID: " + (a.grant || "None")));
      ev.append(el("small", "", "Verification time: " + (a.auth_time ? new Date(a.auth_time * 1000).toLocaleString() : "Not verified")));
      if (a.mode) ev.append(el("small", "", a.mode));
      log.append(ev);
    }
    const back = el("div", "acts");
    back.append(button("", "Back to passkeys", () => { pkActivity = null; drawDevices(); }));
    log.append(back);
    return wrap(sec, log);
  }

  function rowActs(d) {
    const acts = el("div", "acts");
    acts.append(button("", "Rename", () => { editing = d.id; confirming = ""; drawDevices(); document.getElementById("rename-" + d.id)?.focus(); }),
      button("danger-text", "Remove computer", () => { confirming = d.id; editing = ""; drawDevices(); }));
    return acts;
  }

  function removeConfirm(d) {
    const acts = el("div", "acts");
    acts.append(el("span", "hint", "Remove " + d.name + "? Talaria can no longer use it until you connect it again."),
      button("danger", "Remove", () => act(d, "revoke")),
      button("", "Cancel", () => { confirming = ""; drawDevices(); }));
    return acts;
  }

  function renameForm(d) {
    const f = el("form", "acts");
    const input = el("input");
    input.id = "rename-" + d.id;
    input.value = d.name;
    input.maxLength = 64;
    input.required = true;
    input.setAttribute("aria-label", "New name for " + d.name);
    f.append(input, button("primary", "Save", null), button("", "Cancel", () => { editing = ""; drawDevices(); }));
    f.querySelector("button.primary").type = "submit";
    f.onsubmit = async (e) => {
      e.preventDefault();
      busy = true;
      try {
        await api("POST", "/api/devices/" + encodeURIComponent(d.id) + "/rename", { name: input.value });
        editing = "";
      } catch (err) {
        note = "Could not rename " + d.name + ": " + err.message;
      }
      busy = false;
      await loadDevices();
    };
    return f;
  }

  async function act(d, what) {
    busy = true;
    try {
      await api("POST", "/api/devices/" + encodeURIComponent(d.id) + "/" + what);
      if (what === "revoke") delete open[d.id];
    } catch (e) {
      note = "Could not change " + d.name + ": " + e.message;
    }
    busy = false;
    confirming = "";
    await loadDevices();
  }

  function pane(k, heading, hint) {
    const p = document.getElementById("set-" + k);
    p.replaceChildren(el("h2", "", heading));
    if (hint) p.append(el("p", "hint", hint));
    return p;
  }

  async function drawTelegram() {
    const me = ctx.me();
    const p = pane("telegram", "Telegram", "The hub's Telegram bot shows your chats, with the same assistants and permissions as this page.");
    if (me.telegram_admin && agent) await agent.telegramAdmin(p);
    if (!me.telegram_steps) return;
    const dl = el("dl", "kv");
    const linked = el("dd", "", me.notify ? "Checking" : "Send the bot a message to link your Telegram account.");
    dl.append(el("dt", "", "Account"), linked);
    const steps = { collapsed: "Collapsed: a quote that opens on a tap", expanded: "Expanded", off: "Off" }[me.telegram_steps] || me.telegram_steps;
    dl.append(el("dt", "", "Steps in replies"), el("dd", "", steps));
    p.append(dl, el("p", "hint", "The owner sets how replies show their steps (telegram.steps). Notifications through Telegram are in Notifications."));
    if (!me.notify) return;
    try {
      const s = await api("GET", "/api/notify");
      linked.textContent = s.telegram ? "Linked" : "Not linked. Send the bot a message, then open the link it sends you.";
    } catch (e) {
      linked.textContent = "Could not check: " + e.message;
    }
  }

  function drawClaude() {
    const p = pane("claude", "Claude accounts", ctx.me().usage
      ? "The Claude accounts your assistants use, their usage and their sign-ins are on the Usage page."
      : "Ask the owner about the Claude accounts your assistants use.");
    if (!ctx.me().usage) return;
    const a = el("a", "button primary", "Open Usage");
    a.href = "#/usage";
    a.onclick = () => close();
    p.append(a);
  }

  // Prompts: the person's saved prompts. pr.editing is the name of the
  // prompt in the editor, "" for a new one, or null; pr.draft keeps what
  // the editor holds across redraws.
  const pr = { list: null, err: "", editing: null, draft: null, formErr: "", confirm: false };

  async function loadPrompts() {
    try {
      pr.list = await api("GET", "/api/prompts");
      pr.err = "";
    } catch (e) {
      pr.err = "Could not load your prompts: " + e.message;
    }
    if (pr.list && pr.editing && !pr.list.some((x) => x.name === pr.editing)) {
      if (pr.formErr) pr.err = pr.formErr;
      pr.editing = pr.draft = null;
      pr.formErr = "";
      pr.confirm = false;
    }
    if (tab === "prompts") drawPrompts();
  }

  function editPrompt(x) {
    pr.editing = x ? x.name : "";
    pr.draft = { name: x ? x.name : "", text: x ? x.text : "" };
    pr.formErr = "";
    pr.confirm = false;
    drawPrompts();
    document.getElementById("prompt-name")?.focus();
  }

  function stopEditing() {
    pr.editing = pr.draft = null;
    pr.formErr = "";
    pr.confirm = false;
    drawPrompts();
  }

  function drawPrompts() {
    const tg = ctx.me().telegram_steps ? ", and get in Telegram with /prompts" : "";
    const p = pane("prompts", "Prompts", "Prompts you can put into any chat with /prompt:<name>" + tg + ". " +
      "Names use letters, digits and dashes.");
    if (pr.err) p.append(el("p", "err", pr.err));
    if (!pr.list) return;
    const rows = el("div", "set-rows");
    for (const x of pr.list) rows.append(pr.editing === x.name ? promptForm(x) : promptRow(x));
    if (pr.editing === "") rows.append(promptForm(null));
    if (rows.children.length) p.append(rows);
    else p.append(el("p", "none", "You have no prompts yet."));
    if (pr.editing !== "") {
      const acts = el("div", "acts");
      acts.append(button("", "New prompt", () => editPrompt(null)));
      p.append(acts);
    }
  }

  function promptRow(x) {
    const row = el("div", "set-row prompt-row");
    const line = (x.text.split("\n").find((l) => l.trim()) || "").trim();
    const acts = el("div", "acts");
    const edit = button("", "Edit", () => editPrompt(x));
    edit.setAttribute("aria-label", "Edit " + x.name);
    acts.append(edit);
    row.append(el("span", "nm", x.name), el("span", "sub", line), acts);
    return row;
  }

  function promptForm(x) {
    const f = el("form", "set-row prompt-edit");
    const name = el("input");
    name.id = "prompt-name";
    name.value = pr.draft.name;
    name.maxLength = 64;
    name.required = true;
    name.autocomplete = "off";
    name.spellcheck = false;
    name.setAttribute("autocapitalize", "off");
    name.oninput = () => { if (pr.draft) pr.draft.name = name.value; };
    const text = el("textarea");
    text.value = pr.draft.text;
    text.required = true;
    text.spellcheck = false;
    text.oninput = () => { if (pr.draft) pr.draft.text = text.value; };
    const ln = el("label", "", "Name");
    ln.append(name);
    const lt = el("label", "", "Text");
    lt.append(text);
    f.append(ln, lt);
    const err = el("p", "err", pr.formErr);
    err.setAttribute("aria-live", "polite");
    err.hidden = !pr.formErr;
    f.append(err);
    const acts = el("div", "acts");
    if (pr.confirm && x) {
      acts.append(el("span", "hint grow", "Delete " + x.name + "? This cannot be undone."),
        button("", "Cancel", () => { pr.confirm = false; drawPrompts(); }),
        button("danger", "Delete", () => removePrompt(x)));
    } else {
      if (x) acts.append(button("danger-text", "Delete", () => { pr.confirm = true; drawPrompts(); }));
      const save = button("primary", "Save", null);
      save.type = "submit";
      acts.append(el("span", "grow"), button("", "Cancel", stopEditing), save);
    }
    f.append(acts);
    f.onsubmit = (e) => { e.preventDefault(); if (pr.draft) savePrompt(x); };
    return f;
  }

  async function savePrompt(x) {
    const body = { name: pr.draft.name.trim(), text: pr.draft.text };
    busy = true;
    try {
      if (x) await api("PUT", "/api/prompts/" + encodeURIComponent(x.name), body);
      else await api("POST", "/api/prompts", body);
      pr.editing = pr.draft = null;
      pr.formErr = "";
    } catch (e) {
      pr.formErr = e.message + ".";
    }
    busy = false;
    ctx.promptsChanged();
    await loadPrompts();
  }

  async function removePrompt(x) {
    busy = true;
    try {
      await api("DELETE", "/api/prompts/" + encodeURIComponent(x.name));
      pr.editing = pr.draft = null;
      pr.formErr = "";
    } catch (e) {
      pr.formErr = "Could not delete " + x.name + ": " + e.message + ".";
    }
    pr.confirm = false;
    busy = false;
    ctx.promptsChanged();
    await loadPrompts();
  }

  async function drawAccount() {
    const me = ctx.me();
    const p = pane("account", "Account", "");
    const backend = el("dd", "", me.default_backend || "The first one you may use");
    const rows = account.draw(p, me, [["Default assistant", backend.textContent], ["Hub version", me.version || "Unknown"]]);
    if (!me.default_backend) return;
    try {
      const b = (await api("GET", "/api/backends")).find((x) => x.id === me.default_backend);
      if (b && b.name && rows["Default assistant"]) rows["Default assistant"].textContent = b.name;
    } catch (_) { /* the id stays */ }
  }

  function trap(e) {
    if (e.key !== "Tab") return;
    const all = [...dlg.querySelectorAll("button, a[href], input, select, textarea, [tabindex]")]
      .filter((x) => !x.disabled && x.tabIndex >= 0 && x.getClientRects().length);
    if (!all.length) return;
    const first = all[0], last = all[all.length - 1];
    if (e.shiftKey && document.activeElement === first) { e.preventDefault(); last.focus(); }
    else if (!e.shiftKey && document.activeElement === last) { e.preventDefault(); first.focus(); }
  }

  // openDialog opens Settings on section k; direct opens that section on
  // a phone too, instead of the list of sections.
  function openDialog(k, direct) {
    const keys = shownTabs().map(([x]) => x);
    tab = keys.includes(k) ? k : keys.includes(tab) ? tab : keys[0];
    open = {};
    people.reset();
    editing = confirming = "";
    pr.editing = pr.draft = null;
    pr.formErr = "";
    pr.confirm = false;
    if (review()) list.filter((d) => d.addr_changed_at).forEach((d) => { open[d.id] = true; });
    inPane = !!direct && tab === k;
    ctx.closeSide();
    dlg.showModal();
    show(tab);
    document.getElementById("settab-" + tab)?.focus();
    if (ctx.models && !ctx.me().models_admin) modelsPane().discover?.().then((found) => {
      const available = found.length > 0;
      if (available === readOnlyModels) return;
      readOnlyModels = available;
      if (dlg.open) drawTabs();
    });
  }

  function openHostRule(backend, pair) {
    readOnlyModels = true;
    inPane = true;
    show("models", { backend, pair });
  }

  function close() {
    if (!dlg.open) return;
    dlg.close();
    gear.focus();
  }

  function start() {
    gear.onclick = () => openDialog(review() ? "computers" : "");
    document.getElementById("setclose").onclick = close;
    back.onclick = () => {
      inPane = false;
      mode();
      document.getElementById("settab-" + tab)?.focus();
    };
    phone.addEventListener("change", mode);
    dlg.addEventListener("keydown", trap);
    dlg.addEventListener("click", (e) => { if (e.target === dlg) close(); });
    dlg.addEventListener("cancel", (e) => { e.preventDefault(); close(); });
    // The computers arrive on the page stream (pushedDevices); a page without
    // one reads them once.
    if (ctx.me().devices && !ctx.pushing()) loadDevices();
    drawGear();
  }

  return { start, open: openDialog, openHostRule, close, pushedDevices, refreshDevices: loadDevices,
    refreshModelBalance: () => { if (dlg.open && tab === "models") models?.refreshBalance(); } };
};
