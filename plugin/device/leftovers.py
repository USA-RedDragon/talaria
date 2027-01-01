"""Files and folders the agents of each chat created that still exist (docs/protocol.md section 9.4), for the
hub's Leftovers list and the end-of-task card. The record is Hermes's (Talaria Hermes patch 0201,
``tools/created_paths.py``); the user deletes or keeps entries here. Only a path on a chat's record can be deleted,
and only on the machine that chat runs on. Nothing is deleted without the user's request."""
from __future__ import annotations

import heapq
import logging
import os
import posixpath
import subprocess
import sys
import threading
import time
from collections.abc import Mapping
from typing import Any, Optional

logger = logging.getLogger("hermes_device.leftovers")

MAX_ITEMS = 2000
STAT_TIMEOUT_S = 30
DELETE_TIMEOUT_S = 300
REFRESH_EVERY_S = 60
SWEEP_BATCH = 500  # rows the ledger did not change that one refresh re-checks
SWEEP_EVERY_S = 600  # a sweep pass over a chat's unchanged rows starts at most this often
VOLUME_PREFIX = "docker-volume:"
_REFRESHED: dict[str, _Seen] = {}
_REFRESH_LOCK = threading.Lock()

_DELETE_SCRIPT = r'''p=$1
case "$p" in /*) ;; *) exit 3 ;; esac
if [ -L "$p" ] || [ -e "$p" ]; then rm -rf -- "$p" || exit 4; fi
if [ -L "$p" ] || [ -e "$p" ]; then exit 4; fi
exit 0
'''
_VOLUME_SCRIPT = r'''docker volume rm -- "$1" >/dev/null 2>&1 || ! docker volume inspect -- "$1" >/dev/null 2>&1'''
_STAT_SCRIPT = r"""for p in "$@"; do
if [ -d "$p" ] && [ ! -L "$p" ]; then
    row=$(timeout 20 du -sk -- "$p" 2>/dev/null) || { printf 'u\t0\t%s\n' "$p"; continue; }
    printf 'd\t%s\t%s\n' "${row%%[[:space:]]*}" "$p"
elif [ -e "$p" ] || [ -L "$p" ]; then
    s=$(stat -c %s -- "$p" 2>/dev/null) || { printf 'u\t0\t%s\n' "$p"; continue; }
    printf 'f\t%s\t%s\n' "$s" "$p"
else
    printf 'm\t0\t%s\n' "$p"
fi
done
"""


class Refused(Exception):
    def __init__(self, status: int, code: str, message: str):
        super().__init__(message)
        self.status, self.code, self.message = status, code, message


def _core():
    return sys.modules["hermes_device_core"]


def _store():
    try:
        from tools import created_paths
        return created_paths
    except Exception:
        return None


def _db():
    try:
        return _core().session_reads()
    except Exception:
        return None


def _chat_facts(db, chat: str) -> tuple[str, str]:
    """The chat's live session id (the tip of its compression chain) and its title."""
    if db is None:
        return chat, ""
    tip = chat
    try:
        tip = db.compression_tip(chat) or chat
    except Exception:
        pass
    title = ""
    for sid in (tip, chat):
        try:
            row = db.get_session(sid) or {}
        except Exception:
            row = {}
        if isinstance(row.get("title"), str) and row["title"]:
            title = row["title"]
            break
    return tip, title[:200]


def _chats_facts(db, chats: list[str]) -> dict[str, tuple[str, str]]:
    """:func:`_chat_facts` of every chat in ``chats``, batched when supported by the store."""
    read_facts = getattr(db, "chat_facts", None)
    if read_facts is not None:
        try:
            facts = read_facts(chats)
        except Exception:
            facts = None
        if facts is not None:
            return facts
    titles_of = getattr(db, "titles", None)
    if titles_of is None:
        return {chat: _chat_facts(db, chat) for chat in chats}
    tips = {}
    for chat in chats:
        try:
            tips[chat] = db.compression_tip(chat) or chat
        except Exception:
            tips[chat] = chat
    try:
        titles = titles_of(list(dict.fromkeys([*tips, *tips.values()])))
    except Exception:
        titles = {}
    return {chat: (tip, (titles.get(tip) or titles.get(chat) or "")[:200]) for chat, tip in tips.items()}


