"""Follow a durable background log over one resumable device command."""
from __future__ import annotations

import json
import os
import shlex
import time

START_TIMEOUT = 10


_FOLLOW = r'''
import codecs, ctypes, json, os, select, sys

print("ready", flush=True)
if not select.select([0], [], [], 10)[0]:
    sys.exit(1)
(log, pid_file, exit_file), offset = json.loads(sys.stdin.readline())
with open(pid_file) as f:
    pid = int(f.read())
libc = ctypes.CDLL(None)
notify = libc.inotify_init1(os.O_CLOEXEC | os.O_NONBLOCK)
if notify < 0 or libc.inotify_add_watch(notify, os.fsencode(log), 2 | 4 | 1024 | 2048) < 0:
    sys.exit(1)
poll = select.poll()
poll.register(notify, select.POLLIN)
try:
    process = os.pidfd_open(pid)
except ProcessLookupError:
    process = None
else:
    poll.register(process, select.POLLIN)
decoder = codecs.getincrementaldecoder("utf-8")("replace")
with open(log, "rb", buffering=0) as stream:
    stream.seek(offset)
    print("armed", flush=True)
    events = []
    while True:
        done = process is None or any(fd == process for fd, _ in events)
        if any(fd == notify for fd, _ in events):
            os.read(notify, 65536)
        stat = os.stat(log)
        if not os.path.samestat(stat, os.fstat(stream.fileno())) or stat.st_size < stream.tell():
            sys.exit(1)
        while stream.tell() < stat.st_size or done:
            raw = stream.read(min(32768, stat.st_size - stream.tell()))
            if not raw and stream.tell() < stat.st_size:
                sys.exit(1)
            final = done and stream.tell() == stat.st_size
            text = decoder.decode(raw, final)
            end = stream.tell() - len(decoder.getstate()[0])
            code = None
            if final:
                try:
                    with open(exit_file) as f:
                        code = int(f.read())
                except FileNotFoundError:
                    code = -1
            if text or final:
                print(json.dumps([offset, end, code, text]), flush=True)
                offset = end
            if final:
                sys.exit(0)
        events = poll.poll()
'''
COMMAND = "exec python3 -IS -c " + shlex.quote(_FOLLOW)


class JobWatch:
    def __init__(self, channel, files, offset, wake):
        self.channel = channel
        self.deadline = time.monotonic() + START_TIMEOUT
        self.request = json.dumps([files, offset]) + "\n"
        self.pending = b""
        self.fd = channel.stdout.fileno()
        os.set_blocking(self.fd, False)
        self.wake = wake
        channel.proc.watch_output(wake)

    def read(self):
        from tools.process_registry_env_log import LogDelta

        if self.deadline is not None and time.monotonic() >= self.deadline:
            raise TimeoutError("device log watcher did not start")
        for _ in range(16):
            try:
                chunk = os.read(self.fd, 65536)
            except BlockingIOError:
                return
            if not chunk:
                raise EOFError("device stopped following the log")
            *lines, self.pending = (self.pending + chunk).split(b"\n")
            if len(self.pending) > 256 * 1024:
                raise ValueError("oversized device log frame")
            for line in lines:
                if self.request is not None:
                    if line != b"ready":
                        raise ValueError("device log watcher unavailable")
                    self.channel.send(self.request, timeout=5)
                    self.request = None
                    continue
                if self.deadline is not None:
                    if line != b"armed":
                        raise ValueError("device log watcher did not arm")
                    self.deadline = None
                    continue
                start, end, code, text = json.loads(line)
                if (type(start) is not int or type(end) is not int or not 0 <= end - start <= 32771
                        or not isinstance(text, str) or (code is not None and (type(code) is not int or not -1 <= code <= 255))):
                    raise ValueError("invalid device log frame")
                yield LogDelta(end, start, code, text)
        self.wake()

    def close(self):
        self.channel.proc.watch_output(None)
        self.channel.close()
