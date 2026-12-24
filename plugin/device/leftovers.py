"""Files and folders the agents of each chat created that still exist (docs/protocol.md section 9.4), for the
hub's Leftovers list and the end-of-task card. The record is Hermes's (Talaria Hermes patch 0201,
``tools/created_paths.py``); the user deletes or keeps entries here. Only a path on a chat's record can be deleted,
and only on the machine that chat runs on. Nothing is deleted without the user's request."""
from __future__ import annotations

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
VOLUME_PREFIX = "docker-volume:"
_REFRESHED: dict[str, float] = {}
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
    """:func:`_chat_facts` of every chat in ``chats``, the titles of all of them in one read."""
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


def _refresh(store, chat: str, entries: list[dict]) -> None:
    """Re-check a chat's existing entries on its machine, at most once a minute; an offline machine keeps them."""
    now = time.time()
    with _REFRESH_LOCK:
        if now - _REFRESHED.get(chat, 0) < REFRESH_EVERY_S:
            return
        _REFRESHED[chat] = now
    try:
        machine = _Machine(chat)
    except Refused:
        return
    paths = [e["path"] for e in entries if not e["path"].startswith(VOLUME_PREFIX)]
    found = _stat(machine, paths)
    if found is None:
        return
    wanted = set(paths)
    editing = getattr(store, "_editing", None)
    if editing is None:
        with store._LOCK:
            data = store.load(chat)
            if _apply_found(data["entries"], wanted, found, now, lambda e: e):
                store._save(chat, data)
        return
    with editing(chat) as edit:
        _apply_found(list(store._all_entries(edit.data)), wanted, found, now, edit.row)


def _apply_found(entries: list, wanted: set, found: dict, now: float, row) -> bool:
    """Update the rows of ``wanted`` paths whose existence or size the probe saw change; True when any did."""
    changed = False
    for e in entries:
        if not isinstance(e, dict) or e.get("path") not in wanted or not e.get("exists", True):
            continue
        hit = found.get(e["path"])
        if hit == {}:
            continue
        if hit is None:
            e = row(e)
            e["exists"], e["checked"] = False, now
        elif hit["size"] != e.get("size") or hit["dir"] != bool(e.get("dir")):
            e = row(e)
            e["size"], e["dir"], e["checked"] = hit["size"], hit["dir"], now
        else:
            continue
        changed = True
    return changed


_PENDING: list[str] = []
_WORKER: Optional[threading.Thread] = None
_WORKER_LOCK = threading.Lock()
_IDLE = threading.Event()
_IDLE.set()


def _schedule_refresh(store, chats: list[str]) -> None:
    """Queue size checks for ``chats`` on the one background worker. A check runs ``du`` on the chat's machine and
    can take minutes on big build trees, so it never runs on a list request; queued chats are not queued twice."""
    global _WORKER
    with _WORKER_LOCK:
        for chat in chats:
            if chat not in _PENDING:
                _PENDING.append(chat)
        if not _PENDING or (_WORKER is not None and _WORKER.is_alive()):
            return
        _IDLE.clear()
        _WORKER = threading.Thread(target=_refresh_worker, args=(store,), name="leftovers-refresh", daemon=True)
        _WORKER.start()


def _refresh_worker(store) -> None:
    global _WORKER
    while True:
        with _WORKER_LOCK:
            if not _PENDING:
                _WORKER = None
                _IDLE.set()
                return
            chat = _PENDING.pop(0)
        try:
            live = _live(store, store.load(chat))
            if live:
                _refresh(store, chat, live)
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
    items: list[dict] = []
    stale: list[str] = []
    listing = getattr(store, "load_listing", None)
    found = []
    for chat in chats:
        data = listing(chat) if listing else store.load(chat)
        live = data["entries"] if listing else _live(store, data)
        if live:
            found.append((chat, data, live))
    facts = _chats_facts(db, [chat for chat, _, _ in found])
    for chat, data, live in found:
        if refresh:
            stale.append(chat)
        tip, title = facts[chat]
        machine = ""
        try:
            machine = _Machine(chat).name
        except Refused:
            machine = ""
        names = data.get("names") or {}
        items += [_item(e, chat, tip, title, names, machine) for e in live]
    if stale:
        _schedule_refresh(store, stale)
    items.sort(key=lambda it: (-it["size"], it["path"]))
    items = items[:MAX_ITEMS]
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