class _Machine:
    """Where a chat's files are: a connected device, or this server."""

    def __init__(self, chat: str):
        core = _core()
        self.conn = None
        self.name = "the Hermes server"
        self.device_id = ""
        self.dir = ""
        try:
            res = core.upload_resolution(chat)
        except core.BindError as exc:
            if exc.code != "runs_on_pod":
                raise Refused(exc.status, exc.code, exc.message)
            return
        self.device_id, self.dir = res.binding.device_id, res.binding.dir
        self.conn = core.hub().device(self.device_id)
        if self.conn is None:
            raise Refused(409, "device_offline", f"device {self.device_id} is not connected")
        self.name = self.conn.name

    def run(self, script: str, args: list[str], timeout: float) -> tuple[int, str]:
        if self.conn is None:
            proc = subprocess.run(["/bin/sh", "-c", script, "sh", *args], capture_output=True, text=True,
                                  timeout=timeout, check=False)
            return proc.returncode, proc.stdout
        code, out, _err = _core().run_script(self.device_id, script, args, cwd=self.dir or "/", timeout=timeout,
                                             output_in_error=False)
        return code, out

    def remove(self, path: str) -> bool:
        """Remove ``path`` with the device's own file_remove, which needs no command and so works on a full
        disk. False when the device cannot (older, or this is the server): the caller runs a script."""
        core = _core()
        if self.conn is None or core.CAPABILITY_FILE_REMOVE not in getattr(self.conn, "capabilities", ()):
            return False
        try:
            return bool(_core()._load_sibling("hermes_device_files", "files.py").device_remove(self.conn, path))
        except core.BindError as exc:
            raise Refused(exc.status, exc.code, exc.message)

    def refusal(self, path: str) -> Optional[str]:
        if self.conn is not None:
            return _core().device_write_denial(self.conn, path)
        home = os.path.expanduser("~")
        if path in ("/", home) or not path.startswith("/"):
            return f"{path} is protected"
        return None


def _stat(machine: _Machine, paths: list[str]) -> Optional[dict[str, dict]]:
    files = [p for p in paths if not p.startswith(VOLUME_PREFIX)]
    if not files:
        return {}
    try:
        code, out = machine.run(_STAT_SCRIPT, files, STAT_TIMEOUT_S)
    except Exception:
        return None
    if code != 0:
        return None
    # Silence is not absence: run_script can return (0, "", ...) when the
    # output marker was lost. Only a complete probe can retire live entries.
    pending = set(files)
    found: dict[str, dict] = {}
    for line in out.splitlines():
        parts = line.split("\t", 2)
        if len(parts) != 3 or parts[2] not in pending or parts[0] not in ("d", "f", "m", "u"):
            return None
        kind, size, path = parts
        pending.remove(path)
        if kind in ("m", "u"):
            if size != "0":
                return None
            if kind == "u":  # exists, but du or stat failed: keep its last size
                found[path] = {}
            continue
        if not size.isdecimal():
            return None
        found[path] = {"dir": kind == "d", "size": int(size) * (1024 if kind == "d" else 1)}
    return None if pending else found


class _Seen:
    """What the last refresh of a chat saw: when it ran, the ledger's journal generation, each live row's
    fingerprint, and the rolling sweep's remaining paths (rows the ledger did not change still get stat'd, a
    bounded batch per refresh, so a size that grew or a path removed outside the ledger shows up)."""

    __slots__ = ("at", "busy", "pass_at", "rows", "stamp", "sweep")

    def __init__(self) -> None:
        self.at = 0.0
        self.busy: Optional[threading.Event] = None
        self.stamp: Any = None
        self.rows: dict[str, tuple] = {}
        self.sweep: list[str] = []  # remaining paths of the current pass, popped from the end
        self.pass_at: Optional[float] = None

    def sweep_due(self, now: float) -> bool:
        return bool(self.sweep) or self.pass_at is None or now - self.pass_at >= SWEEP_EVERY_S


def _fingerprint(e: Mapping) -> tuple:
    return e.get("time"), e.get("size"), bool(e.get("dir")), e.get("checked")


def _generation(store, chat: str) -> Any:
    """The ledger's journal generation (its record file and journal stamp), or None when the store has none."""
    try:
        generation = getattr(store, "listing_generation", None)
        if generation is not None:
            return generation(chat)
        ledger = getattr(store, "_ledger", None)
        return ledger(chat).stamp if ledger is not None else None
    except Exception:
        return None


