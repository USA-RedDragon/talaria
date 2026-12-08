"""Automatic cleanup of the agent's Firefox tabs (docs/browser.md section 3.4).

The model does not have to remember to close tabs. The plugin records which chat (session) and
turn opened each agent tab, and a reaper closes them:

* a tab that is not kept closes ``grace`` seconds after the turn that opened it ended, and after
  the last time any tool used it (any use resets the grace and moves the tab to the turn that used
  it). A later turn of the same chat, running or ended, does not hold a tab it never used: a chat
  that takes one turn after another would otherwise keep every tab until it went quiet;
* a chat that was idle for ``idle`` seconds loses every tab that is not kept; a deleted or
  archived chat loses all of them, kept ones too;
* a kept tab (the agent showed it to the user, it waits on the user, or the agent asked for it)
  stays until the user closes it, the agent releases it, the chat is deleted, or the chat was
  idle for ``keep`` seconds (0: never);
* a subagent's tabs close when the subagent ends, kept ones move to the parent chat;
* a tab with a tool call in flight is never closed, and only tabs this ledger recorded as opened
  by an agent tool are ever closed: user tabs are not known to it, and the extension refuses
  to close a tab outside its tab group anyway.

State is in memory, and in ``$HERMES_HOME/device/tabs.json`` so that tabs of a Hermes process that
died are still closed by the next one. A process adopts only records of dead processes.
"""
from __future__ import annotations

import json
import os
import tempfile
import threading
import time
from pathlib import Path
from typing import Any, Callable, Optional

GRACE_S = 120.0
IDLE_S = 1800.0
KEEP_S = 86400.0
SWEEP_S = 15.0
FAILS_MAX = 20
# The reason due() gives for a tab closed because its turn ended: the one a chat gets back.
REOPEN_WHY = "turn ended"
VERSION = 1
# Longest wait for tabs.json.lock. A save or adopt that cannot get it is skipped (the records stay
# in memory and the next save writes them), so a browser call never waits on the file.
FLOCK_WAIT_S = 5.0


def _flock(fh: Any) -> None:
    """Take an exclusive flock on ``fh`` within FLOCK_WAIT_S; OSError when it stays taken."""
    import fcntl
    deadline = time.monotonic() + FLOCK_WAIT_S
    while True:
        try:
            fcntl.flock(fh.fileno(), fcntl.LOCK_EX | fcntl.LOCK_NB)
            return
        except BlockingIOError:
            if time.monotonic() >= deadline:
                raise OSError(f"{fh.name} stayed locked for {FLOCK_WAIT_S:g}s") from None
            time.sleep(0.02)


def _alive(pid: int) -> bool:
    if pid <= 0:
        return False
    try:
        os.kill(pid, 0)
    except ProcessLookupError:
        return False
    except PermissionError:
        return True
    except OSError:
        return False
    return True


