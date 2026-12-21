"use strict";
const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const { launch, until, frames } = require("../cdp.js");
const [bin, url, profile, mode] = process.argv.slice(2);
const shots = process.env.OPENROUTER_SHOTS;
const q = (selector) => `document.querySelector(${JSON.stringify(selector)})`;
const chatBalance = "#infoline .or-balance";
const settingsBalance = "#set-models .set-row .or-balance";
const title = "OpenRouter balance: $12.40 left of $150.00 bought. Spent $3.10 this week, $0.80 today. API key limit: $12.40 remaining.";

(async () => {
  const c = await launch(bin, profile).connect();
  const { ev, send } = c;
  const wait = (expr, about) => until(ev, expr, about);
  const size = async (w, h, theme) => {
    await send("Emulation.setDeviceMetricsOverride", { width: w, height: h, deviceScaleFactor: 1, mobile: w === 390 });
    await send("Emulation.setTouchEmulationEnabled", { enabled: w === 390 });
    await send("Emulation.setEmulatedMedia", { features: [{ name: "prefers-color-scheme", value: theme }] });
    await wait(`innerWidth === ${w} && matchMedia('(prefers-color-scheme: ${theme})').matches`, "viewport and theme");
    await frames(ev);
  };
  const capture = async (surface, selector) => {
    const fits = `(() => {
      const n = ${q(selector)};
      const r = n?.getBoundingClientRect();
      return r?.width > 0 && r.left >= 0 && r.right <= innerWidth + 1 && r.top >= 0 && r.bottom <= innerHeight &&
        n.contains(document.elementFromPoint(r.x + r.width / 2, r.y + r.height / 2));
    })()`;
    for (const [layout, w, h] of [["desktop", 1280, 900], ["phone", 390, 844]]) {
      for (const theme of ["light", "dark"]) {
        await size(w, h, theme);
        if (surface === "chat" && w === 390) {
          await wait(`${q('#side')}.getBoundingClientRect().right <= 1`, "the phone sidebar to finish closing");
        }
        await wait(fits, `${surface} to be visible on ${layout} in ${theme}`);
        if (shots) {
          fs.mkdirSync(shots, { recursive: true });
          const s = await send("Page.captureScreenshot", { format: "png" });
          fs.writeFileSync(path.join(shots, `${surface}-${layout}-${theme}.png`), Buffer.from(s.data, "base64"));
        }
      }
    }
    await size(1280, 900, "light");
  };
  const toChat = async (id, model) => {
    await ev(`location.hash = "#/s/pc/${id}"`);
    await wait(`${q('#infoline')}?.innerText.includes(${JSON.stringify(model)})`, `chat ${id}`);
  };
  const openSettings = async () => {
    await wait(`(() => { const d = ${q('#settings')}; if (!d?.open) ${q('#gearbtn')}?.click(); return d?.open; })()`, "Settings dialog");
    await wait(`${q('#settab-models')}?.getClientRects().length`, "Models tab");
    await c.target.click("#settab-models");
    await wait(`${q('#set-models')}?.innerText.includes('OpenRouter')`, "OpenRouter connection row");
  };
  const verify = async (selector, expected) => {
    await wait(`${q(selector)}?.textContent === ${JSON.stringify(expected)}`, expected);
    assert.equal(await ev(`${q(selector)}.title`), title);
    assert.ok(await ev(`${q(selector)}.classList.contains('low')`));
  };

  try {
    await send("Page.enable");
    await size(1280, 900, "light");
    await c.load(url + "/auth/login?next=/", `document.querySelector('#sessions')?.children.length > 0`, "signed-in hub");
    if (mode !== "settings") await toChat("or-demo", "deepseek-v4.1-flash-1214");
    if (mode === "chat-balance") {
      await verify(chatBalance, "$12.40 left");
      assert.doesNotMatch(await ev(`${q('#infoline')}.innerText`), /this week/);
      assert.equal(await ev(`${q(chatBalance)}.querySelectorAll('.bar').length`), 0);
      await ev(`if (${q('#actbtn')}?.getAttribute('aria-expanded') === 'true') ${q('#actclose')}.click()`);
      await capture("chat", chatBalance);
      await size(390, 844, "light");
      const point = await ev(`(() => { const r = ${q(chatBalance)}.getBoundingClientRect(); return { x: r.x + r.width / 2, y: r.y + r.height / 2 }; })()`);
      await send("Input.dispatchTouchEvent", { type: "touchStart", touchPoints: [point] });
      await send("Input.dispatchTouchEvent", { type: "touchEnd", touchPoints: [] });
      await wait(`${q('#toasts')}?.innerText.includes(${JSON.stringify(title)})`, "balance details on tap");
      assert.equal(await ev(`${q('#info')}.open`), false, "tap does not open chat settings");
      await size(1280, 900, "light");
      await toChat("local-demo", "local-model");
      assert.equal(await ev(`!!${q(chatBalance)}`), false);
      await openSettings();
      await verify(settingsBalance, "$12.40 left · $3.10 this week");
    } else if (mode === "settings") {
      await openSettings();
      await verify(settingsBalance, "$12.40 left · $3.10 this week");
      assert.match(await ev(`${q(settingsBalance)}.closest('.set-row').innerText`), /OpenRouter/);
      assert.equal(await ev(`document.querySelectorAll(${JSON.stringify(settingsBalance)}).length`), 1);
      await capture("settings", settingsBalance);
    } else {
      const fetched = `performance.getEntriesByType('resource').some((e) => e.name.endsWith('/api/models/pc/openrouter/balance'))`;
      await wait(fetched, "balance response from older gateway");
      await frames(ev);
      assert.equal(await ev(`!!${q(chatBalance)}`), false);
      await openSettings();
      await frames(ev);
      assert.equal(await ev(`!!${q(settingsBalance)}`), false);
    }
  } finally {
    await c.close();
  }
})().catch((e) => { console.error(e); process.exit(1); });
