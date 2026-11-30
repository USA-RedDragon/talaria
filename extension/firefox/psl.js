// registrableDomain gives a host's registrable domain (eTLD+1) by the
// Public Suffix List in psl_rules.js: "www2.reportfraud.ftc.gov" gives
// "ftc.gov", "a.github.io" gives "a.github.io". An IP address, or a host
// that is itself a public suffix, gives the host. Script taint lets a page
// reach hosts of its own registrable domain (docs/browser.md section 7.2).
"use strict";

const psl = (() => {
  const src = typeof PSL_RULES === "string" ? PSL_RULES : require("./psl_rules.js").PSL_RULES;
  const rules = new Set();
  const wildcards = new Set();
  const exceptions = new Set();
  for (const r of src.split("\n")) {
    if (r.startsWith("!")) {
      exceptions.add(r.slice(1));
    } else if (r.startsWith("*.")) {
      wildcards.add(r.slice(2));
    } else if (r) {
      rules.add(r);
    }
  }
  return { rules, wildcards, exceptions };
})();

function registrableDomain(host) {
  const h = String(host || "").toLowerCase().replace(/\.$/, "");
  if (!h || h.startsWith("[") || h.includes(":") || /^\d+(\.\d+){3}$/.test(h)) {
    return h;
  }
  const labels = h.split(".");
  if (labels.some((l) => !l)) {
    return h;
  }
  // suffix is the number of labels of the public suffix: the longest
  // matching rule, an exception rule winning, the default rule "*" else.
  let suffix = 1;
  for (let i = 0; i < labels.length; i++) {
    const name = labels.slice(i).join(".");
    if (psl.exceptions.has(name)) {
      suffix = labels.length - i - 1;
      break;
    }
    if (psl.rules.has(name)) {
      suffix = labels.length - i;
      break;
    }
    if (i + 1 < labels.length && psl.wildcards.has(labels.slice(i + 1).join("."))) {
      suffix = labels.length - i;
      break;
    }
  }
  return labels.length > suffix ? labels.slice(labels.length - suffix - 1).join(".") : h;
}

if (typeof module !== "undefined" && module.exports) {
  module.exports = { registrableDomain };
}
