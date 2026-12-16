"use strict";
// Drives the real hub page in headless Chrome or Firefox (BiDi; picked when
// the path has "firefox" in it). usage: node run.js BROWSER_BIN HUB_URL PROFILE_DIR
// A chat whose snapshot cut a long tool output that the chat no longer has
// (the hub answers 404 to /tool-output). The card says so inline, and no
// toast rises, neither when the reader opens the card nor when the page opens
// it again by itself after the reader left the chat and came back.
const assert = require("assert");
const [bin, url, dir] = process.argv.slice(2);
const firefox = /firefox/.test(bin);
const open = firefox ? require("../bidi.js").launch(bin, dir) : require("../cdp.js").launch(bin, dir);

(async () => {
  const c = await open.connect();
  const { ev, target } = c;
  const until = async (expr, what, ms = 20000) => {
    const end = Date.now() + ms;
    for (;;) {
      if (await ev(`(() => { try { return !!(${expr}); } catch (e) { return false; } })()`)) return;
      if (Date.now() > end) throw new Error("timed out waiting for " + what);
      await new Promise((r) => setTimeout(r, 25));
    }
  };
  if (firefox) await c.goto(url + "/auth/login?next=/");
  else { await c.send("Page.enable"); await c.load(url + "/auth/login?next=/", "true", "the page"); }
  await until(`document.querySelector('#sessions a.go[href="#/s/pc/gone"]')`, "the chat list");
  // The chat has lost the row: the hub answers as it does for an unknown output.
  await ev(`(() => {
    window.__asked = 0;
    const real = window.fetch.bind(window);
    window.fetch = (u, o) => {
      if (String(u).includes("/tool-output")) {
        window.__asked++;
        return Promise.resolve(new Response(JSON.stringify({ error: "no such tool output in this chat" }), { status: 404, headers: { "Content-Type": "application/json" } }));
      }
      return real(u, o);
    };
    return 1;
  })()`);
  await ev(`location.hash = "#/s/pc/gone"`);
  await until(`document.querySelectorAll("#log .tool").length >= 1`, "the tool card");
  await ev(`document.querySelectorAll("details.toolgroup").forEach((d) => { d.open = true; })`);
  const head = "#log .tool .notice-head";
  await target.click(head);
  await until(`window.__asked >= 1`, "the fetch for the opened card");
  await until(`document.querySelector("#log .tool").textContent.includes("no longer available")`, "the card to say the output is gone");
  // The stream drops and the chat is drawn again from a new snapshot: the page
  // opens the card again by itself (the reader's open state is kept), which
  // fetches the output though nobody asked.
  const before = await ev(`window.__asked`);
  await ev(`document.querySelectorAll("#log .tool").forEach((n) => { n.dataset.old = "1"; })`);
  require("fs").writeFileSync(dir + "/drop", "1");
  await until(`window.__asked > ${before} && !document.querySelector("#log .tool[data-old]") && document.querySelector("#log .tool").textContent.includes("no longer available")`, "the automatic fetch and its inline answer");
  await new Promise((r) => setTimeout(r, 300));
  const toasts = await ev(`[...document.querySelectorAll("#toasts .toast")].map((t) => t.textContent)`);
  assert.deepStrictEqual(JSON.parse(JSON.stringify(toasts)), [], "no toast: " + JSON.stringify(toasts));
  open.proc.kill();
  process.exit(0);
})().catch((e) => { console.error(e && e.stack || e); process.exit(1); });
