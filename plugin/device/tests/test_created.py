"""What a device command created: the plugin no longer asks a device to watch folders and never hands a
device's report of new paths to Hermes. A device's inotify report holds whatever any process made while the
command ran (other chats' commands, the user's editor, builds), so it is no evidence that the command made
anything; Hermes records only what its file tools and the command's own words prove (tools/created_paths.py).
Run inside the Hermes runtime with scripts/test-plugin.sh."""
from __future__ import annotations

import os
import sys
import tempfile
import unittest
from pathlib import Path
from unittest import mock

sys.path.insert(0, str(Path(__file__).resolve().parent))
from test_core import Store, core  # noqa: E402
from test_resume import Recorder  # noqa: E402


class CreatedTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory(dir=os.environ.get("TMPDIR"))
        self.addCleanup(self.tmp.cleanup)
        self.hub = core.Hub(Path(self.tmp.name) / "bindings.json", parent_lookup=Store().lookup)
        for p in (mock.patch.object(core, "settings", lambda: {"backend_id": "alice"}),
                  mock.patch.object(core, "hub", lambda: self.hub)):
            p.start()
            self.addCleanup(p.stop)
        self.dev = Recorder(3)
        self.addCleanup(self.dev.stop)

    def attach(self, capabilities):
        self.dev.conn.capabilities = frozenset(capabilities)
        self.hub.attach(self.dev.conn)

    def run_cmd(self, exit_msg: dict, track=None):
        proc = self.hub.start("d_pc", cmd="make", cwd="/home/alice/src", login=False, timeout=60, stdin=None,
                              track=track)
        sent = self.dev.execs()[-1]
        self.hub.on_message(self.dev.conn, {"type": "exit", "id": sent["id"], "code": 0, **exit_msg})
        self.assertEqual(proc.wait(5), 0)
        return proc, sent

    def test_no_track_even_to_a_device_that_records(self):
        self.attach({core.CAPABILITY_CREATED})
        _, sent = self.run_cmd({}, track=["/home/alice/src"])
        self.assertNotIn("track", sent)

    def test_older_device_gets_no_track(self):
        self.attach(set())
        _, sent = self.run_cmd({}, track=["/home/alice/src"])
        self.assertNotIn("track", sent)

    def test_a_device_report_of_new_paths_is_dropped(self):
        """An older daemon still reports what appeared while the command ran; none of it is kept, shared or not."""
        self.attach({core.CAPABILITY_CREATED})
        proc, _ = self.run_cmd({"created": [
            {"path": "/home/alice/.cache/other-chat", "dir": True, "size": 4},
            {"path": "/home/alice/src/out.txt", "size": 2, "shared": True},
        ], "created_more": 7})
        self.assertEqual(proc.created, [])

    def test_no_created_field(self):
        self.attach({core.CAPABILITY_CREATED})
        proc, _ = self.run_cmd({})
        self.assertEqual(proc.created, [])

    def test_the_command_result_never_carries_created_paths(self):
        src = (Path(core.__file__)).read_text(encoding="utf-8")
        self.assertNotIn('"created_paths":', src)


if __name__ == "__main__":
    unittest.main()
