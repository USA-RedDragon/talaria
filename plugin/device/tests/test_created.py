"""What a device command created (docs/protocol.md section 4.4, CapabilityCreated): the plugin asks the device
to also watch the chat's bound folder and hands the paths the device reports to Hermes with the command's
result. Run inside the Hermes runtime with scripts/test-plugin.sh."""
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

    def test_track_is_sent_only_to_a_device_that_records(self):
        self.attach({core.CAPABILITY_CREATED})
        _, sent = self.run_cmd({}, track=["/home/alice/src", "relative"])
        self.assertEqual(sent["track"], ["/home/alice/src"])

    def test_older_device_gets_no_track(self):
        self.attach(set())
        _, sent = self.run_cmd({}, track=["/home/alice/src"])
        self.assertNotIn("track", sent)

    def test_exit_created_is_kept_on_the_process(self):
        self.attach({core.CAPABILITY_CREATED})
        proc, _ = self.run_cmd({"created": [
            {"path": "/home/alice/.cache/x", "dir": True, "size": 4},
            {"path": "/home/alice/src/out.txt", "size": 2, "shared": True},
            {"path": "relative/no", "size": 1},
            {"path": "/home/alice/bad-size", "size": -3},
            "junk",
        ], "created_more": 7})
        self.assertEqual(proc.created, [
            {"path": "/home/alice/.cache/x", "dir": True, "size": 4},
            {"path": "/home/alice/src/out.txt", "dir": False, "size": 2, "shared": True},
            {"path": "/home/alice/bad-size", "dir": False, "size": 0},
            {"more": 7},
        ])

    def test_no_created_field(self):
        self.attach({core.CAPABILITY_CREATED})
        proc, _ = self.run_cmd({})
        self.assertEqual(proc.created, [])


if __name__ == "__main__":
    unittest.main()
