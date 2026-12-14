"use strict";
// HubDiskWarn is the early warning that a computer is almost out of disk
// space. It writes one line into the page's one banner (the same red bar as
// every other warning) and clears it again, and it never touches a banner
// another owner put there.
//
// text(computers, warn) is the line, or "" when no online computer is below
// the threshold: free space under the larger of warn.percent of the total and
// warn.free_gb GB. create({banner, clearBanner, hidden, owner}).update(
// computers, warn) draws it. A line the user dismissed stays dismissed until
// its text changes.
window.HubDiskWarn = (() => {
  const KEY = "disk";
  const UNITS = ["B", "KB", "MB", "GB", "TB", "PB"];

  // size is a byte count in decimal units with at most 3 digits, such as
  // "3.2 GB" or "900 MB".
  function size(bytes) {
    let n = Math.max(0, bytes);
    let u = 0;
    while (n >= 999.5 && u < UNITS.length - 1) { n /= 1000; u++; }
    const digits = n >= 10 || u === 0 ? 0 : 1;
    const text = n.toFixed(digits).replace(/\.0$/, "");
    return text + " " + UNITS[u];
  }

  function low(c, warn) {
    const d = c && c.online && c.disk;
    if (!d || !warn || !(d.total > 0)) return false;
    const limit = Math.max((d.total * (warn.percent || 0)) / 100, (warn.free_gb || 0) * 1e9);
    return limit > 0 && d.free < limit;
  }

  function text(computers, warn) {
    const lows = (computers || []).filter((c) => low(c, warn));
    const note = (c) => size(c.disk.free) + " free of " + size(c.disk.total);
    if (!lows.length) return "";
    if (lows.length === 1) return lows[0].name + " is almost out of disk space: " + note(lows[0]);
    const parts = lows.map((c) => c.name + " (" + note(c) + ")");
    return parts.slice(0, -1).join(", ") + " and " + parts[parts.length - 1] + " are almost out of disk space";
  }

  function create(ui) {
    let shown = ""; // the line this page last drew
    let dismissed = ""; // the line the user closed
    return {
      update(computers, warn) {
        const line = text(computers, warn);
        // The banner shows another owner's message now: ours is gone, not
        // dismissed. If it is hidden although we drew it, the user closed it.
        if (shown && !ui.hidden() && ui.owner() !== KEY) shown = "";
        else if (shown && ui.hidden()) dismissed = shown;
        if (!line) {
          shown = dismissed = "";
          ui.clearBanner(KEY);
          return;
        }
        if (line === dismissed) return;
        dismissed = "";
        // Another owner's banner, with or without a key, stays.
        if (!ui.hidden() && ui.owner() !== KEY) return;
        if (ui.owner() === KEY && line === shown) return;
        shown = line;
        ui.banner(line, true, KEY);
      },
    };
  }

  return { text, create, size };
})();