def _refresh(store, chat: str, entries: Optional[list[dict]] = None) -> None:
    """Re-check a chat's existing entries on its machine, at most once a minute; an offline machine keeps them.

    Only rows the ledger added or edited since the last refresh are stat'd, plus up to ``SWEEP_BATCH`` rows of
    a rolling sweep over the rest; a pass of the sweep starts at most every ``SWEEP_EVERY_S``. With the ledger's
    generation unchanged and no sweep due, nothing is read or stat'd. A refresh of a chat already in progress
    waits for that one instead of running again. ``entries`` (the chat's live rows) are loaded when needed."""
    now = time.time()
    with _REFRESH_LOCK:
        seen = _REFRESHED.get(chat)
        if seen is None:
            seen = _REFRESHED[chat] = _Seen()
        busy = seen.busy
        if busy is None:
            if now - seen.at < REFRESH_EVERY_S:
                return
            seen.at = now
            seen.busy = threading.Event()
    if busy is not None:
        busy.wait(STAT_TIMEOUT_S + 5)
        return
    try:
        _refresh_seen(store, chat, entries, seen, now)
    finally:
        with _REFRESH_LOCK:
            done, seen.busy = seen.busy, None
        if done is not None:
            done.set()


def _refresh_seen(store, chat: str, entries: Optional[list[dict]], seen: _Seen, now: float) -> None:
    stamp = _generation(store, chat)
    first = not seen.rows and seen.pass_at is None
    same = stamp is not None and stamp == seen.stamp and not first
    if same and not seen.sweep_due(now):
        return
    if same and entries is None:
        # The ledger is as the last refresh left it: its rows are the ones seen then, and only the sweep is due.
        prints, changed, sweep = dict(seen.rows), [], list(seen.sweep)
    else:
        if entries is None:
            entries = _listing(store, chat)
        prints = {e["path"]: _fingerprint(e) for e in entries if isinstance(e, Mapping)
                  and isinstance(e.get("path"), str) and not e["path"].startswith(VOLUME_PREFIX)}
        # A chat's first refresh puts every row in the sweep: the ledger measured them when it recorded them.
        changed = [] if first else [p for p, f in prints.items() if seen.rows.get(p) != f]
        fresh = set(changed)
        sweep = [p for p in seen.sweep if p in prints and p not in fresh]
    pass_at = seen.pass_at
    if not sweep and (pass_at is None or now - pass_at >= SWEEP_EVERY_S):
        fresh = set(changed)
        sweep = sorted((p for p in prints if p not in fresh), reverse=True)
        pass_at = now
    batch = sweep[-SWEEP_BATCH:] if SWEEP_BATCH > 0 else []
    paths = changed + batch[::-1]
    if paths:
        try:
            machine = _Machine(chat)
        except Refused:
            return
        found = _stat(machine, paths)
        if found is None:
            return
        moved = {p for p in paths if p in prints and _moved(prints[p], found.get(p))}
        written = _write_found(store, chat, moved, found, now) if moved else {}
        for p, f in written.items():
            if f is None:
                prints.pop(p, None)
            else:
                prints[p] = f
    seen.rows, seen.stamp = prints, stamp
    seen.sweep, seen.pass_at = sweep[:len(sweep) - len(batch)], pass_at


def _listing(store, chat: str) -> list:
    """The chat's live rows, rolled up: the store's read-only listing when it has one (no clone of the ledger)."""
    listing = getattr(store, "load_listing", None)
    if listing is not None:
        return list(listing(chat)["entries"])
    return _live(store, store.load(chat))


def _moved(fingerprint: tuple, hit: Optional[dict]) -> bool:
    """The probe saw the row gone, or at a size or kind other than the ledger's."""
    if hit is None:
        return True
    return bool(hit) and (hit["size"] != fingerprint[1] or hit["dir"] != fingerprint[2])


def _write_found(store, chat: str, wanted: set, found: dict, now: float) -> dict[str, Optional[tuple]]:
    """Write what the probe saw change; the new fingerprint of each written row (None: it is gone)."""
    editing = getattr(store, "_editing", None)
    if editing is None:
        with store._LOCK:
            data = store.load(chat)
            written = _apply_found(data["entries"], wanted, found, now, lambda e: e)
            if written:
                store._save(chat, data)
        return written
    with editing(chat) as edit:
        matching = getattr(store, "_matching_rows", None)
        entries = matching(edit.ledger, wanted, set()) if matching else list(store._all_entries(edit.data))
        return _apply_found(entries, wanted, found, now, edit.row)


