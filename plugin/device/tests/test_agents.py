"""device-agents toolset tests: the request bus, the inbox for running agents, delivery into
subagents and the hub's routes. Run inside the Hermes runtime with scripts/test-plugin.sh."""
from __future__ import annotations

import json
import sys
import threading
import time
import types
import unittest
from pathlib import Path
from unittest import mock

from fastapi import FastAPI
from starlette.testclient import TestClient

sys.path.insert(0, str(Path(__file__).resolve().parent))
from test_core import core  # noqa: E402
from test_routes import plugin_api  # noqa: E402

agents = core._load_sibling("hermes_device_agents", "agents.py")


class Clock:
    def __init__(self):
        self.t = 1000.0

    def __call__(self):
        return self.t


def hub_answers(bus, reply, polls=1):
    """A hub that takes requests and answers each with reply(request)."""
    def run():
        for _ in range(polls):
            for req in bus.take(2.0):
                bus.answer(req["id"], reply(req))
    th = threading.Thread(target=run, daemon=True)
    th.start()
    return th


class BusTest(unittest.TestCase):
    def test_not_connected(self):
        bus = agents.Bus()
        with self.assertRaises(agents.HubUnavailable):
            bus.call("peers", {"session_id": "s1"}, {})

    def test_round_trip(self):
        bus = agents.Bus()
        bus.take(0)
        seen = []

        def reply(req):
            seen.append(req)
            return {"result": {"ok": req["args"]["x"]}}
        hub_answers(bus, reply)
        self.assertEqual(bus.call("send", {"session_id": "s1"}, {"x": 7}), {"ok": 7})
        self.assertEqual(seen[0]["op"], "send")
        self.assertEqual(seen[0]["caller"], {"session_id": "s1"})
        self.assertTrue(seen[0]["id"].startswith("ar_"))

    def test_refusal(self):
        bus = agents.Bus()
        bus.take(0)
        hub_answers(bus, lambda req: {"error": {"code": "rate_limited", "message": "slow down"}})
        with self.assertRaises(agents.HubRefused) as cm:
            bus.call("send", {"session_id": "s1"}, {})
        self.assertEqual(cm.exception.code, "rate_limited")

    def test_timeout_withdraws_request(self):
        bus = agents.Bus()
        bus.take(0)
        with self.assertRaises(agents.HubUnavailable):
            bus.call("peers", {"session_id": "s1"}, {}, timeout=0.05)
        self.assertEqual(bus.take(0), [])
        self.assertFalse(bus.answer("ar_nope", {"result": 1}))

    def test_session_quota_and_notices(self):
        bus = agents.Bus()
        bus.take(0)
        threads = [threading.Thread(target=lambda: self.assertRaises(
            agents.HubUnavailable, bus.call, "peers", {"session_id": "s1"}, {}, 0.3)) for _ in range(agents.MAX_PER_SESSION)]
        for th in threads:
            th.start()
        deadline = time.monotonic() + 2
        while len(bus._queue) < agents.MAX_PER_SESSION and time.monotonic() < deadline:
            time.sleep(0.01)
        with self.assertRaises(agents.HubUnavailable):
            bus.call("peers", {"session_id": "s1"}, {}, 0.1)
        for _ in range(agents.MAX_QUEUE):
            bus.notify("undelivered", {"session_id": "s1"}, {"message_id": "am_1", "session_id": "s1"})
        for th in threads:
            th.join(2)
        self.assertEqual(sum(1 for r in bus.take(0) if r["op"] == "undelivered"), agents.MAX_TAKE)

    def test_stale_hub(self):
        clock = Clock()
        bus = agents.Bus(now=clock)
        bus.take(0)
        self.assertTrue(bus.connected())
        clock.t += agents.HUB_STALE_S + 1
        self.assertFalse(bus.connected())


