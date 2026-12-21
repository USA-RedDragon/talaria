from __future__ import annotations

from contextlib import closing, contextmanager
import json
import os
from pathlib import Path
import sqlite3
import time
from types import SimpleNamespace


ROUTE_LIMIT = 8192
ROUTE_BYTES = 16 * 1024
DB_PAGES = 16384
ROUTE_TTL = 30 * 24 * 60 * 60
RECEIPT_TTL = 8 * 24 * 60 * 60


class LateTraceStore:
    def __init__(self, path: Path):
        self.path = path

    @contextmanager
    def _db(self):
        self.path.parent.mkdir(mode=0o700, parents=True, exist_ok=True)
        fd = os.open(self.path, os.O_CREAT | os.O_WRONLY, 0o600)
        os.close(fd)
        with closing(sqlite3.connect(self.path, timeout=5)) as db, db:
            db.execute(f"PRAGMA max_page_count = {DB_PAGES}")
            db.execute("PRAGMA secure_delete = ON")
            db.execute("""CREATE TABLE IF NOT EXISTS late_trace (
                       device TEXT NOT NULL, id TEXT NOT NULL, expires REAL NOT NULL,
                       route TEXT, report TEXT, PRIMARY KEY (device, id)) WITHOUT ROWID""")
            yield db

    def register(self, device: str, rid: str, route: dict) -> bool:
        data = json.dumps(route, separators=(",", ":"))
        if len(data) > ROUTE_BYTES:
            return False
        now = time.time()
        with self._db() as db:
            db.execute("BEGIN IMMEDIATE")
            db.execute("DELETE FROM late_trace WHERE expires <= ?", (now,))
            if db.execute("SELECT COUNT(*) FROM late_trace").fetchone()[0] >= ROUTE_LIMIT:
                return False
            db.execute("INSERT INTO late_trace VALUES (?, ?, ?, ?, NULL)", (device, rid, now + ROUTE_TTL, data))
        return True

    def _accept(self, device: str, rid: str, trace: dict, now: float) -> bool:
        with self._db() as db:
            db.execute("BEGIN IMMEDIATE")
            row = db.execute("SELECT report IS NULL FROM late_trace WHERE device = ? AND id = ? AND expires > ?",
                             (device, rid, now)).fetchone()
            if row is None:
                return False
            if row[0]:
                data = json.dumps(trace, separators=(",", ":"))
                db.execute("UPDATE late_trace SET report = ?, expires = ? WHERE device = ? AND id = ?",
                           (data, now + RECEIPT_TTL, device, rid))
        return True

    def record(self, device: str, rid: str, trace: dict) -> bool:
        now = time.time()
        if not self._accept(device, rid, trace, now):
            return False
        with self._db() as db:
            db.execute("BEGIN IMMEDIATE")
            row = db.execute("SELECT route, report FROM late_trace WHERE device = ? AND id = ? AND expires > ?",
                             (device, rid, now)).fetchone()
            if row is None:
                return False
            route, report = row
            if route is not None:
                stored = json.loads(report)
                _record_paths(json.loads(route), stored)
                receipt = json.dumps({key: stored[key] for key in ("mode", "lost", "more", "incomplete")})
                db.execute("UPDATE late_trace SET route = NULL, report = ?, expires = ? WHERE device = ? AND id = ?",
                           (receipt, now + RECEIPT_TTL, device, rid))
        return True


def _record_paths(route: dict, trace: dict) -> None:
    from tools import created_paths

    agent = SimpleNamespace(session_id=route["chat"], _subagent_id=route["by"],
                            _parent_subagent_id=route["parent"], _delegate_goal=route["task"])
    command = route["command"]
    probe = created_paths.CommandProbe(command, route["cwd"], lambda _: (1, ""), route["bound"])
    probe.home = route["home"]
    result = {"created_paths": [{**c, "source": "trace"} for c in trace["created"]],
              "vanished_paths": [{**v, "source": "trace"} for v in trace["vanished"]]}
    found = created_paths.traced_items(result, probe)
    vanished_items = getattr(created_paths, "vanished_items", None)
    if vanished_items is not None:
        found.extend(vanished_items(result, probe))
    if found:
        created_paths.record(agent, found, "terminal", command, source="trace")