class Ledger:
    def __init__(self, path: Optional[Path] = None, clock: Callable[[], float] = time.time,
                 limits: Optional[Callable[[], tuple[float, float, float]]] = None, pid: Optional[int] = None):
        self._path = path
        self._clock = clock
        self._limits = limits or (lambda: (GRACE_S, IDLE_S, KEEP_S))
        self._pid = pid if pid is not None else os.getpid()
        self._lock = threading.RLock()
        self._tabs: dict[tuple[str, int], dict] = {}
        self._sessions: dict[str, dict] = {}
        self._calls: dict[str, int] = {}
        self._tab_calls: dict[tuple[str, int], int] = {}
        # Tabs this ledger closed itself: (device, tab) -> (why, when). A later call that names
        # one gets told, instead of an unexplained "Invalid tab ID".
        self._gone: dict[tuple[str, int], tuple[str, float]] = {}
        # What a chat needs to get back a tab that cleanup closed between its turns: (device, tab) ->
        # (chat, url). A reopened tab: (device, old id) -> (chat, new id).
        self._reopen: dict[tuple[str, int], tuple[str, str]] = {}
        self._moved: dict[tuple[str, int], tuple[str, int]] = {}
        # Tabs removed by the user, Firefox or a page: (device, tab) -> cause text.
        self._lost: dict[tuple[str, int], str] = {}

    # --- recording ------------------------------------------------------------------------------

    def _session(self, sid: str) -> dict:
        # active: None until a turn start or end is seen for the chat. A chat the hooks never named
        # (an older Hermes, or a session id that changed mid-turn) counts as running until idle.
        return self._sessions.setdefault(sid, {"turn": "", "active": None, "seen": self._clock()})

    def opened(self, sid: str, device: str, tab: int, turn: str = "", keep: bool = False, reason: str = "") -> None:
        """An agent tool opened this tab for the chat. A record of the same id is stale (Firefox
        restarted and reused the id) and is replaced."""
        if not sid:
            return
        now = self._clock()
        with self._lock:
            sess = self._session(sid)
            sess["seen"] = now
            self._gone.pop((device, tab), None)
            self._lost.pop((device, tab), None)
            self._reopen.pop((device, tab), None)
            self._moved.pop((device, tab), None)
            self._tabs[(device, tab)] = {
                "session": sid, "turn": turn or sess.get("turn", ""), "opened": now, "used": now,
                "keep": bool(keep), "reason": reason if keep else "", "expire": False, "fails": 0, "pid": self._pid,
                "done": False}
            self.save()

    def get(self, device: str, tab: int) -> Optional[dict]:
        with self._lock:
            rec = self._tabs.get((device, tab))
            return dict(rec) if rec else None

    def mine(self, sid: str, device: str, tab: int) -> bool:
        rec = self.get(device, tab)
        return bool(rec and rec["session"] == sid and not rec["expire"])

    def touch(self, sid: str, device: str, tab: Optional[int]) -> None:
        now = self._clock()
        with self._lock:
            if sid:
                self._session(sid)["seen"] = now
            rec = self._tabs.get((device, tab)) if tab is not None else None
            if rec is not None and rec["session"] == sid:
                rec["used"] = now
                if sid and not rec["keep"]:
                    # Used: the tab belongs to the turn that is running now, and waits for its end.
                    sess = self._session(sid)
                    rec["turn"], rec["done"] = sess.get("turn", ""), sess.get("active") is False

    def keep(self, sid: str, device: str, tab: int, reason: str = "keep") -> bool:
        with self._lock:
            rec = self._tabs.get((device, tab))
            if rec is None or rec["session"] != sid or rec["expire"]:
                return False
            rec["keep"], rec["reason"], rec["used"] = True, reason, self._clock()
            self.save()
            return True

    def release(self, sid: str, device: str, tab: int) -> bool:
        with self._lock:
            rec = self._tabs.get((device, tab))
            if rec is None or rec["session"] != sid or rec["expire"]:
                return False
            rec["keep"], rec["reason"], rec["used"] = False, "", self._clock()
            self.save()
            return True

    def forget(self, device: str, tab: int) -> None:
        with self._lock:
            if self._tabs.pop((device, tab), None) is not None:
                self.save()

    def tabs_of(self, sid: str) -> list[tuple[str, int]]:
        with self._lock:
            return [k for k, r in self._tabs.items() if r["session"] == sid and not r["expire"]]

    # --- calls in flight ------------------------------------------------------------------------

    def begin_call(self, sid: str, device: str, tab: Optional[int] = None) -> None:
        with self._lock:
            self._calls[sid] = self._calls.get(sid, 0) + 1
            if tab is not None:
                self._tab_calls[(device, tab)] = self._tab_calls.get((device, tab), 0) + 1
            if sid:
                self._session(sid)["seen"] = self._clock()

    def end_call(self, sid: str, device: str, tab: Optional[int] = None) -> None:
        with self._lock:
            n = self._calls.get(sid, 0) - 1
            if n > 0:
                self._calls[sid] = n
            else:
                self._calls.pop(sid, None)
            if tab is not None:
                m = self._tab_calls.get((device, tab), 0) - 1
                if m > 0:
                    self._tab_calls[(device, tab)] = m
                else:
                    self._tab_calls.pop((device, tab), None)
            self.touch(sid, device, tab)

    # --- lifecycle from Hermes hooks ------------------------------------------------------------

    def turn_start(self, sid: str, turn: str = "") -> None:
        if not sid:
            return
        with self._lock:
            sess = self._session(sid)
            sess.update(turn=turn, active=True, seen=self._clock())

    def turn_end(self, sid: str, turn: str = "") -> None:
        """A turn of the chat ended: the grace of the tabs that belong to it starts now. The tabs
        of an earlier turn are not touched again, and an end that names an older turn than the one
        running does not end the running one. Without a turn id every tab of the chat is the turn's."""
        if not sid:
            return
        now = self._clock()
        with self._lock:
            sess = self._session(sid)
            current = sess.get("turn", "")
            sess["seen"] = now
            if not turn or not current or turn == current:
                sess["active"] = False
            for rec in self._tabs.values():
                if rec["session"] == sid and not rec["keep"] and (not turn or not rec["turn"] or rec["turn"] == turn):
                    rec["used"], rec["done"] = max(rec["used"], now), True

    def session_gone(self, sids: Any) -> int:
        """Deleted or archived chats: all their tabs, kept ones too, close at the next sweep."""
        ids = {s for s in sids if s}
        n = 0
        with self._lock:
            for rec in self._tabs.values():
                if rec["session"] in ids and not rec["expire"]:
                    rec["expire"] = True
                    n += 1
            for s in ids:
                self._sessions.pop(s, None)
            if n:
                self.save()
        return n

    def child_done(self, child: str, parent: str) -> int:
        """A subagent ended: its tabs close, but a kept one is the user's to see and goes to the parent."""
        n = 0
        with self._lock:
            for rec in self._tabs.values():
                if rec["session"] != child or rec["expire"]:
                    continue
                if rec["keep"] and parent:
                    rec["session"] = parent
                else:
                    rec["expire"] = True
                n += 1
            self._sessions.pop(child, None)
            if n:
                self.save()
        return n

    # --- what is due ----------------------------------------------------------------------------

    def due(self) -> list[tuple[str, int, str]]:
        """``(device, tab, why)`` of the tabs to close now."""
        grace, idle, keep = self._limits()
        now = self._clock()
        out = []
        with self._lock:
            for (device, tab), rec in self._tabs.items():
                sid = rec["session"]
                if self._calls.get(sid) or self._tab_calls.get((device, tab)):
                    continue
                if rec["expire"]:
                    out.append((device, tab, "chat deleted or subagent ended"))
                    continue
                sess = self._sessions.get(sid) or {"active": None, "seen": rec["used"]}
                quiet = now - max(sess["seen"], rec["used"])
                if rec["keep"]:
                    if keep > 0 and quiet >= keep:
                        out.append((device, tab, "kept tab, chat idle"))
                    continue
                if quiet >= idle:
                    out.append((device, tab, "chat idle"))
                elif (sess["active"] is False or rec.get("done")) and now - rec["used"] >= grace:
                    out.append((device, tab, "turn ended"))
        return out

    def closed(self, device: str, tab: int, why: str = "", url: str = "") -> None:
        with self._lock:
            if why:
                self._gone[(device, tab)] = (why, self._clock())
                while len(self._gone) > 200:
                    del self._gone[next(iter(self._gone))]
                rec = self._tabs.get((device, tab))
                if why == REOPEN_WHY and url and rec is not None and rec["session"]:
                    self._reopen[(device, tab)] = (rec["session"], url)
                    while len(self._reopen) > 200:
                        del self._reopen[next(iter(self._reopen))]
        self.forget(device, tab)

    def reopen_url(self, device: str, tab: int, sid: str) -> str:
        """The page of a tab that cleanup closed after its turn ended, when ``sid`` is the chat it
        belonged to; else "". The tab is gone either way, so the caller opens a new one."""
        with self._lock:
            hit = self._reopen.get((device, tab))
        return hit[1] if hit and hit[0] == sid else ""

    def reopened(self, device: str, old: int, sid: str, new: int) -> None:
        """The chat got the tab back as ``new``: ``old`` is its alias from now on."""
        with self._lock:
            self._reopen.pop((device, old), None)
            self._moved[(device, old)] = (sid, new)
            while len(self._moved) > 200:
                del self._moved[next(iter(self._moved))]

    def current_id(self, device: str, tab: int, sid: str) -> int:
        """The id a reopened tab has now (``tab`` itself when it was not reopened for ``sid``)."""
        with self._lock:
            for _ in range(8):
                hit = self._moved.get((device, tab))
                if not hit or hit[0] != sid:
                    break
                tab = hit[1]
        return tab

    def removed(self, device: str, tab: int, cause: str) -> None:
        """The user, Firefox or a page removed the tab (the extension saw it): later calls name it."""
        with self._lock:
            self._lost[(device, tab)] = cause
            while len(self._lost) > 200:
                del self._lost[next(iter(self._lost))]
        self.forget(device, tab)

    def why_lost(self, device: str, tab: int) -> str:
        with self._lock:
            return self._lost.get((device, tab), "")

    def devices(self) -> set[str]:
        with self._lock:
            return {d for d, _ in self._tabs}

    def why_gone(self, device: str, tab: int) -> str:
        """Why cleanup closed this tab, or "" when it did not (the user, Firefox or the page did)."""
        with self._lock:
            hit = self._gone.get((device, tab))
        return hit[0] if hit else ""

    def failed(self, device: str, tab: int) -> None:
        with self._lock:
            rec = self._tabs.get((device, tab))
            if rec is not None:
                rec["fails"] += 1
                if rec["fails"] >= FAILS_MAX:
                    self._tabs.pop((device, tab), None)
                    self.save()

    def count(self) -> int:
        with self._lock:
            return len(self._tabs)

    # --- persistence ----------------------------------------------------------------------------

    def _read(self) -> dict:
        try:
            raw = json.loads(self._path.read_text(encoding="utf-8"))
        except (OSError, ValueError):
            return {}
        if not isinstance(raw, dict) or raw.get("version") != VERSION or not isinstance(raw.get("tabs"), list):
            return {}
        return raw

    def save(self) -> None:
        """Write this process's records, keeping those of other processes. Lock order, here and
        in adopt: the ledger lock, then the file lock (callers already hold the ledger lock)."""
        if not self._path:
            return
        try:
            self._path.parent.mkdir(parents=True, exist_ok=True)
            with self._lock, open(str(self._path) + ".lock", "a", encoding="utf-8") as lock:
                _flock(lock)
                others = [t for t in self._read().get("tabs", []) if isinstance(t, dict) and t.get("pid") != self._pid]
                mine = [dict(rec, device=d, tab=t) for (d, t), rec in sorted(self._tabs.items())]
                fd, tmp = tempfile.mkstemp(prefix=".tabs-", suffix=".tmp", dir=str(self._path.parent))
                try:
                    with os.fdopen(fd, "w", encoding="utf-8") as fh:
                        json.dump({"version": VERSION, "tabs": others + mine}, fh)
                    os.chmod(tmp, 0o600)
                    os.replace(tmp, self._path)
                except BaseException:
                    try:
                        os.unlink(tmp)
                    except OSError:
                        pass
                    raise
        except OSError:
            pass

    def adopt(self) -> int:
        """Take over the records of processes that died, so their tabs close. Their grace starts now."""
        if not self._path or not self._path.exists():
            return 0
        n = 0
        now = self._clock()
        try:
            # The ledger lock first, as save takes them: the opposite order deadlocked with a save of
            # a parallel browser call, and every later call then hung in begin_call.
            with self._lock, open(str(self._path) + ".lock", "a", encoding="utf-8") as lock:
                _flock(lock)
                kept = []
                for t in self._read().get("tabs", []):
                    if not isinstance(t, dict) or not isinstance(t.get("device"), str) or not isinstance(t.get("tab"), int):
                        continue
                    if t.get("pid") != self._pid and _alive(int(t.get("pid") or 0)):
                        kept.append(t)
                        continue
                    key = (t["device"], t["tab"])
                    with self._lock:
                        if key not in self._tabs:
                            self._tabs[key] = {
                                "session": str(t.get("session") or ""), "turn": str(t.get("turn") or ""),
                                "opened": float(t.get("opened") or now), "used": now, "keep": bool(t.get("keep")),
                                "reason": str(t.get("reason") or ""), "expire": False, "fails": 0, "pid": self._pid,
                                "done": not t.get("keep")}
                            n += 1
                with self._lock:
                    mine = [dict(rec, device=d, tab=t) for (d, t), rec in sorted(self._tabs.items())]
                fd, tmp = tempfile.mkstemp(prefix=".tabs-", suffix=".tmp", dir=str(self._path.parent))
                with os.fdopen(fd, "w", encoding="utf-8") as fh:
                    json.dump({"version": VERSION, "tabs": kept + mine}, fh)
                os.chmod(tmp, 0o600)
                os.replace(tmp, self._path)
        except OSError:
            pass
        return n


class Reaper:
    """Runs :meth:`Ledger.due` on a timer and closes what is due through ``close(device, tab)``."""

    def __init__(self, ledger: Ledger, sweep: Callable[[Ledger], None], interval: float = SWEEP_S):
        self.ledger = ledger
        self._sweep = sweep
        self._interval = interval
        self._stop = threading.Event()
        self._thread: Optional[threading.Thread] = None
        self._lock = threading.Lock()

    def start(self) -> None:
        with self._lock:
            if self._thread and self._thread.is_alive():
                return
            self._stop.clear()
            self._thread = threading.Thread(target=self._run, name="talaria-tab-reaper", daemon=True)
            self._thread.start()

    def stop(self) -> None:
        self._stop.set()

    def _run(self) -> None:
        while not self._stop.wait(self._interval):
            try:
                self._sweep(self.ledger)
            except Exception:
                import logging
                logging.getLogger("hermes_device").warning("device-browser: tab cleanup sweep failed", exc_info=True)
