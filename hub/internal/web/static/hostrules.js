"use strict";

window.HubHostRules = (() => {
  const refused = "No allowed host can run this model. No request was sent to an unapproved host.";
  const levels = {
    any: ["No minimum", []],
    fp8: ["FP8 or higher", ["fp8", "mxfp8", "bf16", "fp16", "fp32"]],
    float16: ["16-bit float or higher", ["bf16", "fp16", "fp32"]],
  };
  const pair = (v) => ({ connection_id: v.connection_id, model: v.model });
  const pairKey = (v) => JSON.stringify([v.connection_id, v.model]);
  const targetKey = (v) => JSON.stringify([v.connection_id, v.model, v.selector]);
  const pairsOf = (r) => [...new Map([...r.targets, ...(r.bindings || [])].map((x) => [pairKey(x), pair(x)])).values()];
  const releaseFor = (doc, p) => Object.entries(doc.rules).find(([, r]) => pairsOf(r).some((v) => pairKey(v) === pairKey(p)))?.[0];
  const ruleAt = (doc, id) => Object.hasOwn(doc.rules, id) ? doc.rules[id] : null;
  const sameSet = (a, b) => a.length === b.length && a.every((x) => b.includes(x));
  const level = (formats) => Object.keys(levels).find((k) => sameSet(levels[k][1], formats)) || "custom";
  const formatsLabel = (formats) => levels[level(formats)]?.[0] || formats.map((f) => f.toUpperCase()).join(", ");
  const url = (backend) => "/api/backends/" + encodeURIComponent(backend) + "/host-rules";
  const supported = (d) => d?.version === 1 && Number.isSafeInteger(d.revision) && d.revision >= 0 && !!d.rules && Array.isArray(d.capabilities);
  const read = (api, backend, p, refresh = false) => {
    const q = p && new URLSearchParams(pair(p));
    if (q && refresh) q.set("refresh", "true");
    return api("GET", url(backend) + (q ? "?" + q : ""));
  };
  const older = (e) => e.status === 404;
  const providerNames = { deepinfra: "DeepInfra", siliconflow: "SiliconFlow", doubleword: "Doubleword", modelrun: "ModelRun", fireworks: "Fireworks", morph: "Morph", relace: "Relace" };
  const hostName = (slug) => slug.split("/").map((s, i) => i === 0 && Object.hasOwn(providerNames, s) ? providerNames[s] : s).join(" / ");
  const usd = (rate) => {
    if (rate === "varies") return "Varies";
    const decimal = typeof rate === "string" && /^\+?(?:\d+(?:\.(\d*))?|\.(\d+))(?:e([+-]?\d+))?$/i.exec(rate.trim());
    if (!decimal) return "Not listed";
    const value = Number(rate) * 1_000_000;
    if (!Number.isFinite(value)) return "Not listed";
    if (value > 0 && value < 1e-8) return "<$0.00000001";
    const places = Math.max(2, Math.min(8, (decimal[1] || decimal[2] || "").length - Number(decimal[3] || 0) - 6));
    return new Intl.NumberFormat("en-US", { style: "currency", currency: "USD", minimumFractionDigits: places, maximumFractionDigits: places }).format(value);
  };

  function modelTitle(id) {
    const slug = /^[A-Za-z0-9_.-]+\/([A-Za-z0-9_.-]+)$/.exec(id)?.[1];
    if (!slug) return id;
    const brand = { deepseek: "DeepSeek", glm: "GLM", gpt: "GPT" };
    return slug.split("-").map((word) => {
      const key = word.toLowerCase();
      return Object.hasOwn(brand, key) ? brand[key] : word.charAt(0).toUpperCase() + word.slice(1);
    }).join(" ");
  }

  function catalog(providers) {
    return (providers || []).map((p) => ({ ...p, models: (p.models || []).map((m) => {
      const id = typeof m === "string" ? m : m.id;
      return { id, label: m.label && m.label !== id ? m.label : modelTitle(id) };
    }) }));
  }

  function ineligible(c, h, formats) {
    if (!c) return "Could not read host availability";
    if (c.selector_scope !== "connection" && c.selector_scope !== "provider_slug_scope") return "This connection chooses the host";
    if (c.selector_scope === "provider_slug_scope" && c.catalog_status !== "fresh") {
      return c.catalog_status === "stale" ? "Host listing is out of date. Refresh hosts." : "Host listing is not available. Refresh hosts.";
    }
    if (!h) return "This host is no longer listed";
    if (formats.length && !c.weight_formats) return "Cannot enforce the precision requirement";
    if (formats.length && !h.reported_format) return "Precision not listed";
    if (formats.length && !formats.includes(h.reported_format)) return "Below the precision requirement";
    return "";
  }

  function create({ api, el, backend, initial, providers, editable, focus, unavailable }) {
    const node = el("section", "host-rules");
    node.id = "allowed-hosts";
    node.setAttribute("aria-labelledby", "allowed-hosts-title");
    let doc = initial;
    let draft = null;
    let choosing = false;
    let globalNote = "";
    let reloadNeeded = false;
    let reloading = false;

    const provider = (id) => providers.find((p) => p.id === id);
    const connectionNames = { openrouter: "OpenRouter", deepinfra: "DeepInfra", nous: "Nous Portal" };
    const connName = (id) => provider(id)?.name || (Object.hasOwn(connectionNames, id) ? connectionNames[id] : id);
    const modelName = (p) => provider(p.connection_id)?.models.find((m) => m.id === p.model)?.label || modelTitle(p.model);
    const tagged = (tag, cls, text, attr) => {
      const n = el(tag, cls, text);
      n.setAttribute(attr, "");
      return n;
    };
    const button = (text, fn, attr, cls = "") => {
      const b = el("button", cls, text);
      b.type = "button";
      b.onclick = fn;
      if (attr) b.setAttribute(attr, "");
      return b;
    };
    const message = (text, role) => {
      const p = el("p", role === "alert" ? "host-alert" : "host-status", text);
      p.setAttribute("role", role);
      return p;
    };
    const focusLater = (selector) => queueMicrotask(() => node.querySelector(selector)?.focus());
    const canChange = (d) => editable && !d.busy && !reloadNeeded;

    function summaries(id, r, d) {
      const p = r?.targets[0] || d?.start;
      const title = p ? modelName(p) : id;
      const facts = r ? `${r.targets.length} allowed · ${formatsLabel(r.formats)}` : "New rule";
      const wrap = el("details", "host-model");
      wrap.dataset.hostRelease = id;
      wrap.open = !!d;
      const summary = el("summary", "host-model-summary");
      if (p) summary.title = `${connName(p.connection_id)}: ${p.model}`;
      const words = el("span", "host-model-name");
      words.append(el("b", "", title), el("small", "", facts));
      const v = el("span", "host-chevron", "⌄");
      v.setAttribute("aria-hidden", "true");
      summary.append(words, v);
      summary.onclick = (event) => {
        event.preventDefault();
        if (draft?.busy) return;
        if (d) {
          draft = null;
          draw();
          [...node.querySelectorAll(".host-model")].find((n) => n.dataset.hostRelease === id)?.querySelector("summary").focus();
        } else {
          open(id, p);
        }
      };
      summary.setAttribute("data-host-editor-summary", d ? "open" : "closed");
      wrap.append(summary);
      if (d) wrap.append(editor(d));
      return wrap;
    }

    function draw() {
      const h = el("h3", "host-rules-title", "Allowed hosts");
      h.id = "allowed-hosts-title";
      node.replaceChildren(h, el("p", "hint", "Set a rule once for each model. It applies wherever this agent uses that model."));
      if (!editable) node.append(el("p", "hint", "Only a model admin can change these rules."));
      if (globalNote) node.append(message(globalNote, reloadNeeded ? "alert" : "status"));
      if (reloadNeeded) {
        const b = button("Reload rules", reload);
        b.disabled = reloading;
        node.append(b);
      }
      const entries = Object.entries(doc.rules).sort(([a, ra], [b, rb]) =>
        modelName(ra.targets[0]).localeCompare(modelName(rb.targets[0])) || a.localeCompare(b));
      if (entries.length || draft) {
        const list = el("div", "host-models");
        for (const [id, rule] of entries) list.append(summaries(id, rule, draft?.id === id ? draft : null));
        if (draft && !ruleAt(doc, draft.id)) list.append(summaries(draft.id, null, draft));
        node.append(list);
      } else {
        node.append(el("p", "host-empty", "No allowed host rules yet."));
      }
      if (editable && !reloadNeeded && !draft?.busy && (choosing || !draft || ruleAt(doc, draft.id))) {
        if (choosing) node.append(pairForm("Start rule", (p) => open(releaseFor(doc, p), p), () => {
          choosing = false;
          draw();
          focusLater("[data-host-add]");
        }));
        else if (providers.some((p) => p.models.length)) node.append(button("Add a rule", () => {
          choosing = true;
          draw();
          focusLater('[aria-label="Connection"]');
        }, "data-host-add"));
        else if (!entries.length) node.append(el("p", "hint", "Connect a model before adding a rule."));
      }
    }

    function pairForm(action, choose, cancel, d) {
      const form = el("div", "host-pair-form");
      const cs = el("select", "f"), ms = el("select", "f");
      cs.setAttribute("aria-label", "Connection");
      ms.setAttribute("aria-label", "Exact model");
      for (const p of providers) {
        if (!p.models.length) continue;
        const o = el("option", "", p.name || p.id);
        o.value = p.id;
        cs.append(o);
      }
      const go = button(action, () => choose({ connection_id: cs.value, model: ms.value }), "data-host-choose-model");
      const mapped = d && new Set([...d.pairs.keys(), ...Object.values(doc.rules).flatMap((r) => pairsOf(r).map(pairKey))]);
      const fill = () => {
        ms.replaceChildren();
        for (const m of provider(cs.value)?.models || []) {
          const o = el("option", "", m.label === m.id ? m.id : `${m.label} (${m.id})`);
          o.value = m.id;
          const p = { connection_id: cs.value, model: m.id };
          if (mapped?.has(pairKey(p))) o.disabled = true;
          ms.append(o);
        }
        ms.selectedIndex = [...ms.options].findIndex((o) => !o.disabled);
        go.disabled = !ms.value || (d && !canChange(d));
      };
      cs.onchange = fill;
      const field = (name, input) => {
        const label = el("label", "field", name);
        label.append(input);
        return label;
      };
      fill();
      cs.disabled = ms.disabled = !!d && !canChange(d);
      form.append(field("Connection", cs), field("Exact model", ms), go);
      if (cancel) form.append(button("Cancel", cancel));
      return form;
    }

    function open(id, start, note = "") {
      const saved = id ? ruleAt(doc, id) : null;
      if (!saved && !editable) return;
      id ||= "release-" + Array.from(crypto.getRandomValues(new Uint8Array(16)), (b) => b.toString(16).padStart(2, "0")).join("");
      const rule = saved ? structuredClone(saved) : { targets: [], try_next: false, formats: [] };
      const pairs = new Map(pairsOf(rule).map((p) => [pairKey(p), p]));
      if (start) pairs.set(pairKey(start), start);
      draft = { id, start, rule, revision: doc.revision, pairs, caps: new Map(), pending: new Set(), pickerOpen: !saved, othersOpen: true, mapOpen: false, note, noteAtTop: !!note };
      choosing = false;
      draw();
      focusLater('[data-host-editor-summary="open"]');
      loadCaps(draft, [...pairs.values()], false);
    }

    async function loadCaps(d, pairs, refresh) {
      const pending = pairs.filter((p) => !d.pending.has(pairKey(p)));
      for (const p of pending) d.pending.add(pairKey(p));
      draw();
      while (pending.length && d === draft) {
        await Promise.all(pending.splice(0, 4).map(async (p) => {
          const key = pairKey(p);
          try {
            const result = await read(api, backend, p, refresh);
            if (d !== draft) return;
            d.caps.set(key, result.capabilities?.find((v) => pairKey(v) === key) || null);
          } catch (e) {
            if (d !== draft) return;
            if (older(e)) { unavailable(); return; }
            d.caps.set(key, null);
          } finally {
            d.pending.delete(key);
          }
        }));
      }
      if (d === draft) draw();
    }

    function items(d) {
      const out = new Map();
      for (const [key, p] of d.pairs) {
        if (!d.caps.has(key)) continue;
        const c = d.caps.get(key);
        const groups = new Map();
        for (const h of c?.hosts?.length ? c.hosts : [null]) {
          const selector = h?.selector ?? null;
          if (!groups.has(selector)) groups.set(selector, []);
          groups.get(selector).push(h);
        }
        for (const [selector, hosts] of groups) {
          const target = { ...p, selector };
          const eligible = hosts.filter((h) => !ineligible(c, h, d.rule.formats));
          const shown = eligible.length ? eligible : hosts;
          const unique = (key) => [...new Set(shown.map((h) => h?.[key] ?? null))];
          const format = unique("reported_format").map((f) => f?.toUpperCase() || "Not listed");
          const price = (key) => { const rates = unique(key); return rates.length > 1 ? "varies" : rates[0]; };
          const reason = eligible.length ? "" : ineligible(c, hosts.find((h) => h?.reported_format) || hosts[0], d.rule.formats);
          out.set(targetKey(target), { target, c, format, input: price("input_per_token"), output: price("output_per_token"), reason, offer: !!hosts[0] });
        }
      }
      const approved = d.rule.targets.map((target) => {
        const k = targetKey(target), item = out.get(k), c = d.caps.get(pairKey(target));
        out.delete(k);
        return item || { target, c, reason: d.pending.has(pairKey(target)) ? "Checking host availability" : ineligible(c, null, d.rule.formats) };
      });
      return { approved, others: [...out.values()] };
    }

    function which({ target: t, c }) {
      const which = el("span", "host-which");
      which.append(el("strong", "", t.selector ? hostName(t.selector) : connName(t.connection_id)),
        el("small", "", t.selector ? "Through " + connName(t.connection_id) : c?.selector_scope === "connection" ? "Direct connection" : t.model));
      which.title = `${connName(t.connection_id)}: ${t.model}${t.selector ? " / " + t.selector : ""}`;
      return which;
    }

    function formatTag(item, good = false) {
      const formats = item.format || ["Not listed"];
      const n = el("span", "host-format" + (good ? " host-format-good" : ""), formats.length > 1 ? "Multiple" : formats[0]);
      if (formats.length > 1) n.title = n.ariaLabel = "Reported formats: " + formats.join(", ");
      return n;
    }

    function hostRow(item, index, d) {
      const { target, reason } = item;
      const row = el("li", index < 0 ? "host-choice host-other" : "host-choice");
      if (index >= 0) {
        const rank = el("span", "host-rank", String(index + 1));
        rank.setAttribute("aria-label", `Position ${index + 1}`);
        row.append(rank);
      }
      row.append(which(item), formatTag(item, !reason && index >= 0));
      const input = usd(item.input), output = usd(item.output);
      const price = el("span", "host-price", input === "Not listed" && output === "Not listed" ? "No price" : `${input} / ${output}`);
      price.setAttribute("aria-label", `Input: ${input}; output: ${output}`);
      row.append(price);
      if (index >= 0 && editable && d.rule.targets.length > 1) {
        const last = index === d.rule.targets.length - 1;
        const n = last ? index - 1 : index + 1;
        const b = button(last ? "↑" : "↓", () => {
          [d.rule.targets[index], d.rule.targets[n]] = [d.rule.targets[n], d.rule.targets[index]];
          changed(d, `[data-host-move="${n}"]`);
        }, null, "host-move");
        b.dataset.hostMove = String(index);
        b.disabled = !canChange(d);
        b.setAttribute("aria-label", `Move ${target.selector ? hostName(target.selector) : connName(target.connection_id)} ${last ? "up" : "down"}`);
        row.append(b);
      }
      if (index < 0 || reason) row.append(el("span", "host-reason", reason || "Not on the allowed list"));
      return row;
    }

    function changed(d, selector) {
      d.note = "";
      globalNote = "";
      draw();
      if (selector) focusLater(selector);
    }

    function precision(d) {
      const label = el("label", "host-precision");
      label.append(el("b", "", "Minimum precision"));
      const current = level(d.rule.formats);
      if (!editable) { label.append(el("span", "", formatsLabel(d.rule.formats))); return label; }
      const s = el("select", "f");
      s.setAttribute("aria-label", "Minimum precision");
      for (const [k, [title]] of Object.entries(levels)) {
        const o = el("option", "", title);
        o.value = k;
        s.append(o);
      }
      if (current === "custom") {
        const o = el("option", "", formatsLabel(d.rule.formats));
        o.value = "custom";
        s.append(o);
      }
      s.value = current;
      s.disabled = !canChange(d);
      s.onchange = () => {
        if (s.value === "custom") return;
        d.rule.formats = [...levels[s.value][1]];
        changed(d, '[aria-label="Minimum precision"]');
      };
      label.append(s);
      return label;
    }

    function disclosure(d, key, text, attr) {
      const details = attr ? tagged("details", "host-disclosure", "", attr) : el("details", "host-disclosure");
      details.open = d[key];
      details.ontoggle = () => { if (details.isConnected) d[key] = details.open; };
      details.append(el("summary", "", text));
      return details;
    }

    function picker(d, choices) {
      const details = disclosure(d, "pickerOpen", "Choose hosts", "data-host-pick");
      const pool = el("div", "host-pool");
      for (const item of [...choices.approved, ...choices.others]) {
        if (!item.offer && !d.rule.targets.some((t) => targetKey(t) === targetKey(item.target))) continue;
        const key = targetKey(item.target), index = d.rule.targets.findIndex((t) => targetKey(t) === key);
        const label = el("label", "host-pick-row");
        const input = el("input", "");
        input.type = "checkbox";
        input.checked = index >= 0;
        input.disabled = !canChange(d) || (index < 0 && !!item.reason);
        input.dataset.targetKey = key;
        input.onchange = () => {
          if (input.checked) d.rule.targets.push(item.target);
          else d.rule.targets.splice(index, 1);
          changed(d);
          [...node.querySelectorAll("[data-target-key]")].find((n) => n.dataset.targetKey === key)?.focus();
        };
        label.append(input, which(item), formatTag(item));
        if (item.reason) label.append(el("small", "host-reason", item.reason));
        pool.append(label);
      }
      if (!pool.children.length) pool.append(el("p", "hint", d.pending.size ? "Checking host availability..." : "No hosts are available to select."));
      details.append(pool);
      if (providers.some((p) => p.models.length)) {
        const mapping = disclosure(d, "mapOpen", "Look up this release on another connection");
        mapping.append(el("p", "hint", "Only choose a model that is the same exact release. It is linked when you allow a host on that connection and save."), pairForm("Look up hosts", (p) => {
          d.pairs.set(pairKey(p), p);
          d.note = "";
          loadCaps(d, [p], false);
        }, null, d));
        details.append(mapping);
      }
      if (d.pending.size) details.append(el("p", "hint", "Checking host availability..."));
      const refresh = button("Refresh hosts", () => loadCaps(d, [...d.pairs.values()], true));
      refresh.disabled = !canChange(d) || !!d.pending.size;
      details.append(refresh);
      return details;
    }

    function otherHosts(d, choices) {
      const details = disclosure(d, "othersOpen", `Other hosts shown (${choices.others.length})`);
      const list = el("ul", "host-list");
      list.setAttribute("aria-label", "Other hosts shown");
      for (const item of choices.others) list.append(hostRow(item, -1, d));
      if (list.children.length) details.append(list);
      else details.append(el("p", "hint", d.pending.size ? "Checking host availability..." : "No other hosts listed."));
      const observed = [...d.caps.values()].filter((c) => c?.catalog_source === "openrouter_public");
      if (observed.length) {
        const times = observed.map((c) => c.observed_at).filter(Number.isFinite);
        const seen = times.length ? ` Oldest listing checked ${new Date(Math.min(...times) * 1000).toLocaleString()}.` : "";
        details.append(el("p", "host-provenance", "Formats and prices are reported by OpenRouter's public catalog." + seen));
      }
      return details;
    }

    function editor(d) {
      const box = el("div", "host-editor");
      const choices = items(d);
      const { approved } = choices;
      if (d.note && d.noteAtTop) box.append(message(d.note, "alert"));
      box.append(precision(d));
      const title = el("div", "host-list-title");
      title.append(el("h4", "", "Try in this order"), el("small", "", "USD / 1M tokens · input / output"));
      box.append(title);
      const order = tagged("ol", "host-list", "", "data-host-order");
      order.setAttribute("aria-label", "Allowed hosts in order");
      for (const [i, item] of approved.entries()) order.append(hostRow(item, i, d));
      if (order.children.length) box.append(order);
      else box.append(el("p", "host-empty", "Choose at least one host."));
      const fallback = el("label", "host-fallback");
      const cb = el("input", "");
      cb.type = "checkbox";
      cb.checked = d.rule.try_next;
      cb.disabled = !canChange(d);
      cb.onchange = () => { d.rule.try_next = cb.checked; changed(d, ".host-fallback input"); };
      const desc = el("span", "", "Try the next allowed host");
      desc.append(el("small", "", "If the first host is unavailable."));
      fallback.append(cb, desc);
      box.append(fallback);
      const valid = !!approved.length && (d.rule.try_next ? approved.some((v) => !v.reason) : !approved[0].reason);
      const stop = d.pending.size && !valid ? "Checking whether the allowed hosts can run this model..."
        : !valid && approved.length ? refused
        : d.rule.try_next ? "If no allowed host can run the model, the request stops." : "If the first host cannot run the model, the request stops.";
      box.append(el("p", "host-stop", stop));
      if (d.pairs.size > 1) box.append(el("p", "host-provenance", "An explicit connection uses only its approved hosts. Once a request is sent, it cannot move to another connection."));
      if (editable) box.append(picker(d, choices));
      box.append(otherHosts(d, choices));
      if (d.note && !d.noteAtTop) box.append(message(d.note, "alert"));
      if (editable) actions(box, d, valid);
      return box;
    }

    function actions(box, d, valid) {
      const row = el("div", "host-actions");
      const save = button(d.busy ? "Saving..." : "Save rule", () => put(d, d.rule), "data-host-save", "primary");
      save.disabled = !canChange(d) || !valid;
      const saved = ruleAt(doc, d.id);
      const reset = button(saved ? "Reset changes" : "Cancel", () => {
        if (saved) open(d.id, d.start);
        else { draft = null; draw(); focusLater("[data-host-add]"); }
      });
      reset.disabled = d.busy;
      row.append(save, reset);
      if (saved) {
        const remove = button("Remove rule", () => {
          d.confirm = true;
          draw();
          focusLater("[data-host-confirm-delete]");
        }, "data-host-delete");
        remove.disabled = !canChange(d);
        row.append(remove);
      }
      box.append(row);
      if (d.confirm) {
        const confirm = el("div", "host-confirm");
        confirm.append(el("p", "", "Remove this rule? The model can use hosts the connection chooses again."));
        const remove = button("Remove rule", () => put(d, null), "data-host-confirm-delete", "danger");
        const cancel = button("Keep rule", () => { d.confirm = false; draw(); focusLater("[data-host-delete]"); });
        remove.disabled = cancel.disabled = !canChange(d);
        confirm.append(remove, cancel);
        box.append(confirm);
      }
    }

    const savedMatches = (saved, want) => (!saved || !want) ? !saved && !want
      : saved.try_next === want.try_next && sameSet(saved.formats, want.formats)
        && JSON.stringify(saved.targets.map(targetKey)) === JSON.stringify(want.targets.map(targetKey))
        && (want.bindings || []).every((p) => pairsOf(saved).some((x) => pairKey(x) === pairKey(p)));

    async function put(d, value) {
      if (!canChange(d)) return;
      d.busy = true;
      d.noteAtTop = false;
      d.note = globalNote = "";
      if (value && d.start && !pairsOf(value).some((p) => pairKey(p) === pairKey(d.start))) {
        value = { ...value, bindings: [...(value.bindings || []), pair(d.start)] };
      }
      draw();
      let accepted = false;
      let conflict = false;
      try {
        const result = await api("PUT", url(backend), { release_id: d.id, expected_revision: d.revision, rule: value }).catch((e) => {
          if (e.status !== 409 || e.message !== "revision_conflict") throw e;
          conflict = true;
          return null;
        });
        accepted = !conflict;
        const actual = await read(api, backend);
        if (!supported(actual) || (accepted && (!Number.isSafeInteger(result?.revision) || actual.revision < result.revision))) {
          throw new Error("Missing updated rule revision");
        }
        doc = actual;
        const id = ruleAt(doc, d.id) ? d.id : d.start ? releaseFor(doc, d.start) : null;
        const different = conflict || !savedMatches(ruleAt(doc, d.id), value);
        const note = different ? "Someone else changed the host rules. The latest rule was loaded." : "";
        if (id) {
          if (!different) globalNote = "Rule saved.";
          open(id, d.start, note);
        } else {
          draft = null;
          globalNote = different ? "Someone else changed the host rules. The latest rules were loaded." : "Rule removed.";
          draw();
        }
      } catch (e) {
        if (older(e)) { unavailable(); return; }
        d.busy = false;
        d.confirm = false;
        if (accepted || conflict) {
          reloadNeeded = true;
          globalNote = accepted ? "The agent accepted the change, but the saved rule could not be verified. Reload the rules before editing."
            : "Someone else changed the host rules. The latest rules could not be loaded. Reload the rules before editing.";
        } else {
          d.note = e.status === 422 && e.message === "no_eligible_host" ? refused
            : e.detail || "Could not save the rule. Try again.";
        }
        draw();
      }
    }

    async function reload() {
      reloading = true;
      draw();
      try {
        const actual = await read(api, backend);
        if (!supported(actual)) throw new Error("Missing rule state");
        doc = actual;
        draft = null;
        reloadNeeded = false;
        globalNote = "Latest rules loaded.";
      } catch (e) {
        if (older(e)) { unavailable(); return; }
        globalNote = "Could not reload the rules. Try again.";
      } finally {
        reloading = false;
        draw();
      }
    }

    draw();
    if (focus) {
      const id = releaseFor(doc, focus);
      if (id || editable) open(id, focus);
    }
    return node;
  }

  return { catalog, create, older, read, releaseFor, supported };
})();
