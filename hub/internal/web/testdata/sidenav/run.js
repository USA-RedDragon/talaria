"use strict";
// Drives the real hub page: the Scheduled/Memory/Leftovers block at the
// bottom of the sidebar (the phone drawer at 390, the sidebar at 1280).
// usage: node run.js BROWSER_BIN HUB_URL PROFILE_DIR PHASE
// Chrome emulates a phone for 390; Firefox resizes its window. Asserts, with
// a long chat list: the block stays put while the list scrolls, the last
// chat row scrolls fully above the block and its fade, the block has its own
// surface, divider, shadow and fade, Memory has the book icon and no blue
// dot, and the amber count shows only with changes pending.
// PHASE "pending": the backend has one change waiting; "clear": none.
// With SIDENAV_SHOTS set (Chrome only) it saves screenshots there.
const assert = require("assert");
const fs = require("fs");
const [bin, url, dir, phase] = process.argv.slice(2);
const firefox = /firefox/.test(bin);
const shots = phase === "pending" ? process.env.SIDENAV_SHOTS || "" : "";
const open = firefox ? require("../bidi.js").launch(bin, dir) : require("../cdp.js").launch(bin, dir);
const { proc, connect } = open;

(async () => {
  const c = await connect();
  const { ev } = c;
  const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
  const until = async (expr, what, ms = 20000) => {
    const end = Date.now() + ms;
    let last;
    for (;;) {
      last = await ev(`(() => { try { return ${expr}; } catch (e) { return false; } })()`);
      if (last) return last;
      if (Date.now() > end) throw new Error(`timed out waiting for ${what}; last ${JSON.stringify(last)}`);
      await sleep(25);
    }
  };
  const size = async (w, h, scheme) => {
    if (firefox) await c.send("browsingContext.setViewport", { context: c.context, viewport: { width: w, height: h } });
    else {
      await c.send("Emulation.setDeviceMetricsOverride", { width: w, height: h, deviceScaleFactor: w < 500 ? 2 : 1, mobile: w < 500 });
      await c.send("Emulation.setEmulatedMedia", { features: [{ name: "prefers-color-scheme", value: scheme || "light" }] });
    }
    await until(`innerWidth === ${w}`, "the width");
  };
  const load = async (w) => {
    if (firefox) await c.goto(url + "/auth/login?next=/");
    else await c.load(url + "/auth/login?next=/", "true", "the page");
    await until(`document.querySelectorAll("#sessions .item").length >= 40`, "the long chat list");
    await until(`!document.getElementById("memnav").hidden && !document.getElementById("schednav").hidden && !document.getElementById("leftnav").hidden`, "the three links");
    if (w < 761) {
      await ev(`(document.getElementById("menu").click(), 1)`);
      await until(`document.getElementById("side").classList.contains("open") && document.getElementById("side").getAnimations().length === 0`, "the drawer to open");
    }
  };
  const geo = () => ev(`(() => {
    const r = (n) => { const b = n.getBoundingClientRect(); return { top: b.top, bottom: b.bottom, left: b.left, right: b.right, h: b.height }; };
    const s = document.getElementById("sessions"), nb = document.getElementById("sidenav");
    const items = s.querySelectorAll(".item"), last = items[items.length - 1];
    const lr = r(last), cx = (lr.left + lr.right) / 2, cy = (lr.top + lr.bottom) / 2;
    const hit = document.elementFromPoint(cx, cy);
    const fade = getComputedStyle(nb, "::before");
    return { list: r(s), nav: r(nb), side: r(document.getElementById("side")), foot: r(document.querySelector(".side-foot")), last: lr,
      lastHit: !!hit && last.contains(hit), scrollTop: s.scrollTop, scrollMax: s.scrollHeight - s.clientHeight,
      fadeH: parseFloat(fade.height) || 0, fadeBg: fade.backgroundImage, vh: innerHeight };
  })()`);

  const check = async (w, h) => {
    await size(w, h);
    await load(w);
    const phone = w < 761;
    // A list too long for the screen, the block in view.
    let g = await geo();
    assert.ok(g.scrollMax > 300, `the list does not scroll: ${JSON.stringify(g)}`);
    assert.ok(g.nav.bottom <= g.vh + 1 && g.nav.h > 40, "the block is not in view: " + JSON.stringify(g));
    assert.ok(Math.abs(g.nav.bottom - g.foot.top) <= 1.5, "the block is not right above the footer: " + JSON.stringify(g));
    assert.ok(g.list.bottom <= g.nav.top + 1, "the list runs under the block: " + JSON.stringify(g));
    const top0 = g.nav.top;
    // The block stays put while the list scrolls.
    for (const frac of [0.3, 0.7, 1]) {
      await ev(`(() => { const s = document.getElementById("sessions"); s.scrollTop = (s.scrollHeight - s.clientHeight) * ${frac}; return 1; })()`);
      await sleep(80);
      const m = await geo();
      assert.ok(Math.abs(m.nav.top - top0) < 0.5 && Math.abs(m.nav.bottom - g.nav.bottom) < 0.5, `the block moved at ${frac}: ${m.nav.top} vs ${top0}`);
    }
    // At the bottom the last chat is fully visible above the block and its fade.
    await until(`(() => { const s = document.getElementById("sessions"); return s.scrollTop >= s.scrollHeight - s.clientHeight - 1; })()`, "the list bottom");
    g = await geo();
    assert.ok(g.fadeH > 4, "no fade above the block: " + JSON.stringify(g));
    assert.ok(/gradient/.test(g.fadeBg), "the fade is no gradient: " + g.fadeBg);
    assert.ok(g.last.top >= g.list.top - 0.5, "the last chat is above the list: " + JSON.stringify(g));
    assert.ok(g.last.bottom <= g.nav.top - g.fadeH + 1, `the last chat is under the fade: ${JSON.stringify(g)}`);
    assert.ok(g.lastHit, "the last chat is covered: " + JSON.stringify(g));
    // Surface, divider and shadow of the block; the footer under it.
    const st = await ev(`(() => {
      const nb = document.getElementById("sidenav"), cs = getComputedStyle(nb), sd = getComputedStyle(document.getElementById("side"));
      const n = document.getElementById("memnav"), ic = n.querySelector("svg"), cnt = document.getElementById("memcount");
      const cb = cnt.getBoundingClientRect(), nbx = n.getBoundingClientRect(), vis = !cnt.hidden && getComputedStyle(cnt).display !== "none";
      const sib = (id) => { const x = document.getElementById(id); return x ? x.parentElement === nb : true; };
      return { bg: cs.backgroundColor, sideBg: sd.backgroundColor, border: cs.borderTopWidth, shadow: cs.boxShadow, dot: !!document.querySelector(".memdot"),
        icon: ic ? [ic.getBoundingClientRect().width, getComputedStyle(ic).strokeWidth, getComputedStyle(ic).fill] : null,
        count: { vis, text: cnt.textContent, right: cb.right, navRight: nbx.right, bg: getComputedStyle(cnt).backgroundColor },
        kids: sib("schednav") && sib("memnav") && sib("leftnav") };
    })()`);
    assert.notStrictEqual(st.bg, st.sideBg, "the block has no surface of its own");
    assert.strictEqual(st.border, "1px", "no divider on the block");
    assert.notStrictEqual(st.shadow, "none", "no shadow on the block");
    assert.ok(st.kids, "Scheduled, Memory and Leftovers are not in the block");
    assert.ok(!st.dot, "the blue Memory dot is back");
    assert.ok(st.icon && Math.round(st.icon[0]) === 16 && st.icon[1] === "2px" && st.icon[2] === "none", "Memory has no 1rem stroke icon: " + JSON.stringify(st.icon));
    if (phase === "pending") {
      assert.ok(st.count.vis && st.count.text === "1", "the pending count does not show: " + JSON.stringify(st.count));
      assert.ok(st.count.navRight - st.count.right < 14, "the count is not right-aligned: " + JSON.stringify(st.count));
    } else {
      assert.ok(!st.count.vis && st.count.text === "", "the count shows with nothing pending: " + JSON.stringify(st.count));
    }
    if (shots && !firefox) {
      for (const scheme of ["light", "dark"]) {
        await size(w, h, scheme);
        await sleep(400);
        await ev(`(() => { const s = document.getElementById("sessions"); s.scrollTop = s.scrollHeight; return 1; })()`);
        await sleep(300);
        const r = await c.send("Page.captureScreenshot", { format: "png" });
        fs.writeFileSync(`${shots}/sidenav-${w}-${scheme}.png`, Buffer.from(r.data, "base64"));
      }
    }
  };

  await check(1280, 800);
  await check(390, 800);
  console.log("ok");
  c.close();
  process.exit(0);
})().catch((e) => { console.error(e); proc.kill(); process.exit(1); });