def _apply_found(entries: list, wanted: set, found: dict, now: float, row) -> dict[str, Optional[tuple]]:
    """Update the rows of ``wanted`` paths whose existence or size the probe saw change; their new fingerprints
    (None for a row now gone)."""
    written: dict[str, Optional[tuple]] = {}
    for e in entries:
        if not isinstance(e, dict) or e.get("path") not in wanted or not e.get("exists", True):
            continue
        hit = found.get(e["path"])
        if hit == {}:
            continue
        if hit is None:
            e = row(e)
            e["exists"], e["checked"] = False, now
            written[e["path"]] = None
        elif hit["size"] != e.get("size") or hit["dir"] != bool(e.get("dir")):
            e = row(e)
            e["size"], e["dir"], e["checked"] = hit["size"], hit["dir"], now
            written[e["path"]] = _fingerprint(e)
    return written


_PENDING: list[str] = []
_RUNNING: Optional[str] = None
_WORKER: Optional[threading.Thread] = None
_WORKER_LOCK = threading.Lock()
_IDLE = threading.Event()
_IDLE.set()


def _schedule_refresh(store, chats: list[str]) -> None:
    """Queue size checks for ``chats`` on the one background worker. A check runs ``du`` on the chat's machine and
    can take minutes on big build trees, so it never runs on a list request. A chat already queued or being
    checked is not queued again: the request is merged into that check."""
    global _WORKER
    with _WORKER_LOCK:
        for chat in chats:
            if chat not in _PENDING and chat != _RUNNING:
                _PENDING.append(chat)
        if not _PENDING or (_WORKER is not None and _WORKER.is_alive()):
            return
        _IDLE.clear()
        _WORKER = threading.Thread(target=_refresh_worker, args=(store,), name="leftovers-refresh", daemon=True)
        _WORKER.start()


def _refresh_worker(store) -> None:
    global _RUNNING, _WORKER
    while True:
        with _WORKER_LOCK:
            _RUNNING = None
            if not _PENDING:
                _WORKER = None
                _IDLE.set()
                return
            chat = _RUNNING = _PENDING.pop(0)
        try:
            _refresh(store, chat)
        except Exception:
            logger.warning("leftovers: size refresh of chat %s failed", chat, exc_info=True)


def wait_refreshed(timeout: float) -> bool:
    """Wait until no background size check is queued or running (tests, and the end-of-task card)."""
    return _IDLE.wait(timeout)


def _item(e: Mapping, chat: str, tip: str, title: str, names: Mapping, machine: str) -> dict:
    by = str(e.get("by") or "")
    decision = e.get("decision") if isinstance(e.get("decision"), Mapping) else None
    return {
        "chat": chat, "session_id": tip, "chat_title": title, "path": e["path"], "dir": bool(e.get("dir")),
        "size": int(e.get("size") or 0), "time": float(e.get("time") or 0), "by": by,
        "by_name": "" if by == chat else str(names.get(by) or ""), "tool": str(e.get("tool") or ""),
        "command": str(e.get("command") or "")[:300],
        "decision": {"action": "hand_over" if decision.get("handed_over") else decision.get("action"), "reason": decision.get("reason") or ""} if decision else None,
        "user": "keep" if e.get("user") == "keep" else None, "machine": machine,
    }


def _session_chat(db, session_id: str) -> str:
    """The store key of the chat a session belongs to: the root of its compression chain."""
    if db is None:
        return session_id
    try:
        chain = db.compression_lineage(session_id) or [session_id]
        return chain[0] if isinstance(chain[0], str) and chain[0] else session_id
    except Exception:
        return session_id


def _live(store, data: dict) -> list[dict]:
    """The chat's entries that still exist, rolled up: one inside another entry is covered by it."""
    live = [e for e in data["entries"] if isinstance(e, dict) and e.get("exists", True) and e.get("path")]
    rollup = getattr(store, "uncovered_entries", None)
    if rollup is not None:
        return rollup(live)
    covered = getattr(store, "_covered", None)
    return [e for e in live if not (covered and covered(e, {"entries": live}))]


