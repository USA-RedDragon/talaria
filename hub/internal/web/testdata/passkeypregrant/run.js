"use strict";
const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const { launch } = require("../cdp.js");
const [bin, url, dir, deviceID, authMode] = process.argv.slice(2);
const shots = process.env.PASSKEY_PREGRANT_SHOTS;
const J = JSON.stringify;
const origin = "https://login.example.com";
const chosen = ["Order updates", "Trip planning"];
const account = "Example second account";
const pane = "#set-computers";
const panel = `${pane} .pkpanels`;
const view = name => `${panel} [data-pk-view=${J(name)}]`;
const editor = view("editor");
const site = `${editor} input[name=site]`;
const select = `${editor} select[name=passkey]`;
const qry = sel => `document.querySelector(${J(sel)})`;
const btn = (scope, text) => `[...document.querySelectorAll(${J(`${scope} button`)})].find(b => b.textContent.trim() === ${J(text)} && b.checkVisibility())`;

(async () => {
  const c = await launch(bin, dir).connect();
  const { ev, send, load, until, target } = c;
  const methods = [];
  const writes = [];
  const statuses = [];
  const route = `/api/computers/${encodeURIComponent(deviceID)}/passkey-grants`;
  const hits = u => { const p = new URL(u); return p.origin === url && (p.pathname === route || p.pathname.startsWith(route + "/")); };
  c.on("Network.requestWillBeSent", ({request}) => {
    if (!hits(request.url)) return;
    methods.push(request.method);
    if (request.method !== "GET") writes.push(request);
  });
  c.on("Network.responseReceived", ({response}) => {
    if (hits(response.url)) statuses.push(response.status);
  });
  const press = async (selector, label) => {
    const point = await target.point(selector, {label});
    await send("Input.dispatchMouseEvent", {type: "mousePressed", button: "left", clickCount: 1, ...point});
    await send("Input.dispatchMouseEvent", {type: "mouseReleased", button: "left", clickCount: 1, ...point});
  };
  const click = (scope, label) => press(`${scope} button`, label);
  const current = name => until(`${qry(view(name))}?.checkVisibility()`, `the ${name} view`);
  const look = async (sel, ...needles) => {
    await until(`(() => { const s = ${qry(sel)}; return !!s?.checkVisibility() && ${J(needles)}.every(text => s.innerText.includes(text)); })()`,
      "visible text: " + needles.join(", "));
  };
  const key = async (key, code, windowsVirtualKeyCode, modifiers = 0) => {
    const args = {key, code, windowsVirtualKeyCode, modifiers};
    await send("Input.dispatchKeyEvent", {type:"keyDown", ...args});
    await send("Input.dispatchKeyEvent", {type:"keyUp", ...args});
  };
  const setSite = async text => {
    await press(site);
    await key("a", "KeyA", 65, 2);
    await send("Input.insertText", {text});
    await key("Tab", "Tab", 9);
  };
  const viewport = async (width, height, phone, theme) => {
    await send("Emulation.setDeviceMetricsOverride", {width, height, deviceScaleFactor: 1, mobile: phone});
    await send("Emulation.setEmulatedMedia", {features: [{name: "prefers-color-scheme", value: theme}]});
    await until(`innerWidth === ${width} && matchMedia(${J(`(prefers-color-scheme: ${theme})`)}).matches`, `the ${width}px ${theme} viewport`);
    await c.frames();
  };
  const visiblePoint = expression => `(() => {
    const el = ${expression};
    if (!el || !el.checkVisibility()) return false;
    const clip = el.closest('.set-panes').getBoundingClientRect();
    const b = el.getBoundingClientRect();
    return b.left >= clip.left - 1 && b.right <= clip.right + 1 && b.top >= clip.top - 1 && b.bottom <= clip.bottom + 1 &&
      el.contains(document.elementFromPoint(b.left + b.width / 2, b.top + b.height / 2));
  })()`;
  const capture = async () => {
    for (const [form, width, height, phone] of [["desktop", 1200, 900, false], ["phone", 390, 844, true]]) {
      for (const theme of ["light", "dark"]) {
        await viewport(width, height, phone, theme);
        const review = btn(editor, "Review permission");
        await ev(`(() => {
          const p = ${qry(editor)}.closest('.set-panes');
          p.scrollTop = 0;
          const gap = p.getBoundingClientRect().bottom - ${review}.getBoundingClientRect().bottom;
          if (gap < 21) p.scrollTop = 21 - gap;
        })()`);
        await until(`(${visiblePoint(qry(`${editor} h4`))}) && (${visiblePoint(qry(site))}) && (${visiblePoint(review)})`,
          `unobscured editor heading, site, and review action in ${form} ${theme}`);
        assert.ok(await ev(`(() => { const p = ${qry(editor)}.closest('.set-panes'); return p.scrollWidth <= p.clientWidth; })()`),
          `${form} ${theme}: editor pane must not overflow horizontally`);
        await c.frames();
        if (shots) {
          const { data } = await send("Page.captureScreenshot", {format:"png", captureBeyondViewport:false});
          fs.writeFileSync(path.join(shots, `${form}-${theme}.png`), Buffer.from(data, "base64"));
        }
      }
    }
    await viewport(360, 800, true, "dark");
    assert.ok(await ev(`(() => { const p = ${qry(editor)}.closest('.set-panes'); return p.scrollWidth <= p.clientWidth; })()`),
      "360px phone: editor must not overflow horizontally");
    await target.point(`${editor} button`, {label: "Review permission"});
    await viewport(1200, 900, false, "light");
  };
  try {
    await send("Network.enable");
    await viewport(1200, 900, false, "light");
    await load(url + "/auth/login?next=/", `document.readyState === "complete" && !!document.getElementById("gearbtn")?.onclick`, "authenticated Hub with Settings ready");
    await press("#gearbtn");
    await until(`document.getElementById("settings").open`, "Settings dialog");
    const tab = "#settab-computers";
    if (!(await ev(`${qry(tab)}.getAttribute('aria-selected') === 'true'`))) await press(tab);
    await press(`${pane} .set-row .set-rowhead`);
    await look(panel, "Example work account", account);
    assert.ok(await ev(`!!${btn(panel, "Allow a site")} && !${btn(panel, "Allow a site")}.disabled`),
      "an eligible computer must offer Allow a site in its passkeys panel");
    assert.ok(await ev(`!!${btn(panel, "Backups")}`), "backup management remains available");
    assert.ok(await ev(`!${btn(panel, "Delete passkey")}`), "do not offer an ambiguous RP-wide passkey deletion as a per-account action");
    await click(panel, "Allow a site");
    await current("editor");
    await viewport(390, 844, true, "light");
    await current("editor");
    await viewport(1200, 900, false, "light");
    await look(editor, "Scheduled jobs", "Chats", "Order updates", "Daily at 8 AM", "Weekly report", "Mondays at 9 AM", "Trip planning", "Travel receipts");
    const checks = `${editor} input[type=checkbox]`;
    assert.deepEqual(await ev(`[...document.querySelectorAll(${J(checks)})].map(c => c.checked)`), [false, false, false, false],
      "only the four eligible named targets are offered, with none preselected");
    const reviewBtn = btn(editor, "Review permission");
    assert.ok(await ev(`${reviewBtn}.disabled`), "review requires an explicit target");
    await setSite(origin);
    await until(`Array.from(${qry(select)}.options).some(o => o.textContent.trim() === ${J(account)})`, "both accounts for the exact origin");
    assert.equal(await ev(`${qry(select)}.selectedOptions[0].textContent`), "Example work account");
    await press(`${checks}[value=orders-job]`);
    await press(`${checks}[value=trip-chat]`);
    await ev(`document.activeElement?.blur()`);
    if (!authMode) await capture();
    await setSite("https://login.example.com:8443/");
    if (await ev(`!${reviewBtn}.disabled`)) await click(editor, "Review permission");
    await until(`!${qry(view("review"))}?.checkVisibility() && !Array.from(${qry(select)}.options).some(o => o.textContent.trim() === ${J(account)})`,
      "the unmatched exact origin cannot use a passkey on the same hostname");
    await look(`${editor} [role=alert]`, "No passkey is saved for that exact site.");
    await setSite("HTTPS://LOGIN.EXAMPLE.COM:443/path?x=1#y");
    await until(`Array.from(${qry(select)}.options).some(o => o.textContent.trim() === ${J(account)})`, "canonical site's second passkey option");
    await ev(`(() => { const s = ${qry(select)}; s.focus(); s.selectedIndex = Array.from(s.options).findIndex(o => o.textContent.trim() === ${J(account)}); s.dispatchEvent(new Event('change', {bubbles: true})); })()`);
    const selection = await ev(`${qry(select)}.value`);
    await click(editor, "Review permission");
    await current("review");
    await look(`${view("review")} .pkfacts`, "upstairs-pc", origin, account, ...chosen);
    await look(view("review"), "until you revoke permission or delete the job", "not their helpers", "recent sign-in to Talaria");
    assert.ok(!(await ev(`${qry(view("review"))}.innerText`)).includes("Weekly report"), "review shows only the selected targets");
    assert.equal(writes.length, 0, "preview must not make a write");
    await click(view("review"), "Back");
    await current("editor");
    assert.ok(await ev(`${qry(`${checks}[value=orders-job]`)}.checked && ${qry(`${checks}[value=trip-chat]`)}.checked`), "Back restores the named selection");
    await click(editor, "Review permission");
    await click(view("review"), "Always allow for this site");
    if (authMode) {
      const error = `${view("review")} [role=alert]`;
      await until(`${qry(error)}?.checkVisibility()`, "the recent-sign-in error in the review");
      assert.ok(statuses.includes(428) && writes.length === 1, "the only browser write attempt was refused for stale or unavailable verification");
      const login = `${view("review")} a[target=_blank]`;
      if (authMode === "proxy") {
        assert.ok(!(await ev(`!!${qry(login)}`)), "proxy sign-in cannot re-verify: do not offer a Sign in again link");
        assert.match(await ev(`${qry(error)}.innerText`), /(?:proxy|sign-in method).*(?:cannot|can’t|does not|doesn't|unavailable)/i,
          "explain why this sign-in method cannot verify the permission");
      } else {
        await look(login, "Sign in again");
        assert.equal(new URL(await ev(`${qry(login)}.href`)).searchParams.get("fresh"), "1", "the link requires a fresh sign-in");
      }
      return;
    }
    await current("list");
    await look(`${panel} [role=status]`, "Permission saved.");
    await look(view("list"), account, ...chosen, "Never");
    await until(`!!${btn(view("list"), "Revoke")}`, "the saved permission revoke control");
    const post = writes[0];
    assert.ok(post?.method === "POST", "save issues a single POST");
    const body = JSON.parse(post.postData);
    assert.ok(Object.keys(body).sort().join() === "origin,selection,targets" && body.origin === origin && body.selection === selection &&
      body.targets.length === 2 && body.targets.every(t => Object.keys(t).sort().join() === "id,kind") &&
      body.targets.some(t => t.kind === "job" && t.id === "orders-job") && body.targets.some(t => t.kind === "chat" && t.id === "trip-chat"),
      "save sends only the canonical site, exact chosen account, and two named target references");
    assert.ok(methods.slice(methods.indexOf("POST") + 1).includes("GET"), "the browser independently reloads the grant list");
    await click(view("list"), "Revoke");
    await current("remove");
    await look(view("remove"), "Revoke permission?", origin);
    assert.equal(writes.length, 1, "reviewing a revocation must not send it");
    await click(view("remove"), "Cancel");
    await current("list");
    await click(view("list"), "Revoke");
    await click(view("remove"), "Revoke");
    await current("list");
    await look(`${panel} [role=status]`, "Permission revoked. The passkey is still saved.");
    await until(`!${btn(view("list"), "Revoke")}`, "only the exact saved permission was removed");
    await look(view("list"), "Example work account", account);
    assert.ok(writes.length === 2 && writes[1].method === "DELETE" && new URL(writes[1].url).searchParams.has("grant_id"),
      "revoking sends one exact DELETE, not a site-wide deletion");
    assert.ok(methods.slice(methods.indexOf("DELETE") + 1).includes("GET"), "the browser independently reloads after revoking");
    await click(view("list"), "Activity");
    await current("activity");
    await look(view("activity"), "Permission granted", "Permission revoked", account, ...chosen, "From Settings");
    const activity = await ev(`${qry(view("activity"))}.innerText`);
    const handle = new URL(writes[1].url).searchParams.get("grant_id");
    assert.ok(handle && ![handle, selection, "orders-job", "trip-chat"].some(id => activity.includes(id)),
      "selected-grant activity shows names, not raw grant, selection or target identifiers");
    await click(view("activity"), "Back to passkeys");
    await current("list");
    const link = `#passkeys?device=${encodeURIComponent(deviceID)}&site=${encodeURIComponent(origin)}`;
    await load(url + "/?passkey-deep-link=1" + link, `document.readyState === "complete" && !!document.getElementById("gearbtn")`, "page opened by an agent's setup link");
    await current("editor");
    assert.deepEqual(await ev(`[${qry(site)}.value, document.querySelectorAll(${J(`${checks}:checked`)}).length, ${reviewBtn}.disabled]`),
      [origin, 0, true], "the agent link prefills the site without authorizing or preselecting targets");
    assert.equal(writes.length, 2, "the setup link must not make a write");
  } catch (error) {
    const state = await ev(`(() => ({
      settings: document.getElementById('settings')?.open,
      phoneList: document.getElementById('settings')?.classList.contains('m-list'),
      tab: document.getElementById('settab-computers')?.getAttribute('aria-selected'),
      computer: document.querySelector('#set-computers .set-rowhead')?.getAttribute('aria-expanded'),
      states: ['Loading...', 'Computer is offline', 'Could not load the passkey list.', 'No passkeys on this computer',
        'Allow a site', 'Example work account', 'Permission saved.', 'Permission revoked.'].filter(s => ${qry(panel)}?.innerText.includes(s)),
      views: Array.from(document.querySelectorAll('[data-pk-view]'), v => v.dataset.pkView)
    }))()`).catch(() => null);
    console.error("Settings fixture state:", JSON.stringify(state), "passkey request methods:", methods.join(", "), "statuses:", statuses.join(", "));
    throw error;
  } finally {
    c.close();
  }
})().catch(e => { console.error(e.stack); process.exitCode = 1; });
