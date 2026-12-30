"""One shared writer feeds device command output without blocking the gateway or starting a thread
per command. Run inside the Hermes runtime with scripts/test-plugin.sh."""
from __future__ import annotations

import asyncio
import os
import sys
import threading
import time
import unittest
from pathlib import Path
from unittest import mock

sys.path.insert(0, str(Path(__file__).resolve().parent))
from test_core import Base, core  # noqa: E402

PER_COMMAND = ("device-pump", "device-run", "device-guard-rpc")


class Births:
    def __init__(self):
        self.names: list[str] = []
        self._start = threading.Thread.start
        births = self

        def start(thread, *args, **kwargs):
            births.names.append(thread.name)
            return births._start(thread, *args, **kwargs)
        self.patch = mock.patch.object(threading.Thread, "start", start)

    def __enter__(self):
        self.patch.start()
        return self

    def __exit__(self, *exc):
        self.patch.stop()

    def per_command(self) -> list[str]:
        return [n for n in self.names if n.startswith(PER_COMMAND)]


class ProcessTests(unittest.TestCase):
    def test_small_ready_output_needs_no_writer_wakeup(self):
        proc = core.DeviceProcess("ready", lambda: True)
        self.addCleanup(proc.stdout.close)
        wake = threading.Event()
        proc.watch_output(wake.set)
        with mock.patch.object(core._PIPE_WRITER, "watch", wraps=core._PIPE_WRITER.watch) as watch:
            for i in range(90):
                part = f"{i} é\n"
                self.assertTrue(proc.feed_at(part, proc.received))
                self.assertTrue(wake.wait(1))
                wake.clear()
                self.assertEqual(proc.stdout.readline(), part)
            proc.finish(0)
            self.assertEqual(proc.wait(1), 0)
            self.assertEqual(watch.call_count, 0)

    def test_no_thread_per_process(self):
        with Births() as births:
            procs = [core.DeviceProcess(f"r{i}", lambda: True) for i in range(20)]
            for p in procs:
                p.feed("out\n")
                p.finish(0)
        self.assertEqual(births.per_command(), [])
        for p in procs:
            self.assertEqual(p.wait(2), 0)
            self.assertEqual(p.stdout.read(), "out\n")
            p.stdout.close()

    def test_exit_waits_for_unread_output(self):
        proc = core.DeviceProcess("big", lambda: True)
        chunk = "x" * 65536
        for _ in range(8):
            proc.feed(chunk)
        proc.finish(7, "done")
        self.assertIsNone(proc.poll())
        got = proc.stdout.read()
        proc.stdout.close()
        self.assertEqual(got, chunk * 8 + "done\n")
        self.assertEqual(proc.wait(2), 7)

    def test_order_kept_across_a_full_pipe(self):
        proc = core.DeviceProcess("order", lambda: True)
        parts = [f"{i:06d}" * 2000 for i in range(60)]
        out: list[str] = []
        reader = threading.Thread(target=lambda: (time.sleep(0.2), out.append(proc.stdout.read())))
        reader.start()
        for part in parts:
            proc.feed(part)
        proc.finish(0)
        reader.join(10)
        proc.stdout.close()
        self.assertEqual(out, ["".join(parts)])
        self.assertEqual(proc.wait(2), 0)

    def test_full_pipe_does_not_stall_the_gateway_loop(self):
        proc = core.DeviceProcess("slow", lambda: True)
        self.addCleanup(proc.stdout.close)
        prefix = bytearray()
        while True:
            try:
                prefix.extend(b"p" * os.write(proc._write_fd, b"p" * 4096))
            except BlockingIOError:
                break
        os.set_blocking(proc._write_fd, True)
        self.assertTrue(prefix)
        parts = ["first\n", "second é\n", "third\n"]
        resumed = threading.Event()
        out = []

        def read_later():
            resumed.wait(0.25)
            resumed.set()
            out.append(proc.stdout.read())

        reader = threading.Thread(target=read_later, daemon=True)

        async def run():
            loop = asyncio.get_running_loop()
            hub = core.Hub()
            conn = core.DeviceConn("d_slow", "slow", None, loop, [], "", version=core.RESUME_VERSION)
            conn.pending[proc.request_id] = proc
            lags = []

            async def heartbeat():
                while not resumed.is_set():
                    deadline = loop.time() + 0.005
                    await asyncio.sleep(0.005)
                    lags.append(loop.time() - deadline)

            beat = asyncio.create_task(heartbeat())
            await asyncio.sleep(0)
            reader.start()
            offset = 0
            for part in parts:
                hub.on_message(conn, {"type": "output", "id": proc.request_id, "offset": offset, "data": part})
                offset += len(part.encode())
            hub.on_message(conn, {"type": "exit", "id": proc.request_id, "code": 7, "error": "done"})
            await beat
            return lags

        lags = asyncio.run(run())
        reader.join(2)
        self.assertEqual(out, [prefix.decode() + "".join(parts) + "[done]\n"])
        self.assertEqual(proc.wait(2), 7)
        self.assertLess(max(lags), 0.05, f"max heartbeat lag: {max(lags) * 1000:.1f} ms")
        self.assertGreaterEqual(len(lags), 10)

    def test_output_already_written_to_the_pipe_releases_queue_capacity(self):
        proc = core.DeviceProcess("capacity", lambda: True)
        self.addCleanup(proc.stdout.close)
        first = b"x" * (1 << 20)
        with mock.patch.object(core, "_PIPE_OUTPUT_LIMIT", len(first)):
            self.assertTrue(proc.feed(first.decode()))
            received = bytearray()
            while len(received) < (128 << 10):
                received.extend(os.read(proc.stdout.fileno(), 128 << 10))
            self.assertTrue(proc.feed("tail\n"))
            proc.finish(0)
        self.assertEqual(received + proc.stdout.read().encode(), first + b"tail\n")
        self.assertEqual(proc.wait(1), 0)

    def test_closed_reader_still_exits(self):
        proc = core.DeviceProcess("gone", lambda: True)
        proc.stdout.close()
        for _ in range(4):
            proc.feed("y" * 65536)
        proc.finish(3)
        self.assertEqual(proc.wait(2), 3)

    def test_draining_output_releases_the_writer(self):
        proc = core.DeviceProcess("race", lambda: True)
        proc.feed("q" * 100000)
        self.assertIn(proc, list(core._PIPE_WRITER._waiting.values()))
        data = b""
        while len(data) < 100000:
            data += os.read(proc.stdout.fileno(), 1 << 20)
        proc.feed("r")
        proc.finish(0)
        self.assertEqual(proc.stdout.read(), "r")
        self.assertEqual(proc.wait(2), 0)
        self.assertNotIn(proc, list(core._PIPE_WRITER._waiting.values()))
        proc.stdout.close()

    def test_feed_after_finish_is_dropped(self):
        proc = core.DeviceProcess("late", lambda: True)
        proc.feed("a")
        proc.finish(0)
        proc.feed("b")
        self.assertEqual(proc.stdout.read(), "a")
        proc.stdout.close()
        self.assertTrue(proc.drained())

    def test_exit_fd_readable_after_backlog(self):
        proc = core.DeviceProcess("fd", lambda: True)
        fd = proc.exit_fileno()
        try:
            proc.feed("z" * 200000)
            proc.finish(5)
            self.assertIsNone(proc.poll())
            self.assertEqual(len(proc.stdout.read()), 200000)
            self.assertEqual(proc.wait(2), 5)
            self.assertEqual(os.read(fd, 1), b"")
            self.assertNotIn(proc, list(core._PIPE_WRITER._waiting.values()))
        finally:
            os.close(fd)
            proc.stdout.close()


