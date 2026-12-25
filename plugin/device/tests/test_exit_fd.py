"""A device command's exit fd: Hermes's terminal wait blocks on it instead of polling. Run inside the
Hermes runtime with scripts/test-plugin.sh."""
from __future__ import annotations

import os
import select
import sys
import threading
import time
import unittest
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
from test_core import core  # noqa: E402


def readable(fd: int, timeout: float) -> bool:
    return bool(select.select([fd], [], [], timeout)[0])


class ExitFdTests(unittest.TestCase):
    def test_turns_readable_at_exit_only(self):
        proc = core.DeviceProcess("r1", lambda: True)
        fds = [proc.exit_fileno() for _ in range(3)]
        try:
            proc.feed("out\n")
            self.assertFalse(any(readable(fd, 0.1) for fd in fds))
            self.assertIsNone(proc.poll())
            proc.finish(4)
            for fd in fds:
                self.assertTrue(readable(fd, 2))
                self.assertEqual(os.read(fd, 1), b"")
            self.assertEqual(proc.poll(), 4)
            self.assertEqual(proc.stdout.read(), "out\n")
        finally:
            for fd in fds:
                os.close(fd)
            proc.stdout.close()

    def test_after_exit_is_readable_at_once(self):
        proc = core.finished_process(2, "note")
        proc.wait(2)
        fd = proc.exit_fileno()
        try:
            self.assertTrue(readable(fd, 0))
            self.assertEqual(proc.poll(), 2)
        finally:
            os.close(fd)
            proc.stdout.close()

    def test_poll_reports_the_exit_once_the_fd_is_readable(self):
        for _ in range(50):
            proc = core.DeviceProcess("r2", lambda: True)
            fd = proc.exit_fileno()
            threading.Thread(target=proc.finish, args=(0,)).start()
            try:
                self.assertTrue(readable(fd, 2))
                self.assertEqual(proc.poll(), 0)
            finally:
                os.close(fd)
                proc.stdout.close()

    def test_terminal_wait_blocks_on_it_without_a_drain(self):
        try:
            from tools.environments import base_output
            from tools.environments.base_wait import _BlockingWait
            from tools.environments.fd_wait import open_exit_fd
        except ImportError:
            self.skipTest("this Hermes has no blocking terminal wait")
        proc = core.DeviceProcess("r3", lambda: True)
        fd = open_exit_fd(proc)
        if fd is None:
            self.skipTest("this Hermes does not ask a handle for its exit fd")
        os.close(fd)
        wait = _BlockingWait.open(proc)
        self.assertIsNotNone(wait)
        output = base_output._new_output_collector(proc, False)
        threading.Timer(0.2, lambda: (proc.feed("h\u00e9\n"), proc.finish(3))).start()
        start = time.monotonic()
        try:
            while not wait.exited:
                wait.wait_once(output, 5)
            wait.drain_after_exit(proc, output)
        finally:
            wait.close()
            proc.stdout.close()
        self.assertLess(time.monotonic() - start, 2)
        self.assertEqual((output.render(), proc.poll()), ("h\u00e9\n", 3))


if __name__ == "__main__":
    unittest.main()
