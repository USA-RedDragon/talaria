"use strict";
const assert = require("node:assert/strict");
const fs = require("node:fs");
const vm = require("node:vm");
const sandbox = { window: {} };
vm.runInNewContext(fs.readFileSync(process.argv[2], "utf8"), sandbox);
const { present } = sandbox.window.HubOpenRouter;
const measured = { provider: "openrouter", balance_usd: 12.4, bought_usd: 150, spent_week_usd: 3.1,
  spent_day_usd: 0.8, key_limit_remaining_usd: null, observed_at: "2026-12-20T12:00:00Z" };
for (const [balance, bought, color] of [[12.4, 150, "low"], [15, 150, ""], [2.03, 20.3, ""], [1.99, 10, "low"], [2, 10, ""], [0, 150, "empty"], [-1, 150, "empty"]]) {
  assert.equal(present({ ...measured, balance_usd: balance, bought_usd: bought }).color, color, `${balance} out of ${bought}`);
}
for (const invalid of [null, {}, { ...measured, spent_week_usd: null }, { ...measured, provider: "local" }, { ...measured, observed_at: "unknown" }]) {
  assert.equal(present(invalid), null);
}
const normal = present(measured);
assert.equal(normal.left, "$12.40 left");
assert.equal(normal.week, "$3.10 this week");
assert.equal(normal.title, "OpenRouter balance: $12.40 left of $150.00 bought. Spent $3.10 this week, $0.80 today.");
assert.match(present({ ...measured, key_limit_remaining_usd: 12.4 }).title, /API key limit: \$12\.40 remaining/);
console.log("ok");
