import tempfile
import threading
import time
import unittest
from pathlib import Path
from types import SimpleNamespace
from unittest import mock

import tools
from test_core import Store, core
from test_resume import Recorder


TRACE_CAPS = frozenset({"late_trace", "late_trace_ack"})
TRACE = {"mode": "lsm", "created": [{"path": "/home/alice/.cache/job-out", "dir": True, "size": 4, "uid": 1000}]}


class DurableTraceTests(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.state = Path(tmp.name) / "bindings.json"
        self.agent = SimpleNamespace(session_id="starter", _subagent_id="sa-child", _parent_subagent_id="sa-parent")
        self.recorded = mock.Mock()
        cp = SimpleNamespace(
            chat_key=lambda a: a.session_id,
            creator_id=lambda a: a._subagent_id,
            task_name=lambda a: "builder",
            CommandProbe=lambda command, cwd, run, bound: SimpleNamespace(command=command, cwd=cwd, run=run, bound=bound),
            traced_items=lambda result, probe: result["created_paths"],
            record=self.recorded,
        )
        patch = mock.patch.object(tools, "created_paths", cp, create=True)
        self.addCleanup(patch.stop)
        patch.start()

    def device(self, device_id="d_pc"):
        dev = Recorder(3, device_id)
        self.addCleanup(dev.stop)
        dev.conn.capabilities = TRACE_CAPS
        return dev

    def wait_for(self, predicate):
        deadline = time.monotonic() + 5
        event = threading.Event()
        while not predicate() and time.monotonic() < deadline:
            event.wait(0.01)
        self.assertTrue(predicate())

    def hub(self):
        return core.Hub(self.state, parent_lookup=Store().lookup)

    def start(self, hub):
        route = core.late_recorder(self.agent, object(), "make", "/home/alice/src", "/home/alice/src")
        return hub.start("d_pc", cmd="make", cwd="/home/alice/src", login=False, timeout=60, stdin=None, late=route)

    def test_late_trace_route_and_receipt_survive_gateway_restart_and_callback_limit(self):
        first, second, wrong = self.device(), self.device(), self.device("d_wrong")
        hub = self.hub()
        hub.attach(first.conn)
        for _ in range(257):
            proc = self.start(hub)
            hub.on_message(first.conn, {"type": "exit", "id": proc.request_id, "code": 0})
            self.assertEqual(proc.wait(1), 0)
            proc.stdout.close()
        rid = first.execs()[0]["id"]
        message = {"type": "trace", "id": rid, "ack": True, "trace": TRACE}
        ack = {"type": "trace_ack", "id": rid}

        fresh = self.hub()
        fresh.attach(wrong.conn)
        fresh.attach(second.conn)
        fresh.on_message(wrong.conn, message)
        fresh.on_message(second.conn, message)
        self.wait_for(lambda: ack in second.sent)
        self.assertNotIn(ack, wrong.sent)
        self.assertEqual(self.recorded.call_count, 1)
        args, kwargs = self.recorded.call_args
        self.assertEqual((args[0].session_id, args[0]._subagent_id, args[0]._parent_subagent_id),
                         ("starter", "sa-child", "sa-parent"))
        self.assertEqual(args[1][0]["path"], TRACE["created"][0]["path"])
        self.assertEqual(kwargs, {"source": "trace"})
        self.assertIs(first.execs()[0]["late_trace_durable"], True)

        restarted = self.hub()
        restarted.attach(second.conn)
        restarted.on_message(second.conn, message)
        self.wait_for(lambda: second.sent.count(ack) == 2)
        self.assertEqual(self.recorded.call_count, 1)

    def test_failed_late_trace_record_is_retried_before_ack(self):
        dev = self.device()
        self.recorded.side_effect = [OSError("ledger not writable"), None]
        hub = self.hub()
        hub.attach(dev.conn)
        proc = self.start(hub)
        self.addCleanup(proc.stdout.close)
        self.addCleanup(proc.finish, 0)
        rid = proc.request_id
        message = {"type": "trace", "id": rid, "ack": True, "trace": TRACE}
        ack = {"type": "trace_ack", "id": rid}
        hub.on_message(dev.conn, message)
        self.wait_for(lambda: self.recorded.call_count == 1)
        self.assertNotIn(ack, dev.sent)

        changed = {**TRACE["created"][0], "path": "/home/alice/.cache/other"}
        duplicate = {**message, "trace": {**TRACE, "created": [changed]}}

        def delivered():
            if ack in dev.sent:
                return True
            hub.on_message(dev.conn, duplicate)
            return False

        self.wait_for(delivered)
        self.assertEqual(self.recorded.call_count, 2)
        self.assertEqual(self.recorded.call_args.args[1][0]["path"], TRACE["created"][0]["path"])
