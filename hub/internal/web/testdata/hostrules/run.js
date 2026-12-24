"use strict";
const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const { launch, until, frames } = require("../cdp.js");
const [bin, url, dir, mode] = process.argv.slice(2);
const shots = process.env.HOST_RULE_SHOTS;
const flash = '[data-host-release="release-flash-1214"]';
const kimi = '[data-host-release="release-kimi-31"]';
const root = '#allowed-hosts';
const refused = 'No allowed host can run this model. No request was sent to an unapproved host.';
const q = (s) => `document.querySelector(${JSON.stringify(s)})`;
const shown = (s) => `!!${q(s)}?.getClientRects().length`;

(async () => {
  const c = await launch(bin, dir).connect();
  const { send, ev, target: { click, text } } = c;
  const wait = (expr, about) => until(ev, expr, about);
  const visible = (s) => wait(shown(s), s);
  const has = (s, t) => wait(`${q(s)}?.innerText.includes(${JSON.stringify(t)})`, t);
  const select = (s, value) => ev(`(() => { const n = ${q(s)}; n.value = ${JSON.stringify(value)}; n.dispatchEvent(new Event("change", {bubbles:true})); return n.value; })()`);
  const size = async (w, h, theme) => {
    await send("Emulation.setDeviceMetricsOverride", { width: w, height: h, deviceScaleFactor: 1, mobile: w === 390 });
    await send("Emulation.setEmulatedMedia", { features: [{ name: "prefers-color-scheme", value: theme }] });
    await wait(`innerWidth === ${w} && innerHeight === ${h} && matchMedia('(prefers-color-scheme: ${theme})').matches`, `${w} by ${h}, ${theme}`);
    await frames(ev);
  };
  const snapshot = async (state = mode) => {
    if (!shots) return;
    fs.mkdirSync(shots, { recursive: true });
    for (const [layout, w, h] of [["desktop", 1280, 1320], ["phone", 390, 1320]]) {
      for (const theme of ["light", "dark"]) {
        await size(w, h, theme);
        await ev(`document.querySelector('.set-panes').scrollTop = 0`);
        await frames(ev, 3);
        assert.ok(await ev(`(() => { const n = ${q(root)}; return n.scrollWidth <= n.clientWidth + 1; })()`), "the host section fits the layout");
        assert.ok(await ev(`(() => {
          const panel = document.querySelector('.set-panes').getBoundingClientRect();
          const actions = document.querySelector('.host-model[open] .host-actions');
          return !actions || actions.getBoundingClientRect().bottom <= panel.bottom;
        })()`), "the screenshot shows the editing actions and any save message");
        const s = await send("Page.captureScreenshot", { format: "png" });
        fs.writeFileSync(path.join(shots, `${state}-${layout}-${theme}.png`), Buffer.from(s.data, "base64"));
      }
    }
    await size(1280, 950, "light");
  };
  await send("Page.enable");
  if (mode === "mapped") await send("Page.addScriptToEvaluateOnNewDocument", {
    source: 'Object.defineProperty(Crypto.prototype, "randomUUID", { configurable: true, value: undefined })',
  });
  await size(1280, 950, "light");
  await c.load(url + "/auth/login?next=/", `document.querySelector('#sessions')?.children.length > 0`, "the signed-in hub");
  await wait(`(() => { const d = document.getElementById("settings"); if (!d.open) document.getElementById("gearbtn").click(); return d.open; })()`, "Settings to open");
  const models = "#settab-models";
  await visible(models);
  const modelsSelected = await ev(`${q(models)}.getAttribute('aria-selected') === 'true'`);
  if (mode === "edited") {
    // Exercise entering Models with its first pane already rendered.
    assert.equal(modelsSelected, true, "Settings opens on Models in this fixture");
    await visible(`${flash} > summary`);
  }
  // Clicking an already-selected Models tab reloads and can replace the editor.
  if (!modelsSelected) await click(models);
  if (mode === "old") {
    await has("#set-models", "Connect a model");
    await has("#set-models", "OpenRouter");
    assert.equal(await ev(`!!${q(root)}`), false, "old agent must not show Allowed hosts");
    await click("#settab-routes");
    await click('[aria-label="Edit flash"]');
    assert.equal(await ev(`!!${q('[data-host-rule-link]')}`), false, "old agent route editor has no link");
  } else if (mode === "variants") {
    await has(root, "Kimi K3.1 Pro");
    await click(`${kimi} > summary`);
    await has(`${kimi} [data-host-order]`, "$1.90 / $9.50");
    assert.match(await text(`${kimi} [data-host-order]`), /BF16/);
    assert.doesNotMatch(await text(`${kimi} [data-host-order]`), /Below the precision requirement/);
  } else if (mode === "empty" || mode === "mapped") {
    await has(root, "No allowed host rules yet.");
    if (mode === "empty") await snapshot();
    await click(`${root} [data-host-add]`);
    await select(`${root} [aria-label="Connection"]`, mode === "mapped" ? "nous" : "deepinfra");
    await click(`${root} [data-host-choose-model]`);
    if (mode === "mapped") {
      await has(root, "This connection chooses the host");
      assert.equal(await ev(`${q(`${root} [data-host-save]`)}.disabled`), true);
      await click(`${root} [data-host-pick] .host-disclosure > summary`);
      await select(`${root} [data-host-pick] [aria-label="Connection"]`, "deepinfra");
      await click(`${root} [data-host-pick] [data-host-choose-model]`);
    }
    await visible(`${root} [data-host-pick][open] input[type="checkbox"]`);
    await click(`${root} [data-host-pick] input[type="checkbox"]`);
    await click(`${root} [data-host-save]`);
    await has(root, "Rule saved.");
  } else {
    await has(root, "DeepSeek V4.1 Flash 1214");
    await click(`${flash} > summary`);
    await has(`${flash} [data-host-order]`, "SiliconFlow");
    await has(flash, "Below the precision requirement");
    await has(flash, "Precision not listed");
    await has(flash, "Cannot enforce the precision requirement");
    await has(flash, "$0.098 / $0.294");
    await has(flash, "$0.075 / $0.30");
    await has(flash, "FP8 or higher");
    if (mode === "readonly") {
      await has(root, "Only a model admin can change these rules.");
      assert.equal(await ev(`${q(root)}.querySelectorAll('[data-host-save], [data-host-add], [data-host-delete], [data-host-move]').length`), 0);
      assert.equal(await ev(`!!${q('#set-models .acts .primary')}`), false, "read-only Models cannot connect a model");
    } else if (mode === "edited") {
      await snapshot();
      await click(`${flash} [data-host-move]`);
      assert.match(await text(`${flash} [data-host-order] > li:first-child`), /SiliconFlow/);
      assert.equal(await select(`${flash} [aria-label="Minimum precision"]`, "float16"), "float16");
      assert.equal(await ev(`${q(`${flash} [data-host-save]`)}.disabled`), true);
      assert.equal(await select(`${flash} [aria-label="Minimum precision"]`, "fp8"), "fp8");
      await click(`${flash} [data-host-save]`);
      await has(root, "Rule saved.");
      await click(`${kimi} > summary`);
      await has(`${kimi} [data-host-order]`, "BF16");
      assert.doesNotMatch(await text(`${kimi} [data-host-order]`), /Below the precision requirement/);
      await has(kimi, "$1.90 / $9.50");
      await snapshot("edited-kimi");
      await click(`${kimi} [data-host-delete]`);
      await click(`${kimi} [data-host-confirm-delete]`);
      await has(root, "Rule removed.");
      assert.equal(await ev(`!!${q(kimi)}`), false);
      await click("#settab-routes");
      await click('[aria-label="Edit flash"]');
      await click("[data-host-rule-link]");
      await visible(`${flash}[open] [data-host-order]`);
    } else {
      await click(`${flash} [data-host-move]`);
      await click(`${flash} [data-host-save]`);
      if (mode === "refused") {
        await has(`${flash} [role="alert"]`, refused);
        assert.match(await text(`${flash} [data-host-order] > li:first-child`), /SiliconFlow/);
      } else {
        await has(`${flash} [role="alert"]`, "Someone else changed the host rules. The latest rule was loaded.");
        await has(flash, "If the first host cannot run the model, the request stops.");
        assert.match(await text(`${flash} [data-host-order] > li:first-child`), /DeepInfra/);
      }
      await snapshot();
    }
  }
  await size(390, 844, "dark");
  if (mode !== "old") assert.ok(await ev(`${q(root)}.scrollWidth <= ${q(root)}.clientWidth + 1`));
  console.log("ok " + mode);
  c.close();
  process.exit(0);
})().catch((err) => { console.error(err); process.exit(1); });