class HubThreadTests(Base):
    def test_commands_and_scripts_start_no_thread_per_command(self):
        self.bind()
        env = self.env()
        env.execute("true")
        with Births() as births:
            for i in range(10):
                self.assertEqual(env.execute(f"echo {i}")["output"].strip(), str(i))
                code, out, _ = self.hub.run("d_pc", "echo run", str(self.root))
                self.assertEqual((code, out), (0, "run\n"))
                code, body, _ = core.run_script("d_pc", 'echo "$1"', ["s"], str(self.root))
                self.assertEqual((code, body), (0, "s\n"))
        self.assertEqual(births.per_command(), [])

    def test_guard_rpc_runs_inline(self):
        self.bind()
        token = core._GUARD.set(core.GuardBudget(time.monotonic() + 10, time.monotonic() + 20))
        try:
            with Births() as births:
                out = core.device_realpaths(core.resolve_session(self.session), [str(self.root / "f.txt")])
        finally:
            core._GUARD.reset(token)
        self.assertEqual(out, [str(self.root / "f.txt")])
        self.assertEqual(births.per_command(), [])

    def test_large_output_and_exit_code(self):
        self.bind()
        r = self.env().execute("head -c 300000 /dev/zero | tr '\\0' a; exit 4")
        self.assertEqual(r["returncode"], 4)
        self.assertEqual(r["output"], "a" * 300000)

    def test_run_times_out_and_kills(self):
        self.bind()
        code, out, _ = self.hub.run("d_pc", "sleep 30", str(self.root), timeout=0.3, wait_slack=0.2)
        self.assertEqual((code, out), (core.EXIT_KILLED, "timed out"))
        deadline = time.monotonic() + 5
        while not self.device.kills and time.monotonic() < deadline:
            time.sleep(0.02)
        self.assertTrue(self.device.kills)


if __name__ == "__main__":
    unittest.main()