class InboxTest(unittest.TestCase):
    def setUp(self):
        self.clock = Clock()
        self.bus = agents.Bus(now=self.clock)
        self.inbox = agents.Inbox(self.bus, now=self.clock)

    def test_tool_result_carries_messages_once(self):
        self.inbox.turn_started("s1")
        self.assertEqual(self.inbox.put("s1", "am_1", "[Agent message am_1 from x]\nhi"), "queued")
        with mock.patch.object(agents, "INBOX", self.inbox):
            out = agents.transform_tool_result("terminal", '{"output": "ok"}', session_id="s1")
            self.assertEqual(out, '{"output": "ok"}\n\n[Agent message am_1 from x]\nhi')
            self.assertIsNone(agents.transform_tool_result("terminal", "x", session_id="s1"))
            self.assertIsNone(agents.transform_tool_result("terminal", "x", session_id="s2"))

    def test_turn_end_returns_unread(self):
        self.inbox.turn_started("s1")
        self.inbox.put("s1", "am_1", "hi")
        self.inbox.turn_ended("s1")
        self.assertFalse(self.inbox.running("s1"))
        reqs = self.bus.take(0)
        self.assertEqual([(r["op"], r["args"]) for r in reqs],
                         [("undelivered", {"message_id": "am_1", "session_id": "s1"})])

    def test_stale_items_return(self):
        self.inbox.put("s1", "am_1", "hi")
        self.clock.t += agents.INBOX_TTL_S + 1
        self.assertEqual(self.inbox.take("s1"), [])
        self.assertEqual([r["args"]["message_id"] for r in self.bus.take(0)], ["am_1"])

    def test_full(self):
        for i in range(agents.MAX_INBOX):
            self.assertEqual(self.inbox.put("s1", f"am_{i}", "x"), "queued")
        self.assertEqual(self.inbox.put("s1", "am_x", "x"), "full")
        self.assertEqual(self.inbox.put("s2", "am_y", "x", running_only=True), "not_running")


def fake_registry(records):
    lock = threading.Lock()
    steered = []

    def steer(sid, text):
        if sid in records:
            steered.append((sid, text))
            return True
        return False
    mod = types.SimpleNamespace(_active_subagents_lock=lock, _active_subagents=records, steer_subagent=steer)
    return mod, steered


def record(sid, session, parent="", owner="s1", depth=0, goal="g"):
    return {"subagent_id": sid, "agent": types.SimpleNamespace(session_id=session), "parent_id": parent,
            "depth": depth, "goal": goal, "owner_agent_session_id": owner, "accepting_steer": True}


