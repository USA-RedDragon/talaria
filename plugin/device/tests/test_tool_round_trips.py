"""Device round trips and server threads per model tool call, through Hermes's real dispatch (pre_tool_call guard,
the tool, its created-paths probes) on a bound session. Run inside the Hermes runtime with scripts/test-plugin.sh."""
from __future__ import annotations

import importlib.util
import json
import time
import sys
import weakref
from pathlib import Path
from unittest import mock

sys.path.insert(0, str(Path(__file__).resolve().parent))
from test_core import Base, core  # noqa: E402
from test_exec_threads import Births  # noqa: E402


class Agent:
    def __init__(self, session_id: str):
        self.session_id = session_id
        self._current_task_id = "t"
        self._approval_review_root_session = session_id
        self._inherited_conversation_id = session_id
        self._subagent_id = None
        self._parent_subagent_id = None


class ToolRoundTripTests(Base):
    def setUp(self):
        super().setUp()
        try:
            import model_tools
            from agent import subagent_lifecycle
            from hermes_cli import lifecycle
            from tools import terminal_tool, terminal_tool_backends
            from tools.file_operations import ShellFileOperations
        except ImportError as exc:
            self.skipTest(f"this Hermes lacks {exc.name}")
        if not hasattr(ShellFileOperations, "reports_new_top"):
            self.skipTest("this Hermes probes created paths in separate execs")
        core.install_hooks()
        self.bind()
        self.dispatch = model_tools.handle_function_call
        env = self.env()
        env._hermes_backend_name = "device"
        cfg = dict(terminal_tool._get_env_config(), env_type="device", cwd=str(self.placeholder))
        hooks = lifecycle._plugin_hooks

        def plugin_hooks(name, **kwargs):
            if name == "pre_tool_call":
                return [r for r in (core.pre_tool_call(**kwargs),) if r is not None]
            return hooks(name, **kwargs)

        class Provider:
            name = "device"
            is_remote = True
            is_container = False
            skip_container_guards = False

            def create_environment(self, **_kwargs):
                return env

        self.agent = Agent(self.session)
        token = subagent_lifecycle._ACTIVE_PARENT_AGENT.set(weakref.ref(self.agent))
        self.addCleanup(subagent_lifecycle._ACTIVE_PARENT_AGENT.reset, token)
        for p in (mock.patch.object(lifecycle, "_plugin_hooks", plugin_hooks),
                  mock.patch.object(core, "_record_cwd", lambda task, cwd: None),
                  mock.patch("tools.file_tools_paths._terminal_env_type_for_task", lambda task_id="default": "device"),
                  mock.patch.object(terminal_tool, "_get_env_config", lambda: dict(cfg)),
                  mock.patch.object(terminal_tool_backends, "_get_plugin_env_provider",
                                    lambda name: Provider() if name == "device" else None),
                  mock.patch.object(terminal_tool_backends, "_refuse_plugin_host_provider", lambda *a: None),
                  mock.patch.dict(terminal_tool._active_environments, {"t": env})):
            p.start()
            self.addCleanup(p.stop)
        self.recorded: list[tuple[str, list]] = []
        from tools import created_paths
        original = created_paths.record

        def record(agent, items, tool, *args, **kwargs):
            self.recorded.append((tool, [i["path"] for i in items]))
            return original(agent, items, tool, *args, **kwargs)
        p = mock.patch.object(created_paths, "record", record)
        p.start()
        self.addCleanup(p.stop)
        self.call("terminal", {"command": "true"})
        self.call("write_file", {"path": "warm.txt", "content": "warm\n"})
        (self.home / "Projects").mkdir()
        self.recorded.clear()

    def call(self, tool: str, args: dict) -> tuple[dict, int, list[str]]:
        before = len(self.device.execs)
        with Births() as births:
            out = json.loads(self.dispatch(tool, dict(args), task_id="t", session_id=self.session))
        mine = [m for m in self.device.execs[before:] if core.is_under(m["cwd"], str(self.base))]
        return out, len(mine), births.per_command()

    def test_kernel_round_trips(self):
        from tools import code_execution_tool, code_kernel_remote
        self.addCleanup(code_kernel_remote.shutdown_all_remote_kernels)
        self.device.conn.version = 3
        code = ("from hermes_tools import read_file\n"
                "n = globals().get('n', 0) + 1\n"
                "print(n, [read_file('f.txt')['content'] for _ in range(3)])")
        samples = []
        supports = importlib.util.find_spec("tools.code_kernel_channel") is not None
        with mock.patch.object(code_execution_tool, "_load_config", return_value={"timeout": 30}):
            for channel in ((False, True) if supports else (False,)):
                self.device.conn.capabilities = frozenset({"kernel_input"} if channel else ())
                code_kernel_remote.shutdown_all_remote_kernels()
                results = []
                for cell in range(3):
                    started = time.process_time_ns()
                    before = len(self.device.execs)
                    out = json.loads(self.dispatch("execute_code", {"code": code}, task_id="t",
                                                   session_id=self.session, enabled_tools=["execute_code", "read_file"]))
                    count = sum(core.is_under(msg["cwd"], str(self.base)) for msg in self.device.execs[before:])
                    cpu = time.process_time_ns() - started
                    self.assertEqual(out.get("status"), "success", out)
                    self.assertEqual(out["tool_calls_made"], 3)
                    self.assertIn("two", out["output"])
                    self.assertEqual(out["kernel"]["execution_count"], cell + 1)
                    out.pop("duration_seconds")
                    results.append((out, count, cpu))
                samples.append(results)
        if supports:
            old, new = samples
            self.assertEqual([r[0] for r in old], [r[0] for r in new])
            self.assertGreaterEqual(sum(r[1] for r in old), 5 * sum(r[1] for r in new))
            self.assertLessEqual(max(r[1] for r in new[1:]), 3)
            self.assertLess(sum(r[2] for r in new), sum(r[2] for r in old))
            print("kernel cells (execs, process CPU ns):", [[r[1:] for r in arm] for arm in samples])

    def test_terminal(self):
        out, execs, threads = self.call("terminal", {"command": "echo hi"})
        self.assertEqual((out["output"], out["exit_code"]), ("hi", 0))
        self.assertEqual((execs, threads), (1, []))

    def test_terminal_that_creates_paths(self):
        top = self.home / "Projects" / "made"
        out, execs, threads = self.call("terminal", {"command": f"mkdir -p {top}/a && touch {top}/a/x"})
        self.assertEqual(out["exit_code"], 0)
        self.assertLessEqual(execs, 3)
        self.assertEqual(threads, [])
        self.assertIn(("terminal", [str(top)]), self.recorded)

    def test_read_write_and_patch(self):
        out, execs, threads = self.call("read_file", {"path": "f.txt"})
        self.assertIn("two", out["content"])
        self.assertEqual((execs, threads), (1, []))
        out, execs, threads = self.call("write_file", {"path": "made/new.txt", "content": "hello\n"})
        self.assertEqual((out["bytes_written"], out["verified"]), (6, True))
        self.assertLessEqual(execs, 3)
        self.assertEqual(threads, [])
        self.assertIn(("write_file", [str(self.root / "made")]), self.recorded)
        out, execs, threads = self.call("write_file", {"path": "made/new.txt", "content": "hello2\n"})
        self.assertEqual(out["verified"], True)
        self.assertLessEqual(execs, 3)
        out, execs, threads = self.call("patch", {"path": "made/new.txt", "old_string": "hello2", "new_string": "hi"})
        self.assertTrue(out["success"])
        self.assertLessEqual(execs, 3)
        self.assertEqual(threads, [])
        self.assertEqual((self.root / "made" / "new.txt").read_text(), "hi\n")
