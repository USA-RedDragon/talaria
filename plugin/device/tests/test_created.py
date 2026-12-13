"""What a device command created: the plugin no longer asks a device to watch folders and never hands a
device's inotify report of new paths ("created") to Hermes. That report holds whatever any process made while
the command ran (other chats' commands, the user's editor, builds), so it is no evidence that the command made
anything. A trace is: the talaria-fstrack helper saw the command's own processes create those paths, so a
well-formed "trace" reaches Hermes as the result's "trace" and "created_paths" items with source "trace"
(tools/created_paths.py). Run inside the Hermes runtime with scripts/test-plugin.sh."""
from __future__ import annotations

import os
import sys
import tempfile
import unittest
from pathlib import Path
from unittest import mock

sys.path.insert(0, str(Path(__file__).resolve().parent))
from test_core import Base, Store, core  # noqa: E402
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

    def test_a_trace_is_kept(self):
        self.attach(set())
        proc, _ = self.run_cmd({"created": [{"path": "/home/alice/.cache/other-chat", "dir": True}], "trace": {
            "mode": "lsm", "more": 2, "lost": 0, "created": [
                {"path": "/home/alice/src/out", "dir": True, "size": 40, "uid": 1000, "sudo": False},
                {"path": "/opt/thing", "dir": True, "size": 4, "uid": 0, "sudo": True},
            ]}})
        self.assertEqual(proc.created, [])
        self.assertEqual(proc.trace, {"mode": "lsm", "more": 2, "lost": 0, "incomplete": False, "vanished": [], "created": [
            {"path": "/home/alice/src/out", "dir": True, "size": 40, "uid": 1000, "sudo": False},
            {"path": "/opt/thing", "dir": True, "size": 4, "uid": 0, "sudo": True}]})

    def test_no_trace_field(self):
        self.attach(set())
        proc, _ = self.run_cmd({})
        self.assertIsNone(proc.trace)

    def test_a_malformed_trace_is_dropped(self):
        for bad in ("lsm", [], {"mode": "inotify", "created": []}, {"mode": "lsm"},
                    {"mode": "lsm", "created": {"path": "/x"}}):
            self.assertIsNone(core.parse_trace(bad), bad)

    def test_trace_entries_are_checked(self):
        got = core.parse_trace({"mode": "fentry", "more": -1, "lost": True, "created": [
            {"path": "relative/x"}, {"path": "/a\nb"}, {"path": "/a\x00b"}, "x", {"path": 7},
            {"path": "/ok", "dir": "yes", "size": "4", "uid": "0", "sudo": 1},
        ]})
        self.assertEqual(got, {"mode": "fentry", "more": 0, "lost": 0, "incomplete": False, "vanished": [], "created": [
            {"path": "/ok", "dir": False, "size": 0, "uid": -1, "sudo": False}]})

    def test_vanished_paths_are_kept_and_checked(self):
        got = core.parse_trace({"mode": "lsm", "created": [], "vanished": [
            {"path": "/home/alice/.cache/abb", "uid": 1000}, {"path": "relative"}, {"path": "/a\nb"}, "x",
            {"path": "/home/alice/.cache/o", "uid": "0"}]})
        self.assertEqual(got["vanished"], [{"path": "/home/alice/.cache/abb", "uid": 1000},
                                           {"path": "/home/alice/.cache/o", "uid": -1}])
        self.assertEqual(core.parse_trace({"mode": "lsm", "created": [], "vanished": "no"})["vanished"], [])

    def test_a_trace_is_capped(self):
        got = core.parse_trace({"mode": "lsm", "more": 3, "lost": 0,
                                "created": [{"path": f"/p/{i}"} for i in range(core.MAX_TRACED_PATHS + 5)]})
        self.assertEqual(len(got["created"]), core.MAX_TRACED_PATHS)
        self.assertEqual(got["more"], 8)


class TraceResultTests(Base):
    """The device shell's command result carries a trace the device sent, and nothing else of the exit."""

    def run_with(self, extra: dict) -> dict:
        reply = self.device._reply

        def with_extra(msg):
            reply({**msg, **extra} if msg.get("type") == "exit" else msg)

        self.device._reply = with_extra
        self.bind()
        env = core.DeviceRouterEnvironment(cwd=str(self.placeholder), timeout=30, task_id="t")
        return env.execute("echo hi")

    def test_the_result_carries_the_trace_with_source_trace(self):
        r = self.run_with({"trace": {"mode": "lsm", "more": 1, "lost": 2, "created": [
            {"path": f"{self.root}/out", "dir": True, "size": 40, "uid": 1000, "sudo": False}]}})
        self.assertEqual(r["returncode"], 0)
        self.assertEqual(r["trace"], {"mode": "lsm", "more": 1, "lost": 2, "incomplete": False})
        self.assertEqual(r["created_paths"], [{"path": f"{self.root}/out", "dir": True, "size": 40, "uid": 1000,
                                               "sudo": False, "source": "trace"}])

    def test_the_result_carries_the_paths_the_command_made_and_removed(self):
        r = self.run_with({"trace": {"mode": "lsm", "created": [], "vanished": [
            {"path": f"{self.root}/abb", "uid": 1000}]}})
        self.assertEqual(r["created_paths"], [])
        self.assertEqual(r["vanished_paths"], [{"path": f"{self.root}/abb", "uid": 1000, "source": "trace"}])

    def test_an_inotify_report_or_a_malformed_trace_adds_nothing(self):
        for extra in ({"created": [{"path": f"{self.root}/x", "dir": True}]}, {"trace": {"mode": "lsm"}}):
            r = self.run_with(extra)
            self.assertNotIn("trace", r)
            self.assertNotIn("created_paths", r)


