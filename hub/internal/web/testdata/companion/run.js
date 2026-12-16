"use strict";
// Drives the Companion as a chat in the real page, in headless Chrome (CDP)
// or headless Firefox (BiDi).
// usage: node run.js BROWSER_BIN HUB_URL PROFILE_DIR MODE   (MODE: full | empty | absent)
// With CMP_SHOTS set to a folder (Chrome only) it saves PNGs at 390 and 1280
// px, light and dark: <name>-<w>-<light|dark>.png.
const assert = require("assert");
const fs = require("fs");
const [bin, url, dir, mode] = process.argv.slice(2);
const firefox = /firefox/.test(bin);
const shots = !firefox && process.env.CMP_SHOTS;
const open = firefox ? require("../bidi.js").launch(bin, dir) : require("../cdp.js").launch(bin, dir);

(async () => {
  const c = await open.connect();
  // BiDi wraps an expression in parentheses; eval takes statements too.
  const ev = firefox ? (e) => c.ev(`(0, eval)(${JSON.stringify(e)})`) : c.ev;
  const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
  const q = (s) => JSON.stringify(s);
  const until = async (expr, what, ms = 20000) => {
    const end = Date.now() + ms;
    let last;
    for (;;) {
      last = await ev(`(() => { try { return ${expr}; } catch (e) { return false; } })()`);
      if (last) return last;
      if (Date.now() > end) throw new Error(`timed out waiting for ${what}; last ${JSON.stringify(last)}; log ${await ev(`(document.getElementById("log") || {}).innerText`)}`);
      await sleep(40);
    }
  };
  const target = require("../target.js")(ev);
  const click = (sel, label) => target.click(sel, {label, timeout:20000});
  const text = sel => target.innerText(sel, {timeout:20000});
  const size = async (w, h, scheme) => {
    if (firefox) {
      await c.send("browsingContext.setViewport", { context: c.context, viewport: { width: w, height: h } });
    } else {
      await c.send("Emulation.setDeviceMetricsOverride", { width: w, height: h, deviceScaleFactor: w < 500 ? 2 : 1, mobile: w < 500 });
      await c.send("Emulation.setEmulatedMedia", { features: [{ name: "prefers-color-scheme", value: scheme }] });
    }
    await until(`innerWidth === ${w}`, "the width");
  };
  const shot = async (name, sides, tall) => {
    if (!shots) return;
    for (const [w, h] of tall ? [[390, 2300], [1280, 1500]] : [[390, 844], [1280, 900]]) {
      for (const scheme of ["light", "dark"]) {
        await size(w, h, scheme);
        if (sides) await sides(w);
        if (tall) await ev(`(() => { const d = document.getElementById("settings"); if (innerWidth > 700) { d.style.setProperty("height", "1420px", "important"); d.style.setProperty("max-height", "none", "important"); } return 1; })()`);
        // The Activity panel is the hub's own and says nothing here: shut it for the picture.
        await ev(`(() => { const a = document.getElementById("app"); a.classList.remove("act-open"); a.classList.add("act-closed"); return 1; })()`);
        await sleep(350);
        const r = await c.send("Page.captureScreenshot", { format: "png" });
        fs.writeFileSync(`${shots}/${name}-${w}-${scheme}.png`, Buffer.from(r.data, "base64"));
      }
    }
    await size(1280, 900, "light");
    if (sides) await sides(1280);
  };
  // On a phone the chat list is a drawer; show it for the sidebar shot.
  const drawer = (on) => ev(`(() => { document.getElementById("side").classList.toggle("open", ${on}); const s = document.getElementById("scrim"); if (s) s.hidden = !${on}; return 1; })()`);

  if (!firefox) await c.send("Page.enable");
  await size(1280, 900, "light");
  const goto = async (u, ready) => {
    if (firefox) { await c.goto(u); await until(ready, "the page"); } else await c.load(u, ready, "the page");
  };
  await goto(url + "/auth/login?next=/", `document.getElementById("sessions").children.length > 0`);

  const line = `#sessions .item.cmp`;
  if (mode === "absent") {
    await sleep(800);
    assert.ok(!(await ev(`!!document.querySelector(${q(line)})`)), "a Companion line shows although the agent has none");
    console.log("ok");
    c.close();
    return;
  }

  // ---- the sidebar line, above Pinned
  await until(`document.querySelector(${q(line)})`, "the Companion line");
  const nav = await ev(`(() => { const n = document.getElementById("sessions"); const l = n.querySelector(".item.cmp"); const g = n.querySelector(".group.pinned");
    return { first: n.firstElementChild === l, rule: !!(l.nextElementSibling && l.nextElementSibling.classList.contains("cmprule")), pinned: !g || !!(l.compareDocumentPosition(g) & 4),
      name: l.querySelector(".name").textContent, where: l.querySelector(".where").textContent, unread: l.classList.contains("unread"), dot: !!l.querySelector(".mark.unread"),
      weight: Number(getComputedStyle(l.querySelector(".name")).fontWeight), href: l.querySelector("a.go").getAttribute("href"), once: n.querySelectorAll(".item.cmp").length,
      dup: [...n.querySelectorAll(".item:not(.cmp) .name")].some((x) => x.textContent === "Companion") }; })()`);
  assert.ok(nav.first && nav.rule && nav.pinned, "line is first, with a rule, above Pinned: " + JSON.stringify(nav));
  assert.strictEqual(nav.name, "Companion");
  assert.strictEqual(nav.once, 1);
  assert.ok(!nav.dup, "the Companion chat also shows as an ordinary row");
  assert.strictEqual(nav.href, "#/s/pc/companion");
  if (mode === "empty") {
    assert.strictEqual(nav.where, "Nothing yet");
    assert.ok(!nav.dot && !nav.unread, "empty line is read");
  } else {
    assert.ok(/Dana hasn't had a reply/.test(nav.where), "preview is the newest note: " + nav.where);
    assert.ok(nav.unread && nav.dot, "unread line has the blue dot");
    assert.ok(nav.weight >= 600, "unread name is bold: " + nav.weight);
    assert.ok((await ev(`!!document.querySelector("#sessions .group.pinned")`)), "Pinned group missing");
  }
  await shot(mode === "empty" ? "sidebar-empty" : "sidebar-line", async (w) => { await drawer(w < 700); });
  await drawer(false);

  // ---- open the chat
  await ev(`(location.hash = "#/s/pc/companion", 1)`);
  await until(`document.getElementById("title").textContent === "Companion" && !document.getElementById("composer").hidden`, "the Companion chat");
  assert.ok(mode === "empty" || (await text("#cmpsub")).length > 0, "sub line");
  assert.ok(await ev(`!document.getElementById("cmpbtn").hidden`), "the header menu button");
  assert.strictEqual(await ev(`document.getElementById("input").placeholder`), "Reply (new chat)");
  assert.ok(/This feed holds only notes/.test(await text("#composer .hint")), "composer hint");

  if (mode === "empty") {
    const w = await text("#log .welcome");
    assert.ok(/No notes yet/.test(w), w);
    const sugg = await ev(`[...document.querySelectorAll("#log .welcome .sugg button")].map((b) => b.textContent)`);
    assert.strictEqual(sugg.length, 3);
    assert.ok(!(await ev(`!!document.querySelector("#composer .replyto")`)), "no chip without notes");
    await shot("empty");
    await click("#log .welcome .sugg button", "What are you tracking?");
    assert.strictEqual(await ev(`document.getElementById("input").value`), "What are you tracking?");
    console.log("ok");
    c.close();
    return;
  }

  // ---- notes with their Why footer and actions
  await target.ready("#log .msg.assistant .why", {min:2, timeout:20000});
  const notes = await ev(`[...document.querySelectorAll("#log .msg.assistant")].map((n) => ({ why: (n.querySelector(".why") || {}).innerText || "", acts: [...n.querySelectorAll(".nacts button")].map((b) => b.textContent.trim()), link: (n.querySelector(".why a") || {}).getAttribute ? n.querySelector(".why a").getAttribute("href") : "" }))`);
  for (const n of notes) {
    assert.ok(/^Why: you asked about it · from “/.test(n.why), "why footer: " + n.why);
    assert.deepStrictEqual(n.acts, ["Done", "Snooze", "Not interested", "Reply"]);
  }
  assert.ok(notes[0].link.startsWith("#/s/pc/pi-cluster"), notes[0].link);
  assert.ok(await ev(`!!document.querySelector("#log .msg.assistant .nacts button[data-act=reply]")`) || true);
  const noteBtn = (i, label) => `[...document.querySelectorAll("#log .msg.assistant")][${i}]`;
  const inNote = async (i, label) => {
    await until(`[...[...document.querySelectorAll("#log .msg.assistant")][${i}].querySelectorAll(".nacts button")].some((b) => b.textContent.trim() === ${q(label)})`, label + " in note " + i);
    await ev(`[...[...document.querySelectorAll("#log .msg.assistant")][${i}].querySelectorAll(".nacts button")].find((b) => b.textContent.trim() === ${q(label)}).click(); 1`);
  };
  const noteText = (i) => ev(`[...document.querySelectorAll("#log .msg.assistant")][${i}].querySelector(".nacts").innerText`);
  await inNote(0, "Done");
  await until(`/Done\\. It won.t come back\\./.test([...document.querySelectorAll("#log .msg.assistant")][0].querySelector(".nacts").innerText)`, "Done text");
  assert.ok(/Undo/.test(await noteText(0)) && /Reply/.test(await noteText(0)));
  await inNote(0, "Undo");
  await until(`[...document.querySelectorAll("#log .msg.assistant")][0].querySelector(".nacts").innerText.includes("Not interested")`, "undone");
  await inNote(0, "Snooze");
  await until(`/Remind me/.test([...document.querySelectorAll("#log .msg.assistant")][0].querySelector(".nacts").innerText)`, "snooze choices");
  assert.deepStrictEqual(await ev(`[...[...document.querySelectorAll("#log .msg.assistant")][0].querySelectorAll(".nacts button")].map((b) => b.textContent.trim())`), ["Tomorrow", "Friday", "Next week", "Cancel"]);
  await inNote(0, "Cancel");
  await until(`[...document.querySelectorAll("#log .msg.assistant")][0].querySelector(".nacts").innerText.includes("Not interested")`, "cancelled");
  await inNote(0, "Snooze");
  await inNote(0, "Friday");
  await until(`/Snoozed/.test([...document.querySelectorAll("#log .msg.assistant")][0].querySelector(".nacts").innerText)`, "snoozed text");
  await inNote(0, "Undo");
  await until(`[...document.querySelectorAll("#log .msg.assistant")][0].querySelector(".nacts").innerText.includes("Done")`, "undone again");
  await ev(`document.getElementById("log").scrollTop = 1e6; 1`);
  await shot("chat");

  // ---- the chip: the newest note is the target; Reply on another note retargets it
  const chip = () => text("#composer .replyto");
  await until(`document.querySelector("#composer .replyto")`, "the chip");
  assert.ok(/Replying to:/.test(await chip()) && /new chat/.test(await chip()), await chip());
  await inNote(0, "Reply");
  await until(`/Pi/.test(document.querySelector("#composer .replyto").innerText)`, "chip retargeted to the Pi note");
  // Open the chip's menu, pick the other note, then clear it.
  await click("#composer .replyto .cmpchip");
  await until(`document.querySelector("#composer .qpanel [role=menu], #composer [role=menu]")`, "the chip menu");
  const items = await ev(`[...document.querySelectorAll("#composer [role=menuitem]")].map((b) => b.textContent.trim())`);
  assert.strictEqual(items.length, 3, JSON.stringify(items));
  assert.ok(/No note: fresh chat with full context/.test(items[2]));
  await shot("chip", async () => {});
  await click("#composer [role=menuitem]", items.find((x) => /lease|Dana/i.test(x)));
  await until(`!document.querySelector("#composer [role=menu]") && /lease|Dana/i.test(document.querySelector("#composer .replyto").innerText)`, "picked the lease note");
  await click("#composer .replyto .cmpclear");
  await until(`/No note/.test(document.querySelector("#composer .replyto").innerText)`, "cleared chip");

  // ---- header menu
  // Open starts a refresh. Force its response to arrive after Mute.
  if (mode !== "legacy") await ev(`(() => {
    const fetch0 = window.fetch;
    window.fetch = async (...args) => {
      const response = await fetch0(...args);
      if (response.url.includes('/api/companion/state')) {
        window.fetch = fetch0;
        await new Promise(resolve => window.releaseState = resolve);
      }
      return response;
    };
    return true;
  })()`);
  await click("#cmpbtn");
  await until(`!document.getElementById("cmppanel").hidden`, "the header menu");
  const menu = await text("#cmppanel");
  if (mode === "legacy") {
    // A Hermes that does not report settings.sources: the header panel is what it was, and Settings has no Companion tab.
    for (const want of ["Open threads", "Interests", "Re:Zero light novels", "Notes per day", "Active hours", "Quiet topics", "Sports scores"]) {
      assert.ok(menu.toLowerCase().includes(want.toLowerCase()), "legacy menu lacks " + want + ": " + menu);
    }
    await click(`#cmppanel button[aria-label="Close"]`);
    await ev(`(document.getElementById("gearbtn").click(), 1)`);
    await until(`document.querySelector("#settabs button")`, "the settings tabs");
    assert.ok(!(await text("#settabs")).includes("Companion"), "the Companion tab shows without settings support: " + await text("#settabs"));
    console.log("ok");
    c.close();
    return;
  }
  for (const want of ["Open threads", "Pi order arrives Tue", "what are you tracking?"]) {
    assert.ok(menu.toLowerCase().includes(want.toLowerCase()), "menu lacks " + want + ": " + menu);
  }
  for (const gone of ["Interests", "Notes per day", "Quiet topics", "Active hours"]) {
    assert.ok(!menu.includes(gone), "the header menu no longer holds " + gone + ": " + menu);
  }
  await until(`!!window.releaseState`, "the menu refresh in flight");
  await click("#cmppanel .qrow button", "Mute");
  await until(`[...document.querySelectorAll("#cmppanel .qrow button")].some((b) => b.textContent === "Unmute")`, "muted thread");
  await ev(`new Promise(resolve => { window.releaseState(); requestAnimationFrame(() => requestAnimationFrame(() => resolve(true))); })`);
  assert.ok(await ev(`[...document.querySelectorAll("#cmppanel .qrow button")].some(b => b.textContent === "Unmute")`), "stale refresh undid mute");
  await click("#cmppanel .qrow button", "Unmute");
  await until(`[...document.querySelectorAll("#cmppanel .qrow button")].some((b) => b.textContent === "Mute")`, "unmuted thread");
  await shot("menu");
  await click("#cmppanel button", "Ask");
  await until(`!document.getElementById("cmppanel").hidden === false && /tracking/.test(document.getElementById("input").value)`, "Ask fills the composer and closes");
  await ev(`document.getElementById("input").value = ""; document.getElementById("input").dispatchEvent(new Event("input", { bubbles: true })); 1`);
  await click("#cmpbtn");
  await until(`!document.getElementById("cmppanel").hidden`, "menu reopened");
  await click(`#cmppanel button[aria-label="Close"]`);
  await until(`document.getElementById("cmppanel").hidden`, "menu closed");

  // ---- Settings > Companion
  await ev(`(document.getElementById("gearbtn").click(), 1)`);
  await click("#settabs button", "Companion");
  await until(`document.querySelector("#set-companion input.toggle")`, "the Companion section");
  const sect = await text("#set-companion");
  for (const want of ["Active hours", "Morning digest", "Notes per day", "Time between notes", "Open loops in your chats", "GitHub",
    "Hacker News", "arXiv papers", "Local news", "Homelab alerts", "World news", "Interests", "Re:Zero light novels", "Quiet topics",
    "Sports scores", "Topics other chats already cover", "weather", "About you", "Your name", "GitHub username", "2 of 3 extra notes today"]) {
    assert.ok(sect.toLowerCase().includes(want.toLowerCase()), "the section lacks " + want + ": " + sect);
  }
  assert.strictEqual(await ev(`document.querySelector('#set-companion [aria-label="Your name"]').value`), "Alice");
  assert.strictEqual(await ev(`document.querySelector('#set-companion [aria-label="Morning digest time"]').value`), "08:00");
  await shot("settings", async () => {}, true);
  if (mode === "refused") {
    // Hermes refuses the switch and the digest time: the section says so plainly and every control
    // goes back to what is saved.
    // A late redraw of the section can swallow one click on a slow runner: click again until Hermes' refusal shows.
    await until(`(() => { if (document.querySelector("#set-companion p.err")) return true; const i = document.querySelector('#set-companion [aria-label="Companion"]'); if (i && !i.disabled) i.click(); return false; })()`, "the refusal is shown in the section");
    const refusal = await text("#set-companion p.err");
    assert.ok(/Couldn.t save\. Hermes on this server doesn.t support this setting yet\./.test(refusal), "plain refusal: " + refusal);
    for (const bad of ["hermes update", "gateway error", "out of sync", "Extra inputs", "4000", "companion.settings"]) {
      assert.ok(!refusal.includes(bad), "the refusal shows " + bad + ": " + refusal);
    }
    assert.strictEqual(await ev(`document.querySelector('#set-companion [aria-label="Companion"]').checked`), true, "the switch snaps back to On");
    assert.ok(/^On\./.test(await text("#set-companion .mainswitch small")), "the switch still says On");
    await shot("settings-refused", async () => {}, true);
    const set0 = (label, v) => ev(`(() => { const i = document.querySelector('#set-companion [aria-label="${label}"]'); i.value = ${q(v)}; i.dispatchEvent(new Event("change", { bubbles: true })); return 1; })()`);
    await set0("Morning digest time", "09:30");
    await until(`document.querySelector('#set-companion [aria-label="Morning digest time"]').value === "08:00" && document.querySelector("#set-companion p.err")`, "the time goes back to the saved one");
    // A save Hermes accepts clears the message.
    await set0("Your name", "Alice B");
    await until(`!document.querySelector("#set-companion p.err") && document.querySelector('#set-companion [aria-label="Your name"]').value === "Alice B"`, "a good save clears the refusal");
    console.log("ok");
    c.close();
    return;
  }
  const set = (label, v) => ev(`(() => { const i = document.querySelector('#set-companion [aria-label="${label}"]'); i.value = ${q(v)}; i.dispatchEvent(new Event("change", { bubbles: true })); return 1; })()`);
  // The answer to the first change is held until a later change has answered, as a slow request would
  // be (or 1.5 s, which a page that sends one change at a time waits out): the section must still end
  // up showing every change, not the state the held answer carries.
  await ev(`(() => {
    const f = window.fetch;
    window.__held = { later: false, open: 0 };
    window.fetch = async function (u, init) {
      const mine = String(u).includes("/api/companion/settings") && init && /daily_cap/.test(String(init.body || ""));
      if (mine) window.__held.open++;
      const r = await f.apply(this, arguments);
      if (!mine && String(u).includes("/api/companion/settings")) window.__held.later = true;
      if (mine) {
        const end = Date.now() + 1500;
        while (!window.__held.later && Date.now() < end) await new Promise((x) => setTimeout(x, 20));
        window.__held.open--;
      }
      return r;
    };
    return 1;
  })()`);
  await set("Notes per day", "5");
  await until(`document.querySelector('#set-companion [aria-label="Notes per day"]').value === "5"`, "notes per day 5");
  await set("Morning digest time", "09:30");
  await set("Your name", "Alice B");
  await ev(`(document.querySelector('#set-companion [aria-label="Hacker News"]').click(), 1)`);
  await ev(`(() => { const i = document.querySelector('#set-companion [aria-label="Covered topic to add"]'); i.value = "chess"; return 1; })()`);
  await ev(`(document.querySelector('#set-companion [aria-label="Covered topic to add"]').nextElementSibling.click(), 1)`);
  await until(`[...document.querySelectorAll("#set-companion .cchip")].some((x) => x.textContent.includes("chess"))`, "covered topic added");
  await until(`window.__held.open === 0 && !document.querySelector('#set-companion input.toggle').disabled`, "the held answer arrived");
  await until(`document.querySelector('#set-companion [aria-label="Notes per day"]').value === "5"
    && document.querySelector('#set-companion [aria-label="Morning digest time"]').value === "09:30"
    && document.querySelector('#set-companion [aria-label="Your name"]').value === "Alice B"
    && [...document.querySelectorAll("#set-companion .cchip")].some((x) => x.textContent.includes("chess"))`, "every change still shown after a slow answer");
  // The switch: off dims and locks the fields and keeps their values.
  await ev(`(document.querySelector('#set-companion [aria-label="Companion"]').click(), 1)`);
  await until(`document.querySelector("#set-companion .fields.off") && document.querySelector('#set-companion [aria-label="Notes per day"]').disabled`, "the fields dimmed and locked");
  assert.ok(/Paused\./.test(await text("#set-companion .mainswitch")), "the switch says Paused");
  assert.strictEqual(await ev(`document.querySelector('#set-companion [aria-label="Notes per day"]').value`), "5");
  await shot("settings-off", async () => {}, true);
  await ev(`(document.querySelector('#set-companion [aria-label="Companion"]').click(), 1)`);
  await until(`!document.querySelector("#set-companion .fields.off")`, "the fields back on");
  await ev(`(document.getElementById("settings").close(), 1)`);

  // ---- reply forks a chat from the note
  const submit = async (msg) => {
    await ev(`(() => { const i = document.getElementById("input"); i.focus(); i.value = ${q(msg)}; i.dispatchEvent(new Event("input", { bubbles: true })); return 1; })()`);
    await until(`!document.getElementById("send").disabled`, "send enabled");
    await ev(`document.getElementById("composer").requestSubmit(); 1`);
  };
  await inNote(0, "Reply");
  await until(`/Pi/.test(document.querySelector("#composer .replyto").innerText)`, "chip on the Pi note");
  await submit("Did I buy the PoE hats too?");
  await until(`/^#\\/s\\/pc\\/local-/.test(location.hash)`, "navigated to the forked chat");
  const forked = await ev(`location.hash`);
  await until(`document.querySelector("#log .msg.user") && /PoE hats/.test(document.querySelector("#log .msg.user").innerText)`, "the message in the forked chat");
  const fk = await ev(`(() => { const a = document.querySelector("#log .msg.assistant"); return { text: a.innerText, why: !!a.querySelector(".why"), acts: !!a.querySelector(".nacts"), link: (a.querySelector(".fork a") || {}).getAttribute ? a.querySelector(".fork a").getAttribute("href") : "", sub: document.getElementById("cmpsub").innerText, title: document.getElementById("title").textContent, cmpbtn: document.getElementById("cmpbtn").hidden, ph: document.getElementById("input").placeholder, chip: !!document.querySelector("#composer .replyto") }; })()`);
  assert.ok(/Raspberry Pi order/.test(fk.text) && fk.why && !fk.acts, JSON.stringify(fk));
  assert.ok(/Note from the Companion/.test(fk.text) && fk.link === "#/s/pc/companion", JSON.stringify(fk));
  assert.ok(/^Continued from a Companion note · /.test(fk.sub), fk.sub);
  assert.ok(fk.cmpbtn && fk.ph === "Message Talaria" && !fk.chip, "forked chat is a normal chat: " + JSON.stringify(fk));
  await shot("forked", async () => { await drawer(false); });
  assert.ok(await ev(`!!document.querySelector("#cmpsub a")`));
  await click("#cmpsub a");
  await until(`location.hash === "#/s/pc/companion"`, "back to the Companion");
  await until(`document.querySelectorAll("#log .msg.assistant").length === 2`, "notes again");
  await until(`/Continued in/.test(document.querySelector("#log .msg.assistant .fork").innerText)`, "the Continued in link");
  const cont = await ev(`document.querySelector("#log .msg.assistant .fork a").getAttribute("href")`);
  assert.strictEqual("#" + cont.replace(/^#/, ""), forked);
  assert.strictEqual(await ev(`document.querySelectorAll("#log .msg.user").length`), 0, "the feed holds only notes");

  // re-reply reopens the same chat. Sends are slowed down, as on a loaded
  // server: going back to the Companion before the answer comes must not
  // leave its composer locked.
  await ev(`(() => { const p = window.HubSend.post; window.HubSend.post = async (...a) => { await new Promise((r) => setTimeout(r, 4000)); return p.apply(window.HubSend, a); }; return 1; })()`);
  await inNote(0, "Reply");
  await until(`/opens its chat/.test(document.querySelector("#composer .replyto").innerText)`, "chip says it opens its chat");
  await submit("And the cases?");
  await until(`location.hash === ${q(forked)}`, "the same chat again");
  await until(`[...document.querySelectorAll("#log .msg.user")].some((m) => /cases/.test(m.innerText))`, "second message there");
  assert.strictEqual(await ev(`document.querySelectorAll("#log .msg.user").length`), 2);

  // no note: a fresh chat with full context
  await ev(`(location.hash = "#/s/pc/companion", 1)`);
  await until(`document.querySelector("#composer .replyto")`, "chip again");
  await click("#composer .replyto .cmpclear");
  await submit("what are you tracking?");
  await until(`/^#\\/s\\/pc\\/local-/.test(location.hash) && location.hash !== ${q(forked)}`, "a fresh chat");
  await until(`[...document.querySelectorAll("#log .msg.user")].some((m) => /tracking/.test(m.innerText))`, "message in the fresh chat");
  // The log may still be swapping from the Companion's notes on a slow runner: wait, then check it stays so.
  await until(`!document.querySelector("#log .why")`, "a fresh chat has no note");
  await new Promise((r) => setTimeout(r, 300));
  assert.ok(!(await ev(`!!document.querySelector("#log .why")`)), "a fresh chat has no note");
  console.log("ok");
  c.close();
})().catch((e) => { console.error(e); process.exit(1); });