def list_items(session_id: str = "", refresh: bool = True) -> dict:
    store = _store()
    if store is None:
        return {"items": [], "total_size": 0}
    db = _db()
    chats = [_session_chat(db, session_id)] if session_id else store.chats()
    listing = getattr(store, "load_listing", None)
    names = {}

    def candidates():
        for chat in chats:
            data = listing(chat) if listing else store.load(chat)
            live = data["entries"] if listing else _live(store, data)
            if live:
                names[chat] = data.get("names") or {}
                for entry in live:
                    yield chat, entry

    selected = heapq.nsmallest(MAX_ITEMS, candidates(), key=lambda pair: (-int(pair[1].get("size") or 0), pair[1]["path"]))
    visible = list(dict.fromkeys(chat for chat, _ in selected))
    facts = _chats_facts(db, visible)
    machines = {}
    for chat in visible:
        try:
            machines[chat] = _Machine(chat).name
        except Refused:
            machines[chat] = ""
    items = [_item(entry, chat, *facts[chat], names[chat], machines[chat]) for chat, entry in selected]
    if refresh and names:
        _schedule_refresh(store, list(names))
    return {"items": items, "total_size": sum(it["size"] for it in items)}


def _entry(store, chat: str, path: str, allow_gone: bool = False) -> dict:
    if not isinstance(chat, str) or not chat or not isinstance(path, str) or not path:
        raise Refused(400, "bad_request", "chat and path are required")
    for e in store.load(chat)["entries"]:
        if e.get("path") == path and (allow_gone or e.get("exists", True)):
            return e
    raise Refused(404, "unknown_path", f"{path} is not a path this chat's agents created")


def delete(chat: str, path: str) -> dict:
    store = _store()
    if store is None:
        raise Refused(404, "unknown_path", "this Hermes keeps no record of created paths")
    entry = _entry(store, chat, path, allow_gone=True)
    if entry.get("exists", True) is False:
        # Already settled as gone (an agent removed it, or an earlier delete): nothing to remove, nothing to refuse.
        return {"deleted": True}
    machine = _Machine(chat)
    if path.startswith(VOLUME_PREFIX):
        name = path[len(VOLUME_PREFIX):]
        code, _ = machine.run(_VOLUME_SCRIPT, [name], DELETE_TIMEOUT_S)
        if code != 0:
            raise Refused(422, "delete_refused", f"docker could not remove the volume {name}")
    else:
        clean = posixpath.normpath(path)
        why = machine.refusal(clean)
        if why or clean != path or machine.dir and (clean == machine.dir or machine.dir.startswith(clean + "/")):
            raise Refused(422, "delete_refused", why or f"{path} holds the chat's own folder")
        if not machine.remove(clean):
            code, _ = machine.run(_DELETE_SCRIPT, [clean], DELETE_TIMEOUT_S)
            if code != 0:
                raise Refused(422, "delete_refused", f"{machine.name} could not delete {path} (exit {code})")
    store.user_mark(chat, [path], deleted=True)
    return {"deleted": True}


def keep(chat: str, paths: Any) -> dict:
    store = _store()
    if store is None or not isinstance(paths, list) or not all(isinstance(p, str) for p in paths):
        raise Refused(400, "bad_request", "chat and paths are required")
    return {"kept": store.user_mark(chat, paths, kept=True)}



def tidy(chat: str) -> dict:
    """What the hub's "Tidy up" button submits to the chat as an injected message of ``kind``: ``{"kind", "text"}``,
    the text of a short turn in which the chat's agent only reviews its leftovers with the ``leftovers`` tool and
    reports what it deleted and kept (Talaria Hermes patch 0210). The hub sends it as an injected kind, so it
    never shows as the user's message. Nothing is deleted here."""
    store = _store()
    if store is None or not hasattr(store, "review_request"):
        raise Refused(404, "unknown_path", "this Hermes cannot review leftovers (needs Talaria Hermes patch 0210)")
    if not isinstance(chat, str) or not chat:
        raise Refused(400, "bad_request", "chat is required")
    _refresh(store, chat, _live(store, store.load(chat)))
    req = store.review_request(chat)
    if req is None:
        raise Refused(404, "nothing_to_review", "this chat has no leftovers")
    return {"chat": chat, "session_id": _chat_facts(_db(), chat)[0], **req}
