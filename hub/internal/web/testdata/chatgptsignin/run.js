"use strict";
const assert = require("node:assert/strict");
const [bin, url, dir, state] = process.argv.slice(2);
const { connect } = require("../cdp.js").launch(bin, dir);

(async () => {
  const c = await connect();
  try {
    await c.load(url + "/auth/login?next=/", `document.getElementById("sessions").children.length`, "chat list");
    await c.ev(`location.hash = "#/s/pc/s1"`);
    await c.until(`document.getElementById("infoline").textContent.includes("ChatGPT")`, "ChatGPT account");
    const note = await c.ev(`(() => {
      const box = document.getElementById("claudenote");
      return { visible: !!box.getClientRects().length, text: box.textContent, button: !!box.querySelector("button") };
    })()`);
    assert.equal(note.visible, !!state);
    if (state) {
      assert.match(note.text, /ChatGPT sign-in ended/);
      assert.match(note.text, /hermes auth add openai-codex --type oauth --no-browser/);
      assert.doesNotMatch(note.text, /Claude|quota/);
      assert.equal(note.button, false);
      await c.ev(`location.hash = "#/s/pc/parent"`);
      await c.until(`document.getElementById("infoline").textContent.includes("account1")`, "Claude parent");
      assert.equal(await c.ev(`document.getElementById("claudenote").hidden`), true);
      assert.equal(await c.ev(`document.getElementById("banner").textContent.includes("ChatGPT")`), false);
    }
  } finally { await c.close(); }
})().catch((e) => { console.error(e); process.exit(1); });
