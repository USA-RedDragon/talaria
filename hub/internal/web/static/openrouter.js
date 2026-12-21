"use strict";
window.HubOpenRouter = (() => {
  const minute = 60000;
  const usd = new Intl.NumberFormat("en-US", { style: "currency", currency: "USD" });
  const money = (value) => usd.format(value);

  function present(data) {
    if (!data || data.provider !== "openrouter" || !Number.isFinite(Date.parse(data.observed_at)) ||
        ![data.balance_usd, data.bought_usd, data.spent_week_usd, data.spent_day_usd].every(Number.isFinite) ||
        (data.key_limit_remaining_usd !== null && !Number.isFinite(data.key_limit_remaining_usd))) return null;
    const { balance_usd: left, bought_usd: bought, spent_week_usd: week, spent_day_usd: day, key_limit_remaining_usd: key } = data;
    const threshold = Math.max(2, bought * 0.1);
    const below = threshold - left > Number.EPSILON * threshold;
    const color = left <= 0 ? "empty" : below ? "low" : "";
    const leftText = money(left) + " left";
    const weekText = money(week) + " this week";
    return { left: leftText, week: weekText, color,
      title: `OpenRouter balance: ${leftText} of ${money(bought)} bought. Spent ${weekText}, ${money(day)} today.` +
        (key === null ? "" : ` API key limit: ${money(key)} remaining.`) };
  }

  function create({ api, el, toast }) {
    const entries = new Map();
    function refresh(backend, redraw) {
      const before = entries.get(backend);
      if (before?.loading) {
        before.loading.add(redraw);
        return;
      }
      if (before && Date.now() - before.at < minute) return;
      const entry = { data: before?.data, loading: new Set([redraw]) };
      entries.set(backend, entry);
      api("GET", `/api/models/${encodeURIComponent(backend)}/openrouter/balance`).then(present, () => null).then((data) => {
        const listeners = entry.loading;
        entries.set(backend, { data, at: Date.now() });
        if (data || before?.data) for (const update of listeners) update(backend);
      });
    }

    function chip(backend, settings) {
      const data = entries.get(backend)?.data;
      if (!data) return null;
      const tag = settings ? "span" : "button";
      const text = settings ? `${data.left} · ${data.week}` : data.left;
      const node = el(tag, "or-balance" + (data.color ? " " + data.color : ""), text);
      node.title = data.title;
      if (!settings) {
        node.type = "button";
        node.onclick = (e) => { e.preventDefault(); e.stopPropagation(); toast(data.title); };
      }
      return node;
    }

    return { chip, refresh };
  }

  return { create, present };
})();
