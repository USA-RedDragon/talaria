"use strict";
const assert = require("assert");
const fs = require("fs");
const path = require("path");
const [bin, url, dir, liveURL] = process.argv.slice(2);
const shots = process.env.THINK_SCROLL_SHOTS;
const { proc, connect } = require("../cdp.js").launch(bin, dir);

(async () => {
  const c = await connect();
  const { ev, send } = c;
  const active = `Array.from(document.querySelectorAll("#log details.reasoning")).at(-1)`;
  const state = `(() => {
    const log = document.getElementById("log"), d = ${active}, body = d.lastElementChild;
    return { open: d.open, top: body.scrollTop, gap: body.scrollHeight - body.clientHeight - body.scrollTop,
      height: body.clientHeight, outerTop: log.scrollTop, outerGap: log.scrollHeight - log.clientHeight - log.scrollTop };
  })()`;
  const publish = async (endpoint) => {
    const r = await fetch(`${liveURL}/${endpoint}`);
    assert.strictEqual(r.status, 204);
  };
  const delta = async (step, suffix) => {
    await publish(step);
    await c.until(`(${active}).lastElementChild.textContent.endsWith(${JSON.stringify(suffix)})`, `the ${step} thinking delta`);
    await c.frames(3);
    return ev(state);
  };
  const pinned = (s) => assert.ok(s.open && s.top > 0 && s.gap < 2, `open thinking did not follow the new words: ${JSON.stringify(s)}`);
  const point = (sel) => ev(`(() => {
    const e = ${sel}, r = e.getBoundingClientRect(), log = document.getElementById("log").getBoundingClientRect();
    const x = r.left + r.width / 2, y = (Math.max(r.top, log.top) + Math.min(r.bottom, log.bottom)) / 2;
    return e.contains(document.elementFromPoint(x, y)) && { x, y };
  })()`);
  const wheel = async (sel, deltaY) => {
    const p = await point(sel);
    assert.ok(p, "the scroll target is visible");
    await send("Input.dispatchMouseEvent", { type: "mouseWheel", ...p, deltaX: 0, deltaY });
    await c.frames(4);
  };
  const desktop = process.env.THINK_SCROLL_LAYOUT === "desktop";
  const layout = desktop ? "desktop" : "phone";
  const width = desktop ? 1280 : 390;
  await send("Page.enable");
  await send("Emulation.setDeviceMetricsOverride", { width, height: desktop ? 800 : 844, deviceScaleFactor: 1, mobile: !desktop });
  await c.load(url + "/auth/login?next=/", `document.getElementById("sessions").children.length > 0`, "the chat list");
  await ev(`location.hash = "#/s/pc/think-scroll"; 1`);
  await c.until(`document.querySelector("#log details.reasoning") && document.getElementById("log").textContent.includes("before inviting everyone?") && window.HubLogSettled()`, "the stored chat to settle");
  assert.ok(!(await ev(`document.querySelector("#log details.reasoning").open`)), "stored thinking starts collapsed");
  await publish("start");
  const first = await delta("opening", "32. Check seed labels, table space, and signs.\n");
  assert.ok(first.open && first.height > 100 && first.outerGap < 2, `first live block is visible at the page bottom: ${JSON.stringify(first)}`);
  pinned(await delta("rain", "confirm the rain plan before sending invitations."));

  if (shots) {
    for (const scheme of ["light", "dark"]) {
      await send("Emulation.setEmulatedMedia", { features: [{ name: "prefers-color-scheme", value: scheme }] });
      await c.until(`innerWidth === ${width} && matchMedia('(prefers-color-scheme: ${scheme})').matches`, "the screenshot viewport and theme");
      pinned(await delta(scheme, scheme === "light" ? "Keep a spare table near the entrance." : "Post the rain plan beside the entrance."));
      assert.ok(await point(`(${active}).lastElementChild`), "the active thinking is unobscured");
      const { data } = await send("Page.captureScreenshot", { format: "png" });
      fs.writeFileSync(path.join(shots, `${layout}-${scheme}.png`), Buffer.from(data, "base64"));
    }
  }

  await wheel(`(${active}).lastElementChild`, -110);
  const reading = await ev(state);
  assert.ok(reading.gap > 60, "the reader moved back inside thinking");
  const more = await delta("aisle", "Keep the access aisle clear.");
  assert.ok(Math.abs(more.top - reading.top) < 2 && more.gap > reading.gap, "new thinking must not interrupt reading earlier thoughts");
  await wheel(`(${active}).lastElementChild`, 2000);
  assert.ok((await ev(state)).gap < 2, "the reader returned to the end of thinking");
  pinned(await delta("sign-in", "Have a sign-in sheet available."));

  await wheel(`Array.from(document.querySelectorAll("#log .msg.user")).at(-1)`, -550);
  const above = await ev(state);
  assert.ok(above.outerGap > 200, `the reader moved up in the chat: ${JSON.stringify(above)}`);
  const later = await delta("setup", "Check that the room opens early for setup.");
  assert.ok(Math.abs(later.outerTop - above.outerTop) < 2, "new thinking must not interrupt reading earlier messages");
  await ev(`document.getElementById("tobottom").click(); 1`);
  await c.until(`(${state}).outerGap < 2`, "the jump back to the latest message");
  const summary = await point(`(${active}).firstElementChild`);
  assert.ok(summary, "the thinking disclosure is visible");
  await send("Input.dispatchMouseEvent", { type: "mousePressed", ...summary, button: "left", clickCount: 1 });
  await send("Input.dispatchMouseEvent", { type: "mouseReleased", ...summary, button: "left", clickCount: 1 });
  await c.until(`!(${active}).open`, "the thinking block to collapse");
  assert.ok(!(await delta("invite", "The invite is ready for review.")).open, "new words leave a collapsed block closed");
  c.close();
  process.exit(0);
})().catch((e) => { console.error(e); proc.kill(); process.exit(1); });