class TreeTest(unittest.TestCase):
    def setUp(self):
        self.reg, self.steered = fake_registry({
            "sa-0-a": record("sa-0-a", "c1"),
            "sa-1-b": record("sa-1-b", "c2"),
            "sa-0-c": record("sa-0-c", "c3", parent="sa-0-a", owner="c1", depth=1),
            "sa-0-z": record("sa-0-z", "z1", owner="other"),
        })
        tools = types.ModuleType("tools")
        tools.delegate_tool_registry = self.reg
        self.patch = mock.patch.dict(sys.modules, {"tools": tools, "tools.delegate_tool_registry": self.reg})
        self.patch.start()
        self.addCleanup(self.patch.stop)
        lifecycle = mock.patch.object(agents, "_LIFECYCLE", None)
        lifecycle.start()
        self.addCleanup(lifecycle.stop)

    def test_caller_of_subagent(self):
        c = agents.caller_of("c3")
        self.assertEqual(c["root_session_id"], "s1")
        self.assertEqual(c["subagent_id"], "sa-0-c")
        self.assertEqual(c["parent_session_id"], "c1")
        self.assertEqual(c["parent_subagent_id"], "sa-0-a")
        self.assertEqual(sorted(s["subagent_id"] for s in c["tree"]), ["sa-0-a", "sa-0-c", "sa-1-b"])

    def test_caller_of_names_a_cron_job(self):
        browser = types.SimpleNamespace(cron_job_id=lambda sid: "faab67fa8abd" if sid in ("s1", "c3") else "")
        jobs = types.ModuleType("cron.jobs")
        jobs.get_job = lambda jid: {"id": jid, "name": "re-zero chapter check"} if jid == "faab67fa8abd" else None
        cron_pkg = types.ModuleType("cron")
        with mock.patch.dict(sys.modules, {"hermes_device_browser": browser, "cron": cron_pkg, "cron.jobs": jobs}):
            self.assertEqual(agents.caller_of("s1")["cron_job"], {"id": "faab67fa8abd", "name": "re-zero chapter check"})
            self.assertEqual(agents.caller_of("c3")["cron_job"]["id"], "faab67fa8abd")
            self.assertNotIn("cron_job", agents.caller_of("c2"))
            jobs.get_job = lambda jid: (_ for _ in ()).throw(RuntimeError("no store"))
            self.assertEqual(agents.caller_of("s1")["cron_job"], {"id": "faab67fa8abd", "name": ""})

    def test_chat_has_no_cron_job(self):
        browser = types.SimpleNamespace(cron_job_id=lambda sid: "")
        with mock.patch.dict(sys.modules, {"hermes_device_browser": browser}):
            self.assertNotIn("cron_job", agents.caller_of("s1"))
        with mock.patch.dict(sys.modules, {"hermes_device_browser": types.SimpleNamespace(
                cron_job_id=lambda sid: 1 / 0)}):
            self.assertNotIn("cron_job", agents.caller_of("s1"))

    def test_caller_of_chat(self):
        c = agents.caller_of("s1")
        self.assertEqual(c["root_session_id"], "s1")
        self.assertNotIn("subagent_id", c)
        self.assertEqual(len(c["tree"]), 3)

    def test_deliver(self):
        inbox = agents.Inbox(agents.Bus())
        with mock.patch.object(agents, "INBOX", inbox):
            self.assertEqual(agents.deliver({"mode": "steer", "message_id": "am_1", "session_id": "c1",
                                             "subagent_id": "sa-0-a", "text": "stop"}), {"status": "steered"})
            self.assertEqual(self.steered, [("sa-0-a", "stop")])
            self.assertEqual(agents.deliver({"mode": "steer", "message_id": "am_1", "session_id": "c9",
                                             "subagent_id": "sa-0-a", "text": "x"}), {"status": "gone"})
            self.assertEqual(agents.deliver({"mode": "inbox", "message_id": "am_2", "session_id": "c2",
                                             "subagent_id": "sa-1-b", "text": "hi"}), {"status": "steered"})
            self.assertEqual(self.steered[-1], ("sa-1-b", "hi"))
            self.assertEqual(inbox.take("c2"), [])
            self.assertEqual(agents.deliver({"mode": "inbox", "message_id": "am_3", "session_id": "s1",
                                             "text": "hi"}), {"status": "not_running"})
            inbox.turn_started("s1")
            self.assertEqual(agents.deliver({"mode": "inbox", "message_id": "am_3", "session_id": "s1",
                                             "text": "hi"}), {"status": "queued"})
            with self.assertRaises(ValueError):
                agents.deliver({"mode": "steer", "message_id": "am_4", "session_id": "s1", "text": "x"})
            with self.assertRaises(ValueError):
                agents.deliver({"mode": "shout", "message_id": "am_4", "session_id": "s1", "text": "x"})


def snapshot(sid, session, parent="", owner="s1", depth=0, goal="g", steerable=True):
    """An ActiveSubagent of Talaria Hermes patch 0005."""
    return types.SimpleNamespace(subagent_id=sid, session_id=session, parent_subagent_id=parent or None,
                                 parent_session_id=owner or None, depth=depth, goal=goal, model="m",
                                 status="running", started_at=1.0, steerable=steerable)


class FakeLifecycle:
    def __init__(self, active):
        self.active = active
        self.steered = []

    def list_active(self):
        return tuple(self.active)

    def steer_active(self, subagent_id, text):
        if any(a.subagent_id == subagent_id and a.steerable for a in self.active):
            self.steered.append((subagent_id, text))
            return True
        return False


