"use strict";
// Drives the real hub page in headless Chrome. usage:
//   node run.js CHROME HUB_URL PROFILE_DIR LAYOUT RELOAD
// LAYOUT is "desktop" or "phone", RELOAD is "reload" or "stay".
// Three messages are sent behind a running turn. With RELOAD the page is
// reloaded before Stop, so it knows them only from the hub's records. Stop
// must put all three back in the message box, once each, in the order sent,
// after what the box held; no bubble of them stays; the hub queues nothing.
const assert = require("assert");
const [bin, url, dir, layout, reload] = process.argv.slice(2);
const { proc, connect } = require("../cdp.js").launch(bin, dir);
const { until } = require("../cdp.js");
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const MSGS = ["queued one", "queued two", "queued three"];

(async () => {
  const c = await connect();
  const { ev } = c;
  await c.send("Page.enable");
  if (layout === "phone") {
    await c.send("Emulation.setDeviceMetricsOverride", { width: 390, height: 844, deviceScaleFactor: 3, mobile: true });
    await c.send("Emulation.setTouchEmulationEnabled", { enabled: true, maxTouchPoints: 5 });
  } else {
    await c.send("Emulation.setDeviceMetricsOverride", { width: 1280, height: 900, deviceScaleFactor: 1, mobile: false });
  }
  const open = async () => {
    await ev(`(location.hash = "#/s/pc/run", 1)`);
    await until(ev, `!document.getElementById("composer").hidden && document.getElementById("send").classList.contains("stopmode")`, "the running chat");
  };
  await c.load(url + "/auth/login?next=/", `document.getElementById("sessions").children.length > 0`, "the chat list");
  // The turn starts from a real submit, so Hermes holds its own admission.
  await ev(`(location.hash = "#/s/pc/run", 1)`);
  await until(ev, `!document.getElementById("composer").hidden`, "the chat");
  await ev(`(() => { const i = document.getElementById("input"); i.value = "run slow"; i.dispatchEvent(new Event("input")); document.getElementById("send").click(); return 1; })()`);
  await open();
  for (const [n, text] of MSGS.entries()) {
    await ev(`(() => { const i = document.getElementById("input"); i.value = ${JSON.stringify(text)}; i.dispatchEvent(new Event("input")); document.getElementById("send").click(); return 1; })()`);
    await until(ev, `[...document.querySelectorAll("#log .msg.user")].some((b) => b.textContent.includes(${JSON.stringify(text)}))`, "the bubble of " + text);
    // The page posts each send as it is made, so two sent before the hub
    // answered the first may be admitted in either order. Send the next one
    // only once this one waits in the hub's queue: the order the user sent
    // them in is then the order the hub holds them in.
    await until(ev, `document.querySelectorAll("#log .queued").length >= ${n + 1}`, "the hub to queue " + text);
  }
  await until(ev, `document.querySelectorAll("#log .queued").length >= 3`, "all three to wait");
  if (reload === "reload") {
    await c.load(url + "/?r=1#/s/pc/run", `document.getElementById("sessions").children.length > 0`, "the chat list after reload");
    await open();
    await until(ev, `[...document.querySelectorAll("#log .msg.user")].filter((b) => /queued (one|two|three)/.test(b.textContent)).length >= 3`, "the three messages shown again after reload");
  }
  const bubbles = () => ev(`[...document.querySelectorAll("#log .msg.user")].filter((b) => /queued (one|two|three)/.test(b.textContent)).length`);
  // Stop with the stop button (Esc on desktop), with something typed meanwhile.
  await ev(`(() => { const i = document.getElementById("input"); i.value = "typed before"; i.dispatchEvent(new Event("input")); return 1; })()`);
  if (layout === "phone") {
    // The button reads send while the box has text; empty box stops. Move the text aside.
    await ev(`(() => { const i = document.getElementById("input"); i.value = ""; i.dispatchEvent(new Event("input")); document.getElementById("send").click(); return 1; })()`);
  } else {
    await ev(`(() => { document.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true })); return 1; })()`);
  }
  await until(ev, `document.getElementById("input").value.includes("queued three")`, "the messages back in the box");
  await sleep(1500);
  const box = await ev(`document.getElementById("input").value`);
  const want = layout === "phone" ? MSGS.join("\n\n") : ["typed before", ...MSGS].join("\n\n");
  assert.strictEqual(box, want, `${layout}/${reload}: box ${JSON.stringify(box)}`);
  assert.strictEqual(await bubbles(), 0, "their bubbles are gone");
  const q = await ev(`fetch("/api/sessions/pc/run/inputs").then((r) => r.json()).then((j) => j.pending.length)`);
  assert.strictEqual(q, 0, "the hub queues nothing");
  {
    // A reload after Stop must not bring them back as bubbles either.
    await c.load(url + "/?r=2#/s/pc/run", `document.getElementById("sessions").children.length > 0`, "the chat list after Stop");
    await sleep(1000);
    const seen = [];
    for (let k = 0; k < 40; k++) { seen.push(await bubbles()); await sleep(100); }
    assert.strictEqual(seen[seen.length - 1], 0, "nothing came back as a bubble after reload");
  }
  console.log("ok");
  c.close();
  await new Promise((r) => { if (proc.exitCode !== null) r(); else proc.once("exit", r); });
})().catch((e) => { console.error(e); proc.kill(); process.exit(1); });
