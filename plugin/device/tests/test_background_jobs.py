"""Hermes background jobs on a device (``terminal(background=true)``) across a gateway restart.

The job runs on the device, writing a log, a pid file and an exit file. Hermes polls those files
through the device backend, hands the job to the next gateway on a graceful restart, and the next
gateway reads on from the saved offset. The device refuses any folder outside its roots, so every
probe must run in a folder the device allows. Run inside the Hermes runtime with
scripts/test-plugin.sh."""
from __future__ import annotations

import json
import sys
import time
import unittest
from pathlib import Path
from unittest import mock

sys.path.insert(0, str(Path(__file__).resolve().parent))
from test_core import Base, core  # noqa: E402

handoff = core._load_sibling("hermes_device_handoff", "handoff.py")


def wait_until(predicate, timeout=15.0):
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        if predicate():
            return True
        time.sleep(0.02)
    return False


class BackgroundJobRestartTests(Base):
    def setUp(self):
        try:
            from tools import process_registry as pr
            from tools import process_registry_restart_handoff as restart
        except ImportError:
            self.skipTest("this Hermes does not hand background jobs to the next gateway")
        super().setUp()
        self.pr, self.restart = pr, restart
        self.checkpoint = self.base / "processes.json"
        # A simulated gateway shutdown must not leave the test process refusing new legs.
        for p in (mock.patch.object(handoff, "handing_off", False),
                  mock.patch.object(handoff, "_handed", []),
                  mock.patch.object(handoff, "_loaded", {}),
                  mock.patch.object(pr, "_checkpoint_path", lambda: self.checkpoint),
                  mock.patch.object(pr, "ENV_POLL_INTERVAL_SECONDS", 0.05),
                  mock.patch.object(restart, "configured_handoff_backends", lambda: ["device"])):
            p.start()
            self.addCleanup(p.stop)
        self.bind()
        self.env_ = self.env()
        self.addCleanup(self.env_.cleanup)

    def registry(self):
        registry = self.pr.ProcessRegistry()
        registry.register_reattach_provider(core.PLUGIN_ID, handoff)
        return registry

    def spawn(self, registry, command):
        session = registry.spawn_via_env(self.env_, command, task_id="t1", session_key="agent:main:webapp:dm:1",
                                         backend="device")
        session.notify_on_complete = True
        session.parent_session_id = self.session
        registry._write_checkpoint()
        return session

    @staticmethod
    def completions(registry):
        events = []
        while not registry.completion_queue.empty():
            event = registry.completion_queue.get_nowait()
            if event.get("type") == "completion":
                events.append(event)
        return events

    def next_gateway(self):
        new = self.registry()
        with mock.patch.object(self.restart, "_environment_for", lambda backend, session: self.env_):
            self.assertEqual(new.recover_from_checkpoint(), 1)
        return new

    def test_only_the_launch_registers_the_jobs_late_trace(self):
        registry = self.registry()
        self.env_.execute("true")
        self.device.conn.capabilities = frozenset({"late_trace", "late_trace_ack"})
        late = core.LateRecorder(lambda trace: None, lambda home: {"chat": self.session})
        launch = core._make_spawn_via_env(self.pr.ProcessRegistry.spawn_via_env)
        with mock.patch.object(core, "_current_late_recorder", return_value=late):
            session = launch(registry, self.env_, "sleep 0.6; exit 7", backend="device")
        self.assertTrue(session._completion_event.wait(10))
        self.assertEqual(session.exit_code, 7)
        probes = [m for m in self.device.execs if "kill -0" in m["cmd"]]
        self.assertTrue(probes)
        self.assertFalse(any(m.get("late_trace") for m in probes))
        (job,) = [m for m in self.device.execs if m.get("late_trace_durable")]
        self.assertIn("nohup bash", job["cmd"])

    def enable_watch(self):
        if sys.platform != "linux" or not hasattr(self.pr.ProcessRegistry, "_read_env_watch"):
            self.skipTest("requires Linux and a registry with process watches")
        self.device.conn.version = 3
        self.device.conn.capabilities = frozenset({"kernel_input"})

    def test_a_stuck_watch_falls_back_without_relaunching_the_job(self):
        self.enable_watch()
        watcher = core.job_watch
        with mock.patch.object(watcher, "COMMAND", "exec sleep 20"), \
                mock.patch.object(watcher, "START_TIMEOUT", 0.25):
            session = self.spawn(self.registry(), "echo x >> runs; printf tail; exit 7")
            self.assertTrue(session._completion_event.wait(3))
        self.assertEqual((session.output_buffer, session.exit_code), ("tail", 7))
        self.assertEqual((self.root / "runs").read_text(), "x\n")
        (stream,) = [m for m in self.device.execs if m.get("kernel_input")]
        self.assertIn(stream["id"], self.device.kills)
        self.assertTrue(any("kill -0" in m["cmd"] for m in self.device.execs))

    def test_streams_a_live_log_and_exit_without_status_commands(self):
        self.enable_watch()
        gate = self.root / "gate"
        gate.touch()
        registry = self.registry()
        session = self.spawn(registry, "printf 'one\\n'; while test -f gate; do sleep .05; done; printf 'hé'; exit 4")
        try:
            self.assertTrue(wait_until(lambda: session.output_buffer == "one\n", 4))
            self.assertFalse(session.exited)
        finally:
            gate.unlink()
        self.assertTrue(session._completion_event.wait(5))
        self.assertEqual((session.exit_code, session.output_buffer, session.env_offset), (4, "one\nhé", 7))
        self.assertFalse([m["id"] for m in self.device.execs if "kill -0" in m["cmd"]])
        self.assertEqual(sum(bool(m.get("kernel_input")) for m in self.device.execs), 1)

    def test_handoff_continues_at_the_last_complete_utf8_byte(self):
        self.enable_watch()
        old = self.registry()
        gate = self.root / "gate"
        gate.touch()
        session = self.spawn(old, r"printf 'first\303'; while test -f gate; do sleep .05; done; printf '\251end'; exit 9")
        try:
            self.assertTrue(wait_until(lambda: session.output_buffer == "first", 5))
            self.assertEqual(old.hand_off_for_restart(["device"]), 1)
            self.assertEqual(json.loads(self.checkpoint.read_text())[0]["reattach"]["offset"], 5)
            self.assertFalse(session._reader_thread.is_alive())
            self.assertEqual(len(self.device.kills), 1)
        finally:
            gate.unlink()
        new = self.next_gateway()
        resumed = new.get(session.id)
        self.assertTrue(resumed._completion_event.wait(10))
        self.assertEqual((resumed.output_buffer, resumed.env_offset, resumed.exit_code), ("firstéend", 10, 9))
        self.assertEqual(self.completions(old), [])
        self.assertEqual([e["output"] for e in self.completions(new)], ["firstéend"])
        self.assertFalse([m["id"] for m in self.device.execs if "kill -0" in m["cmd"]])

    def test_a_failed_reader_replays_only_the_uncommitted_tail(self):
        self.enable_watch()
        gate = self.root / "gate"
        gate.touch()
        session = self.spawn(self.registry(), "printf begin; while test -f gate; do sleep .05; done; printf end; exit 8")
        try:
            self.assertTrue(wait_until(lambda: session.output_buffer == "begin", 5))
            (stream,) = [m for m in self.device.execs if m.get("kernel_input")]
            self.device.procs[stream["id"]].kill()
            self.assertTrue(wait_until(lambda: any("kill -0" in m["cmd"] for m in self.device.execs), 5))
        finally:
            gate.unlink()
        self.assertTrue(session._completion_event.wait(5))
        self.assertEqual((session.output_buffer, session.env_offset, session.exit_code), ("beginend", 8, 8))
        self.assertEqual(sum("nohup bash" in m["cmd"] for m in self.device.execs), 1)

    def test_the_probes_are_not_refused_by_the_device(self):
        """Hermes probes from "/", which is outside the device's roots: no probe may be refused,
        or the job reads as unreachable and then as lost."""
        registry = self.registry()
        session = self.spawn(registry, "printf 'one\\n'; sleep 0.3; exit 4")
        self.assertTrue(wait_until(lambda: session.exited), session.output_buffer)
        self.assertEqual((session.exit_code, session.completion_reason), (4, "exited"))
        self.assertEqual(session.output_buffer, "one\n")
        self.assertFalse([m for m in self.device.execs if m["cwd"] == "/"])

    def test_a_running_job_is_reattached_and_reports_through_the_next_gateway(self):
        old = self.registry()
        session = self.spawn(old, "printf 'first\\n'; sleep 1.5; printf 'second\\n'; exit 3")
        self.assertTrue(wait_until(lambda: "first" in session.output_buffer))
        self.assertEqual(old.hand_off_for_restart(["device"]), 1)
        self.assertFalse(session.exited)
        entry = json.loads(self.checkpoint.read_text())[0]
        self.assertEqual((entry["session_id"], entry["reattach"]["kind"]), (session.id, "env"))

        new = self.next_gateway()
        resumed = new.get(session.id)
        self.assertTrue(resumed._completion_event.wait(15), resumed.output_buffer)
        (event,) = self.completions(new)
        self.assertEqual((event["session_id"], event["exit_code"]), (session.id, 3))
        self.assertEqual((event["output"].count("first"), event["output"].count("second")), (1, 1))
        self.assertNotEqual(event.get("completion_reason"), "lost")
        self.assertEqual(self.completions(old), [])

    def test_a_job_that_finished_during_the_restart_delivers_its_exit_and_output(self):
        old = self.registry()
        session = self.spawn(old, "printf 'before\\n'; sleep 1.5; printf 'while away\\n'; exit 5")
        self.assertTrue(wait_until(lambda: "before" in session.output_buffer))
        self.assertEqual(old.hand_off_for_restart(["device"]), 1)
        exit_file = Path(session.env_files[2])
        self.assertTrue(wait_until(exit_file.exists), "the job never finished on the device")

        new = self.next_gateway()
        resumed = new.get(session.id)
        self.assertTrue(resumed._completion_event.wait(15), resumed.output_buffer)
        (event,) = self.completions(new)
        self.assertEqual(event["exit_code"], 5)
        self.assertNotEqual(event.get("completion_reason"), "lost")
        self.assertEqual((event["output"].count("before"), event["output"].count("while away")), (1, 1))


if __name__ == "__main__":
    unittest.main()