class LifecycleTreeTest(unittest.TestCase):
    """With subagent_lifecycle.list_active and steer_active, the plugin never reads the registry."""

    def setUp(self):
        self.lifecycle = FakeLifecycle([
            snapshot("sa-0-a", "c1"),
            snapshot("sa-1-b", "c2"),
            snapshot("sa-0-c", "c3", parent="sa-0-a", owner="c1", depth=1),
            snapshot("sa-0-z", "z1", owner="other"),
            snapshot("sa-0-q", "c4", steerable=False),
            snapshot("sa-0-n", None),
        ])
        patch = mock.patch.object(agents, "_LIFECYCLE", self.lifecycle)
        patch.start()
        self.addCleanup(patch.stop)
        broken = types.ModuleType("tools")
        modules = mock.patch.dict(sys.modules, {"tools": broken, "tools.delegate_tool_registry": None})
        modules.start()
        self.addCleanup(modules.stop)

    def test_caller_of_subagent(self):
        c = agents.caller_of("c3")
        self.assertEqual(c["root_session_id"], "s1")
        self.assertEqual((c["subagent_id"], c["parent_session_id"], c["parent_subagent_id"]),
                         ("sa-0-c", "c1", "sa-0-a"))
        self.assertEqual(sorted(s["subagent_id"] for s in c["tree"]), ["sa-0-a", "sa-0-c", "sa-1-b"])
        self.assertEqual(agents.caller_of("c1")["parent_subagent_id"], "")

    def test_deliver_steers_through_the_lifecycle(self):
        inbox = agents.Inbox(agents.Bus())
        with mock.patch.object(agents, "INBOX", inbox):
            self.assertEqual(agents.deliver({"mode": "steer", "message_id": "am_1", "session_id": "c1",
                                             "subagent_id": "sa-0-a", "text": "stop"}), {"status": "steered"})
            self.assertEqual(agents.deliver({"mode": "steer", "message_id": "am_2", "session_id": "c4",
                                             "subagent_id": "sa-0-q", "text": "x"}), {"status": "gone"})
            self.assertEqual(agents.deliver({"mode": "inbox", "message_id": "am_3", "session_id": "c2",
                                             "subagent_id": "sa-1-b", "text": "hi"}), {"status": "steered"})
        self.assertEqual(self.lifecycle.steered, [("sa-0-a", "stop"), ("sa-1-b", "hi")])


class LifecycleContractTest(unittest.TestCase):
    def test_sibling_wakes_live_and_restored_agent_wait(self):
        try:
            from agent.subagent_lifecycle import SubagentLifecycleService
            from tools import delegate_tool_carried as carry, delegate_tool_registry as registry
            from tools import delegate_tool_wait as wait
            from tools.process_registry import _handle_process
        except ImportError:
            self.skipTest("requires the Talaria Agent delegation runtime")

        sid = "sa-0-waittest"
        text = "[Agent message am_0123456789abcdef from subagent sa-1-sibling]\nready"
        for carried, mode in ((False, "steer"), (True, "steer"), (False, "inbox"), (True, "inbox")):
            with self.subTest(carried=carried, mode=mode), mock.patch.object(agents, "_LIFECYCLE", SubagentLifecycleService), \
                    mock.patch.object(agents, "INBOX", agents.Inbox(agents.Bus())):
                child = types.SimpleNamespace(session_id="wait-session")
                record = dict(subagent_id=sid, agent=child, status="running", owner_agent_session_id="parent")
                registry._register_subagent(record)
                stopped = threading.Event()
                waiting = threading.Event()
                inputs = []
                worker = None
                try:
                    result = json.loads(_handle_process({"action": "wait_agent", "timeout": 86400}, task_id=sid))
                    self.assertEqual(result["status"], "waiting_for_agent_message")
                    if carried:
                        state = dict(subagent_id=sid, session_id=child.session_id, waits=wait.state_waits(child))
                        registry._unregister_subagent(sid, agent=child)
                        unit = types.SimpleNamespace(delegation_id="unit", parent_session_id="parent", dispatched_at=1,
                                                     task={"handoff": {"children": {"0": state}}}, result=None)
                        carry.stage([unit], None)
                        child = types.SimpleNamespace(session_id=state["session_id"], _handoff_unit_id="unit")
                        wait.restore(child, state["waits"])
                        registry._register_subagent(dict(record, agent=child))

                    def should_stop():
                        waiting.set()  # await_exit has published waiting and drained early steers
                        return stopped.is_set()

                    worker = threading.Thread(target=lambda: inputs.append(wait.await_exit(child, sid, should_stop)))
                    worker.start()
                    self.assertTrue(waiting.wait(2))
                    result = agents.deliver({"mode": mode, "message_id": "am_0123456789abcdef",
                                             "session_id": child.session_id, "subagent_id": sid, "text": text})
                    worker.join(2)
                    self.assertFalse(worker.is_alive(), "sibling message did not wake wait_agent")
                    self.assertIn(text, inputs[0])
                    self.assertEqual(wait.waits_of(child), [])
                    self.assertEqual(agents.INBOX.take(child.session_id), [])
                    self.assertEqual(result, {"status": "steered"})
                finally:
                    stopped.set()
                    wait.nudge(child)
                    if worker is not None:
                        worker.join(2)
                    registry._unregister_subagent(sid, agent=child)

    def test_snapshot_fields_match_hermes(self):
        try:
            from agent.subagent_lifecycle import ActiveSubagent, SubagentLifecycleService
        except ImportError:
            self.skipTest("this Hermes has no subagent_lifecycle.list_active")
        import dataclasses
        names = {f.name for f in dataclasses.fields(ActiveSubagent)}
        self.assertLessEqual({"subagent_id", "session_id", "parent_subagent_id", "parent_session_id", "depth",
                              "goal", "steerable"}, names)
        for name in ("list_active", "steer_active"):
            self.assertTrue(callable(getattr(SubagentLifecycleService, name)), name)