if __name__ == "__main__":
    unittest.main()


class LateRecorderContextTests(unittest.TestCase):
    """The recorder runs on a thread of its own, after the exit, but asks the device things (the home folder) as
    the chat that started the job: it must run in the context of the start."""

    def test_the_recorder_runs_in_the_context_of_the_start(self):
        import contextvars
        import threading
        try:
            from tools import created_paths
        except ImportError:
            self.skipTest("this Hermes has no created-paths ledger")
        var: contextvars.ContextVar = contextvars.ContextVar("test_late_chat", default="none")
        seen: list = []
        done = threading.Event()

        def traced(result, probe):
            seen.append(var.get())
            done.set()
            return []
        token = var.set("the-chat")
        try:
            record = core.late_recorder(object(), object(), "make", "/home/alice", None)
        finally:
            var.reset(token)
        with mock.patch.object(created_paths, "traced_items", traced), \
                mock.patch.object(created_paths, "CommandProbe", lambda *a, **k: object()), \
                mock.patch.object(created_paths, "env_run", lambda *a, **k: None):
            threading.Thread(target=record, args=({"created": []},)).start()
            self.assertTrue(done.wait(5))
        self.assertEqual(seen, ["the-chat"])

    def test_two_traces_at_once_are_both_recorded(self):
        import contextvars
        import threading
        try:
            from tools import created_paths
        except ImportError:
            self.skipTest("this Hermes has no created-paths ledger")
        var: contextvars.ContextVar = contextvars.ContextVar("test_late_chat_two", default="none")
        seen: list = []
        both_in = threading.Barrier(2, timeout=5)

        def traced(result, probe):
            both_in.wait()  # inside the start's context in both threads at the same time
            seen.append(var.get())
            return []
        token = var.set("the-chat")
        try:
            record = core.late_recorder(object(), object(), "make", "/home/alice", None)
        finally:
            var.reset(token)
        errors: list = []

        def run():
            try:
                record({"created": []})
            except Exception as exc:
                errors.append(exc)
        with mock.patch.object(created_paths, "traced_items", traced), \
                mock.patch.object(created_paths, "CommandProbe", lambda *a, **k: object()), \
                mock.patch.object(created_paths, "env_run", lambda *a, **k: None):
            threads = [threading.Thread(target=run) for _ in range(2)]
            for t in threads:
                t.start()
            for t in threads:
                t.join(10)
        self.assertEqual(errors, [])
        self.assertEqual(seen, ["the-chat", "the-chat"])


class LateTraceTests(CreatedTests):
    """A background job outlives the command that started it. The device keeps its watch and sends the trace after
    the exit, in a ``trace`` message; the recorder the starter left gets it."""

    def start(self, got):
        proc = self.hub.start("d_pc", cmd="make", cwd="/home/alice/src", login=False, timeout=60, stdin=None,
                              late=got.append)
        return proc, self.dev.execs()[-1]

    TRACE = {"mode": "lsm", "created": [{"path": "/home/alice/.cache/job-out", "dir": True, "size": 4, "uid": 1000}]}

    def wait_for(self, got):
        import time
        deadline = time.monotonic() + 5
        while not got and time.monotonic() < deadline:
            time.sleep(0.01)

    def test_the_exec_asks_for_a_late_trace_and_the_trace_after_the_exit_reaches_the_recorder(self):
        self.attach({core.CAPABILITY_LATE_TRACE})
        got: list = []
        proc, sent = self.start(got)
        self.assertIs(sent.get("late_trace"), True)
        self.hub.on_message(self.dev.conn, {"type": "exit", "id": sent["id"], "code": 0})
        self.assertEqual(proc.wait(5), 0)
        self.assertEqual(got, [])
        self.hub.on_message(self.dev.conn, {"type": "trace", "id": sent["id"], "trace": self.TRACE})
        self.wait_for(got)
        self.assertEqual([t["created"][0]["path"] for t in got], ["/home/alice/.cache/job-out"])
        # Once only.
        self.hub.on_message(self.dev.conn, {"type": "trace", "id": sent["id"], "trace": self.TRACE})
        self.assertEqual(len(got), 1)

    def test_a_trace_in_the_exit_reaches_the_recorder_once_and_a_later_one_is_ignored(self):
        # A job that ended before its start command did: no survivors, so the device puts the trace in the exit.
        self.attach({core.CAPABILITY_LATE_TRACE})
        got: list = []
        proc, sent = self.start(got)
        self.hub.on_message(self.dev.conn, {"type": "exit", "id": sent["id"], "code": 0, "trace": self.TRACE})
        self.assertEqual(proc.wait(5), 0)
        self.wait_for(got)
        self.assertEqual([t["created"][0]["path"] for t in got], ["/home/alice/.cache/job-out"])
        self.hub.on_message(self.dev.conn, {"type": "trace", "id": sent["id"], "trace": self.TRACE})
        self.assertEqual(len(got), 1)

    def test_a_device_without_the_capability_gets_no_flag_and_no_late_trace_is_taken(self):
        self.attach(set())
        got: list = []
        proc, sent = self.start(got)
        self.assertNotIn("late_trace", sent)
        self.hub.on_message(self.dev.conn, {"type": "exit", "id": sent["id"], "code": 0})
        self.hub.on_message(self.dev.conn, {"type": "trace", "id": sent["id"], "trace": self.TRACE})
        self.assertEqual(got, [])

    def test_a_foreground_command_has_no_recorder_and_no_flag(self):
        self.attach({core.CAPABILITY_LATE_TRACE})
        proc = self.hub.start("d_pc", cmd="make", cwd="/home/alice/src", login=False, timeout=60, stdin=None)
        self.assertNotIn("late_trace", self.dev.execs()[-1])
