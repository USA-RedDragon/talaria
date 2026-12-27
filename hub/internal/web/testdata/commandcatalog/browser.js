"use strict";
const assert = require("node:assert/strict");
const { launch, until } = require("../cdp.js");
const [bin, url, dir] = process.argv.slice(2);
const { proc, connect } = launch(bin, dir);

(async () => {
  const { ev, send } = await connect();
  await send("Page.navigate", { url: url + "/auth/login?next=/" });
  await until(ev, `window.HubComposer && document.getElementById("composer")`, "hub page");
  await ev(`location.hash = "#/s/pc/s1"`);
  await until(ev, `!document.getElementById("composer").hidden`, "composer");
  await ev(`window.samePage = true; document.getElementById("input").focus()`);
  const rows = `Object.fromEntries([...document.querySelectorAll("#pop .opt")].map(e => [e.querySelector(".c").textContent, e.querySelector(".d").textContent]))`;
  const present = (description) => `(${rows})["/my-new-skill"] === ${description ? JSON.stringify(description) : "undefined"}`;
  const open = () => send("Input.insertText", { text: "/my" });
  const close = async () => {
    await send("Input.dispatchKeyEvent", { type: "rawKeyDown", key: "Escape", code: "Escape", windowsVirtualKeyCode: 27 });
    await send("Input.dispatchKeyEvent", { type: "keyUp", key: "Escape", code: "Escape" });
    assert.equal(await ev(`document.getElementById("pop").hidden`), true);
  };
  const mutate = async (description) => {
    assert.equal(await ev(`fetch("/fixture/skill?description=" + encodeURIComponent(${JSON.stringify(description)}), { method: "POST" }).then(r => r.status)`), 204);
  };
  await open();
  await until(ev, `(${rows})["/my-skill"] === "A skill" && ${present("")}`, "original catalog");
  await send("Input.insertText", { text: "-" });
  await close();
  await mutate("A fresh skill");
  await ev(`document.getElementById("input").select()`);
  await open();
  await until(ev, present("A fresh skill"), "new skill after reopening");
  await close();
  await mutate("An edited skill");
  await ev(`document.getElementById("input").select()`);
  await open();
  await until(ev, present("An edited skill"), "edited description after reopening");
  await close();
  await mutate("");
  await ev(`document.getElementById("input").select()`);
  await open();
  await until(ev, `(${rows})["/my-skill"] === "A skill" && ${present("")}`, "deleted skill absent after reopening");
  assert.equal(await ev("window.samePage"), true);
})().catch((e) => {
  console.error(e);
  process.exitCode = 1;
}).finally(() => proc.kill());