class RecordingCtx:
    def __init__(self, lifecycle=None):
        self.hooks: dict[str, list] = {}
        if lifecycle is not None:
            self.subagent_lifecycle = lifecycle

    def register_tool(self, *args, **kwargs):
        pass

    def register_hook(self, name, callback):
        self.hooks.setdefault(name, []).append(callback)


class TurnHookTest(unittest.TestCase):
    def setUp(self):
        self.inbox = agents.Inbox(agents.Bus())
        for patch in (mock.patch.object(agents, "INBOX", self.inbox), mock.patch.object(agents, "_LIFECYCLE", None)):
            patch.start()
            self.addCleanup(patch.stop)

    def register(self, hooks, lifecycle=None):
        ctx = RecordingCtx(lifecycle)
        agents.register(ctx, types.SimpleNamespace(valid_hooks=lambda: frozenset(hooks)))
        return ctx

    def test_turn_hooks_when_hermes_has_them(self):
        lifecycle = FakeLifecycle([])
        ctx = self.register({"pre_llm_call", "post_llm_call", "agent_turn_start", "agent_turn_end"}, lifecycle)
        self.assertEqual(sorted(ctx.hooks), ["agent_turn_end", "agent_turn_start", "transform_tool_result"])
        self.assertIs(agents._LIFECYCLE, lifecycle)

    def test_llm_call_hooks_on_an_older_hermes(self):
        ctx = self.register({"pre_llm_call", "post_llm_call"}, types.SimpleNamespace(launch=lambda r: None))
        self.assertEqual(sorted(ctx.hooks), ["post_llm_call", "pre_llm_call", "transform_tool_result"])
        self.assertIsNone(agents._LIFECYCLE)

    def test_failed_or_stopped_turn_ends_running_state(self):
        ctx = self.register({"agent_turn_start", "agent_turn_end"})
        for outcome in ("failed", "cancelled", "timed_out", "success"):
            payload = {"session_id": "s1", "turn_id": "t1", "task_id": "k", "platform": "tui", "model": "m"}
            ctx.hooks["agent_turn_start"][0](**payload)
            self.assertTrue(self.inbox.running("s1"))
            self.assertEqual(self.inbox.put("s1", "am_1", "hi", running_only=True), "queued")
            ctx.hooks["agent_turn_end"][0](**payload, outcome=outcome)
            self.assertFalse(self.inbox.running("s1"), outcome)
            self.assertEqual(self.inbox.put("s1", "am_2", "hi", running_only=True), "not_running")
            self.assertEqual(self.inbox.take("s1"), [])

    def test_hermes_turn_events_reach_the_hooks(self):
        """In a Hermes with Talaria Hermes patch 0005, a failed turn's real agent_turn_end clears the state."""
        try:
            from agent.turn_lifecycle_events import fire_turn_end, fire_turn_start
            from hermes_cli import plugins
        except ImportError:
            self.skipTest("this Hermes has no agent_turn_start/agent_turn_end")
        ctx = self.register(plugins.VALID_HOOKS)
        manager = plugins.get_plugin_manager()
        hooks = {name: ctx.hooks[name] for name in ("agent_turn_start", "agent_turn_end")}
        with mock.patch.object(manager, "_discovered", True), mock.patch.dict(manager._hooks, hooks):
            agent = types.SimpleNamespace(session_id="s9", platform="tui", model="m", _persist_disabled=False)
            started = fire_turn_start(agent, turn_id="t9", task_id="k9")
            self.assertTrue(self.inbox.running("s9"))
            fire_turn_end(started, outcome="failed")
        self.assertFalse(self.inbox.running("s9"))


