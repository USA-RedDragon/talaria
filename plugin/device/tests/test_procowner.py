"""Who started a command, and which chat a process belongs to (docs/protocol.md section 4.13). Run inside the
Hermes runtime with scripts/test-plugin.sh."""
from __future__ import annotations

import json
import sys
import threading
import unittest
from pathlib import Path
from unittest import mock

sys.path.insert(0, str(Path(__file__).resolve().parent))
from test_core import Base, FakeDevice, core  # noqa: E402

files = core._load_sibling("hermes_device_files", "files.py")

OWNER = {"chat": "chat-1", "by": "sa-0-x", "session": "sess-1"}


class OwnerDevice(FakeDevice):
    """Answers proc_owner from a table; remembers the exec requests."""

    capability = True
    table: dict = {}

    def make_conn(self, device_id, name, tmp, home):
        conn = super().make_conn(device_id, name, tmp, home)
        if self.capability:
            conn.capabilities = frozenset({core.CAPABILITY_PROC_OWNER})
        return conn

    async def _recv(self, text):
        msg = json.loads(text)
        if msg["type"] == "proc_owner":
            self.asked = msg
            rows = [{"pid": p, **self.table.get(p, {})} for p in msg["pids"]]
            threading.Thread(target=lambda: self._reply(
                {"type": "proc_owner_result", "id": msg["id"], "ok": True, "procs": rows}), daemon=True).start()
            return
        await super()._recv(text)


class ProcOwnerTests(Base):
    def setUp(self):
        super().setUp()
        self.device = OwnerDevice(self.hub, str(self.root), str(self.devtmp), str(self.home))
        self.addCleanup(self.device.close)
        self.bind()

    def test_a_command_carries_who_started_it(self):
        env = self.env()
        with mock.patch.object(core, "exec_owner", lambda: dict(OWNER)):
            env.execute("true", cwd=str(self.root))
        self.assertIn(OWNER, [m.get("owner") for m in self.device.execs])

    def test_a_command_with_no_agent_to_name_carries_no_owner(self):
        env = self.env()
        with mock.patch.object(core, "exec_owner", lambda: None):
            env.execute("true", cwd=str(self.root))
        self.assertNotIn("owner", self.device.execs[-1])

    def test_process_owners_reads_the_devices_records(self):
        self.device.table = {7: {"unit": "talaria-cmd-ab.scope", **OWNER}, 8: {}}
        got = self.env().process_owners([7, 8])
        self.assertEqual(got, {7: ("talaria-cmd-ab.scope", "chat-1", "sa-0-x", "sess-1"), 8: ("", "", "", "")})
        self.assertEqual(self.device.asked["pids"], [7, 8])

    def test_a_device_without_the_capability_answers_nothing(self):
        self.device.conn.capabilities = frozenset()
        self.assertIsNone(self.env().process_owners([7]))


if __name__ == "__main__":
    unittest.main()
