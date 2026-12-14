"use strict";
// Opens Settings in the real hub page (headless Chrome) and says which of the
// Profiles and Subagent routes tabs it offers.
// usage: node run.js CHROME HUB_URL PROFILE_DIR EXPECT
// EXPECT "shown": both tabs are there (an admin of a backend whose plugin backs profiles);
//   "hidden": neither is, and the Models tab (another plugin's screen) still is.
const assert = require("assert");
const [bin, url, dir, expect] = process.argv.slice(2);
const { connect } = require("../cdp.js").launch(bin, dir);
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

(async () => {
  const c = await connect();
  const { ev, send } = c;
  const until = async (expr, what, ms = 30000) => {
    const end = Date.now() + ms;
    for (;;) {
      const v = await ev(`(() => { try { return ${expr}; } catch (e) { return false; } })()`);
      if (v) return v;
      if (Date.now() > end) throw new Error("timed out waiting for " + what);
      await sleep(40);
    }
  };
  await send("Page.enable");
  await send("Page.navigate", { url: url + "/auth/login?next=/" });
  await until(`document.getElementById("gearbtn") && document.getElementById("sessions")`, "the hub page");
  const me = await ev(`fetch("/api/me").then((r) => r.json()).then((m) => ({ backends: m.model_settings_backends, flag: m.model_settings }))`);
  await until(`(() => { if (!document.getElementById("settings").open) document.getElementById("gearbtn").click(); return document.getElementById("settings").open; })()`, "Settings to open");
  await until(`document.getElementById("settab-computers") || document.getElementById("settab-account")`, "the tabs");
  const tabs = await ev(`[...document.querySelectorAll("#settabs [id^=settab-]")].map((b) => b.id.slice(7))`);
  if (expect === "shown") {
    assert.ok(tabs.includes("profiles") && tabs.includes("routes"), `both tabs expected, got ${tabs} (me ${JSON.stringify(me)})`);
    assert.ok((me.backends || []).length > 0 && me.flag === true, "the answer names the backends: " + JSON.stringify(me));
  } else {
    assert.ok(!tabs.includes("profiles") && !tabs.includes("routes"), `no profile tabs expected, got ${tabs} (me ${JSON.stringify(me)})`);
    assert.ok((me.backends || []).length === 0 && me.flag === false, "the answer names no backend: " + JSON.stringify(me));
    assert.ok(tabs.includes("models"), `the other tabs stay: ${tabs}`);
  }
  console.log(expect + " ok " + JSON.stringify(tabs));
  c.close();
  process.exit(0);
})().catch((e) => { console.error(e); process.exit(1); });
