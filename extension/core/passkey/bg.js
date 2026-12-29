// The passkey background: the only place keys live. The locked store sits in
// browser.storage.local as an AES-GCM envelope under a key derived (scrypt)
// from the unlock passphrase; the plaintext lives in this page's memory only
// and is gone when Firefox exits, so passkeys unlock once per Firefox start.
// The daemon decides every get() ceremony (the reverse RPC passkey_request)
// and the extension only signs what it allowed; a create() is the user's own
// enrollment prompt in this extension's window. While a ceremony runs on a
// tab, the generic eval, capture and DOM tools are refused there.
'use strict';
globalThis.talariaPasskey = (() => {
  const AUTHN = self.AUTHN;
  const PK = self.PK;
  const SYNC = self.PKSYNC;
  const UNLOCK_WAIT_MS = 2 * 60 * 1000;
  const CEREMONY_OP = "passkey_ceremony";
  const SELECTED_SCOPE = "selected";
  const SELECTION_KEY = "passkey_selection_key";
  const SELECTION_FORMAT = /^v1\.[A-Za-z0-9_-]{43}$/;
  const genericOps = new Set(["eval", "screenshot", "snapshot", "read_text", "read_refs", "click", "type",
    "press", "scroll", "hover", "wait_for", "settle", "frames", "inspect", "fill"]);

  const state = {
    sites: new Map(),      // "rp_id\x00origin" -> {rp_id, origin}
    loopback: false,
    unlocked: false,
    passphrase: "",        // memory only, wiped on lock
    store: { creds: {} },  // plaintext while unlocked
    meta: { last_backup: 0, vault_version: 0, last_sync: 0, synced: true },
    authn: null,
    pkSeq: 0,
    pkPending: new Map(),
    ceremonies: new Map(), // tab id -> start time
    flows: new Map(),      // window flow id -> resolve
    flowSeq: 0,
    windows: new Map(),    // view -> window id
    ready: null,
  };

  // ---- storage ----
  async function load() {
    const s = await browser.storage.local.get(["passkey_store", "passkey_meta"]);
    if (s && s.passkey_meta) { Object.assign(state.meta, s.passkey_meta); }
    return s && s.passkey_store || null;
  }
  state.ready = load();

  async function persist() {
    // Re-encrypt the store under the same passphrase with a fresh envelope.
    const blob = await state.authn.backup(state.passphrase);
    await browser.storage.local.set({ passkey_store: JSON.parse(blob), passkey_meta: state.meta });
  }

  function hasStore() {
    return load().then((s) => !!(s && s.ct));
  }

  let selectionKey;
  function localSelectionKey() {
    if (!selectionKey) {
      selectionKey = (async () => {
        const stored = await browser.storage.local.get([SELECTION_KEY]);
        let key = stored[SELECTION_KEY];
        if (!key) {
          key = PK.b64u(crypto.getRandomValues(new Uint8Array(32)));
          await browser.storage.local.set({ [SELECTION_KEY]: key });
        }
        return crypto.subtle.importKey("raw", PK.unb64u(key), { name: "HMAC", hash: "SHA-256" }, false, ["sign"]);
      })().catch((err) => { selectionKey = undefined; throw err; });
    }
    return selectionKey;
  }

  function selectionInput(id, c) {
    if (!c || c.confirmed !== true || c.deleted || !c.pkcs8 || typeof c.origin !== "string") { return undefined; }
    const origin = originOk({ frameId: 0, url: c.origin });
    if (!origin || origin.origin !== c.origin || origin.hostname !== c.rpId) { return undefined; }
    return JSON.stringify([id, c.pkcs8, c.rpId, c.origin, c.user?.id, c.created, c.restored, c.selection_generation]);
  }

  async function selectionOf(data) {
    const tag = await crypto.subtle.sign("HMAC", await localSelectionKey(), PK.te.encode(data));
    return "v1." + PK.b64u(new Uint8Array(tag));
  }

  // ---- unlock / lock ----
  async function unlock(passphrase) {
    const stored = await load();
    try {
      if (stored && stored.ct) {
        // The stored envelope is the authn backup format.
        const creds = await AUTHN.Authenticator.decrypt(JSON.stringify(stored), passphrase);
        state.store = { creds };
      } else if (!stored) {
        // First run: the passphrase chosen now wraps the store from now on.
        state.store = { creds: {} };
      } else {
        return { ok: false, stage: "envelope" };
      }
      state.passphrase = passphrase;
      state.unlocked = true;
      state.authn = new AUTHN.Authenticator(state.store);
      await persist();
    } catch (err) {
      state.lastUnlockErr = String(err);
      state.unlocked = false;
      state.passphrase = "";
      return { ok: false, stage: "crypto", error: String(err) };
    }
    // Pull the vault: other devices' passkeys arrive with the same
    // passphrase. The pull is awaited, so a ceremony right after the unlock
    // sees them; a hub that cannot be reached never blocks the unlock
    // itself.
    if (state.meta.synced !== false) { await syncNow().catch(() => {}); }
    return { ok: true };
  }

  function lock() {
    state.unlocked = false;
    state.passphrase = "";
    state.store = { creds: {} };
    state.authn = null;
  }

  // ---- vault sync ----
  async function syncNow() {
    if (!state.unlocked) { return false; }
    const transport = (call) => daemonCall("passkey_vault", call);
    const info = {};
    const version = await SYNC.sync(state.store, state.passphrase, transport, undefined, info);
    state.meta.vault_version = version;
    state.meta.computers = info.computers;
    state.meta.last_sync = Date.now();
    state.meta.synced = true;
    await persist();
    return true;
  }

  // ---- daemon reverse RPC ----
  function daemonCall(type, args) {
    return new Promise((resolve, reject) => {
      const id = "pk" + (++state.pkSeq);
      state.pkPending.set(id, { resolve, reject });
      globalThis.talariaPasskeySend({ type, id, args });
      setTimeout(() => {
        if (state.pkPending.delete(id)) { reject(new Error("the daemon did not answer")); }
      }, 30000);
    });
  }

  function daemonAnswer(msg) {
    const p = state.pkPending.get(msg.id);
    if (!p) { return; }
    state.pkPending.delete(msg.id);
    if (msg.ok) {
      // The reply's result arrives parsed when it was JSON on the wire.
      const res = typeof msg.result === "string" ? JSON.parse(msg.result) : (msg.result || {});
      p.resolve(res);
    } else {
      const err = new Error(msg.error || "the daemon refused");
      err.code = msg.code;
      p.reject(err);
    }
  }

  // ---- extension windows (device prompts, never chat inputs) ----
  function openView(view, data) {
    return new Promise((resolve) => {
      const id = "flow" + (++state.flowSeq);
      state.flows.set(id, resolve);
      let url = browser.runtime.getURL("passkey.html") + "?flow=" + encodeURIComponent(id);
      if (data) { url += "&d=" + encodeURIComponent(JSON.stringify(data)); }
      url += "#" + view;
      browser.windows.create({ type: "popup", url, width: 500, height: 640, allowScriptsToClose: true }).then((w) => {
        state.windows.set(view, w.id);
        // A closed window without an answer ends the flow.
        const cleanup = (wid) => {
          if (wid === w.id && state.flows.has(id)) {
            state.flows.delete(id);
            resolve(null);
          }
        };
        browser.windows.onRemoved.addListener(cleanup);
        setTimeout(() => {
          if (state.flows.has(id)) {
            state.flows.delete(id);
            resolve(null);
          }
        }, UNLOCK_WAIT_MS);
      });
    });
  }

  async function uiCommand(msg, sender) {
    try {
      return await uiCommandInner(msg, sender);
    } catch (err) {
      return { error: String(err && err.stack || err) };
    }
  }

  async function uiCommandInner(msg, sender) {
    switch (msg.cmd) {
    case "state": {
      const stored = await load();
      return { unlocked: state.unlocked, has_store: !!(stored && stored.ct), meta: state.meta,
        sites: [...state.sites.values()],
        creds: Object.entries(state.store.creds).filter(([, c]) => !c.deleted).map(([id, c]) => ({ id, rpId: c.rpId, user: c.user && c.user.name,
          confirmed: c.confirmed !== false })) };
    }
    case "list": {
      // The toolbar popup's list: the same metadata the hub may read, never a
      // key, a credential id or a user handle.
      if (!ownPage(sender)) { return { error: "refused" }; }
      const stored = await load();
      return Object.assign({ has_store: !!(stored && stored.ct) }, await creds());
    }
    case "window":
      if (!ownPage(sender)) { return { error: "refused" }; }
      return popupWindow(msg);
    case "unlock": {
      const ok = await unlock(String(msg.passphrase || ""));
      return { ok };
    }
    case "lock": { lock(); return { ok: true }; }
    case "sync": { const ok = await syncNow(); return { ok, meta: state.meta }; }
    case "syncon": { state.meta.synced = true; await persist(); return { ok: true, meta: state.meta }; }
    case "syncoff": { state.meta.synced = false; await persist(); return { ok: true, meta: state.meta }; }
    case "export": {
      // The backup file has its own passphrase, the one the user chose in
      // the Export window; deleted passkeys stay out of it.
      if (!state.unlocked) { return { error: "locked" }; }
      const pw = String(msg.passphrase || "");
      if (!pw) { return { error: "a backup passphrase is needed" }; }
      const live = Object.fromEntries(Object.entries(state.store.creds).filter(([, c]) => !c.deleted));
      const blob = await new AUTHN.Authenticator({ creds: live }).backup(pw);
      state.meta.last_backup = Date.now();
      await persist();
      return { blob: JSON.parse(blob), meta: state.meta };
    }
    case "restore": {
      const creds = await AUTHN.Authenticator.decrypt(typeof msg.blob === "string" ? msg.blob : JSON.stringify(msg.blob),
        String(msg.passphrase || ""));
      // A restored key replaces a deleted one of the same id, and is marked
      // restored now so the vault merge keeps it over the older tombstone.
      const now = Date.now();
      for (const [id, c] of Object.entries(creds)) {
        const mine = state.store.creds[id];
        if (!mine || mine.deleted) {
          state.store.creds[id] = Object.assign({}, c, { restored: now,
            selection_generation: PK.b64u(crypto.getRandomValues(new Uint8Array(16))) });
        }
      }
      state.authn = new AUTHN.Authenticator(state.store);
      await persist();
      syncNow().catch(() => {});
      return { ok: true, count: Object.keys(creds).length };
    }
    case "confirm": {
      state.authn.confirm(String(msg.credential || ""));
      await persist();
      syncNow().catch(() => {});
      return { ok: true };
    }
    case "delete": {
      // The user's own Delete window: the site's keys leave this computer
      // and, through the vault, every computer that syncs.
      if (!state.unlocked) { return { error: "locked" }; }
      const rpId = String(msg.rp_id || "");
      const n = state.authn.remove(rpId);
      await persist();
      if (state.meta.synced !== false) { syncNow().catch(() => {}); }
      return { ok: true, deleted: n };
    }
    case "answer": {
      const done = state.flows.get(String(msg.flow || ""));
      if (done) { state.flows.delete(String(msg.flow || "")); done(msg.answer === undefined ? null : msg.answer); }
      return { ok: true };
    }
    case "close": {
      const wid = state.windows.get(String(msg.view || ""));
      if (wid != null) { browser.windows.remove(wid).catch(() => {}); state.windows.delete(String(msg.view || "")); }
      return { ok: true };
    }
    default:
      return { error: "unknown passkey command" };
    }
  }

  // ownPage reports whether the message came from one of this extension's
  // own pages, not from a content script.
  function ownPage(sender) {
    return String(sender && sender.url || "").startsWith(browser.runtime.getURL(""));
  }

  // popupWindow is the toolbar popup's button: it opens one of the
  // extension's own windows, which is where every decision and every
  // passphrase stays. The name, origin and account in the window come from
  // the stored passkey, not from the popup. Firefox closes the popup when the
  // window takes focus, so only the Unlock waits for its window.
  const POPUP_WINDOWS = new Set(["backups", "sync", "delete", "import", "unlock"]);
  async function popupWindow(msg) {
    await state.ready;
    const view = String(msg.view || "");
    if (!POPUP_WINDOWS.has(view)) { return { error: "unknown window" }; }
    if (view === "unlock") {
      if (!state.unlocked) { await openView("unlock", null); }
      return { ok: true, unlocked: state.unlocked };
    }
    if (!state.unlocked) { return { error: "locked" }; }
    if (view === "import") {
      openView("import", null);
      return { ok: true };
    }
    const rpId = String(msg.rp_id || ""), account = String(msg.account || "");
    const live = Object.values(state.store.creds).filter((x) => x.rpId === rpId && !x.deleted);
    const c = live.find((x) => account && x.user && (x.user.name || x.user.displayName) === account) || live[0];
    if (!c) { return { error: "no such passkey" }; }
    openView(view, { rpId, origin: String(c.origin || "https://" + rpId), rpName: String(c.rpName || ""),
      account: String(c.user && (c.user.name || c.user.displayName) || "") });
    return { ok: true };
  }

  function accountOf(c) {
    return String(c?.user?.name || c?.user?.displayName || "");
  }

  async function selectedCredential(authn, rpId, origin, allowed, selection) {
    const unavailable = "refused: selected passkey is not available for this sign-in";
    if (typeof selection !== "string" || !SELECTION_FORMAT.test(selection) || !Array.isArray(allowed)) {
      throw new Error(unavailable);
    }
    const candidates = authn.usable(rpId, allowed).map((id) => [id, authn.store.creds[id]]);
    for (const [id, c] of candidates) {
      const input = c.origin === origin && selectionInput(id, c);
      if (input && await selectionOf(input) === selection) {
        return { id, input, account: accountOf(c) };
      }
    }
    throw new Error(unavailable);
  }

  // ---- the page's ceremony (from the relay) ----
  function originOk(sender) {
    if (sender.frameId !== 0 || !sender.url) { return null; }
    let u;
    try { u = new URL(sender.url); } catch (e) { return null; }
    const loop = state.loopback && (u.hostname === "localhost" || u.hostname === "127.0.0.1");
    if (u.protocol !== "https:" && !loop) { return null; }
    return u;
  }

  async function ensureUnlocked() {
    if (state.unlocked) { return true; }
    const stored = await load();
    const answer = await openView(stored && stored.ct ? "unlock" : "unlock", null);
    return answer !== null && state.unlocked;
  }

  async function ceremony(msg, sender) {
    await state.ready;
    const u = originOk(sender);
    if (!u) { return { error: "refused: only a top frame on an https page can ask" }; }
    const origin = u.origin;
    const rpId = String(msg.opts && msg.opts.rpId || u.hostname);
    if (u.hostname !== rpId) { return { error: "refused: rpId does not match origin" }; }
    const tabId = sender.tab && sender.tab.id;
    if (msg.op === "create") {
      if (!tabId) { return { error: "refused: no tab" }; }
      if (!(await ensureUnlocked())) { return { error: "refused: locked" }; }
      state.ceremonies.set(tabId, Date.now());
      try {
        const answer = await openView("enroll", { rpId, origin, rpName: msg.opts.rpName || rpId,
          account: msg.opts.user && (msg.opts.user.displayName || msg.opts.user.name) || "" });
        if (answer !== "save") { return { error: "NotAllowedError: canceled" }; }
        const created = await state.authn.create({ rpId, origin, challenge: msg.opts.challenge,
          user: msg.opts.user, rpName: msg.opts.rpName, excludeCredentials: msg.opts.excludeCredentials });
        await persist();
        syncNow().catch(() => {});
        // Ask the user to confirm the key is listed on the site before it
        // can sign; until then it stays staged.
        const confirmFlow = async () => {
          const ok = await openView("confirm", { rpId, origin, credential: created.id,
            account: msg.opts.user && (msg.opts.user.displayName || msg.opts.user.name) || "" });
          if (ok === "listed") {
            state.authn.confirm(created.id);
            await persist();
            syncNow().catch(() => {});
          }
        };
        confirmFlow().catch(() => {});
        return { result: created };
      } finally {
        state.ceremonies.delete(tabId);
      }
    }
    if (msg.op === "get") {
      if (!tabId) { return { error: "refused: no tab" }; }
      // The store must be unlocked before the daemon is asked, so a once
      // grant is never consumed for a ceremony that cannot sign.
      if (!(await ensureUnlocked())) {
        return { decline: true };
      }
      const decision = await daemonCall("passkey_request", { tab_id: tabId, rp_id: rpId, origin, selectable: true,
        user_verification: msg.opts.userVerification });
      if (decision.allow !== true) { return { decline: true }; }
      state.ceremonies.set(tabId, Date.now());
      let account = "";
      const report = (result) => daemonCall("passkey_use", { rp_id: rpId, origin, approval_id: decision.approval_id,
        scope: decision.scope, auth_time: decision.auth_time, uv: decision.uv, account, result }).catch(() => {});
      try {
        const authn = state.authn;
        if (!state.unlocked || !authn) { throw new Error("refused: locked"); }
        let allowed = msg.opts.allowCredentials === undefined ? [] : msg.opts.allowCredentials;
        let selected;
        if (decision.scope === SELECTED_SCOPE) {
          selected = await selectedCredential(authn, rpId, origin, allowed, decision.selection);
          allowed = [selected.id];
          account = selected.account;
        } else if (decision.selection !== undefined && decision.selection !== "") {
          throw new Error("refused: unknown passkey selection scope");
        }
        const checkSelection = () => {
          if (selected && (!state.unlocked || state.authn !== authn ||
            selectionInput(selected.id, authn.store.creds[selected.id]) !== selected.input)) {
            throw new Error("refused: the selected passkey changed during sign-in");
          }
        };
        checkSelection();
        const result = await authn.get({ rpId, origin, challenge: msg.opts.challenge,
          allowCredentials: allowed, userVerification: msg.opts.userVerification,
          allow: true, grant: { id: decision.approval_id, scope: decision.scope,
            authTime: decision.auth_time, uv: decision.uv } });
        checkSelection();
        account = accountOf(authn.store.creds[result.id]);
        await persist();
        checkSelection();
        report("ok");
        return { result };
      } catch (err) {
        report(err.message);
        return { error: err.message };
      } finally {
        state.ceremonies.delete(tabId);
      }
    }
    return { error: "refused: unknown ceremony" };
  }

  // creds is the daemon's passkey_creds op: what the hub may show of each
  // credential. Metadata only: never a key, a credential id or a user handle.
  // Locked, nothing is known (the plaintext lives only in memory).
  async function creds() {
    await state.ready;
    const authn = state.authn;
    if (!state.unlocked || !authn) { return { creds: [], locked: true, selectable: true }; }
    const sec = (ms) => Math.floor((ms || 0) / 1000);
    const m = state.meta;
    const rows = await Promise.all(Object.entries(authn.store.creds).filter(([, c]) => !c.deleted).map(async ([id, c]) => {
      const created = c.created || 0;
      let sync = "none";
      if (m.synced === false) { sync = "off"; } else if (m.last_sync && m.last_sync >= created) { sync = "synced"; } else if (m.vault_version || m.last_sync) { sync = "pending"; }
      const input = selectionInput(id, c);
      const selection = input && await selectionOf(input);
      const metadata = { rp_id: String(c.rpId), rp_name: String(c.rpName || ""), origin: String(c.origin || "https://" + c.rpId),
        account: accountOf(c), created: sec(created),
        last_backup: m.last_backup && m.last_backup >= created ? sec(m.last_backup) : 0,
        sync, last_sync: sec(m.last_sync), staged: c.confirmed === false };
      if (selection) { metadata.selection = selection; }
      return { id, c, input, metadata };
    }));
    const locked = !state.unlocked;
    const current = ({ id, c, input }) => input ? selectionInput(id, authn.store.creds[id]) === input : authn.store.creds[id] === c;
    const creds = !locked && state.authn === authn ? rows.filter(current).map(({ metadata }) => metadata) : [];
    return { creds, locked, selectable: true };
  }

  // open is the daemon's passkey_open op: the hub asks this extension to
  // open its own Backups or Delete window for a site's passkey; the user
  // acts there. Locked, the Unlock window comes first.
  const HUB_WINDOWS = new Set(["backups", "delete"]);
  async function open(args) {
    await state.ready;
    const rpId = String(args && args.rp_id || ""), origin = String(args && args.origin || "");
    const view = String(args && args.window || "");
    if (!HUB_WINDOWS.has(view) || !rpId) { return { opened: false }; }
    const show = () => {
      // Backups opens without a passkey too: a new computer restores there.
      const c = Object.values(state.store.creds).find((x) => x.rpId === rpId && !x.deleted);
      if (!c && view !== "backups") { return false; }
      openView(view, { rpId, origin, account: c && c.user && (c.user.name || c.user.displayName) || "" });
      return true;
    };
    if (state.unlocked) { return { opened: show() }; }
    openView("unlock", null).then(() => { if (state.unlocked) { show(); } });
    return { opened: true };
  }

  // The plugin's passkey_status op: whether this site has an active passkey.
  async function status(args) {
    await state.ready;
    const rpId = String(args.rp_id || "");
    const creds = Object.values(state.store.creds).filter((c) => c.rpId === rpId && c.confirmed !== false && !c.deleted);
    return { enrolled: creds.length > 0, locked: !state.unlocked, account: creds[0] && creds[0].user && creds[0].user.name || "",
      rp_name: creds[0] && creds[0].rpName || "" };
  }

  function config(msg) {
    state.sites = new Map((msg.passkey_sites || []).map((s) => [String(s.rp_id) + "\0" + String(s.origin),
      { rp_id: String(s.rp_id), origin: String(s.origin) }]));
    state.loopback = !!msg.passkey_loopback;
  }

  // Refuse the generic tools while a ceremony runs on the tab.
  function guardOp(op, args) {
    if (!genericOps.has(op)) { return null; }
    const tabId = args && typeof args.tab_id === "number" ? args.tab_id : null;
    if (tabId == null || !state.ceremonies.has(tabId)) { return null; }
    return "a passkey ceremony is running on this tab, so its page cannot be read or driven while the sign-in happens";
  }

  return { state, config, daemonAnswer, ceremony, uiCommand, status, creds, open, guardOp, syncNow, unlock, lock, hasStore };
})();
