"""file_remove (docs/protocol.md section 4.14): a delete that needs no command and no spool folder, so it works when
the device's disk is full. Run inside the Hermes runtime with scripts/test-plugin.sh."""
from __future__ import annotations

import json
import shutil
import sys
import threading
import unittest
from pathlib import Path
from unittest import mock

sys.path.insert(0, str(Path(__file__).resolve().parent))
from test_core import Base, FakeDevice, core  # noqa: E402

files = core._load_sibling("hermes_device_files", "files.py")


class RemoveDevice(FakeDevice):
    """Answers file_remove like the daemon, and refuses every command (a full disk starts none)."""

    capability = True
    refuse = ""
    full = False

    def make_conn(self, device_id, name, tmp, home):
        conn = super().make_conn(device_id, name, tmp, home)
        if self.capability:
            conn.capabilities = frozenset({core.CAPABILITY_FILE_REMOVE})
        return conn

    async def _recv(self, text):
        msg = json.loads(text)
        if msg["type"] == "file_remove":
            self.asked = msg
            if self.refuse:
                reply = {"type": "file_result", "id": msg["id"], "ok": False, "code": "refused", "error": self.refuse}
            else:
                shutil.rmtree(msg["path"], ignore_errors=True)
                reply = {"type": "file_result", "id": msg["id"], "ok": True, "result": {"existed": True}}
            threading.Thread(target=lambda: self._reply(reply), daemon=True).start()
            return
        if msg["type"] == "exec" and self.full:
            self.execs.append(msg)
            threading.Thread(target=lambda: self._reply(
                {"type": "exit", "id": msg["id"], "code": 126,
                 "error": "mkdir commands/x: no space left on device"}), daemon=True).start()
            return
        await super()._recv(text)


class FileRemoveTests(Base):
    def setUp(self):
        super().setUp()
        self.device = RemoveDevice(self.hub, str(self.root), str(self.devtmp), str(self.home))
        self.addCleanup(self.device.close)
        self.bind()
        self.device.execs.clear()
        self.device.full = True

    def test_a_remove_needs_no_command(self):
        victim = self.root / "build"
        (victim / "deep").mkdir(parents=True)
        self.assertTrue(core.remove_for_session(self.session, str(victim)))
        self.assertFalse(victim.exists())
        self.assertEqual(self.device.execs, [], "file_remove started a command")
        self.assertEqual(self.device.asked["path"], str(victim))

    def test_the_device_refusing_a_path_is_an_error_with_its_words(self):
        self.device.refuse = "the path is, or holds, the home folder"
        with self.assertRaises(core.BindError) as cm:
            core.remove_for_session(self.session, str(self.home))
        self.assertEqual(cm.exception.code, "delete_refused")
        self.assertIn("home folder", cm.exception.message)

    def test_a_device_without_the_capability_answers_none(self):
        self.device.conn.capabilities = frozenset()
        self.assertIsNone(core.remove_for_session(self.session, str(self.root / "x")))

    def test_leftovers_delete_prefers_file_remove(self):
        left = core._load_sibling("hermes_device_leftovers", "leftovers.py")
        victim = self.root / "made"
        victim.mkdir()
        machine = left._Machine(self.session)
        with mock.patch.object(core, "run_script", side_effect=AssertionError("ran a command")):
            self.assertTrue(machine.remove(str(victim)))
        self.assertFalse(victim.exists())


if __name__ == "__main__":
    unittest.main()