class ToolTest(unittest.TestCase):
    def test_send_checks_arguments_before_the_hub(self):
        bus = agents.Bus()
        bus.take(0)
        with mock.patch.object(agents, "BUS", bus), mock.patch.object(agents, "caller_of", lambda sid: {"session_id": sid}):
            self.assertEqual(json.loads(agents._send({"to": "", "text": "x"}, session_id="s1"))["code"], "bad_arguments")
            self.assertEqual(json.loads(agents._send({"to": "a", "text": "x" * (agents.MAX_TEXT + 1)},
                                                     session_id="s1"))["code"], "too_long")
            self.assertEqual(bus.take(0), [])
            hub_answers(bus, lambda req: {"result": {"message_id": "am_1", "seen": req["args"],
                                                     "caller": req["caller"]}})
            out = json.loads(agents._send({"to": " b ", "text": "hi", "reply_to": "am_0"}, session_id="s1",
                                          task_id="t"))
        self.assertEqual(out["seen"], {"to": "b", "text": "hi", "reply_to": "am_0"})
        self.assertEqual(out["caller"], {"session_id": "s1"})

    def test_browser_note_joins_the_inbox(self):
        browser = types.SimpleNamespace(schedule_note=lambda tool, args, result, sid: result + " +note")
        with mock.patch.dict(sys.modules, {"hermes_device_browser": browser}):
            self.assertEqual(agents.transform_tool_result("cronjob_manage", "r", "s9", args={}), "r +note")
            agents.INBOX.put("s9", "m1", "hello", running_only=False)
            self.assertIn("hello", agents.transform_tool_result("cronjob_manage", "r", "s9", args={}))

    def test_send_says_write_the_text_in_the_call(self):
        # Agents drafted a message in execute_code (or opened it on a print("x") stub) before the
        # real agent_send, and made no-op calls to pick up a reply.
        schema = agents.SCHEMAS["agent_send"]
        desc = schema["description"]
        self.assertIn("Write the message straight into text", desc)
        self.assertIn("not in execute_code, a file or a print first", desc)
        self.assertIn("never make a stub or no-op call to receive one", desc)
        self.assertIn("written here directly", schema["parameters"]["properties"]["text"]["description"])

    def test_offered_needs_hub(self):
        bus = agents.Bus()
        with mock.patch.object(agents, "BUS", bus):
            self.assertFalse(agents.offered())
            bus.take(0)
            self.assertTrue(agents.offered())


