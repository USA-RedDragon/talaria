"use strict";
// Drives the real hub page in headless Chrome or Firefox on a model pick
// that needs a confirmation. usage: node run.js BROWSER_BIN HUB_URL PROFILE_DIR
// Asserts that "Model switch needs your OK" shows with the question while
// the pick waits, that the panel closing does not end it, and that once the
// reader approves it (the model changed) the tag is gone and stays gone
// after a reload and after leaving the chat and coming back.
const assert = require("assert");
const [bin, url, dir] = process.argv.slice(2);
const firefox = /firefox/.test(bin);
const open = firefox ? require("../bidi.js").launch(bin, dir) : require("../cdp.js").launch(bin, dir);

(async () => {
  const c = await open.connect();
  const { ev } = c;
  const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
  const until = async (expr, what, ms = 20000) => {
    const end = Date.now() + ms;
    let last;
    for (;;) {
      last = await ev(`(() => { try { return ${expr}; } catch (e) { return false; } })()`);
      if (last) return last;
      if (Date.now() > end) throw new Error(`timed out waiting for ${what}; last ${JSON.stringify(last)}`);
      await sleep(40);
    }
  };
  if (firefox) await c.send("browsingContext.setViewport", { context: c.context, viewport: { width: 1280, height: 900 } });
  else await c.send("Page.enable");
  const goto = async (u, ready) => {
    if (firefox) { await c.goto(u); await until(ready, "the page"); } else await c.load(u, ready, "the page");
  };
  const ready = (id) => `location.hash === "#/s/pc/${id}" && !document.getElementById("info").hidden && document.getElementById("infoline").textContent.length > 0 && !document.getElementById("composer").hidden`;
  const toChat = async (id) => {
    await ev(`(location.hash = "#/s/pc/${id}", 1)`);
    await until(ready(id), "chat " + id);
    await sleep(500);
  };
  const tag = () => ev(`(() => { const n = document.querySelector("#infoline .asking"); return !!n && !n.hidden; })()`);
  const goneFor = async (what) => {
    await sleep(900);
    assert.strictEqual(await tag(), false, what);
  };

  await goto(url + "/auth/login?next=/", `document.getElementById("sessions") && document.getElementById("sessions").children.length > 0`);
  await ev(`localStorage.clear()`);
  await toChat("s1");
  assert.strictEqual(await tag(), false, "no tag before a pick");

  // A pick that needs a confirmation: the tag and the question show.
  await ev(`document.getElementById("info").open = true`);
  await until(`document.getElementById("model").options.length > 1`, "the model list");
  await ev(`(() => { const m = document.getElementById("model"); m.value = "local\\nbig"; m.onchange(); return 1; })()`);
  await until(`document.querySelector("#settings-note .confirm")`, "the question");
  assert.strictEqual(await tag(), true, "the tag shows while the pick waits");

  // Closing the panel does not answer it; the chat after a reload asks again.
  await ev(`document.getElementById("info").open = false`);
  assert.strictEqual(await tag(), true, "the tag stays when the panel closes");
  await ev(`location.reload()`); await sleep(300); await until(ready("s1"), "the reloaded chat");
  await until(`(() => { const n = document.querySelector("#infoline .asking"); return n && !n.hidden; })()`, "the tag after a reload");
  await ev(`document.getElementById("info").open = true`);
  await until(`document.querySelector("#settings-note .confirm")`, "the question after a reload");

  // The reader approves it: the model changed and the tag is gone, for good.
  await ev(`(() => { for (const b of document.querySelectorAll("#settings-note .confirm button")) if (/anyway/.test(b.textContent)) b.click(); return 1; })()`);
  await until(`document.getElementById("infoline").textContent.includes("big")`, "the new model");
  await goneFor("the tag goes when the pick is approved");
  await ev(`location.reload()`); await sleep(300); await until(ready("s1"), "the reloaded chat");
  await goneFor("the tag stays gone after a reload");
  await toChat("s2");
  await toChat("s1");
  await goneFor("the tag stays gone after leaving the chat and coming back");

  console.log("ok");
  await c.close();
})().catch((e) => { console.error(e); process.exit(1); });
