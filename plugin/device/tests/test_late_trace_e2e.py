"""A background command's late trace, end to end (docs/protocol.md 4.12): the real exec route on uvicorn and the
plugin's Hub and DeviceProcess (the agent side), and a real device daemon (internal/device with a real spool
and executor) on the other end of the exec leg.

internal/device's TestLateTraceReachesTheChatsLedger starts this module with HERMES_LATE_E2E_DIR set and drives the
daemon through files in that directory: this side writes ``port``, then ``started`` once the start command has
exited (the job still runs, as far as the daemon can tell, until the Go side writes ``job-done``) and
``result.json`` at the end. The assertion: the chat's created-paths ledger holds the path the device's late
trace named, with source ``trace``. The recorder runs on a thread of the device leg, after the start command's
exit, so it must run in the context of the start (the chat the job belongs to). Skipped otherwise.
"""
from __future__ import annotations

import json
import os
import sys
import tempfile
import threading
import time
import unittest
from pathlib import Path
from types import SimpleNamespace
from unittest import mock

sys.path.insert(0, str(Path(__file__).resolve().parent))
from test_core import Store, core  # noqa: E402
from test_routes import plugin_api  # noqa: E402

DIR = os.environ.get("HERMES_LATE_E2E_DIR", "")
ROOT = os.environ.get("HERMES_LATE_E2E_ROOT", "")
TRACED = os.environ.get("HERMES_LATE_E2E_TRACED", "")
DEVICE = "d_e2e"
SESSION = "late-e2e-chat"
# The job's start command makes the path the fake file tracker reports, then returns; the job (as far as the
# daemon's spool can tell) goes on until the Go side ends it.
COMMAND = 'mkdir -p "$HOME/.cache/late-e2e-out" && echo started'


# A local run in a Hermes that has no created-paths ledger of its own (upstream's) borrows the ledger module of
# a talaria-agent checkout; the image the CI runs in has it.
FORK_SRC = os.environ.get("HERMES_LATE_E2E_FORK_SRC", "")
if DIR and FORK_SRC:
    import tools
    tools.__path__.append(str(Path(FORK_SRC) / "tools"))


@unittest.skipUnless(DIR, "run by internal/device with TALARIA_LATE_E2E=1")
class LateTraceEndToEnd(unittest.TestCase):
    def setUp(self):
        import uvicorn
        from fastapi import FastAPI

        self.tmp = tempfile.TemporaryDirectory(dir=os.environ.get("TMPDIR"))
        self.addCleanup(self.tmp.cleanup)
        self.store = Store()
        self.store.rows[SESSION] = None
        self.hub = core.Hub(Path(self.tmp.name) / "bindings.json", parent_lookup=self.store.lookup)
        self.cfg = {"backend_id": "alice", "placeholder": self.tmp.name, "hub_public_key_env": "HERMES_LATE_E2E_KEY",
                    "grace_seconds": 600}
        for p in (mock.patch.object(core, "hub", lambda: self.hub), mock.patch.object(core, "settings", lambda: self.cfg),
                  mock.patch.object(core, "grace_seconds", lambda: 600.0),
                  mock.patch.object(core, "hermes_version", lambda: "v0.22.7")):
            p.start()
            self.addCleanup(p.stop)
        app = FastAPI()
        app.include_router(plugin_api.router, prefix="/api/plugins/device")
        self.server = uvicorn.Server(uvicorn.Config(app, host="127.0.0.1", port=0, log_level="warning"))
        thread = threading.Thread(target=self.server.run, daemon=True)
        thread.start()
        self.addCleanup(thread.join, 10)
        self.addCleanup(setattr, self.server, "should_exit", True)
        self.wait(lambda: self.server.started, "uvicorn")
        port = self.server.servers[0].sockets[0].getsockname()[1]
        (Path(DIR) / "port").write_text(str(port))

    def wait(self, cond, what, timeout=20):
        deadline = time.monotonic() + timeout
        while not cond():
            if time.monotonic() > deadline:
                self.fail(f"timed out waiting for {what}")
            time.sleep(0.05)

    def note(self, name: str, text: str = "") -> None:
        path = Path(DIR) / name
        path.with_suffix(".tmp").write_text(text)
        path.with_suffix(".tmp").rename(path)
        print(f"[plugin] {name} {text}", flush=True)

    def test_a_background_commands_late_trace_reaches_the_chats_ledger(self):
        try:
            from tools import created_paths
        except ImportError:
            self.skipTest("this Hermes has no created-paths ledger")
        self.wait(lambda: self.hub.device(DEVICE) is not None, "the device to connect")
        conn = self.hub.device(DEVICE)
        self.assertIn(core.CAPABILITY_LATE_TRACE, conn.capabilities)
        self.assertIn(core.CAPABILITY_LATE_TRACE_ACK, conn.capabilities)
        self.hub.bind(SESSION, DEVICE, ROOT)
        agent = SimpleNamespace(session_id=SESSION)
        with mock.patch("agent.subagent_lifecycle.get_active_subagent_parent", lambda: agent):
            # What the terminal tool does for a background command: the spawn hook makes the recorder in the
            # chat's context, and the command runs through the device route. The chat is the context variable
            # of the running turn; the recorder's thread has none of its own.
            token = core.SESSION_OVERRIDE.set(SESSION)
            try:
                env = core.DeviceRouterEnvironment(cwd=ROOT, timeout=60, task_id="late-e2e")
                spawn = core._make_spawn_via_env(lambda self, e, command, *a, **k: e.execute(command, cwd=ROOT, timeout=60))
                result = spawn(None, env, COMMAND)
            finally:
                core.SESSION_OVERRIDE.reset(token)
            self.assertEqual(result["returncode"], 0, result)
            self.assertIn("started", result["output"])
            # The exit came without a trace: the job's processes outlive it (the daemon's spool still sees some).
            self.assertNotIn("trace", result)
            self.note("started")
            key = created_paths.chat_key(agent)

            def entries():
                return [e for e in created_paths.load(key)["entries"] if isinstance(e, dict)]
            self.wait(lambda: any(e.get("path") == TRACED for e in entries()), "the late trace's ledger entry")
        got = [e for e in entries() if e.get("path") == TRACED]
        self.note("result.json", json.dumps(got))
        self.assertEqual(len(got), 1, got)
        self.assertEqual(got[0].get("source"), "trace")
        self.assertTrue(got[0].get("dir"))
        self.wait(lambda: (Path(DIR) / "acked").exists(), "the daemon to clear the acknowledged spool")


if __name__ == "__main__":
    unittest.main()
