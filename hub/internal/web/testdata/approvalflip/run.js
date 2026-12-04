"use strict";
// Drives the real hub page (headless Chrome through the DevTools protocol, or
// headless Firefox through WebDriver BiDi; picked when the path has "firefox"
// in it) on a chat that waits on two approvals.
// usage: node run.js BROWSER_BIN HUB_URL PROFILE_DIR (steps over stdin/stdout)
// A recorder watches every approval card from the first frame. The test then
// asks the Go side to hand the session to a gateway that lists no prompts and
// to list them again: a card must never show it was closed, and must keep
// live buttons the whole time.
const assert = require("assert");
const [bin, url, dir] = process.argv.slice(2);
const kind = /firefox/.test(bin) ? "firefox" : "chrome";
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const { proc, connect } = kind === "firefox" ? require("../bidi.js").launch(bin, dir) : require("../cdp.js").launch(bin, dir);

(async () => {
  const c = await connect();
  const { ev } = c;
  const until = async (expr, what, ms = 30000) => {
    const end = Date.now() + ms;
    let last;
    for (;;) {
      last = await ev(`(() => { try { return ${expr}; } catch (e) { return false; } })()`).catch(() => false);
      if (last) return last;
      if (Date.now() > end) throw new Error(`${kind}: timed out waiting for ${what}; last ${JSON.stringify(last)}`);
      await sleep(25);
    }
  };
  const live = `[...document.querySelectorAll("#log .approval, #log .settled")].filter((a) => a.querySelector("button:not([disabled]):not(.notice-head)"))`;
  await (kind === "firefox" ? c.goto(url + "/auth/login?next=/") : (await c.send("Page.enable"), c.send("Page.navigate", { url: url + "/auth/login?next=/" })));
  await until(`document.querySelectorAll('#sessions a.go[href="#/s/pc/carry"]').length === 1`, "the chat list");
  await ev(`location.hash = "#/s/pc/carry"`);
  await until(`${live}.length === 2`, "two live approval cards");
  // Let the first draw settle: the page loads a chat's prompts after its first frame.
  await sleep(1500);
  await until(`${live}.length === 2`, "two live approval cards after the first draw");
  // Record every moment a card says it is closed, or one has no live buttons.
  await ev(`(() => {
    window.__flips = [];
    const look = () => {
      const cards = [...document.querySelectorAll("#log .approval, #log .settled")];
      const bad = cards.filter((a) => /Not answered|closed this|restarted|no longer open/i.test(a.textContent) || !a.querySelector("button:not([disabled]):not(.notice-head)"));
      if (bad.length) window.__flips.push(bad.map((a) => a.textContent.slice(0, 120)));
    };
    // A frame is what the user sees: two cards with live buttons at each.
    const frame = () => { look(); if (document.querySelectorAll("#log .approval, #log .settled").length !== 2) window.__flips.push(["cards at a frame", document.getElementById("log").innerText.slice(0, 150)]); requestAnimationFrame(frame); };
    requestAnimationFrame(frame);
    new MutationObserver(look).observe(document.getElementById("log"), { subtree: true, childList: true, characterData: true, attributes: true });
    return 1;
  })()`);
  // The Go test hands the session to a gateway with no prompts (step 1), then
  // lists them again (step 2): it reads a line on stdin after each STEP.
  const lines = require("readline").createInterface({ input: process.stdin })[Symbol.asyncIterator]();
  for (const step of ["step1", "step2"]) {
    console.error("AT", step, JSON.stringify(await ev(`document.getElementById("log").innerText.slice(0,80)`)));
    console.log(step);
    await lines.next();
    await sleep(2500);
  }
  console.error("END", JSON.stringify(await ev(`document.getElementById("log").innerText`)), JSON.stringify((await ev(`window.__flips`)).length));
  const flips = await ev(`window.__flips`);
  assert.deepStrictEqual(flips, [], `${kind}: a card flipped: ${JSON.stringify(flips)}`);
  assert.strictEqual(await ev(`${live}.length`), 2, `${kind}: both cards stay live`);
  assert.strictEqual(await ev(`document.querySelectorAll("#log .approval").length`), 2, `${kind}: no extra card`);
  await c.close();
})().then(() => process.exit(0), (e) => { console.error(e.stack || e); process.exit(1); }).finally(() => { try { proc.kill(); } catch (_) { /* gone */ } });