class AlertToolTest(unittest.TestCase):
    def test_subscribe_uses_host_session_and_default_delivery(self):
        ctx = mock.Mock()
        with mock.patch.object(agents, "install_cron_hooks"), mock.patch.object(agents, "_LIFECYCLE", None):
            agents.register(ctx, types.SimpleNamespace(valid_hooks=lambda: frozenset()))
        registered = {call.args[0]: call.args[1:] for call in ctx.register_tool.call_args_list}
        self.assertIn("alert_subscribe", registered)
        toolset, schema, handler = registered["alert_subscribe"]
        self.assertEqual(toolset, agents.TOOLSET)
        self.assertEqual(schema["parameters"]["required"], ["matchers"])
        self.assertNotIn("session_id", schema["parameters"]["properties"])

        bus = agents.Bus()
        bus.take(0)
        with mock.patch.object(agents, "BUS", bus), mock.patch.object(agents, "_registry", return_value=[]):
            hub = hub_answers(bus, lambda req: {"result": {"op": req["op"], "args": req["args"],
                                                           "session_id": req["caller"]["session_id"]}})
            result = json.loads(handler({"matchers": "", "session_id": "untrusted"}, session_id="chat-1"))
            hub.join(2)
        self.assertEqual(result, {"op": "alert_subscribe", "args": {"matchers": "", "delivery": "wake"},
                                  "session_id": "chat-1"})

    def test_subscribe_forwards_options_without_rewriting_matchers(self):
        bus = agents.Bus()
        bus.take(0)
        handler = agents.HANDLERS.get("alert_subscribe")
        self.assertIsNotNone(handler)
        properties = agents.SCHEMAS["alert_subscribe"]["parameters"]["properties"]
        self.assertEqual(properties["matchers"]["type"], "string")
        self.assertEqual(properties["min_severity"]["enum"], ["info", "warning", "critical"])
        self.assertEqual(properties["delivery"]["enum"], ["wake", "queue"])
        self.assertEqual(properties["delivery"]["default"], "wake")
        with mock.patch.object(agents, "BUS", bus), mock.patch.object(agents, "_registry", return_value=[]):
            for matchers in ("{}", '{alertname="RequestSlow", service=~"api,worker"}', 'service!="api"'):
                with self.subTest(matchers=matchers):
                    args = {"matchers": matchers, "min_severity": "warning", "delivery": "queue", "name": "API"}
                    hub = hub_answers(bus, lambda req: {"result": req["args"]})
                    result = json.loads(handler(args, session_id="chat-1"))
                    hub.join(2)
                    self.assertEqual(result, args)

    def test_subscribe_rejects_invalid_options_before_the_bus(self):
        bus = mock.Mock(**{"call.return_value": {}})
        handler = agents.HANDLERS.get("alert_subscribe")
        self.assertIsNotNone(handler)
        invalid = ({}, {"matchers": []}, {"matchers": "", "min_severity": "debug"},
                   {"matchers": "", "delivery": "later"}, {"matchers": "", "name": 3})
        with mock.patch.object(agents, "BUS", bus):
            for args in invalid:
                with self.subTest(args=args):
                    self.assertEqual(json.loads(handler(args, session_id="chat-1")).get("code"), "bad_arguments")
        bus.call.assert_not_called()

    def test_subscribe_refuses_non_chat_callers_before_the_bus(self):
        lifecycle = FakeLifecycle([snapshot("sa-0-child", "child-1", owner="chat-1")])
        bus = mock.Mock(**{"call.return_value": {}})
        handler = agents.HANDLERS["alert_subscribe"]
        with mock.patch.object(agents, "BUS", bus), mock.patch.object(agents, "_LIFECYCLE", lifecycle):
            for sid in ("child-1", "cron_0123456789ab_20261227_100000"):
                with self.subTest(session_id=sid):
                    result = json.loads(handler({"matchers": "{}", "session_id": "chat-1"}, session_id=sid))
                    self.assertEqual(result.get("code"), "chat_only")
        bus.call.assert_not_called()

    def test_subscribe_refuses_automation_context_without_caller_metadata(self):
        from agent.delegation_context import delegated_child_context
        from gateway.session_context import _VAR_MAP

        bus = mock.Mock(**{"call.return_value": {}})
        handler = agents.HANDLERS["alert_subscribe"]
        with mock.patch.object(agents, "BUS", bus), mock.patch.object(agents, "_registry", return_value=[]):
            with self.subTest(caller="child"), delegated_child_context():
                result = json.loads(handler({"matchers": "{}"}, session_id="chat-1"))
                self.assertEqual(result.get("code"), "chat_only")
            cron_scope = _VAR_MAP["HERMES_CRON_SESSION"]
            token = cron_scope.set("1")
            try:
                with self.subTest(caller="cron"):
                    result = json.loads(handler({"matchers": "{}"}, session_id="chat-1"))
                    self.assertEqual(result.get("code"), "chat_only")
            finally:
                cron_scope.reset(token)
        bus.call.assert_not_called()

    def test_list_scopes_request_to_the_current_host_session(self):
        bus = agents.Bus()
        bus.take(0)
        handler = agents.HANDLERS.get("alert_subscriptions")
        self.assertIsNotNone(handler)
        self.assertEqual(agents.SCHEMAS["alert_subscriptions"]["parameters"]["properties"], {})
        expected = {"subscriptions": [{"id": "subscription-1"}]}
        with mock.patch.object(agents, "BUS", bus), mock.patch.object(agents, "_registry", return_value=[]):
            seen = []
            hub = hub_answers(bus, lambda req: seen.append(req) or {"result": expected})
            token = core.SESSION_OVERRIDE.set("chat-2")
            try:
                result = json.loads(handler({"session_id": "untrusted", "name": "untrusted"}))
            finally:
                core.SESSION_OVERRIDE.reset(token)
            hub.join(2)
        self.assertEqual(result, expected)
        self.assertEqual([(req["op"], req["args"], req["caller"]["session_id"]) for req in seen],
                         [("alert_subscriptions", {}, "chat-2")])

    def test_unsubscribe_uses_only_subscription_id(self):
        bus = agents.Bus()
        bus.take(0)
        handler = agents.HANDLERS.get("alert_unsubscribe")
        self.assertIsNotNone(handler)
        self.assertEqual(agents.SCHEMAS["alert_unsubscribe"]["parameters"]["required"], ["id"])
        seen = []
        with mock.patch.object(agents, "BUS", bus), mock.patch.object(agents, "_registry", return_value=[]):
            error = {"code": "not_found", "message": "subscription not found"}
            hub = hub_answers(bus, lambda req: seen.append(req) or {"error": error})
            result = json.loads(handler({"id": "subscription-1", "session_id": "untrusted"}, session_id="chat-1"))
            hub.join(2)
        self.assertEqual(result, {"code": "not_found", "error": "subscription not found"})
        self.assertEqual([(req["op"], req["args"], req["caller"]["session_id"]) for req in seen],
                         [("alert_unsubscribe", {"id": "subscription-1"}, "chat-1")])

    def test_unsubscribe_rejects_invalid_ids_before_the_bus(self):
        bus = mock.Mock(**{"call.return_value": {}})
        handler = agents.HANDLERS.get("alert_unsubscribe")
        self.assertIsNotNone(handler)
        with mock.patch.object(agents, "BUS", bus):
            for args in ({}, {"id": 42}, {"id": "  "}):
                with self.subTest(args=args):
                    self.assertEqual(json.loads(handler(args, session_id="chat-1")).get("code"), "bad_arguments")
        bus.call.assert_not_called()


