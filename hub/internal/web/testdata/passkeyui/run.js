"use strict";
// Drives the passkey card and the Settings passkey list in the real hub page
// (headless Chrome through the shared cdp.js), against the approved mockup.
// usage: node run.js CHROME HUB_URL PROFILE_DIR DEVICE_ID
// Chats k1..k4 each wait on a passkey card for login.example.com.
//   k1: stale sign-in. Always for this site -> "Verify this approval", Cancel
//       returns to the choices, then Approve without verification.
//   k2: fresh sign-in. Once -> "Confirm your approval", Approve.
//   k3: fresh, then lapses before Approve -> "Your verification expired."
//   k4: Deny answers at once.
// Then Settings > Computers: two grants, Revoke asks first, the activity.
// PASSKEYUI_SHOTS=dir saves <name>-<390|1280>-<light|dark>.png.
const assert = require("assert");
const fs = require("fs");
const [bin, url, dir, deviceID] = process.argv.slice(2);
const shots = process.env.PASSKEYUI_SHOTS || "";
const { launch, until } = require("../cdp.js");
const { connect } = launch(bin, dir);
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const J = JSON.stringify;

(async () => {
  const c = await connect();
  const { ev, send } = c;
  globalThis.__ev = ev;
  const view = async (w, h, dark) => {
    await send("Emulation.setDeviceMetricsOverride", { width: w, height: h, deviceScaleFactor: 1, mobile: w < 700 });
    await send("Emulation.setEmulatedMedia", { features: [{ name: "prefers-color-scheme", value: dark ? "dark" : "light" }] });
  };
  await send("Page.enable");
  await view(1280, 900, false);
  await send("Page.navigate", { url: url + "/auth/login?next=/" });
  await until(ev, `!!document.getElementById("gearbtn") && !!document.getElementById("sessions")`, "the hub page");
  await ev(`(() => { window.__errs = []; addEventListener("error", (e) => window.__errs.push(String(e.message))); addEventListener("unhandledrejection", (e) => window.__errs.push(String(e.reason && e.reason.stack || e.reason))); return true; })()`);
  // The card asks how fresh the sign-in is; the test says.
  await ev(`(() => {
    window.__fresh = true;
    const real = window.fetch.bind(window);
    window.fetch = (u, o) => String(u).includes("/api/passkey-verification")
      ? Promise.resolve(new Response(JSON.stringify({ signed_in_at: 1700000000, fresh: window.__fresh }), { status: 200, headers: { "Content-Type": "application/json" } }))
      : real(u, o);
    return true;
  })()`);

  const card = `document.querySelector("#log .approval")`;
  const btns = `[...${card}.querySelectorAll("button")]`;
  const text = () => ev(`${card}.innerText`);
  const labels = () => ev(`${btns}.map((b) => b.childNodes[0].textContent.trim())`);
  const open = async (id, title) => {
    await until(ev, `!!document.querySelector('#sessions a.go[href="#/s/pc/${id}"]')`, "the chat " + id);
    await ev(`document.querySelector('#sessions a.go[href="#/s/pc/${id}"]').click()`);
    await until(ev, `document.getElementById("title").textContent === ${J(title)} && !document.querySelector("#log .loading") && !!${card} && ${card}.checkVisibility({ visibilityProperty: true })`, "the visible card of " + id);
  };
  // sent waits for the card to say the hub took the answer; a refusal shows in the card, so say it.
  const sent = async (what) => {
    try {
      await until(ev, `!document.querySelector("#log .approval") || ${card}.innerText.includes("Sent.")`, what);
    } catch (e) {
      throw new Error(e.message + "\ncard: " + (await ev(`(${card} || { innerText: "(gone)" }).innerText`)));
    }
  };
  const press = async (label) => {
    await until(ev, `${btns}.some((b) => b.childNodes[0].textContent.trim() === ${J(label)})`, "the button " + label);
    await ev(`${btns}.find((b) => b.childNodes[0].textContent.trim() === ${J(label)}).click()`);
  };
  const shoot = async (name, sel) => {
    if (!shots) return;
    for (const [w, h] of [[390, 900], [1280, 900]]) {
      for (const dark of [false, true]) {
        await view(w, h, dark);
        // The Settings dialog scrolls inside itself: let it grow so the panel is whole.
        await ev(`(() => { const d = document.getElementById("settings"); const on = d.open; for (const n of [d, ...d.querySelectorAll(".set-panes, .set-tabs, .set-pane")]) { for (const [k, v] of on ? [["height", "auto"], ["max-height", "none"], ["overflow", "visible"]] : []) n.style.setProperty(k, v, "important"); } return true; })()`);
        if (await ev(`!document.getElementById("app").classList.contains("act-closed")`)) await ev(`document.getElementById("actbtn")?.click()`);
        await sleep(300);
        await ev(`${sel}.scrollIntoView({ block: "center" })`);
        await sleep(150);
        const r = await ev(`(() => { const b = ${sel}.getBoundingClientRect(); return { x: Math.max(0, b.x - 8), y: Math.max(0, b.y - 8), width: Math.min(b.width + 16, ${w}), height: b.height + 16 }; })()`);
        const png = await send("Page.captureScreenshot", { format: "png", clip: Object.assign(r, { scale: 1 }), captureBeyondViewport: true });
        fs.writeFileSync(`${shots}/${name}-${w}-${dark ? "dark" : "light"}.png`, Buffer.from(png.data, "base64"));
      }
    }
    await view(1280, 900, false);
  };
  const has = (t, want, what) => assert.ok(t.includes(want), `${what}: missing ${J(want)} in\n${t}`);
  const hasNot = (t, bad, what) => assert.ok(!t.includes(bad), `${what}: unexpected ${J(bad)} in\n${t}`);
  const JOBS = "Scheduled jobs on this computer sign in to this site without asking you until you revoke access.";
  const UNVERIFIED = "Without a fresh sign-in, the approval is unverified. Sites that require verification may refuse to sign you in.";
  const VERIFIED = "Sign-ins on this approval tell the site you verified it.";

  // ---- k1: stale sign-in
  await ev(`window.__fresh = false`);
  await open("k1", "Shot passkey k1");
  let t = await text();
  has(t, "Let Talaria sign in to Example Login?", "k1 title");
  for (const w of ["Site", "https://login.example.com", "Account", "Jacob", "Computer", "desktop"]) has(t, w, "k1 rows");
  has(t, "Sites that use Example Login may then be able to sign you in.", "k1 warning");
  has(t, "One sign-in only.", "once sub");
  has(t, "Only for requests from this chat.", "chat sub");
  has(t, JOBS, "always sub");
  assert.deepStrictEqual(await labels(), ["Once", "This chat", "Always for this site", "Deny"]);
  await shoot("card-choose", card);
  await press("Always for this site");
  await until(ev, `${card}.innerText.includes("Verify this approval")`, "the verify screen");
  t = await text();
  for (const w of ["Site", "Account", "Permission", "Always for this site", JOBS,
    "Sign in with Authentik again, then approve within five minutes.", UNVERIFIED]) has(t, w, "k1 verify");
  hasNot(t, VERIFIED, "k1 verify");
  assert.deepStrictEqual(await labels(), ["Sign in with Authentik", "Approve without verification", "Cancel"]);
  assert.strictEqual(await ev(`document.querySelectorAll("#log .approval").length`), 1);
  await shoot("card-verify-stale", card);
  await press("Cancel");
  await until(ev, `${card}.innerText.includes("Let Talaria sign in to")`, "back on the choices");
  await press("Always for this site");
  await until(ev, `${card}.innerText.includes("Verify this approval")`, "the verify screen again");
  await press("Approve without verification");
  await sent("the answer sent");

  // ---- k2: fresh sign-in
  await ev(`window.__fresh = true`);
  await open("k2", "Shot passkey k2");
  await press("Once");
  await until(ev, `${card}.innerText.includes("Confirm your approval")`, "the confirm screen");
  t = await text();
  for (const w of ["Site", "Account", "Permission", "Once", "Signed in with Authentik at", VERIFIED]) has(t, w, "k2 confirm");
  hasNot(t, "Sign in with Authentik again", "k2 confirm");
  assert.deepStrictEqual(await labels(), ["Cancel", "Approve"]);
  await shoot("card-verify-fresh", card);
  await press("Approve");
  await sent("the answer sent");

  // ---- k3: the sign-in lapses before Approve
  await open("k3", "Shot passkey k3");
  await press("This chat");
  await until(ev, `${card}.innerText.includes("Confirm your approval")`, "the confirm screen");
  await ev(`window.__fresh = false`);
  await press("Approve");
  await until(ev, `${card}.innerText.includes("Your verification expired.")`, "the expiry notice");
  t = await text();
  has(t, "Verify this approval", "k3 review");
  has(t, "Sign in with Authentik again, then approve within five minutes.", "k3 review");
  await shoot("card-expired", card);
  await press("Cancel");

  // ---- k4: Deny answers at once
  await open("k4", "Shot passkey k4");
  await press("Deny");
  await sent("the deny sent");

  // ---- Settings > Computers (a fresh page: no stand-in for the verification)
  await send("Page.navigate", { url: url + "/" });
  await until(ev, `!!document.getElementById("gearbtn") && !!document.querySelector("#sessions a.go")`, "the page again");
  await until(ev, `(() => { if (!document.getElementById("settings").open) document.getElementById("gearbtn").click(); return document.getElementById("settings").open; })()`, "Settings");
  await ev(`document.getElementById("settab-computers").click()`);
  await until(ev, `!!document.querySelector("#set-computers .set-rowhead")`, "the computer row");
  await ev(`document.querySelector("#set-computers .set-rowhead").click()`);
  const sec = `document.querySelector("#set-computers .pkpanels")`;
  const click = (label, scope = sec) => ev(`[...${scope}.querySelectorAll("button")].find((b) => b.textContent === ${J(label)}).click()`);
  await until(ev, `${sec}.querySelectorAll(".set-grant").length >= 2`, "the passkey rows");
  t = await ev(`${sec}.innerText`);
  for (const w of ["Example Login", "login.example.com", "Account", "Jacob", "Always for this site", "Scheduled jobs sign in to this site without asking you.",
    "Last used", "Never", "Backup", "Not backed up", "Last backed up:", "id.example.org", "Sam", "This chat"]) has(t, w, "settings list");
  const names = await ev(`[...${sec}.querySelectorAll(".set-grant")].map((r) => [...r.querySelectorAll(".acts button")].map((b) => b.textContent).join("|"))`);
  assert.deepStrictEqual(names, ["Backups|Activity|Revoke|Delete passkey", "Backups|Activity|Revoke|Delete passkey"]);
  assert.ok(!t.includes("Sign-in permissions"), "the activity panel opens on its button");
  await shoot("settings-passkeys", `${sec}.firstElementChild`);
  // Backups and Delete only ask the computer's extension to open its own window.
  await click("Backups");
  await until(ev, `${sec}.innerText.includes("Opened the Backups window on")`, "the Backups request answered");
  await ev(`[...${sec}.querySelectorAll(".set-grant")][0].querySelector(".danger-text").click()`);
  await until(ev, `${sec}.innerText.includes("Opened the Delete passkey window on")`, "the Delete request answered");
  // Revoke asks first and names the account.
  await ev(`[...${sec}.querySelectorAll("button")].find((b) => b.textContent === "Revoke").click()`);
  await until(ev, `${sec}.innerText.includes("Revoke permission?")`, "the Revoke confirmation");
  t = await ev(`${sec}.innerText`);
  for (const w of ["Site", "login.example.com", "Account", "Jacob", "Talaria can no longer use this permission, including for scheduled jobs. Your passkey stays on this computer.",
    "Existing site sessions stay signed in."]) has(t, w, "revoke confirm");
  await shoot("settings-revoke", `${sec}.firstElementChild`);
  await click("Cancel");
  await until(ev, `${sec}.querySelectorAll(".set-grant").length >= 2 && !${sec}.innerText.includes("Revoke permission?")`, "the list back");
  await ev(`[...${sec}.querySelectorAll("button")].find((b) => b.textContent === "Revoke").click()`);
  await until(ev, `${sec}.innerText.includes("Revoke permission?")`, "the Revoke confirmation again");
  await ev(`[...${sec}.querySelectorAll("button")].filter((b) => b.textContent === "Revoke").pop().click()`);
  await until(ev, `!${sec}.innerText.includes("Revoke permission?")`, "the revoke done");
  // Activity opens the panel of that site: result, time, site, scope line, approval id, verification time.
  await ev(`[...${sec}.querySelectorAll(".set-grant")][0].querySelector(".acts button:nth-child(2)").click()`);
  await until(ev, `${sec}.innerText.includes("Sign-in permissions")`, "the activity panel");
  t = await ev(`${sec}.lastElementChild.innerText`);
  for (const w of ["Permission granted", "login.example.com", "Always for this site \u00b7 This computer \u00b7 Pre-approval", "Approval ID: n1", "Verification time:"]) has(t, w, "activity");
  hasNot(t, "other.example.net", "activity is the site's only");
  await shoot("settings-activity", `${sec}.lastElementChild`);
  await click("Back to passkeys", `${sec}.lastElementChild`);
  await until(ev, `!${sec}.innerText.includes("Sign-in permissions")`, "back on the passkeys");
  console.log("passkey ui ok");
  process.exit(0);
})().catch(async (e) => { console.error(e && e.stack || e);
  try { console.error("page: " + (await globalThis.__ev(`(async () => JSON.stringify({ open: document.getElementById("settings").open, tab: document.querySelector("#settabs [aria-selected=true]")?.id, dev: document.getElementById("devices").innerHTML.slice(0, 300), errs: window.__errs, paneHidden: document.getElementById("set-computers").hidden, api: await (await fetch("/api/devices")).text() }))()`))); } catch (x) { /* page gone */ } process.exit(1); });
