"use strict";
const assert = require("node:assert/strict");
const [bin, url, dir, cut, engine] = process.argv.slice(2);
const cdp = require("../cdp.js");
const driver = engine === "chrome" ? cdp : require("../bidi.js");
(async () => {
  const c = await driver.launch(bin, dir).connect();
  const start = url + "/auth/login?next=" + encodeURIComponent("/#/s/pc/s1");
  if (engine === "chrome") await c.send("Page.navigate", {url:start});
  else await c.goto(start);
  const has = text => `document.querySelector('#log')?.innerText.includes(${JSON.stringify(text)})`;
  await cdp.until(c.ev, has("initial-answer"), "initial stream");
  await c.ev("(window.originalDocument = document, true)");
  assert.equal((await fetch(cut)).status, 204);
  await cdp.until(c.ev, has("missed-answer-two"), "catch-up after the stream cut");
  await cdp.frames(c.ev);
  assert(await c.ev("window.originalDocument === document"), "reconnect reloaded the page");
  const rows = await c.target.texts("#log .msg.user, #log .msg.assistant");
  assert.deepEqual(rows.map(t => t.trim().split("\n")[0]), ["before-gap", "initial-answer",
    "missed-question-one", "missed-answer-one", "missed-question-two", "missed-answer-two"]);
  c.close();
})().catch(e => {console.error(e); process.exit(1);});