class CronToolsetsTest(unittest.TestCase):
    def wrap(self, listed, setting=None):
        core = types.SimpleNamespace(settings=lambda: {} if setting is None else {"cron_agents": setting})
        return agents._make_cron_toolsets(core)(lambda job, cfg: list(listed))({}, {})

    def test_job_without_device_agents_can_still_agent_send(self):
        self.assertEqual(self.wrap(["terminal", "web"]), ["terminal", "web", agents.TOOLSET])
        self.assertEqual(self.wrap([agents.TOOLSET, "web"]), [agents.TOOLSET, "web"])

    def test_zero_tool_job_and_the_setting_turn_it_off(self):
        self.assertEqual(self.wrap([]), [])
        self.assertEqual(self.wrap(["web"], setting=False), ["web"])

    def test_description_tells_the_model(self):
        self.assertIn("agent_send", agents.CRON_NOTE)
        self.assertIn("device picks another computer", agents.CRON_NOTE)


class RoutesTest(unittest.TestCase):
    def setUp(self):
        app = FastAPI()
        app.include_router(plugin_api.router, prefix="/api/plugins/device")
        self.client = TestClient(app)
        self.bus = agents.Bus()
        p = mock.patch.object(agents, "BUS", self.bus)
        p.start()
        self.addCleanup(p.stop)

    def test_poll_and_answer(self):
        result = {}

        def tool():
            result["v"] = self.bus.call("peers", {"session_id": "s1"}, {})
        self.bus.take(0)
        th = threading.Thread(target=tool)
        th.start()
        r = self.client.get("/api/plugins/device/agents/requests?wait=2")
        self.assertEqual(r.status_code, 200)
        reqs = r.json()["requests"]
        self.assertEqual(len(reqs), 1)
        r = self.client.post(f"/api/plugins/device/agents/requests/{reqs[0]['id']}", json={"result": {"chats": []}})
        self.assertEqual(r.status_code, 204)
        th.join(5)
        self.assertEqual(result["v"], {"chats": []})
        r = self.client.post(f"/api/plugins/device/agents/requests/{reqs[0]['id']}", json={"result": 1})
        self.assertEqual(r.status_code, 404)
        r = self.client.post("/api/plugins/device/agents/requests/x", json={"result": 1, "error": {}})
        self.assertEqual(r.status_code, 400)

    def test_empty_poll_returns(self):
        t0 = time.monotonic()
        r = self.client.get("/api/plugins/device/agents/requests?wait=0.2")
        self.assertEqual(r.json(), {"requests": []})
        self.assertLess(time.monotonic() - t0, 2)

    def test_deliver_route(self):
        r = self.client.post("/api/plugins/device/agents/deliver", json={"mode": "x"})
        self.assertEqual(r.status_code, 400)
        r = self.client.post("/api/plugins/device/agents/deliver",
                             json={"mode": "inbox", "message_id": "am_1", "session_id": "s-idle", "text": "hi"})
        self.assertEqual(r.json(), {"status": "not_running"})


if __name__ == "__main__":
    unittest.main()
