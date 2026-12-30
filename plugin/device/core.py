"""Shared state of the device plugin: connected devices, session bindings, lineage resolution,
the terminal backend and the server-side reader wrappers.

Loaded once per process under the fixed module name ``hermes_device_core`` so the agent half
(``__init__.py``) and the dashboard routes (``dashboard/plugin_api.py``) share one hub.
docs/protocol.md sections 3, 4, 8 and 9 are the normative description.
"""
from __future__ import annotations

import asyncio
import collections
import contextvars
import hashlib
import hmac
import importlib.util
import json
import logging
import os
import posixpath
import queue
import re
import selectors
import shlex
import sys
import tempfile
import threading
import time
import uuid
import weakref
from dataclasses import dataclass, field
from pathlib import Path
from typing import Any, Callable, Iterable, Optional

logger = logging.getLogger("hermes_device")

PLUGIN_ID = "device"
PLUGIN_VERSION = "0.32.86"

PROTOCOL_VERSION = 3
MIN_PROTOCOL_VERSION = 2
RESUME_VERSION = 3
TYPE_HELLO = "hello"
TYPE_WELCOME = "welcome"
TYPE_EXEC = "exec"
TYPE_KILL = "kill"
TYPE_OUTPUT = "output"
TYPE_EXIT = "exit"
TYPE_TRACE = "trace"
TYPE_TRACE_ACK = "trace_ack"
TYPE_DISK = "disk"  # Wire constant only: the hub consumes this frame before the device leg.
TYPE_PING = "ping"
TYPE_PONG = "pong"
TYPE_RESUME = "resume"
TYPE_EXEC_HANDOFF = "exec_handoff"
TYPE_KERNEL_INPUT = "kernel_input"
TYPE_BROWSER = "browser"
TYPE_BROWSER_RESULT = "browser_result"
TYPE_BROWSER_STATUS = "browser_status"
TYPE_BROWSER_START = "browser_start"

# Capabilities the plugin accepts from a device's hello (section 4.1).
CAPABILITY_BROWSER = "browser"
CAPABILITY_MCP = "mcp"
CAPABILITY_DETACH = "detach"
CAPABILITY_KERNEL_INPUT = "kernel_input"
TYPE_DETACH = "detach"
# Chunked binary file reads (section 4.11): file_stat and file_read, answered by file_result and,
# for a read, binary frames that start with the 32 ASCII bytes of the request id.
CAPABILITY_FILE_READ = "file_read"
CAPABILITY_CREATED = "created"
# A command whose scope outlives it (a background job) gets its trace in a later ``trace`` message (section 4.12).
CAPABILITY_LATE_TRACE = "late_trace"
CAPABILITY_LATE_TRACE_ACK = "late_trace_ack"
# Who started a command, and which command a process belongs to (section 4.13).
CAPABILITY_PROC_OWNER = "proc_owner"
# Remove a path without a command or a spool folder: works on a full disk (section 4.14).
CAPABILITY_FILE_REMOVE = "file_remove"
TYPE_FILE_REMOVE = "file_remove"
TYPE_PROC_OWNER = "proc_owner"
TYPE_PROC_OWNER_RESULT = "proc_owner_result"
MAX_PROC_OWNER_PIDS = 64
MAX_OWNER_FIELD = 200
PROC_OWNER_TIMEOUT_S = 10.0
TYPE_FILE_STAT = "file_stat"
TYPE_FILE_READ = "file_read"
TYPE_FILE_RESULT = "file_result"
FILE_READ_MAX_LENGTH = 16777216
FILE_FRAME_MAX = 262144
FILE_ID_LEN = 32
FILE_NOT_FOUND = "not_found"
FILE_NOT_REGULAR = "not_regular"
FILE_REFUSED = "refused"
FILE_CHANGED = "changed"
FILE_FAILED = "failed"
FILE_CANCELLED = "cancelled"
CAPABILITIES = frozenset({CAPABILITY_BROWSER, CAPABILITY_MCP, CAPABILITY_DETACH, CAPABILITY_FILE_READ,
                          CAPABILITY_CREATED, CAPABILITY_LATE_TRACE, CAPABILITY_LATE_TRACE_ACK,
                          CAPABILITY_PROC_OWNER, CAPABILITY_FILE_REMOVE, CAPABILITY_KERNEL_INPUT})

BROWSER_NOT_CONNECTED = "not_connected"
BROWSER_REFUSED = "refused"
BROWSER_TIMEOUT = "timeout"
BROWSER_CANCELLED = "cancelled"
BROWSER_FAILED = "failed"
BROWSER_DEFAULT_TIMEOUT_S = 60
BROWSER_MAX_TIMEOUT_S = 300
MAX_BROWSER_RESULT = 16_777_216
# MCP servers on the device (section 4.9).
TYPE_MCP = "mcp"
TYPE_MCP_RESULT = "mcp_result"
MCP_OP_LIST = "list"
MCP_OP_TOOLS = "tools"
MCP_OP_CALL = "call"
MCP_UNKNOWN_SERVER = "unknown_server"
MCP_UNAVAILABLE = "unavailable"
MCP_BUSY = "busy"
MCP_TOO_LARGE = "too_large"
MCP_TIMEOUT = "timeout"
MCP_CANCELLED = "cancelled"
MCP_FAILED = "failed"
MCP_REFUSED = "refused"
MCP_NOT_CONNECTED = "not_connected"
MCP_DEFAULT_TIMEOUT_S = 120
MCP_MAX_TIMEOUT_S = 3600
MAX_MCP_RESULT = 16_777_216
MAX_MCP_REQUEST = 4_194_304
MCP_SERVER_RE = re.compile(r"[a-z0-9][a-z0-9_-]{0,31}")
# How long past its timeout the plugin waits for a browser_result before it gives up and kills it.
BROWSER_SLACK_S = 10.0

CLOSE_PROTOCOL_ERROR = 1002
CLOSE_SERVICE_RESTART = 1012
CLOSE_UNAUTHORIZED = 4401
CLOSE_ASSERTION_REFUSED = 4403
CLOSE_PING_TIMEOUT = 4408
CLOSE_REPLACED = 4409
CLOSE_UNSUPPORTED_VERSION = 4426
CLOSE_UNSUPPORTED_PLATFORM = 4427
# The Windows shells a device may name in hello.shell (internal/winshell). A Windows device with
# another shell gets CLOSE_UNSUPPORTED_PLATFORM. Its wire paths are those of its bash: /c/Users/x
# for Git Bash (also under powershell), /mnt/c/Users/x for WSL.
SHELL_GIT_BASH, SHELL_POWERSHELL, SHELL_WSL = "git-bash", "powershell", "wsl"
WINDOWS_SHELLS = (SHELL_GIT_BASH, SHELL_POWERSHELL, SHELL_WSL)
CLOSE_BACKEND_UNAVAILABLE = 4502

EXIT_REFUSED = 126
EXIT_REFUSAL_REPORTED = 1
ROOTS_REFUSAL = "outside the allowed roots"
_MISSING_DIR_REFUSALS = ("no such file or directory", "not a directory", "cannot find the path")


def is_missing_dir_refusal(error: Optional[str]) -> bool:
    """True when a device refused a command because its working directory is not there (the device
    names the cause after \"working directory\"); the command did not run."""
    text = (error or "").lower()
    return "working directory" in text and any(m in text for m in _MISSING_DIR_REFUSALS)
EXIT_KILLED = 130
EXIT_LOST = 255
# The structured answer to "did this command run?": a result dict's ``not_run`` field and a
# DeviceProcess's ``not_run`` attribute carry it when the command never reached a device because the
# device is not connected. Callers read this, never the words of the message.
NOT_RUN_DEVICE_OFFLINE = "device_offline"
EXIT_REASON_OOM = "oom"
# The exit message's "trace": what the talaria-fstrack helper saw the command's own processes create
# (docs/protocol.md section 4.12).
TRACE_MODES = ("lsm", "fentry")
MAX_TRACED_PATHS = 500
MAX_LATE_TRACES = 256
MAX_TRACE_PATH = 4096


def _count(value: Any) -> int:
    return value if isinstance(value, int) and not isinstance(value, bool) and value >= 0 else 0


def parse_trace(raw: Any) -> Optional[dict]:
    """A device's ``trace`` of a command's created paths, checked field by field: ``{"mode", "created": [{"path",
    "dir", "size", "uid", "sudo"}], "more", "lost", "incomplete"}``. None when it is not a well-formed trace. Entries that are not
    absolute paths (or hold a NUL or a newline) are skipped; more than MAX_TRACED_PATHS count in ``more``."""
    if not isinstance(raw, dict) or raw.get("mode") not in TRACE_MODES or not isinstance(raw.get("created"), list):
        return None
    created: list[dict] = []
    more = _count(raw.get("more"))
    for item in raw["created"]:
        path = item.get("path") if isinstance(item, dict) else None
        if not isinstance(path, str) or not path.startswith("/") or len(path) > MAX_TRACE_PATH \
                or any(c in path for c in "\x00\n\r"):
            continue
        if len(created) >= MAX_TRACED_PATHS:
            more += 1
            continue
        uid = item.get("uid")
        created.append({"path": path, "dir": item.get("dir") is True, "size": _count(item.get("size")),
                        "uid": uid if isinstance(uid, int) and not isinstance(uid, bool) and uid >= 0 else -1,
                        "sudo": item.get("sudo") is True})
    return {"mode": raw["mode"], "created": created, "more": more, "lost": _count(raw.get("lost")),
            "incomplete": raw.get("incomplete") is True, "vanished": _parse_vanished(raw.get("vanished"))}


def _parse_vanished(raw: Any) -> list[dict]:
    """The trace's ``vanished``: top-most paths the command's processes made and removed again before it ended,
    ``[{"path", "uid"}]``, checked like ``created`` (a path that is not absolute or holds a NUL or a newline is
    skipped)."""
    out: list[dict] = []
    for item in raw if isinstance(raw, list) else ():
        path = item.get("path") if isinstance(item, dict) else None
        if not isinstance(path, str) or not path.startswith("/") or len(path) > MAX_TRACE_PATH \
                or any(c in path for c in "\x00\n\r"):
            continue
        if len(out) >= MAX_TRACED_PATHS:
            break
        uid = item.get("uid")
        out.append({"path": path, "uid": uid if isinstance(uid, int) and not isinstance(uid, bool) and uid >= 0 else -1})
    return out


def with_trace(result: Any, trace: Optional[dict]) -> Any:
    """The command's result with its trace: ``trace`` ({"mode", "more", "lost"}) and ``created_paths``, the traced
    paths with source ``trace`` (Hermes's tools/created_paths.py). Without a trace the result is unchanged."""
    if not trace or not isinstance(result, dict):
        return result
    return {**result, "trace": {k: trace[k] for k in ("mode", "more", "lost", "incomplete")},
            "created_paths": [{**c, "source": "trace"} for c in trace["created"]],
            "vanished_paths": [{**v, "source": "trace"} for v in trace.get("vanished") or ()]}


PING_INTERVAL_S = 25
PING_TIMEOUT_S = 15
HELLO_TIMEOUT_S = 10
SILENCE_TIMEOUT_S = 60
DEFAULT_GRACE_S = 120
MAX_GRACE_S = 3600
DEFAULT_RECONNECT_WAIT_S = 60
MAX_RECONNECT_WAIT_S = 600
# A tool call waits for a device that dropped (or, in a new gateway, has not come back yet) this
# recently; one that has been away longer fails at once.
RECONNECT_RECENT_S = 600

# The assertion ``sub`` of a hub service device, such as the sandbox (protocol.md section 7.3).
SERVICE_USER = "service"

# Where the dashboard mounts the plugin's HTTP routes (section 9).
PLUGIN_BASE = "/api/plugins/device"
PLUGIN_EXEC_PATH = "/api/plugins/device/ws"
ACP_HOST_PATH = "/acp"
ACP_HOST_USAGE_PATH = "/usage"
# acp-host adds this _meta member, {"dir": <binding dir>}, to session/load and session/resume results
# (docs/protocol.md 6.2); the plugin only keeps the name in step with Go.
ACP_BINDING_META = "deviceBinding"

# The image this Hermes runs, reported as welcome.hermes_image (protocol.md section 4.1).
IMAGE_REPOSITORY_ENV = "HERMES_IMAGE_REPOSITORY"
IMAGE_TAG_ENV = "HERMES_IMAGE_TAG"
# The upstream image a patched image builds on, reported as welcome.hermes_base_image, so that a
# device can run that upstream build's client when it cannot pull the patched image.
BASE_IMAGE_ENV = "HERMES_BASE_IMAGE"
MAX_HERMES_IMAGE = 512

SEND_TIMEOUT_S = 15.0
# A cleanup's send (snapshot removal) gives up sooner: nothing waits for it, and the next one queues behind it.
CLEANUP_SEND_TIMEOUT_S = 3.0
MAX_LINEAGE_HOPS = 100
BINDINGS_VERSION = 2
MAX_DIR_ENTRIES = 500
MAX_READ_BYTES = 16 * 1024 * 1024
DEFAULT_FALLBACK_ROOT = "/work"

STATE_BOUND = "bound"
STATE_NEVER_BOUND = "never_bound"
STATE_FAIL_CLOSED = "fail_closed"

DEVICE_ID_RE = re.compile(r"[A-Za-z0-9_-]{1,64}")
FILE_AND_COMMAND_TOOLS = frozenset({
    "terminal", "process_manage", "read_terminal", "close_terminal", "read_file", "write_file", "patch",
    "search_files", "execute_code"})
FILE_PATH_TOOLS = ("read_file", "write_file", "patch", "search_files")
POD_ONLY_TOOLS = frozenset({"cronjob_manage", "kanban_create", "kanban_schedule", "kanban_unblock"})
# A cron run is a never-bound session, so with ``fallback: device`` its tools run on the sandbox.
# Sandbox and bound sessions may then schedule jobs, but not the job fields that run or fetch on
# the pod itself.
CRON_TOOL = "cronjob_manage"
CRON_POD_ARGS = ("script", "monitor", "monitor_script", "monitor_url", "no_agent", "workdir")
# The stored job fields that run or fetch on the pod, and the actions that may still act on such a
# job from a device or sandbox session.
CRON_JOB_POD_FIELDS = ("script", "monitor_script", "monitor_url", "no_agent", "workdir")
CRON_SAFE_ACTIONS = frozenset({"create", "list", "remove", "pause", "cancel"})
_BOM = "\ufeff"


class DeviceError(Exception):
    """A request the plugin cannot carry out (unknown device, offline, refused dir)."""


class BrowserError(DeviceError):
    """A browser request that did not succeed. ``code`` is a browser_result code."""

    def __init__(self, code: str, message: str):
        super().__init__(message)
        self.code = code


class MCPError(DeviceError):
    """An MCP request to a device failed; ``code`` is one of the MCP_* codes."""

    def __init__(self, code: str, message: str):
        super().__init__(message)
        self.code = code


class LineageError(Exception):
    """The session lineage could not be read completely."""


def _load_sibling(module_name: str, file_name: str):
    module = sys.modules.get(module_name)
    if module is None:
        spec = importlib.util.spec_from_file_location(module_name, Path(__file__).with_name(file_name))
        module = importlib.util.module_from_spec(spec)
        sys.modules[module_name] = module
        spec.loader.exec_module(module)
    return module


assertion = _load_sibling("hermes_device_assertion", "assertion.py")
job_watch = _load_sibling("hermes_device_job_watch", "job_watch.py")


# --- settings ---------------------------------------------------------------------------------

def _config() -> dict[str, Any]:
    try:
        from hermes_cli.config import load_config_readonly
        return load_config_readonly() or {}
    except Exception:
        logger.debug("device: config not readable", exc_info=True)
        return {}


def settings() -> dict[str, Any]:
    """``plugins.entries.device.settings`` from config.yaml, or ``{}``."""
    entry = ((_config().get("plugins") or {}).get("entries") or {}).get(PLUGIN_ID) or {}
    value = entry.get("settings") if isinstance(entry, dict) else None
    return value if isinstance(value, dict) else {}


def backend_id() -> str:
    value = settings().get("backend_id")
    return value if isinstance(value, str) else ""


def placeholder() -> str:
    """The configured placeholder directory, normalized, or "" when unset."""
    value = settings().get("placeholder")
    if not isinstance(value, str) or not value.strip():
        return ""
    return os.path.realpath(os.path.expanduser(value.strip()))


def fallback() -> str:
    """``local``, ``refuse`` or ``device`` (section 8.1). A bad value refuses never-bound sessions."""
    value = settings().get("fallback", "local")
    if value in ("local", "refuse"):
        return value
    if value == "device":
        if fallback_device():
            return value
        logger.error("device: fallback device needs the fallback_device setting; refusing never-bound sessions")
        return "refuse"
    logger.error("device: fallback %r is not local, refuse or device; refusing never-bound sessions", value)
    return "refuse"


def fallback_device() -> str:
    """The sandbox device (id or name) that never-bound sessions run on with ``fallback: device``."""
    value = settings().get("fallback_device")
    return value.strip() if isinstance(value, str) else ""


def fallback_root() -> str:
    """The sandbox directory that holds one working directory per session lineage, or "" when
    the setting is not an absolute path."""
    value = settings().get("fallback_root", DEFAULT_FALLBACK_ROOT)
    if not isinstance(value, str) or not posixpath.isabs(value.strip()):
        logger.error("device: fallback_root %r is not an absolute path; never-bound sessions fail closed", value)
        return ""
    return posixpath.normpath(value.strip())


def grace_seconds() -> float:
    """How long a dropped version 3 leg keeps its pending commands for a resume (section 4.7).
    0 turns resume off."""
    value = settings().get("grace_seconds", DEFAULT_GRACE_S)
    if isinstance(value, bool) or not isinstance(value, (int, float)) or value < 0:
        logger.error("device: grace_seconds %r is not a number of seconds; using %d", value, DEFAULT_GRACE_S)
        return float(DEFAULT_GRACE_S)
    return float(min(value, MAX_GRACE_S))


def reconnect_wait_seconds() -> float:
    """How long a tool call waits for its device to reconnect before it fails with "not
    connected". 0 fails at once."""
    value = settings().get("reconnect_wait_seconds", DEFAULT_RECONNECT_WAIT_S)
    if isinstance(value, bool) or not isinstance(value, (int, float)) or value < 0:
        logger.error("device: reconnect_wait_seconds %r is not a number of seconds; using %d", value,
                     DEFAULT_RECONNECT_WAIT_S)
        return float(DEFAULT_RECONNECT_WAIT_S)
    return float(min(value, MAX_RECONNECT_WAIT_S))


def _hook_timeout() -> float:
    """Hermes's ``plugins.hook_callback_timeout``; 0 when hooks run without one."""
    try:
        from hermes_cli.plugins import _resolve_hook_callback_timeout
        return max(0.0, float(_resolve_hook_callback_timeout()))
    except Exception:
        return 30.0


def dev_static_tokens() -> bool:
    return settings().get("dev_static_tokens") is True


def device_write_roots() -> list[str]:
    roots = settings().get("device_write_roots") or []
    return [r for r in roots if isinstance(r, str) and r] if isinstance(roots, list) else []


def terminal_cwd() -> str:
    term = _config().get("terminal") or {}
    value = term.get("cwd") if isinstance(term, dict) else None
    return value if isinstance(value, str) else ""


def configured_devices() -> dict[str, str]:
    """Dev mode: device name -> static token. ``token_env`` names an env var holding it."""
    out: dict[str, str] = {}
    devices = settings().get("devices") or {}
    if not isinstance(devices, dict):
        return out
    for name, spec in devices.items():
        if not isinstance(spec, dict):
            continue
        token = spec.get("token") or (os.environ.get(spec["token_env"], "") if spec.get("token_env") else "")
        if isinstance(token, str) and len(token) >= 16:
            out[str(name)] = token
        else:
            logger.warning("device: %s has no token of at least 16 characters; ignored", name)
    return out


def authenticate_static(name: str, token: str) -> bool:
    expected = configured_devices().get(name)
    return bool(expected) and hmac.compare_digest(expected.encode(), (token or "").encode())


def hermes_home() -> Path:
    from hermes_constants import get_hermes_home
    return Path(get_hermes_home())


def hermes_version() -> str:
    try:
        from hermes_cli.version_info import get_version_info
        base = get_version_info().base_version
    except Exception:
        return "unknown"
    return base if base.startswith("v") or base == "unknown" else f"v{base}"


def hermes_image() -> str:
    """The image reference of this Hermes from HERMES_IMAGE_REPOSITORY and HERMES_IMAGE_TAG, or "".
    The tag may carry the digest (``v0.23.1@sha256:...``) or be only the digest (``sha256:...``)."""
    repo = os.environ.get(IMAGE_REPOSITORY_ENV, "").strip()
    tag = os.environ.get(IMAGE_TAG_ENV, "").strip()
    if not repo or not tag:
        return ""
    if tag.startswith("@"):
        ref = repo + tag
    elif tag.startswith("sha256:"):
        ref = f"{repo}@{tag}"
    else:
        ref = f"{repo}:{tag}"
    if len(ref) > MAX_HERMES_IMAGE or not ref.isprintable() or any(c.isspace() for c in ref):
        logger.warning("device: %s and %s do not form an image reference; not reported",
                       IMAGE_REPOSITORY_ENV, IMAGE_TAG_ENV)
        return ""
    return ref


def hermes_base_image() -> str:
    """The upstream image reference from HERMES_BASE_IMAGE, or "" when it is unset or not pinned
    by digest."""
    ref = os.environ.get(BASE_IMAGE_ENV, "").strip()
    if not ref:
        return ""
    if len(ref) > MAX_HERMES_IMAGE or not ref.isprintable() or any(c.isspace() for c in ref) or "@sha256:" not in ref:
        logger.warning("device: %s is not an image reference pinned by digest; not reported", BASE_IMAGE_ENV)
        return ""
    return ref


# --- hub public keys --------------------------------------------------------------------------

_VERIFIER = assertion.Verifier()
_KEY_CACHE: dict[str, Any] = {"text": None, "keys": []}
_KEY_LOCK = threading.Lock()

# The default env var of the hub public keys, and its name before the rename of hermes-device to talaria,
# still read (with one warning) when the new one is unset.
HUB_KEY_ENV = "TALARIA_HUB_PUBLIC_KEY"
LEGACY_HUB_KEY_ENV = "HERMES_DEVICE_HUB_PUBLIC_KEY"
_KEY_ENV_WARNED: list = []


def hub_key_text() -> Optional[bytes]:
    s = settings()
    path = s.get("hub_public_key_file")
    if isinstance(path, str) and path:
        try:
            return Path(os.path.expanduser(path)).read_bytes()
        except OSError as exc:
            logger.error("device: cannot read hub_public_key_file %s: %s", path, exc)
            return None
    env_name = s.get("hub_public_key_env") or HUB_KEY_ENV
    value = os.environ.get(str(env_name))
    if not value and env_name == HUB_KEY_ENV:
        value = os.environ.get(LEGACY_HUB_KEY_ENV)
        if value and not _KEY_ENV_WARNED:
            _KEY_ENV_WARNED.append(True)
            logger.warning("device: the environment variable %s is deprecated; use %s. A later release stops "
                           "reading it.", LEGACY_HUB_KEY_ENV, HUB_KEY_ENV)
    return value.encode("utf-8", errors="surrogatepass") if value else None


def verifier() -> Any:
    """The process-wide verifier with the currently configured keys (re-read on every call, so a
    rotated key file takes effect without a restart; the nonce cache is kept)."""
    text = hub_key_text()
    with _KEY_LOCK:
        if text != _KEY_CACHE["text"]:
            keys: list = []
            if text is not None:
                try:
                    keys = assertion.parse_public_keys(text)
                except assertion.Refused as exc:
                    logger.error("device: hub public keys refused: %s", exc)
            _KEY_CACHE.update(text=text, keys=keys)
        _VERIFIER.keys = list(_KEY_CACHE["keys"])
    return _VERIFIER


def move_path(session_id: str) -> str:
    """The ``htp`` of a move assertion: the PUT binding route of the session, with the session
    id as it is, not escaped (section 9, move rules)."""
    return f"{PLUGIN_BASE}/sessions/{session_id}/binding"


def verify_move(session_id: str, device_id: str, directory: str, token: Any) -> Any:
    """Check the hub's move assertion of a PUT binding (section 9, move rules) and return its
    claims. Raises :class:`BindError` 403 ``move_refused`` unless the hub signed it for this
    backend, this session, this device and this folder in the last 30 seconds, it was not used
    before, and the device, when connected, belongs to the assertion's user."""
    if not isinstance(token, str) or not token:
        raise BindError(403, "move_refused", "the move assertion is missing")
    want = assertion.Expect(audience=backend_id(), leg=assertion.LEG_MOVE, method="PUT",
                            path=move_path(session_id))
    try:
        claims = verifier().verify(token, want)
    except assertion.Refused as exc:
        logger.warning("device: move assertion refused for session %s: %s", session_id, exc)
        raise BindError(403, "move_refused", f"the move assertion was refused ({exc.kind})") from None
    for name, got, expected in (("session_id", claims.session_id, session_id),
                                ("device_id", claims.device_id, device_id), ("dir", claims.dir, directory)):
        if got != expected:
            logger.warning("device: move assertion for session %s names another %s", session_id, name)
            raise BindError(403, "move_refused", f"the move assertion names another {name}")
    conn = hub().device(device_id)
    if conn is not None and conn.user != claims.sub:
        logger.warning("device: move assertion for session %s: device %s belongs to another user",
                       session_id, device_id)
        raise BindError(403, "move_refused", "the device belongs to another hub user")
    return claims


# --- process handle ---------------------------------------------------------------------------

_PIPE_OUTPUT_LIMIT = 16 << 20
_PIPE_WRITE_SIZE = 64 << 10


class _PipeWriter:
    """One daemon thread writes the output pipes of all device commands."""

    def __init__(self):
        self._lock = threading.Lock()
        self._waiting: dict[int, "DeviceProcess"] = {}
        self._selector: Optional[selectors.BaseSelector] = None
        self._wake_r = self._wake_w = -1

    def watch(self, proc: "DeviceProcess", fd: int) -> None:
        with self._lock:
            if self._selector is None:
                self._selector = selectors.DefaultSelector()
                self._wake_r, self._wake_w = os.pipe()
                os.set_blocking(self._wake_w, False)
                self._selector.register(self._wake_r, selectors.EVENT_READ)
                threading.Thread(target=self._run, name="device-pipe-writer", daemon=True).start()
            self._waiting[fd] = proc
        self._wake()

    def forget(self, proc: "DeviceProcess", fd: int) -> None:
        with self._lock:
            if self._waiting.get(fd) is proc:
                del self._waiting[fd]

    def _wake(self) -> None:
        try:
            os.write(self._wake_w, b"x")
        except BlockingIOError:
            pass

    def _sync(self, registered: dict[int, "DeviceProcess"]) -> None:
        with self._lock:
            wanted = dict(self._waiting)
        for fd in [fd for fd, proc in registered.items() if wanted.get(fd) is not proc]:
            try:
                self._selector.unregister(fd)
            except (KeyError, ValueError, OSError):
                pass
            del registered[fd]
        for fd, proc in wanted.items():
            if fd in registered:
                continue
            try:
                self._selector.register(fd, selectors.EVENT_WRITE)
                registered[fd] = proc
            except (KeyError, ValueError, OSError):
                proc._pipe_failed()

    def _run(self) -> None:
        registered: dict[int, DeviceProcess] = {}
        while True:
            self._sync(registered)
            for key, _ in self._selector.select():
                if key.fd == self._wake_r:
                    os.read(self._wake_r, 4096)
                    continue
                registered[key.fd]._writable()


_PIPE_WRITER = _PipeWriter()


class DeviceProcess:
    """ProcessHandle for one command running on a device. The shared writer feeds output into a
    pipe in order; :meth:`exit_fileno` lets the terminal wait block on exit too. With ``capture``
    there is no pipe: the output is kept for :meth:`captured`.

    Hermes's process registry can adopt it as a background process (section 8.4). It has no
    host process, so ``pid`` is None, and it has no stdin or stderr pipe."""

    pid = None
    stdin = None
    stderr = None

    def __init__(self, request_id: str, kill_fn: Callable[[], bool],
                 detach_fn: Optional[Callable[[], bool]] = None, capture: bool = False):
        self.request_id = request_id
        self.kernel_user: Optional[str] = None
        self._kill_fn = kill_fn
        self._detach_fn = detach_fn
        # Output bytes (UTF-8) received so far; a resume asks the device for the rest.
        self.received = 0
        self._capture: Optional[list[str]] = [] if capture else None
        if capture:
            self._stdout = None
            self._write_fd = -1
        else:
            read_fd, self._write_fd = os.pipe()
            os.set_blocking(self._write_fd, False)
            self._stdout = os.fdopen(read_fd, "r", encoding="utf-8", errors="replace")
        self._unwritten: collections.deque[bytes | bytearray] = collections.deque()
        self._queued_bytes = 0
        self._write_offset = 0
        self._exit: Optional[int] = None
        self._returncode: Optional[int] = None
        self._done = threading.Event()
        self._finished = False
        self.refused = False
        self.not_run = ""  # NOT_RUN_DEVICE_OFFLINE when the command never reached the device
        self.error = ""
        self.cwd = ""
        self.created: list[dict] = []
        self.trace: Optional[dict] = None
        # Called with the parsed trace when it comes after the exit (a background job's), see on_message.
        self.late: Optional[Callable[[dict], None]] = None
        self.late_durable = False
        self._lock = threading.Lock()
        self._exit_writers: list[int] = []
        self._output_wake: Optional[Callable[[], None]] = None

    def watch_output(self, wake: Optional[Callable[[], None]]) -> None:
        with self._lock:
            self._output_wake = wake

    def feed(self, data: str) -> bool:
        """Queue output, or report that admitting it would exceed the command's backlog limit."""
        if not data:
            return True
        with self._lock:
            if self._finished:
                return True
            if self._capture is not None:
                self._capture.append(data)
            elif self._write_fd >= 0:
                chunk = data.encode("utf-8", errors="replace")
                if self._queued_bytes + len(chunk) > _PIPE_OUTPUT_LIMIT:
                    return False
                self._enqueue_locked(chunk)
            return True

    def _enqueue_locked(self, chunk: bytes) -> None:
        if self._write_fd < 0:
            return
        idle = not self._unwritten
        if idle and len(chunk) <= _PIPE_WRITE_SIZE and not os.get_blocking(self._write_fd):
            try:
                written = os.write(self._write_fd, chunk)
            except BlockingIOError:
                pass
            except OSError:
                self._close_pipe_locked()
                return
            else:
                if self._output_wake is not None:
                    self._output_wake()
                if written == len(chunk):
                    return
                chunk = chunk[written:]
        for offset in range(0, len(chunk), _PIPE_WRITE_SIZE):
            part = chunk[offset:offset + _PIPE_WRITE_SIZE]
            tail = self._unwritten[-1] if len(self._unwritten) > 1 else None
            if isinstance(tail, bytearray) and len(tail) + len(part) <= _PIPE_WRITE_SIZE:
                tail.extend(part)
            else:
                self._unwritten.append(bytearray(part) if len(part) < _PIPE_WRITE_SIZE else part)
        self._queued_bytes += len(chunk)
        if idle:
            _PIPE_WRITER.watch(self, self._write_fd)

    def feed_at(self, data: str, offset: Any) -> bool:
        """Feed a version 3 output chunk that starts at byte ``offset`` of the command's output:
        skip bytes already received, and note bytes the device no longer had."""
        raw = data.encode("utf-8", errors="surrogatepass")
        if isinstance(offset, bool) or not isinstance(offset, int) or offset < 0:
            offset = self.received
        if offset > self.received:
            if not self.feed(f"\n[talaria: {offset - self.received} bytes of output were lost while the device "
                             f"was disconnected]\n"):
                return False
        elif offset < self.received:
            raw = raw[self.received - offset:]
            offset = self.received
        if raw and not self.feed(raw.decode("utf-8", errors="replace")):
            return False
        self.received = max(self.received, offset + len(raw))
        return True

    def finish(self, code: int, note: str = "") -> None:
        with self._lock:
            if self._finished:
                return
            if note:
                note = note if note.endswith("\n") else note + "\n"
                if self._capture is not None:
                    self._capture.append(note)
                else:
                    self._enqueue_locked(note.encode("utf-8", errors="replace"))
            self._finished = True
            self._exit = int(code)
            writers = self._complete_locked()
        self._close_writers(writers)

    def _complete_locked(self) -> list[int]:
        if self._unwritten or not self._finished or self._done.is_set():
            return []
        self._close_pipe_locked()
        self._returncode = self._exit
        self._done.set()
        if self._output_wake is not None:
            self._output_wake()
        writers, self._exit_writers = self._exit_writers, []
        return writers

    def _close_pipe_locked(self) -> None:
        if self._write_fd >= 0:
            _PIPE_WRITER.forget(self, self._write_fd)
            try:
                os.close(self._write_fd)
            except OSError:
                pass
            self._write_fd = -1

    def _pipe_failed(self) -> None:
        with self._lock:
            self._unwritten.clear()
            self._queued_bytes = 0
            self._close_pipe_locked()
            writers = self._complete_locked()
        self._close_writers(writers)

    def _writable(self) -> None:
        with self._lock:
            if not self._unwritten:
                return
            fd = self._write_fd
            data = self._unwritten[0]
            offset = self._write_offset
        try:
            n = os.write(fd, memoryview(data)[offset:offset + _PIPE_WRITE_SIZE])
        except BlockingIOError:
            return
        except OSError:
            self._pipe_failed()
            return
        with self._lock:
            if self._output_wake is not None:
                self._output_wake()
            self._write_offset += n
            self._queued_bytes -= n
            if self._write_offset == len(data):
                self._unwritten.popleft()
                self._write_offset = 0
            if not self._unwritten:
                _PIPE_WRITER.forget(self, fd)
            writers = self._complete_locked()
        self._close_writers(writers)

    @staticmethod
    def _close_writers(writers: list[int]) -> None:
        for fd in writers:
            try:
                os.close(fd)
            except OSError:
                pass

    def drained(self) -> bool:
        """Whether every output byte fed so far is in the pipe (or was dropped with a closed reader)."""
        with self._lock:
            return not self._unwritten

    def captured(self) -> str:
        with self._lock:
            return "".join(self._capture or ())

    @property
    def stdout(self):
        return self._stdout

    @property
    def returncode(self) -> Optional[int]:
        return self._returncode

    def poll(self) -> Optional[int]:
        return self._returncode if self._done.is_set() else None

    def wait(self, timeout: Optional[float] = None) -> Optional[int]:
        self._done.wait(timeout=timeout)
        return self._returncode

    def exit_fileno(self) -> int:
        """A new fd, the caller's to close, that turns readable (EOF) once :meth:`poll` reports the
        exit: Hermes's terminal wait blocks on it with the output pipe, with no drain thread or poll."""
        read_fd, write_fd = os.pipe()
        with self._lock:
            if not self._done.is_set():
                self._exit_writers.append(write_fd)
                return read_fd
        os.close(write_fd)
        return read_fd

    def kill(self) -> None:
        if not self._kill_fn():
            self.finish(EXIT_KILLED, "[device offline; command abandoned]")

    def detach(self) -> bool:
        """Ask the device to lift its own timeout of the command (section 4.10). False when the
        device does not offer ``detach``, the command is not running there, or the send failed."""
        return self.poll() is None and self._detach_fn is not None and self._detach_fn()


def format_bytes(n: int) -> str:
    """Bytes as GiB or MiB with at most one decimal, for example 1.5 GiB."""
    for unit, size in (("GiB", 1 << 30), ("MiB", 1 << 20), ("KiB", 1 << 10)):
        if n >= size:
            return f"{n / size:.1f}".removesuffix(".0") + " " + unit
    return f"{n} bytes"


def oom_note(memory_max: Any) -> str:
    """The note the model sees for a command the device's kernel killed for memory (exit reason
    ``oom``, docs/protocol.md section 4.4)."""
    if isinstance(memory_max, int) and not isinstance(memory_max, bool) and memory_max > 0:
        return (f"[killed: out of memory (limit {format_bytes(memory_max)}). The command used more memory than "
                f"the device allows one command, so the device stopped it; use less memory, for example by "
                f"narrowing a search]")
    return ("[killed: out of memory. The device ran out of memory and stopped the command; use less memory, "
            "for example by narrowing a search]")


def finished_process(code: int, note: str, *, not_run: str = "") -> DeviceProcess:
    proc = DeviceProcess(uuid.uuid4().hex, lambda: False)
    proc.not_run = not_run
    proc.finish(code, note)
    return proc


# --- connections --------------------------------------------------------------------------------

@dataclass
class DeviceConn:
    """One connected device. ``send_text`` and ``close`` coroutines run on ``loop``."""

    device_id: str
    name: str
    send_text: Callable[[str], Any]
    loop: asyncio.AbstractEventLoop
    roots: list[str]
    tmp_dir: str
    home: str = ""
    # The device's pwd -P of home, once device_homes has asked for it; "" when it could not tell.
    real_home: Optional[str] = None
    hostname: str = ""
    os: str = ""
    arch: str = ""
    shell: str = ""
    client_version: str = ""
    close: Optional[Callable[[int, str], Any]] = None
    # The hub user the device belongs to (the assertion ``sub``; SERVICE_USER for a service
    # device, "" in dev mode).
    user: str = ""
    # The negotiated exec leg protocol version (section 4.1).
    version: int = MIN_PROTOCOL_VERSION
    # The capabilities both sides accepted (section 4.1).
    capabilities: frozenset = frozenset()
    # The device's last browser_status, without its type.
    browser: dict = field(default_factory=dict)
    # Browser requests waiting for their browser_result. They never wait for a resume.
    browser_calls: dict[str, "BrowserCall"] = field(default_factory=dict)
    # The MCP servers the device's config lists (section 4.9), with CAPABILITY_MCP.
    mcp_servers: tuple = ()
    # MCP requests waiting for their mcp_result. They never wait for a resume.
    mcp_calls: dict[str, "BrowserCall"] = field(default_factory=dict)
    # File stats and reads waiting for their file_result and binary frames (files.py), by id.
    file_ops: dict = field(default_factory=dict)
    connected_at: float = field(default_factory=time.time)
    conn_id: str = field(default_factory=lambda: uuid.uuid4().hex)
    standby_until: float = 0.0
    pending: dict[str, DeviceProcess] = field(default_factory=dict)
    lock: threading.Lock = field(default_factory=threading.Lock)

    def send(self, msg: dict, timeout: float = SEND_TIMEOUT_S) -> None:
        """Thread-safe send from any thread except the loop's own."""
        try:
            running = asyncio.get_running_loop()
        except RuntimeError:
            running = None
        if running is self.loop:
            raise DeviceError("device send called on the event loop thread")
        fut = asyncio.run_coroutine_threadsafe(self.send_text(json.dumps(msg)), self.loop)
        try:
            fut.result(timeout=timeout)
        except BaseException:
            fut.cancel()
            raise

    @property
    def windows(self) -> bool:
        return str(self.os or "").lower() == "windows"

    def within_roots(self, path: str) -> bool:
        fold = self.windows
        return any(is_under(path, r, fold) for r in self.roots)

    def info(self) -> dict:
        out = {"device_id": self.device_id, "name": self.name, "hostname": self.hostname, "os": self.os,
               "arch": self.arch, "home": self.home, "roots": list(self.roots),
               "client_version": self.client_version, "connected_at": int(self.connected_at),
               "capabilities": sorted(self.capabilities)}
        if str(self.os or "").lower() == "windows":
            out["shell"] = self.shell
        if CAPABILITY_BROWSER in self.capabilities:
            out["browser"] = dict(self.browser) or {"connected": False}
        if CAPABILITY_MCP in self.capabilities:
            out["mcp_servers"] = list(self.mcp_servers)
        return out


class BrowserCall:
    """One browser or MCP request waiting for its browser_result or mcp_result."""

    def __init__(self, request_id: str):
        self.request_id = request_id
        self._done = threading.Event()
        self.ok = False
        self.result: Any = None
        self.code = ""
        self.error = ""

    def finish(self, ok: bool, result: Any = None, code: str = "", error: str = "") -> None:
        if self._done.is_set():
            return
        self.ok, self.result, self.code, self.error = ok, result, code, error
        self._done.set()

    def wait(self, timeout: float) -> bool:
        return self._done.wait(timeout)


_DRIVE_PATH = re.compile(r"^([A-Za-z]):(?:[\\/](.*))?$")


def device_path(path: str) -> str:
    """The wire form of a device path: ``C:\\Users\\x`` and ``C:/Users/x`` become ``/c/Users/x``,
    backslashes become slashes, and the result is normalised without a trailing slash."""
    path = str(path or "")
    m = _DRIVE_PATH.match(path)
    if m:
        path = "/" + m.group(1).lower() + "/" + (m.group(2) or "")
    return posixpath.normpath(path.replace("\\", "/"))


def is_under(path: str, root: str, fold: bool = False) -> bool:
    """Whether ``path`` is ``root`` or inside it. With ``fold`` (a Windows device, whose file system
    ignores case) both are compared in the wire form of :func:`device_path` and case-folded."""
    if fold:
        path, root = device_path(path).lower(), device_path(root).lower()
    else:
        path, root = posixpath.normpath(path), posixpath.normpath(root)
    return path == root or path.startswith(root.rstrip("/") + "/")


# --- bindings ---------------------------------------------------------------------------------

@dataclass(frozen=True)
class Binding:
    session_id: str
    device_id: str
    dir: str
    generation: str
    bound_at: float

    def to_json(self) -> dict:
        return {"session_id": self.session_id, "device_id": self.device_id, "dir": self.dir,
                "generation": self.generation, "bound_at": self.bound_at}


@dataclass(frozen=True)
class Resolution:
    state: str
    session_id: str
    via: Optional[str] = None
    binding: Optional[Binding] = None
    reason: str = ""
    # The lineage root of a never-bound session; it names the session's sandbox directory.
    root: Optional[str] = None
    # True when the session is served (or would be) by the fallback sandbox device.
    sandbox: bool = False

    def to_json(self) -> dict:
        return {"state": self.state, "via": self.via}


class StateUnavailable(DeviceError):
    """bindings.json exists but cannot be read; every non-bound session fails closed."""


ParentLookup = Callable[[str], tuple[bool, Optional[str]]]


class BindError(DeviceError):
    def __init__(self, status: int, code: str, message: str):
        super().__init__(message)
        self.status, self.code, self.message = status, code, message


class Hub:
    """Process-wide registry of connected devices and the persisted bindings (section 8.2)."""

    def __init__(self, state_path: Optional[Path] = None, parent_lookup: Optional[ParentLookup] = None,
                 session_check: Optional[Callable[[str], Optional[str]]] = None):
        self._lock = threading.RLock()
        self._session_check = session_check
        self._devices: dict[str, DeviceConn] = {}
        self._seen: set[str] = set()
        self._state_path = state_path
        self._parent_lookup = parent_lookup
        self._parents: dict[str, str] = {}
        self._orphans: dict[str, str] = {}
        self._cwds: dict[str, str] = {}
        # session -> (generation, cwd of its parent when it was spawned)
        self._cwd_seeds: dict[str, tuple[str, str]] = {}
        self._state_error = ""
        self._bindings: dict[str, Binding] = {}
        self._ever_bound: set[str] = set()
        self._sandbox_dirs: dict[tuple[str, str], str] = {}
        self._sandbox_ready: set[tuple[str, str]] = set()
        self._removal_worker: Optional[threading.Thread] = None
        self._removal_requested = False
        self._parked: dict[str, dict[str, DeviceProcess]] = {}
        # (device id, command id) -> recorder of a trace that follows the command's exit.
        self._late: dict[tuple[str, str], Callable[[dict], None]] = {}
        self._late_store = (_load_sibling("hermes_device_late_trace", "late_trace.py").LateTraceStore(
            state_path.with_name("late-traces.sqlite3")) if state_path is not None else None)
        self._late_active: set[tuple[str, str]] = set()
        self._park_timers: dict[str, tuple[threading.Timer, object]] = {}
        # Commands the plugin killed. A resume never lists them, so the device kills them too.
        self._killed: set[str] = set()
        # Signalled on every attach, for tool calls that wait for a device to reconnect.
        self._arrived = threading.Condition(self._lock)
        # When each device's last connection to this process dropped.
        self._gone_at: dict[str, float] = {}
        # Devices whose last wait ran out: later calls fail at once until the device connects.
        self._waited_out: set[str] = set()
        self._names: dict[str, str] = {}
        self._born = time.monotonic()
        self._load()

    # persistence
    def _load(self) -> None:
        path = self._state_path
        if not path or not path.exists():
            return
        try:
            raw = json.loads(path.read_text(encoding="utf-8"))
            if not isinstance(raw, dict):
                raise ValueError("not a JSON object")
            if raw.get("version") == BINDINGS_VERSION:
                self._load_v2(raw)
            elif "version" not in raw:
                self._migrate_v1(raw)
                self._save()
            else:
                raise ValueError(f"unknown version {raw.get('version')!r}")
        except Exception as exc:
            self._bindings, self._ever_bound = {}, set()
            self._state_error = f"{path} is unreadable ({exc})"
            logger.error("device: %s; every session that is not bound fails closed until it is fixed",
                         self._state_error)

    def _load_v2(self, raw: dict) -> None:
        bindings: dict[str, Binding] = {}
        for sid, b in (raw.get("bindings") or {}).items():
            bindings[sid] = Binding(session_id=sid, device_id=str(b["device_id"]), dir=str(b["dir"]),
                                    generation=str(b["generation"]), bound_at=float(b.get("bound_at") or 0))
        ever = raw.get("ever_bound") or []
        if not isinstance(ever, list):
            raise ValueError("ever_bound is not a list")
        self._bindings = bindings
        self._ever_bound = {str(s) for s in ever} | set(bindings)
        self._seen.update(b.device_id for b in bindings.values())

    def _migrate_v1(self, raw: dict) -> None:
        """v1 (proof of concept) keyed bindings by device name. In dev mode the device id is the
        configured name, so a name that is a valid id carries over; others are dropped but stay in
        ever_bound, so their sessions fail closed instead of running on the server."""
        stamp = self._state_path.stat().st_mtime if self._state_path else time.time()
        bindings: dict[str, Binding] = {}
        ever: set[str] = set()
        for sid, b in (raw.get("bindings") or {}).items():
            ever.add(str(sid))
            if not isinstance(b, dict):
                continue
            name, directory = str(b.get("device") or ""), b.get("dir")
            if DEVICE_ID_RE.fullmatch(name) and isinstance(directory, str) and directory.startswith("/"):
                bindings[sid] = Binding(session_id=sid, device_id=name, dir=directory,
                                        generation=str(b.get("generation") or uuid.uuid4().hex[:12]), bound_at=stamp)
            else:
                logger.warning("device: v1 binding of session %s (device %r) dropped; the session fails closed",
                               sid, name)
        self._bindings, self._ever_bound = bindings, ever
        self._seen.update(b.device_id for b in bindings.values())
        logger.info("device: migrated %d v1 bindings to version %d", len(bindings), BINDINGS_VERSION)

    def _save(self) -> None:
        if not self._state_path:
            return
        path = self._state_path
        path.parent.mkdir(parents=True, exist_ok=True)
        doc = {"version": BINDINGS_VERSION,
               "bindings": {sid: {"device_id": b.device_id, "dir": b.dir, "generation": b.generation,
                                  "bound_at": b.bound_at} for sid, b in sorted(self._bindings.items())},
               "ever_bound": sorted(self._ever_bound)}
        fd, tmp = tempfile.mkstemp(prefix=".bindings-", suffix=".tmp", dir=str(path.parent))
        try:
            with os.fdopen(fd, "w", encoding="utf-8") as fh:
                json.dump(doc, fh, indent=2)
                fh.write("\n")
                fh.flush()
                os.fsync(fh.fileno())
            os.chmod(tmp, 0o644)
            os.replace(tmp, path)
        except BaseException:
            try:
                os.unlink(tmp)
            except OSError:
                pass
            raise

    def _require_state(self) -> None:
        if self._state_error:
            raise StateUnavailable(self._state_error)

    # devices
    def attach(self, conn: DeviceConn) -> list[dict]:
        """Register ``conn`` as the device's connection. On a version 3 connection the commands
        that a dropped or replaced connection of the device left pending move to it; the result
        is the ``resume`` list for them (section 4.7). Otherwise they fail."""
        with self._lock:
            old = self._devices.get(conn.device_id)
            self._devices[conn.device_id] = conn
            self._seen.add(conn.device_id)
            self._gone_at.pop(conn.device_id, None)
            self._waited_out.discard(conn.device_id)
            if conn.name:
                self._names[conn.name] = conn.device_id
            self._arrived.notify_all()
            timer = self._park_timers.pop(conn.device_id, None)
            carried = self._parked.pop(conn.device_id, {})
            if old is not None and old is not conn:
                with old.lock:
                    if old.version >= RESUME_VERSION:
                        carried.update(old.pending)
                        old.pending.clear()
            killed = {rid: carried.pop(rid) for rid in list(carried) if rid in self._killed}
            self._killed.difference_update(killed)
            rejected = {rid: carried.pop(rid) for rid, proc in list(carried.items())
                        if proc.kernel_user is not None and (conn.user != proc.kernel_user
                                                           or CAPABILITY_KERNEL_INPUT not in conn.capabilities)}
            lost = {}
            if conn.version < RESUME_VERSION:
                lost, carried = carried, {}
            with conn.lock:
                conn.pending.update(carried)
        if timer is not None:
            timer[0].cancel()
        for proc in killed.values():
            proc.finish(EXIT_KILLED, "[command killed while the device was disconnected]")
        for proc in rejected.values():
            proc.finish(EXIT_LOST, "[kernel device identity or capability changed]")
        for proc in lost.values():
            proc.finish(EXIT_LOST, "[device reconnected with protocol version 2, which cannot resume; command lost]")
        resume = [{"id": rid, "offset": proc.received} for rid, proc in carried.items()]
        if old is not None and old is not conn:
            logger.warning("device: %s connected again; closing the previous connection", conn.device_id)
            self._fail_pending(old, "[device reconnected; command lost]")
            self._fail_browser(old, f"device {conn.device_id} reconnected during the browser operation")
            if old.close is not None:
                try:
                    asyncio.run_coroutine_threadsafe(old.close(CLOSE_REPLACED, "replaced by a newer connection"),
                                                     old.loop)
                except RuntimeError:
                    logger.debug("device: old connection loop is closed", exc_info=True)
        logger.info("device: %s (%s) connected from %s with protocol %d, roots=%s, resuming %d commands",
                    conn.device_id, conn.name, conn.hostname, conn.version, conn.roots, len(resume))
        sync_device_safe_roots()
        if conn.user == SERVICE_USER:
            try:
                self.sandbox_removals()
            except Exception:
                logger.warning("device: could not resume sandbox removals", exc_info=True)
        return resume

    def detach(self, conn: DeviceConn, resumable: bool = False) -> None:
        """Forget ``conn``. With ``resumable`` (a version 3 leg that dropped while the gateway
        keeps running), its pending commands wait ``grace_seconds`` for the device to reconnect
        and resume them; otherwise they fail at once with exit 255."""
        grace = grace_seconds() if resumable and conn.version >= RESUME_VERSION else 0.0
        self._fail_browser(conn, f"device {conn.device_id} disconnected during the browser operation")
        if conn.file_ops:
            _load_sibling("hermes_device_files", "files.py").fail_all(conn, f"device {conn.name} disconnected")
        with self._lock:
            current = self._devices.get(conn.device_id) is conn
            if current:
                del self._devices[conn.device_id]
                self._gone_at[conn.device_id] = time.monotonic()
            park = current and grace > 0
            if park:
                with conn.lock:
                    procs = dict(conn.pending)
                    conn.pending.clear()
                if procs:
                    self._parked.setdefault(conn.device_id, {}).update(procs)
                    old = self._park_timers.pop(conn.device_id, None)
                    if old is not None:
                        old[0].cancel()
                    token = object()
                    timer = threading.Timer(grace, self._expire, args=(conn.device_id, token))
                    timer.daemon = True
                    self._park_timers[conn.device_id] = (timer, token)
                    timer.start()
                    logger.info("device: %s disconnected; keeping %d commands for %ss for a resume",
                                conn.device_id, len(procs), grace)
                    return
        self._fail_pending(conn, "[device disconnected; command lost]")
        logger.info("device: %s disconnected", conn.device_id)
        sync_device_safe_roots()

    def _expire(self, device_id: str, token: object) -> None:
        with self._lock:
            current = self._park_timers.get(device_id)
            if current is None or current[1] is not token:
                return
            del self._park_timers[device_id]
            procs = self._parked.pop(device_id, {})
            self._killed.difference_update(procs)
        for proc in procs.values():
            proc.finish(EXIT_LOST, f"[device {device_id} did not reconnect within {grace_seconds():g}s; "
                                   "command lost]")
        if procs:
            logger.warning("device: %s did not reconnect in time; %d commands lost", device_id, len(procs))

    def _fail_pending(self, conn: DeviceConn, note: str) -> None:
        with self._lock, conn.lock:
            procs = list(conn.pending.values())
            self._killed.difference_update(conn.pending)
            conn.pending.clear()
        for proc in procs:
            proc.finish(EXIT_LOST, note)

    @staticmethod
    def _fail_browser(conn: DeviceConn, why: str) -> None:
        with conn.lock:
            calls = list(conn.browser_calls.values())
            conn.browser_calls.clear()
            mcp_calls = list(conn.mcp_calls.values())
            conn.mcp_calls.clear()
        for call in calls:
            call.finish(False, code=BROWSER_NOT_CONNECTED, error=why)
        for call in mcp_calls:
            call.finish(False, code=MCP_NOT_CONNECTED, error=why.replace("browser operation", "MCP request"))

    def device(self, device_id: str) -> Optional[DeviceConn]:
        with self._lock:
            return self._devices.get(device_id)

    def devices(self) -> list[DeviceConn]:
        with self._lock:
            return list(self._devices.values())

    def _lookup(self, key: str) -> tuple[Optional[DeviceConn], bool]:
        """``(device, ambiguous)``: the connected device with id ``key``, else the one named ``key``;
        ``ambiguous`` when several connected devices have that name. Call with the lock."""
        conn = self._devices.get(key)
        if conn is not None:
            return conn, False
        named = [c for c in self._devices.values() if c.name == key]
        return (named[0] if len(named) == 1 else None), len(named) > 1

    def _may_come_back(self, key: str, known: bool = False) -> bool:
        """Whether a tool call should wait for ``key`` (an id or a name): a device this process
        knows of that dropped within RECONNECT_RECENT_S, or, in a gateway that started that
        recently, one it has not seen connect yet. ``known``: the caller read the device id from
        stored state (a binding, a scheduled job's or a session's browser device), so it counts as
        known though this process never saw it connect. Call with the lock."""
        handoff = sys.modules.get("hermes_device_handoff")
        if handoff is not None and getattr(handoff, "handing_off", False):
            return False
        device_id = self._names.get(key, key)
        if device_id in self._waited_out:
            return False
        if device_id not in self._seen and not known and key != fallback_device():
            return False
        since = self._gone_at.get(device_id, self._born)
        return time.monotonic() - since < RECONNECT_RECENT_S

    def await_device(self, key: str, timeout: Optional[float] = None,
                     known: bool = False, mark_waited_out: bool = True) -> tuple[Optional[DeviceConn], float]:
        """``(connection, seconds waited)`` for the device with id or name ``key``. A device that
        is away but may come back (a gateway handoff, a hub restart) is waited for up to
        ``timeout`` (reconnect_wait_seconds); the connection is None when it did not come back.
        ``known``: see _may_come_back. ``mark_waited_out``: a wait that runs out makes later calls
        fail at once until the device reconnects; a short wait (the pre_tool_call hook's) sets this
        false so it does not decide for the handler's full wait."""
        limit = reconnect_wait_seconds() if timeout is None else timeout
        start = time.monotonic()
        with self._lock:
            conn, ambiguous = self._lookup(key)
            if conn is not None or ambiguous or limit <= 0 or not self._may_come_back(key, known):
                return conn, 0.0
            logger.info("device: %s is not connected; waiting up to %ss for it to reconnect", key, limit)
            deadline = start + limit
            while conn is None:
                left = deadline - time.monotonic()
                if left <= 0:
                    if mark_waited_out:
                        self._waited_out.add(self._names.get(key, key))
                    logger.warning("device: %s did not reconnect within %ss", key, limit)
                    return None, time.monotonic() - start
                self._arrived.wait(left)
                conn, ambiguous = self._lookup(key)
                if ambiguous:
                    return None, time.monotonic() - start
        waited = time.monotonic() - start
        logger.info("device: %s reconnected after %.1fs", key, waited)
        return conn, waited

    def seen(self, device_id: str) -> bool:
        with self._lock:
            return device_id in self._seen

    def find_device(self, name_or_id: str) -> DeviceConn:
        """A connected device by id, else by unique name."""
        conn = self.device(name_or_id)
        if conn is not None:
            return conn
        matches = [c for c in self.devices() if c.name == name_or_id]
        if len(matches) == 1:
            return matches[0]
        if len(matches) > 1:
            raise DeviceError(f"several connected devices are named {name_or_id!r}; use the device id: "
                              + ", ".join(sorted(c.device_id for c in matches)))
        raise DeviceError(f"no connected device is named {name_or_id!r}")

    def _stop_output_overflow(self, conn: DeviceConn, proc: DeviceProcess) -> None:
        rid = proc.request_id
        with self._lock, conn.lock:
            if conn.pending.get(rid) is not proc:
                return
            self._killed.add(rid)
        proc.error = "output backlog limit exceeded"
        proc.finish(EXIT_LOST, f"\n[talaria: {proc.error}; device command stop requested]")

        async def kill() -> None:
            try:
                await asyncio.wait_for(conn.send_text(json.dumps({"type": TYPE_KILL, "id": rid})), SEND_TIMEOUT_S)
            except Exception:
                logger.debug("device: could not stop command %s after output overflow", rid, exc_info=True)

        task = kill()
        try:
            asyncio.run_coroutine_threadsafe(task, conn.loop)
        except RuntimeError:
            task.close()

    def on_message(self, conn: DeviceConn, msg: dict) -> None:
        kind, rid = msg.get("type"), msg.get("id", "")
        if kind in (TYPE_BROWSER_RESULT, TYPE_BROWSER_STATUS):
            if CAPABILITY_BROWSER in conn.capabilities:
                self._on_browser(conn, msg)
            return
        if kind == TYPE_MCP_RESULT:
            if CAPABILITY_MCP in conn.capabilities:
                self._on_mcp(conn, msg)
            return
        if kind == TYPE_FILE_RESULT:
            if CAPABILITY_FILE_READ in conn.capabilities or CAPABILITY_FILE_REMOVE in conn.capabilities:
                _load_sibling("hermes_device_files", "files.py").on_result(conn, msg)
            return
        if kind == TYPE_PROC_OWNER_RESULT:
            if CAPABILITY_PROC_OWNER in conn.capabilities:
                _load_sibling("hermes_device_files", "files.py").on_result(conn, msg)
            return
        if kind == TYPE_TRACE and isinstance(rid, str):
            if msg.get("ack") is True:
                if CAPABILITY_LATE_TRACE_ACK in conn.capabilities:
                    self._on_durable_late_trace(conn, rid, parse_trace(msg.get("trace")))
            else:
                self._on_late_trace(conn, rid, msg)
            return
        if kind not in (TYPE_OUTPUT, TYPE_EXIT) or not isinstance(rid, str):
            return
        with conn.lock:
            proc = conn.pending.get(rid) if kind == TYPE_OUTPUT else conn.pending.pop(rid, None)
        if kind == TYPE_EXIT:
            with self._lock:
                self._killed.discard(rid)
        if proc is None:
            return
        if kind == TYPE_OUTPUT:
            data = msg.get("data")
            data = data if isinstance(data, str) else ""
            accepted = proc.feed_at(data, msg.get("offset")) if conn.version >= RESUME_VERSION else proc.feed(data)
            if not accepted:
                self._stop_output_overflow(conn, proc)
            return
        error = msg.get("error") if isinstance(msg.get("error"), str) else ""
        try:
            code = int(msg.get("code", 1))
        except (TypeError, ValueError):
            code = 1
        if not proc.error:
            proc.refused = bool(error) and code == EXIT_REFUSED
            proc.error = error
        if proc.refused and proc.cwd:
            self._forget_sandbox_dir(conn, proc.cwd)
        # A device's report of the paths that appeared while the command ran ("created") is never kept: inotify
        # names no process, so it holds what other chats, the user and builds made too (tools/created_paths.py).
        # A trace is kept: the device's helper saw the command's own processes create those paths.
        proc.trace = parse_trace(msg.get("trace"))
        if proc.late_durable:
            if proc.trace is not None:
                self._on_durable_late_trace(conn, rid, proc.trace)
        elif proc.trace is not None and proc.late is not None:
            # A background job that ended before its start command: the trace came with the exit.
            self._run_late(proc.late, proc.trace, rid)
        elif proc.trace is None and proc.late is not None and CAPABILITY_LATE_TRACE in conn.capabilities:
            # The device kept the watch: the job's processes still run. Its trace follows in a ``trace`` message.
            with self._lock:
                if len(self._late) >= MAX_LATE_TRACES:
                    self._late.pop(next(iter(self._late)))
                self._late[(conn.device_id, rid)] = proc.late
        note = f"[{error}]" if error else ""
        if msg.get("reason") == EXIT_REASON_OOM:
            note = oom_note(msg.get("memory_max"))
        proc.finish(code, note)

    def _on_late_trace(self, conn: DeviceConn, rid: str, msg: dict) -> None:
        """A command's trace after its exit: handed to the recorder the command's starter left, on a thread of
        its own (the recorder asks the device, and this thread reads the device's messages)."""
        with self._lock:
            late = self._late.pop((conn.device_id, rid), None)
        trace = parse_trace(msg.get("trace"))
        if late is None or trace is None:
            return
        self._run_late(late, trace, rid)

    def _on_durable_late_trace(self, conn: DeviceConn, rid: str, trace: Optional[dict]) -> None:
        store = self._late_store
        if store is None or trace is None or not re.fullmatch(r"[0-9a-f]{32}", rid):
            return
        key = (conn.device_id, rid)
        with self._lock:
            if self._devices.get(conn.device_id) is not conn or key in self._late_active or len(self._late_active) >= 16:
                return
            self._late_active.add(key)

        def run() -> None:
            try:
                if store.record(*key, trace):
                    conn.send({"type": TYPE_TRACE_ACK, "id": rid})
            except Exception:
                logger.warning("device: late trace %s was not acknowledged", rid, exc_info=True)
            finally:
                with self._lock:
                    self._late_active.discard(key)

        thread = threading.Thread(target=run, name=f"device-late-{rid[:8]}", daemon=True)
        try:
            thread.start()
        except RuntimeError:
            with self._lock:
                self._late_active.discard(key)
            logger.warning("device: could not start late trace recorder", exc_info=True)

    @staticmethod
    def _run_late(late: Callable[[dict], None], trace: dict, rid: str) -> None:
        def run() -> None:
            try:
                late(trace)
            except Exception:
                logger.exception("device: recording a late trace failed")
        threading.Thread(target=run, name=f"device-late-{rid[:8]}", daemon=True).start()

    def _on_browser(self, conn: DeviceConn, msg: dict) -> None:
        if msg.get("type") == TYPE_BROWSER_STATUS:
            status = {"connected": msg.get("connected") is True}
            if msg.get("can_start") is True:
                status["can_start"] = True
            if msg.get("extension_dev") is True:
                status["extension_dev"] = True
            for key in ("browser", "extension_version", "extension_update", "extension_update_version",
                        "extension_build", "extension_shipped"):
                if isinstance(msg.get(key), str) and msg[key]:
                    status[key] = msg[key][:64]
            features = msg.get("extension_features")
            if isinstance(features, list):
                status["extension_features"] = sorted({f[:48] for f in features if isinstance(f, str) and f})[:64]
            conn.browser = status
            logger.info("device: %s browser %s", conn.device_id, "connected" if status["connected"] else "not connected")
            return
        rid = msg.get("id")
        if not isinstance(rid, str):
            return
        with conn.lock:
            call = conn.browser_calls.pop(rid, None)
        if call is None:
            return
        if msg.get("ok") is True:
            call.finish(True, result=msg.get("result"))
            return
        code = msg.get("code") if isinstance(msg.get("code"), str) else BROWSER_FAILED
        error = msg.get("error") if isinstance(msg.get("error"), str) else "browser operation failed"
        call.finish(False, code=code, error=error)

    def browser_call(self, device_id: str, op: str, args: dict, timeout: float = BROWSER_DEFAULT_TIMEOUT_S,
                     start: bool = False, slack: Optional[float] = None) -> Any:
        """Run one browser operation on the device (docs/browser.md section 4) and return its
        result; with start, send browser_start instead (section 5.1) and ignore op and args.
        The wait ends ``slack`` seconds (default BROWSER_SLACK_S) after the operation's own
        timeout. Raises BrowserError. Call from a worker thread, never the event loop."""
        conn = self.device(device_id)
        if conn is None:
            raise BrowserError(BROWSER_NOT_CONNECTED, f"device {device_id} is not connected")
        if CAPABILITY_BROWSER not in conn.capabilities:
            raise BrowserError(BROWSER_NOT_CONNECTED,
                               f"device {conn.name} [{device_id}] does not offer browser control: set browser.enabled "
                               f"to true in its talaria config, run talaria browser install, and restart "
                               f"talaria run")
        timeout = max(1.0, min(float(timeout), BROWSER_MAX_TIMEOUT_S))
        rid = uuid.uuid4().hex
        call = BrowserCall(rid)
        with conn.lock:
            conn.browser_calls[rid] = call
        try:
            if start:
                conn.send({"type": TYPE_BROWSER_START, "id": rid, "timeout": timeout})
            else:
                conn.send({"type": TYPE_BROWSER, "id": rid, "op": op, "args": args, "timeout": timeout})
        except Exception as exc:
            with conn.lock:
                conn.browser_calls.pop(rid, None)
            raise BrowserError(BROWSER_NOT_CONNECTED, f"could not reach device {device_id}: {exc}") from exc
        if not call.wait(timeout + max(0.0, BROWSER_SLACK_S if slack is None else slack)):
            with conn.lock:
                conn.browser_calls.pop(rid, None)
            try:
                conn.send({"type": TYPE_KILL, "id": rid})
            except Exception:
                logger.debug("device: kill of browser request %s not sent", rid, exc_info=True)
            raise BrowserError(BROWSER_TIMEOUT, f"device {device_id} did not answer the {op} request in {timeout:g}s")
        if not call.ok:
            raise BrowserError(call.code, call.error)
        return call.result

    @staticmethod
    def _on_mcp(conn: DeviceConn, msg: dict) -> None:
        rid = msg.get("id")
        if not isinstance(rid, str):
            return
        with conn.lock:
            call = conn.mcp_calls.pop(rid, None)
        if call is None:
            return
        if msg.get("ok") is True:
            call.finish(True, result=msg.get("result"))
            return
        code = msg.get("code") if isinstance(msg.get("code"), str) else MCP_FAILED
        error = msg.get("error") if isinstance(msg.get("error"), str) else "MCP request failed"
        call.finish(False, code=code[:32], error=error[:4000])

    def mcp_call(self, device_id: str, op: str, server: str = "", tool: str = "", arguments: Optional[dict] = None,
                 timeout: float = MCP_DEFAULT_TIMEOUT_S, interrupted: Optional[Callable[[], bool]] = None) -> Any:
        """Run one MCP operation on the device (section 4.9) and return its result. Raises
        MCPError. Call from a worker thread, never the event loop. The caller checks that the
        session may use this device."""
        conn = self.device(device_id)
        if conn is None:
            raise MCPError(MCP_NOT_CONNECTED, f"device {device_id} is not connected")
        if CAPABILITY_MCP not in conn.capabilities:
            raise MCPError(MCP_NOT_CONNECTED, f"device {conn.name} [{device_id}] has no MCP servers: list them under "
                                              f"mcp.servers in its talaria config and restart talaria run")
        if op != MCP_OP_LIST and server not in conn.mcp_servers:
            raise MCPError(MCP_UNKNOWN_SERVER, f"device {conn.name} has no MCP server named {server[:64]!r}; it has: "
                                               + (", ".join(conn.mcp_servers) or "none"))
        timeout = max(1.0, min(float(timeout), MCP_MAX_TIMEOUT_S))
        rid = uuid.uuid4().hex
        msg: dict = {"type": TYPE_MCP, "id": rid, "op": op, "timeout": timeout}
        if op != MCP_OP_LIST:
            msg["server"] = server
        if op == MCP_OP_CALL:
            msg["tool"] = tool
            msg["arguments"] = arguments if isinstance(arguments, dict) else {}
        if len(json.dumps(msg)) > MAX_MCP_REQUEST:
            raise MCPError(MCP_REFUSED, f"the MCP request is over {MAX_MCP_REQUEST} bytes")
        call = BrowserCall(rid)
        with conn.lock:
            conn.mcp_calls[rid] = call
        try:
            conn.send(msg)
        except Exception as exc:
            with conn.lock:
                conn.mcp_calls.pop(rid, None)
            raise MCPError(MCP_NOT_CONNECTED, f"could not reach device {device_id}: {exc}") from exc
        deadline = time.monotonic() + timeout + BROWSER_SLACK_S
        stopped = False
        while not call.wait(min(0.5, max(0.0, deadline - time.monotonic()))):
            stopped = interrupted is not None and interrupted()
            if stopped or time.monotonic() >= deadline:
                break
        if not call.wait(0):
            with conn.lock:
                conn.mcp_calls.pop(rid, None)
            try:
                conn.send({"type": TYPE_KILL, "id": rid})
            except Exception:
                logger.debug("device: kill of MCP request %s not sent", rid, exc_info=True)
            if stopped:
                raise MCPError(MCP_CANCELLED, "the MCP request was cancelled because the turn was interrupted")
            raise MCPError(MCP_TIMEOUT, f"device {device_id} did not answer the MCP {op} request in {timeout:g}s")
        if not call.ok:
            raise MCPError(call.code, call.error)
        return call.result

    # sandbox directories (section 8.3, fallback device)
    def sandbox_removals(self, sid: str = "") -> None:
        """Persist only the exact explicit request. A reconnect wakes the same single worker.

        The queue is scoped to the configured service and root; a change of sandbox cannot
        redirect an old request. Do not infer work from directory listings on the device.
        """
        target, root = fallback_device(), fallback_root()
        if not self._state_path or fallback() != "device" or not target or not root or root == "/":
            return
        key = hashlib.sha256(json.dumps([backend_id(), target, root]).encode()).hexdigest()
        queue = self._state_path.parent / "sandbox-removals" / key
        if sid:
            if not _SANDBOX_NAME.fullmatch(sid) or self._state_error or self.ever_bound(sid):
                return
            queue.mkdir(parents=True, exist_ok=True, mode=0o700)
            (queue / sid).touch(mode=0o600)
        elif not queue.is_dir():
            return
        with self._lock:
            self._removal_requested = True
            if self._removal_worker and self._removal_worker.is_alive():
                return
            self._removal_worker = threading.Thread(target=self._drain_removals, args=(queue, target, root),
                                                    daemon=True, name="sandbox-removals")
            self._removal_worker.start()

    def _drain_removals(self, queue: Path, target: str, root: str) -> None:
        while True:
            with self._lock:
                if not self._removal_requested:
                    self._removal_worker = None
                    return
                self._removal_requested = False
                conn, _ = self._lookup(target)
            if conn is None or conn.user != SERVICE_USER or root not in conn.roots:
                continue
            try:
                for marker in queue.iterdir():
                    if self.device(conn.device_id) is not conn:
                        break
                    if _SANDBOX_NAME.fullmatch(marker.name) and not marker.is_symlink() and marker.is_file():
                        try:
                            self._remove_sandbox_dir(conn, root, marker.name)
                            marker.unlink(missing_ok=True)
                        except Exception:
                            logger.warning("device: sandbox removal pending for %s", marker.name, exc_info=True)
            except OSError:
                logger.warning("device: cannot read sandbox removal queue", exc_info=True)

    def _remove_sandbox_dir(self, conn: DeviceConn, root: str, sid: str) -> None:
        directory = posixpath.join(root, sid)
        self._require_state()
        if self.ever_bound(sid) or any(b.device_id == conn.device_id and is_under(b.dir, directory)
                                       for b in self.bindings()):
            return
        # A delayed delete must not touch a recreated session.
        if (self._parent_lookup or db_parent_lookup)(sid)[0]:
            return
        direct = CAPABILITY_FILE_REMOVE in conn.capabilities
        cmd = "/usr/bin/python3 -I -B -S -c " + shlex.quote(_CHECK_SANDBOX_TREE) + " " + shlex.quote(directory)
        if not direct:
            cmd += " && rm -rf -- " + shlex.quote(directory)
        code, _, _ = self.run(conn.device_id, cmd, root, timeout=300, expected=conn)
        if code == 42:  # absent or unsafe: do not retry against a replacement
            return
        if code:
            raise DeviceError(f"sandbox tree check or removal failed ({code})")
        if direct:
            _load_sibling("hermes_device_files", "files.py").device_remove(conn, directory)
        with self._lock:
            self._sandbox_ready.discard((conn.conn_id, directory))
            self._sandbox_dirs.pop((conn.device_id, directory), None)

    def note_sandbox_dir(self, device_id: str, directory: str, mkdir_cwd: str) -> None:
        """Record a sandbox session directory, created with mkdir -p (run in ``mkdir_cwd``, a
        device root) before the first command that runs in it or below it on each connection of
        the device, and again after the device refused a command there."""
        with self._lock:
            self._sandbox_dirs[(device_id, directory)] = mkdir_cwd

    def _sandbox_dir_of(self, device_id: str, cwd: str) -> Optional[tuple[str, str]]:
        """``(sandbox dir, mkdir cwd)`` of the sandbox directory that holds ``cwd``. Call with the lock."""
        probe = posixpath.normpath(cwd)
        while True:
            mkdir_cwd = self._sandbox_dirs.get((device_id, probe))
            if mkdir_cwd is not None:
                return probe, mkdir_cwd
            parent = posixpath.dirname(probe)
            if parent == probe:
                return None
            probe = parent

    def in_sandbox(self, device_id: str, cwd: str) -> bool:
        with self._lock:
            return self._sandbox_dir_of(device_id, cwd) is not None

    def _forget_sandbox_dir(self, conn: DeviceConn, cwd: str) -> None:
        """The device refused a command in ``cwd`` (for example, the agent deleted its sandbox
        directory): make the next command create the directory again."""
        with self._lock:
            found = self._sandbox_dir_of(conn.device_id, cwd)
            if found is not None:
                self._sandbox_ready.discard((conn.conn_id, found[0]))

    def needs_sandbox_dir(self, device_id: str, cwd: str) -> bool:
        """Whether a command in ``cwd`` would first create its sandbox directory (see _ensure_sandbox_dir)."""
        with self._lock:
            conn = self._devices.get(device_id)
            found = self._sandbox_dir_of(device_id, cwd)
            return conn is not None and found is not None and (conn.conn_id, found[0]) not in self._sandbox_ready

    def _ensure_sandbox_dir(self, conn: DeviceConn, device_id: str, cwd: str) -> Optional[DeviceProcess]:
        """None when ``cwd`` is in no sandbox directory or the directory exists; else a finished
        process that reports why it could not be created."""
        with self._lock:
            found = self._sandbox_dir_of(device_id, cwd)
            if found is None or (conn.conn_id, found[0]) in self._sandbox_ready:
                return None
        directory, root = found
        code, out, proc = self.run(device_id, "mkdir -p -- " + shlex.quote(directory), root)
        if code != 0:
            why = proc.error or out.strip() or f"exit {code}"
            return finished_process(EXIT_LOST if code == EXIT_LOST else EXIT_REFUSED,
                                    f"[talaria: could not create the sandbox directory {directory} on device "
                                    f"{device_id}: {why}]")
        with self._lock:
            self._sandbox_ready.add((conn.conn_id, directory))
        return None

    # execution
    def start(self, device_id: str, *, cmd: str, cwd: str, login: bool, timeout: float,
              stdin: Optional[str], note: str = "", track: Optional[list[str]] = None,
              send_timeout: float = SEND_TIMEOUT_S,
              late: Optional[Callable[[dict], None]] = None,
              owner: Optional[dict] = None, expected: Optional[DeviceConn] = None,
              capture: bool = False, kernel_input: bool = False) -> DeviceProcess:
        """Send ``cmd`` to the device. ``note`` is output that comes before the command's own. With ``capture``
        the output is kept for :meth:`DeviceProcess.captured` instead of going into a pipe."""
        conn = self.device(device_id)
        if conn is None or (expected is not None and conn is not expected):
            return finished_process(EXIT_LOST, f"{note}[device {device_id} is not connected; the command did not run]",
                                    not_run=NOT_RUN_DEVICE_OFFLINE)
        if not posixpath.isabs(cwd or ""):
            return finished_process(EXIT_REFUSED, f"[talaria: no device directory for this command ({cwd!r})]")
        if kernel_input and (conn.version < RESUME_VERSION or CAPABILITY_KERNEL_INPUT not in conn.capabilities
                             or stdin is not None or capture):
            raise DeviceError("streaming kernel input requires a negotiated duplex command")
        failed = self._ensure_sandbox_dir(conn, device_id, cwd)
        if failed is not None:
            return failed
        rid = uuid.uuid4().hex
        proc = DeviceProcess(rid, lambda: self._kill(device_id, rid), lambda: self._detach_command(device_id, rid),
                             capture=capture)
        proc.cwd = cwd
        if kernel_input:
            proc.kernel_user = conn.user
        proc.late = late
        proc.feed(note)
        with conn.lock:
            conn.pending[rid] = proc
        msg = {"type": TYPE_EXEC, "id": rid, "cmd": cmd, "cwd": cwd, "login": bool(login), "timeout": timeout}
        if kernel_input:
            msg["kernel_input"] = True
        if stdin is not None:
            msg["stdin"] = stdin
        if late is not None and CAPABILITY_LATE_TRACE in conn.capabilities:
            msg["late_trace"] = True
            if (isinstance(late, LateRecorder) and self._late_store is not None
                    and CAPABILITY_LATE_TRACE_ACK in conn.capabilities):
                try:
                    route = late.route(conn.home if posixpath.isabs(conn.home or "") else "")
                    proc.late_durable = bool(route and self._late_store.register(conn.device_id, rid, route))
                except Exception:
                    logger.warning("device: could not persist late trace route %s", rid, exc_info=True)
                if proc.late_durable:
                    msg["late_trace_durable"] = True
        if owner and CAPABILITY_PROC_OWNER in conn.capabilities:
            msg["owner"] = owner
        try:
            conn.send(msg, timeout=send_timeout)
        except Exception as exc:
            with conn.lock:
                conn.pending.pop(rid, None)
            proc.finish(EXIT_LOST, f"[could not reach device {device_id}: {exc}]")
        return proc

    def _kill(self, device_id: str, rid: str) -> bool:
        """Send ``kill`` on the connection that holds the command. The command is also marked
        killed, so that a resume never lists it, even when this kill went into a socket that was
        already dead; the device then kills it as a command the plugin no longer waits for. A
        command parked for a resume is dropped and reported killed at once."""
        with self._lock:
            self._killed.add(rid)
            self._parked.get(device_id, {}).pop(rid, None)
            conn = self._devices.get(device_id)
            held = False
            if conn is not None:
                with conn.lock:
                    held = rid in conn.pending
        if not held:
            with self._lock:
                self._killed.discard(rid)
            return False
        try:
            conn.send({"type": TYPE_KILL, "id": rid})
            return True
        except Exception:
            return False

    def _detach_command(self, device_id: str, rid: str) -> bool:
        """Send ``detach`` on the connection that holds the command, when it offers ``detach``."""
        with self._lock:
            conn = self._devices.get(device_id)
        if conn is None or CAPABILITY_DETACH not in conn.capabilities:
            return False
        with conn.lock:
            if rid not in conn.pending:
                return False
        try:
            conn.send({"type": TYPE_DETACH, "id": rid})
            return True
        except Exception:
            logger.debug("device: detach of %s failed", rid, exc_info=True)
            return False

    def run(self, device_id: str, cmd: str, cwd: str, timeout: float = 20,
            stdin: Optional[str] = None, wait_slack: float = 5,
            expected: Optional[DeviceConn] = None,
            send_timeout: float = SEND_TIMEOUT_S) -> tuple[int, str, DeviceProcess]:
        """Run a short command synchronously and return ``(code, output, process)``. The device's own
        ``timeout`` and ``wait_slack`` seconds after it are the longest this waits."""
        proc = self.start(device_id, cmd=cmd, cwd=cwd, login=False, timeout=timeout, stdin=stdin, expected=expected,
                          capture=True, send_timeout=send_timeout)
        if proc.wait(timeout + wait_slack) is None:
            proc.kill()
            proc.wait(min(5, max(0.2, wait_slack)))
            return EXIT_KILLED, "timed out", proc
        if proc.stdout is None:
            out = proc.captured()
        else:
            with proc.stdout:
                out = proc.stdout.read()
        return proc.returncode if proc.returncode is not None else 1, out, proc

    # bindings
    def binding(self, session_id: str) -> Optional[Binding]:
        with self._lock:
            return self._bindings.get(session_id) if session_id else None

    def bindings(self) -> list[Binding]:
        with self._lock:
            return sorted(self._bindings.values(), key=lambda b: b.session_id)

    def ever_bound(self, session_id: str) -> bool:
        with self._lock:
            return session_id in self._ever_bound

    def _check_claim(self, session_id: str, device_id: str, operator: bool, move: bool = False) -> None:
        """Refuse a bind that would take a session from another device (section 9 PUT rules).

        A device (``operator`` false: the PUT route, so the splice, the ACP bridge and the hub
        for a device) may bind a session whose lineage resolves to that device, or one that is
        unbound and was never bound anywhere in its lineage. The operator's ``/device`` may move a
        session whose own binding names another device, and may bind any session that is not
        bound now; it may not carve a session out of a lineage bound to another device through an
        ancestor. A move the user made in the hub (``move``: the PUT route with a verified move
        assertion, section 9 move rules) may do all of that and carve too: it gives only this
        session a binding of its own, and the ancestor keeps its binding."""
        if move:
            return
        res = self.resolve(session_id)
        if res.state == STATE_BOUND and res.binding.device_id != device_id:
            if res.via == session_id:
                if operator:
                    return
                raise BindError(409, "bound_to_other_device",
                                f"session {session_id} is bound to device {res.binding.device_id}; only that "
                                f"device, or /device in the session, can move it")
            raise BindError(409, "bound_to_other_device",
                            f"session {session_id} is bound to device {res.binding.device_id} through session "
                            f"{res.via}; run /device off in the session first to move it")
        if res.state == STATE_FAIL_CLOSED and not operator:
            raise BindError(409, "not_bindable",
                            f"session {session_id} {res.reason}, so only /device in the session can bind it")

    def bind(self, session_id: str, device_id: str, directory: str, *, operator: bool = False,
             move: bool = False) -> Binding:
        """Bind ``session_id`` to ``directory`` on a connected device (section 9 PUT rules).
        ``operator`` is true for the ``/device`` command, ``move`` for a move the user made in the
        hub (its assertion already verified). Raises :class:`BindError` with the HTTP status and
        error code."""
        if not session_id:
            raise BindError(400, "bad_request", "no session id")
        if self._state_error:
            raise BindError(503, "state_unavailable", self._state_error)
        conn = self.device(device_id)
        if conn is None:
            if self.seen(device_id):
                raise BindError(409, "device_offline", f"device {device_id} is not connected")
            raise BindError(404, "unknown_device", f"device {device_id} is not connected and was never seen")
        if not isinstance(directory, str) or not posixpath.isabs(directory):
            raise BindError(400, "bad_dir", "dir must be an absolute device path")
        directory = posixpath.normpath(directory)
        why = self._session_check(session_id) if self._session_check else None
        if why:
            raise BindError(409, "not_device_session", why)
        self._check_claim(session_id, device_id, operator, move)
        real = device_pwd(self, device_id, directory)
        with self._lock:
            # Again under the lock: a bind of this session or an ancestor may have landed meanwhile.
            self._check_claim(session_id, device_id, operator, move)
            existing = self._bindings.get(session_id)
            if existing is not None and existing.device_id == device_id and existing.dir == real:
                return existing
            binding = Binding(session_id=session_id, device_id=device_id, dir=real,
                              generation=uuid.uuid4().hex[:12], bound_at=round(time.time(), 3))
            previous = (dict(self._bindings), set(self._ever_bound))
            self._bindings[session_id] = binding
            self._ever_bound.add(session_id)
            try:
                self._save()
            except Exception as exc:
                self._bindings, self._ever_bound = previous
                raise BindError(500, "state_write_failed", f"could not write bindings: {exc}") from exc
        logger.info("device: session %s bound to %s:%s", session_id, device_id, real)
        return binding

    def unbind(self, session_id: str) -> bool:
        with self._lock:
            self._require_state()
            if session_id not in self._bindings:
                return False
            removed = self._bindings.pop(session_id)
            try:
                self._save()
            except Exception:
                self._bindings[session_id] = removed
                raise
        logger.info("device: session %s unbound", session_id)
        return True

    def device_cwd(self, binding: Binding, session_id: str = "") -> str:
        """The working directory of ``session_id`` (default: the binding's own session). Every
        session has its own: a subagent starts in the directory its parent was in when the
        subagent was spawned, and neither moves the other afterwards."""
        sid = session_id or binding.session_id
        with self._lock:
            found = self._cwds.get(f"{sid}:{binding.generation}")
            if found is not None:
                return found
            seed = self._cwd_seeds.get(sid)
            if seed is not None and seed[0] == binding.generation:
                return seed[1]
            return binding.dir

    def set_device_cwd(self, binding: Binding, cwd: str, session_id: str = "") -> None:
        if cwd and posixpath.isabs(cwd):
            with self._lock:
                self._cwds[f"{session_id or binding.session_id}:{binding.generation}"] = cwd

    # lineage (section 8.3)
    def note_parent(self, session_id: str, parent_id: Optional[str]) -> None:
        """Record a parent link learned in process (a delegate child before its row exists)."""
        if session_id and parent_id and session_id != parent_id:
            with self._lock:
                fresh = session_id not in self._parents
                self._parents.setdefault(session_id, parent_id)
            if fresh:
                self._seed_cwd(session_id, parent_id)

    def _seed_cwd(self, session_id: str, parent_id: str) -> None:
        """A new child session starts in the directory its parent is in now (Hermes seeds a
        subagent's cwd the same way); it never shares the parent's cwd after that."""
        try:
            res = self.resolve(parent_id)
        except Exception:
            return
        b = res.binding if res.state == STATE_BOUND else None
        if b is None:
            return
        with self._lock:
            cwd = self._cwds.get(f"{parent_id}:{b.generation}")
            if cwd is None:
                seed = self._cwd_seeds.get(parent_id)
                cwd = seed[1] if seed is not None and seed[0] == b.generation else None
            if cwd and session_id not in self._cwd_seeds:
                self._cwd_seeds[session_id] = (b.generation, cwd)

    def note_orphan(self, session_id: str, reason: str) -> None:
        """Mark a side agent whose starting session could not be found: it fails closed."""
        if session_id:
            with self._lock:
                self._orphans[session_id] = reason

    def _parent(self, session_id: str) -> Optional[str]:
        with self._lock:
            cached = self._parents.get(session_id)
        if cached is not None:
            return cached
        lookup = self._parent_lookup or db_parent_lookup
        try:
            found, parent = lookup(session_id)
        except LineageError:
            raise
        except Exception as exc:
            raise LineageError(f"the session store failed ({exc})") from exc
        if not found:
            raise LineageError(f"session {session_id} has no row in the session store yet")
        if parent:
            with self._lock:
                self._parents[session_id] = parent
        return parent or None

    def resolve(self, session_id: str) -> Resolution:
        with self._lock:
            state_error = self._state_error
        if not session_id:
            return Resolution(STATE_FAIL_CLOSED, "", reason="has no session id in this context")
        seen: set[str] = set()
        saw_ever = False
        cur = session_id
        for _ in range(MAX_LINEAGE_HOPS + 1):
            if cur in seen:
                return Resolution(STATE_FAIL_CLOSED, session_id, reason="has a cycle in its lineage")
            seen.add(cur)
            binding = self.binding(cur)
            if binding is not None:
                return Resolution(STATE_BOUND, session_id, via=cur, binding=binding)
            with self._lock:
                orphan = self._orphans.get(cur)
            if orphan:
                return Resolution(STATE_FAIL_CLOSED, session_id, reason=orphan)
            saw_ever = saw_ever or self.ever_bound(cur)
            try:
                parent = self._parent(cur)
            except LineageError as exc:
                return Resolution(STATE_FAIL_CLOSED, session_id, reason=f"has an unreadable lineage: {exc}")
            if parent is None:
                if saw_ever:
                    return Resolution(STATE_FAIL_CLOSED, session_id, reason="was bound to a device and is not now")
                if state_error:
                    return Resolution(STATE_FAIL_CLOSED, session_id, reason=f"cannot be checked: {state_error}")
                return Resolution(STATE_NEVER_BOUND, session_id, root=cur)
            cur = parent
        return Resolution(STATE_FAIL_CLOSED, session_id,
                          reason=f"has a lineage longer than {MAX_LINEAGE_HOPS} hops")


def fail_closed_message(res: Resolution) -> str:
    sid = res.session_id or "(none)"
    if res.sandbox:
        return (f"talaria: session {sid} {res.reason or 'runs in the sandbox device'}, so this did not "
                f"run. Sessions that are not bound to a device run only in the sandbox, never on the server. Try "
                f"again when the sandbox is back, or bind the session with /device <device> <dir>.")
    return (f"talaria: session {sid} {res.reason or 'cannot be served'}, so this does not run on the "
            f"server. Rebind it with /device <device> <dir>.")


def refusal_message(res: Resolution) -> str:
    if res.state == STATE_NEVER_BOUND and fallback() == "device":
        return fail_closed_message(sandbox_resolution(res))
    if res.state == STATE_NEVER_BOUND:
        return (f"talaria: session {res.session_id or '(none)'} is not bound to a device and this server "
                f"refuses unbound sessions (fallback: refuse). Bind it with /device <device> <dir>.")
    return fail_closed_message(res)


def session_reads(db=None):
    """Reads of the Hermes session store (sessionstore.py) over ``db``, default the process's store; raises
    ``sessionstore.Unavailable``."""
    return _load_sibling("hermes_device_sessionstore", "sessionstore.py").reads(db)


def db_parent_lookup(session_id: str) -> tuple[bool, Optional[str]]:
    """``(row found, parent id)`` from the Hermes session store."""
    store = _load_sibling("hermes_device_sessionstore", "sessionstore.py")
    try:
        db = store.reads()
    except store.Unavailable:
        raise LineageError("the session store is unavailable") from None
    row = db.get_session(session_id)
    if row is None:
        return False, None
    parent = row.get("parent_session_id")
    return True, (str(parent) if parent else None)


def _live_policy(session_id: str):
    """The frozen local-session policy of a live session in this gateway, or None when this
    process cannot tell (no gateway runner, a messaging session, a session not loaded)."""
    from gateway import run_api
    runner = getattr(run_api, "_ACTIVE_RUNNER", None)
    if runner is None:
        return None
    from gateway.session_authorities import all_authorities
    from gateway.session_policy import policy_for_source
    for authority in all_authorities(runner):
        live = (getattr(authority, "sessions", None) or {}).get(session_id)
        if live is not None:
            return policy_for_source(authority.runner, live.source)
    return None


def not_device_session_reason(session_id: str) -> Optional[str]:
    """Why a session can never serve a device (a bypass worker, or a frozen terminal backend
    that is not ``device``), or None when it can or this process cannot tell."""
    try:
        policy = _live_policy(session_id)
    except Exception:
        logger.debug("device: policy of %s not readable", session_id, exc_info=True)
        return None
    if policy is None:
        return None
    if getattr(policy, "safe_mode", False) or getattr(policy, "ignore_user_config", False):
        return (f"session {session_id} runs in a safe-mode or config-bypass worker, which loads no plugins, so it "
                f"cannot run on a device")
    try:
        terminal = json.loads(policy.terminal_json)
    except Exception:
        return None
    backend = str(terminal.get("TERMINAL_ENV") or "local").strip().lower() if isinstance(terminal, dict) else ""
    if backend != PLUGIN_ID:
        return f"session {session_id} has terminal backend {backend!r}, not {PLUGIN_ID!r}, so it cannot run on a device"
    return None


_HUB: Optional[Hub] = None
_HUB_LOCK = threading.Lock()


def hub() -> Hub:
    global _HUB
    with _HUB_LOCK:
        if _HUB is None:
            _HUB = Hub(hermes_home() / "device" / "bindings.json", session_check=not_device_session_reason)
        return _HUB


# --- session id -------------------------------------------------------------------------------

SESSION_OVERRIDE: contextvars.ContextVar[Optional[str]] = contextvars.ContextVar(
    "hermes_device_session_id", default=None)


def current_session_id() -> str:
    """The session the running turn serves: the plugin's own override (set around reference
    expansion, which runs before the turn binds the session), else the HERMES_SESSION_ID context
    variable of gateway.session_context. Never the process environment, which agent
    construction overwrites. "" when unset."""
    override = SESSION_OVERRIDE.get()
    if override is not None:
        return override
    try:
        from gateway.session_context import _SESSION_ID, _UNSET
    except Exception:
        return ""
    value = _SESSION_ID.get()
    return "" if value is _UNSET or not isinstance(value, str) else value


def session_cwd() -> str:
    """The session cwd context variable Hermes sets from the frozen policy, or ""."""
    try:
        from agent.runtime_cwd import scoped_session_cwd
        return scoped_session_cwd()
    except Exception:
        return ""


def is_placeholder_cwd(cwd: str) -> bool:
    ph = placeholder()
    if not ph or not cwd:
        return False
    try:
        return posixpath.normpath(cwd) == ph or os.path.realpath(cwd) == ph
    except (OSError, ValueError):
        return False


def resolve_session(session_id: str, cwd: Optional[str] = None) -> Resolution:
    """Section 8.3 for a running turn: lineage resolution, plus the placeholder rule (a session
    whose cwd is the placeholder and that has no binding fails closed), plus the implicit
    sandbox binding of ``fallback: device``."""
    res = hub().resolve(session_id)
    if res.state == STATE_NEVER_BOUND:
        job = job_resolution(res)
        if job is not None:
            return job
    if res.state == STATE_NEVER_BOUND and any(is_placeholder_cwd(c) for c in (session_cwd(), cwd or "")):
        return Resolution(STATE_FAIL_CLOSED, session_id,
                          reason="was created for a device (its cwd is the placeholder) but is not bound")
    if res.state == STATE_NEVER_BOUND and fallback() == "device":
        return sandbox_resolution(res)
    return res


def job_resolution(res: Resolution) -> Optional[Resolution]:
    """For a run of a scheduled job that has a device (docs/browser.md section 3.5): bound to that
    device and the job's directory, or fail closed when it cannot be used. None for any other
    session."""
    jobs = sys.modules.get("hermes_device_jobs")
    if jobs is None or getattr(jobs, "_browser_ref", None) is None:
        return None
    return jobs.resolution(res)


_SANDBOX_NAME = re.compile(r"[A-Za-z0-9_-][A-Za-z0-9._-]{0,127}")


# file_remove unlinks a symlink rather than following it, but a sandbox delete must
# leave even the link itself intact. Check the entire tree without following links.
# Service devices run commands without a spool; isolate Python from the work tree.
_CHECK_SANDBOX_TREE = """
import os, sys
path = sys.argv[1]
root = os.path.dirname(path)
if os.getcwd() != root or os.path.islink(path) or not os.path.isdir(path):
    sys.exit(42)
def fail(error):
    raise error
for base, dirs, files in os.walk(path, onerror=fail):
    for name in dirs + files:
        item = os.path.join(base, name)
        if os.path.islink(item) and os.path.commonpath([root, os.path.realpath(item)]) != root:
            sys.exit(42)
"""


def on_session_delete(session_id: str = "", reason: str = "", explicit_delete: bool = False, **_kwargs) -> None:
    """Only the named, committed user delete; never prune, expiry or cascade ids."""
    if explicit_delete is True and reason == "delete" and session_id:
        try:
            hub().sandbox_removals(session_id)
        except Exception:
            logger.warning("device: could not queue sandbox removal", exc_info=True)


def sandbox_dir_name(session_id: str) -> str:
    """The directory name of a lineage root in the sandbox: the session id when it is a safe
    file name, else a cleaned prefix, "~" and a hash of the id. Safe names never hold "~", so
    distinct ids never share a directory."""
    if _SANDBOX_NAME.fullmatch(session_id):
        return session_id
    clean = re.sub(r"[^A-Za-z0-9._-]", "_", session_id)[:64].lstrip(".") or "session"
    return f"{clean}~{hashlib.sha256(session_id.encode('utf-8', 'surrogatepass')).hexdigest()[:12]}"


def sandbox_resolution(res: Resolution) -> Resolution:
    """The implicit binding of a never-bound session to its directory on the sandbox device
    (``fallback: device``), or a sandbox fail-closed resolution when the sandbox cannot serve it.
    The binding is computed, not stored: it never enters ``bindings`` or ``ever_bound``, so an
    explicit bind still works and wins."""
    sid, target, root = res.session_id, fallback_device(), fallback_root()
    if not target or not root:
        return Resolution(STATE_FAIL_CLOSED, sid, sandbox=True,
                          reason="has no sandbox: fallback_device or fallback_root is not set correctly")
    try:
        conn = hub().device(target)
        if conn is None and hub().seen(target):
            raise DeviceError(f"device {target} is not connected")
        if conn is None:
            conn = hub().find_device(target)
    except DeviceError as exc:
        why = f"is ambiguous ({exc})" if "several" in str(exc) else "is not connected"
        return Resolution(STATE_FAIL_CLOSED, sid, sandbox=True, reason=f"runs in the sandbox device {target}, which {why}")
    device_root = next((r for r in conn.roots if is_under(root, r)), None)
    if device_root is None:
        return Resolution(STATE_FAIL_CLOSED, sid, sandbox=True,
                          reason=f"runs in the sandbox device {conn.name} [{conn.device_id}], whose roots "
                                 f"({', '.join(conn.roots) or 'none'}) do not hold fallback_root {root}")
    lineage_root = res.root or sid
    directory = posixpath.join(root, sandbox_dir_name(lineage_root))
    generation = "sb" + hashlib.sha256(f"{conn.device_id}\0{directory}".encode()).hexdigest()[:10]
    hub().note_sandbox_dir(conn.device_id, directory, device_root)
    binding = Binding(session_id=lineage_root, device_id=conn.device_id, dir=directory, generation=generation,
                      bound_at=0.0)
    return Resolution(STATE_BOUND, sid, via=lineage_root, binding=binding, root=lineage_root, sandbox=True)


def where(res: Resolution) -> str:
    """How a bound resolution reads in messages."""
    b = res.binding
    if res.sandbox:
        return f"runs in the sandbox device {b.device_id if b else fallback_device()}"
    return f"is bound to device {b.device_id if b else '?'}"


def resolve_current() -> Resolution:
    return resolve_session(current_session_id())


@dataclass(frozen=True)
class GuardBudget:
    """What the pre_tool_call guard may spend: Hermes abandons a hook callback that runs past
    ``plugins.hook_callback_timeout`` and blocks that tool's later calls while it backs off. The guard
    ends inside half of that timeout; its waits for an away device take at most a quarter of it, in all."""
    wait_until: float  # time.monotonic() deadline of every wait for the device
    end: float  # time.monotonic() deadline of the whole guard

    @classmethod
    def start(cls) -> Optional["GuardBudget"]:
        cap = _hook_timeout()
        if cap <= 0:
            return None
        now = time.monotonic()
        return cls(now + cap / 4, now + cap / 2)

    def wait_left(self) -> float:
        return max(0.0, self.wait_until - time.monotonic())

    def left(self) -> float:
        return max(0.0, self.end - time.monotonic())


# Set while pre_tool_call runs; tool handlers run outside it and wait the full reconnect time.
_GUARD: contextvars.ContextVar[Optional[GuardBudget]] = contextvars.ContextVar("hermes_device_guard", default=None)


def _device_wait() -> tuple[Optional[float], bool]:
    """``(timeout, mark_waited_out)`` for Hub.await_device: the full wait in a tool handler, what is
    left of the guard's wait budget in the pre_tool_call hook."""
    budget = _GUARD.get()
    if budget is None:
        return None, True
    return budget.wait_left(), False


# Seconds a terminal call's guard waited for the device, by session, for the command's note.
_WAITED: dict[str, float] = {}
_WAITED_LOCK = threading.Lock()


def await_resolution(res: Resolution) -> tuple[Resolution, float]:
    """For a tool call: wait for the device of a bound session, or the sandbox device of a sandbox
    session, while it reconnects (Hub.await_device). Returns the resolution to use and the seconds
    waited."""
    if res.state == STATE_BOUND and res.binding is not None:
        # A binding (stored, or a scheduled job's device) names a device this Hermes knows, also when
        # this process has not seen it connect yet (a gateway that took over from a carrier, 4.7 point 8).
        timeout, mark = _device_wait()
        _, waited = hub().await_device(res.binding.device_id, timeout=timeout, known=True, mark_waited_out=mark)
        return res, waited
    if res.state == STATE_FAIL_CLOSED and res.sandbox and fallback_device():
        timeout, mark = _device_wait()
        conn, waited = hub().await_device(fallback_device(), timeout=timeout, mark_waited_out=mark)
        if conn is not None and waited > 0:
            return resolve_session(res.session_id), waited
        return res, waited
    return res, 0.0


def note_waited(session_id: str, waited: float) -> None:
    if waited > 0 and session_id:
        with _WAITED_LOCK:
            _WAITED[session_id] = _WAITED.get(session_id, 0.0) + waited


def take_waited(session_id: str) -> float:
    with _WAITED_LOCK:
        return _WAITED.pop(session_id, 0.0)


def reconnect_note(device_id: str, waited: float) -> str:
    """The status line of a command that waited for its device."""
    return f"[talaria: waited {waited:.0f}s for device {device_id} to reconnect]\n"


def valid_hooks() -> frozenset[str]:
    """The plugin hook names this Hermes knows. Hooks that a patched Hermes adds are registered
    only when it has them."""
    try:
        from hermes_cli.plugins import VALID_HOOKS
    except ImportError:
        return frozenset()
    return frozenset(VALID_HOOKS)


# The session.list audience of one device: the Talaria hub sends it on the device's gateway leg.
LIST_AUDIENCE_PREFIX = "hermes-device:"


def filter_session_list(audience: Any = None, session_ids: Any = None, **_kwargs) -> Optional[list[str]]:
    """The ``filter_session_list`` hook (Talaria Hermes patch 0004): for audience ``hermes-device:<id>``,
    the ids among ``session_ids`` whose lineage is bound to device ``<id>``. None for any other
    audience, which this plugin does not judge. A session that cannot be resolved is left out."""
    if not isinstance(audience, str) or not audience.startswith(LIST_AUDIENCE_PREFIX):
        return None
    device_id = audience[len(LIST_AUDIENCE_PREFIX):]
    kept: list[str] = []
    if not device_id:
        return kept
    h = hub()
    for sid in session_ids or ():
        if not isinstance(sid, str) or not sid:
            continue
        try:
            res = h.resolve(sid)
        except Exception:
            logger.debug("device: cannot resolve %s for a session list", sid, exc_info=True)
            continue
        if res.state == STATE_BOUND and res.binding is not None and res.binding.device_id == device_id:
            kept.append(sid)
    return kept


def runs_on_pod(res: Resolution) -> bool:
    return res.state == STATE_NEVER_BOUND and fallback() == "local"


# --- device helpers -----------------------------------------------------------------------------

_MARK = "__HERMES_DEVICE_{}__"


def _sh(script: str, *args: str) -> str:
    """A command line that runs ``script`` with /bin/sh whatever the device user's shell is."""
    return "exec /bin/sh -c " + " ".join(shlex.quote(a) for a in (script, "sh", *args))


def run_script(device_id: str, script: str, args: Iterable[str], cwd: str, timeout: float = 30,
               stdin: Optional[str] = None, output_in_error: bool = True,
               wait_slack: float = 5, send_timeout: float = SEND_TIMEOUT_S) -> tuple[int, str, str]:
    """Run a /bin/sh script on the device. Returns ``(code, output after the marker, error)``.
    The marker keeps shell startup noise out of the result. Without the marker the error is the
    output, unless output_in_error is false (for output that may hold file contents)."""
    mark = _MARK.format(uuid.uuid4().hex[:12])
    full = f"printf '%s\\n' {shlex.quote(mark)}\n{script}"
    code, out, proc = hub().run(device_id, _sh(full, *args), cwd, timeout, stdin=stdin, wait_slack=wait_slack,
                                send_timeout=send_timeout)
    idx = out.find(mark + "\n")
    body = out[idx + len(mark) + 1:] if idx >= 0 else ""
    err = proc.error or ("" if idx >= 0 or not output_in_error else out.strip())
    return code, body, err


def device_pwd(h: Hub, device_id: str, directory: str) -> str:
    """The device's ``pwd -P`` of ``directory``. Raises :class:`BindError` 422 when refused."""
    code, out, proc = h.run(device_id, "pwd -P", directory)
    if code != 0:
        message = proc.error or out.strip() or f"exit {code}"
        if code == EXIT_LOST:
            raise BindError(409, "device_offline", message)
        raise BindError(422, "dir_refused", message)
    lines = [ln for ln in out.strip().splitlines() if ln.startswith("/")]
    if not lines:
        raise BindError(422, "dir_refused", f"device did not report a directory for {directory}")
    return posixpath.normpath(lines[-1])


_LIST_DIRS = r"""
cd -P -- "$1" 2>/dev/null || { echo "cannot enter $1" >&2; exit 2; }
pwd -P
for f in * .*; do
  case $f in .|..) continue ;; esac
  [ -d "$f" ] && printf '%s\0' "$f"
done
exit 0
"""


def list_device_dirs(device_id: str, path: str) -> tuple[str, list[str]]:
    """``(resolved path, subdirectory names)`` on the device; raises :class:`BindError`."""
    conn = hub().device(device_id)
    if conn is None:
        raise BindError(409, "device_offline", f"device {device_id} is not connected")
    path = path or (conn.roots[0] if conn.roots else "")
    if not posixpath.isabs(path):
        raise BindError(400, "bad_dir", "path must be an absolute device path")
    path = posixpath.normpath(path)
    code, body, err = run_script(device_id, _LIST_DIRS, [path], cwd=path)
    if code == EXIT_LOST:
        raise BindError(409, "device_offline", err or f"device {device_id} is not connected")
    if code != 0:
        raise BindError(422, "dir_refused", err or body.strip() or f"exit {code}")
    head, _, rest = body.partition("\n")
    names = sorted({n for n in rest.split("\0") if n and "/" not in n})
    return posixpath.normpath(head.strip() or path), names[:MAX_DIR_ENTRIES]


_RESOLVE = r"""
for p in "$@"; do
  n=0
  while [ -L "$p" ] && [ $n -lt 40 ]; do
    t=$(readlink -- "$p") || break
    case $t in /*) p=$t ;; *) p=$(dirname -- "$p")/$t ;; esac
    n=$((n+1))
  done
  d=$(dirname -- "$p"); b=$(basename -- "$p"); rest=""
  while [ ! -d "$d" ]; do rest=$(basename -- "$d")/$rest; d=$(dirname -- "$d"); done
  d=$(cd -P -- "$d" 2>/dev/null && pwd -P) || d=/
  case $b in /) printf '%s\0' "$d" ;; *) printf '%s\0' "${d%/}/$rest$b" ;; esac
done
"""


def run_script_bounded(device_id: str, script: str, args: Iterable[str], cwd: str, timeout: float = 30,
                       what: str = "answer") -> tuple[int, str, str]:
    """run_script, and in the pre_tool_call hook one that ends inside the guard's budget (see GuardBudget):
    the device's timeout and the wait after it come from what is left of it, and a worker keeps a step
    that Hub.start itself holds up (a sandbox mkdir) inside it too. Raises DeviceError when it ran out."""
    budget = _GUARD.get()
    if budget is None:
        return run_script(device_id, script, args, cwd, timeout)
    left = budget.left()
    if left <= 0.05:
        raise DeviceError(f"device {device_id} did not answer in time to {what}")
    timeout = min(timeout, max(0.05, left * 0.6))
    if not hub().needs_sandbox_dir(device_id, cwd):
        return run_script(device_id, script, args, cwd, timeout=timeout, wait_slack=max(0.0, left - timeout),
                          send_timeout=max(0.05, left))
    box: list = []
    done = threading.Event()
    ctx = contextvars.copy_context()

    def work() -> None:
        try:
            box.append(ctx.run(run_script, device_id, script, args, cwd, timeout=timeout,
                               wait_slack=max(0.0, left - timeout)))
        except BaseException as exc:
            box.append(exc)
        finally:
            done.set()
    threading.Thread(target=work, daemon=True, name="device-guard-rpc").start()
    if not done.wait(left) or not box:
        raise DeviceError(f"device {device_id} did not answer in time to {what}")
    if isinstance(box[0], BaseException):
        raise box[0]
    return box[0]


def device_realpaths(res: Resolution, paths: list[str]) -> list[str]:
    """Each absolute device path with symlinks resolved on the device (missing tails kept)."""
    if not paths:
        return []
    b = res.binding
    code, body, err = run_script_bounded(b.device_id, _RESOLVE, paths, cwd=b.dir, what=f"check {', '.join(paths)}")
    out = [posixpath.normpath(p) for p in body.split("\0")[:len(paths)] if p]
    if code != 0 or len(out) != len(paths):
        raise DeviceError(err or f"device {b.device_id} could not resolve {', '.join(paths)} (exit {code})")
    return out


_READ = r"""
p=$1; max=$2
if [ -d "$p" ]; then echo D; exit 0; fi
if [ ! -e "$p" ]; then echo N; exit 0; fi
if [ ! -f "$p" ]; then echo X; exit 0; fi
n=$(wc -c < "$p" 2>/dev/null | tr -d ' ') || exit 3
echo "F $n"
head -c "$max" < "$p" 2>/dev/null || exit 3
"""


@dataclass(frozen=True)
class DeviceFile:
    kind: str  # "file", "dir", "missing", "other"
    size: int = 0
    text: str = ""


def read_device_file(res: Resolution, path: str, max_bytes: int = MAX_READ_BYTES) -> DeviceFile:
    b = res.binding
    code, body, err = run_script(b.device_id, _READ, [path, str(max_bytes)], cwd=b.dir)
    head, _, rest = body.partition("\n")
    if code != 0 or not head:
        raise DeviceError(err or f"device {b.device_id} could not read {path} (exit {code})")
    if head == "D":
        return DeviceFile("dir")
    if head == "N":
        return DeviceFile("missing")
    if head == "X":
        return DeviceFile("other")
    if head.startswith("F "):
        try:
            size = int(head[2:].strip())
        except ValueError:
            size = len(rest)
        return DeviceFile("file", size, rest)
    raise DeviceError(f"device {b.device_id} sent an unreadable answer for {path}")


def active_conn(res: Resolution) -> DeviceConn:
    timeout, mark = _device_wait()
    conn = (hub().await_device(res.binding.device_id, timeout=timeout, mark_waited_out=mark)[0]
            if res.binding else None)
    if conn is None:
        device = res.binding.device_id if res.binding else "?"
        raise DeviceError(f"device {device} is not connected; session {res.session_id} cannot reach its files")
    return conn


def device_abs_path(res: Resolution, path: str, *, cwd: Optional[str] = None) -> str:
    """``path`` as an absolute device path: ``~`` against the device home, relative paths against
    the session's device cwd."""
    path = (path or "").strip()
    if not path:
        raise DeviceError("empty path")
    if path == "~" or path.startswith("~/"):
        home = active_conn(res).home
        if not posixpath.isabs(home or ""):
            raise DeviceError("the device did not report its home directory")
        path = home + path[1:]
    elif path.startswith("~"):
        raise DeviceError(f"{path}: ~user paths are not supported on devices")
    if not posixpath.isabs(path):
        path = posixpath.join(cwd or hub().device_cwd(res.binding, res.session_id), path)
    return posixpath.normpath(path)


# --- device write denylist (section 8.6) --------------------------------------------------------

_PROBE_HOME = "/__hermes_device_probe_home__"


def device_denylist(home: str) -> tuple[set[str], list[str], set[str]]:
    """``(denied paths, denied prefixes, approval paths)`` of Hermes's write denylist rebuilt for
    a device home. Hermes's builders realpath on the server and add server HERMES_HOME files, so
    they are called with a probe home; entries under it are moved to the device home, /etc
    entries are kept, and the server's HERMES_HOME entries are dropped."""
    from agent import file_safety
    from agent.file_safety import build_write_denied_paths, build_write_denied_prefixes
    if hasattr(file_safety, "build_write_approval_paths"):
        approval_paths = file_safety.build_write_approval_paths
    else:
        # Upstream keyed the approval paths by approval class after v0.23.1 (~/.ssh/config, login shell rc files).
        def approval_paths(h: str) -> set[str]:
            return set(file_safety._approval_paths_by_key(h))

    home = posixpath.normpath(home)

    def rebase(p: str) -> Optional[str]:
        if p == _PROBE_HOME or p.startswith(_PROBE_HOME + "/"):
            return home.rstrip("/") + p[len(_PROBE_HOME):]
        if p.startswith("/etc/"):
            return p
        return None

    denied = {q for p in build_write_denied_paths(_PROBE_HOME) if (q := rebase(p))}
    prefixes = [q for p in build_write_denied_prefixes(_PROBE_HOME) if (q := rebase(p))]
    approval = {q for p in approval_paths(_PROBE_HOME) if (q := rebase(p))}
    return denied, prefixes, approval


_REAL_HOME = r"""cd -P -- "$1" 2>/dev/null && pwd -P"""


def device_homes(conn: DeviceConn) -> list[str]:
    """The device's home as it reported it and, when it differs, its real path (``pwd -P`` on the
    device, asked once per connection). Roots are real paths, so a home behind a symbolic link
    would otherwise never match a path inside them."""
    home = posixpath.normpath(conn.home)
    if conn.real_home is None and conn.roots:
        code, body, _err = run_script_bounded(conn.device_id, _REAL_HOME, [home], cwd=conn.roots[0], timeout=10,
                                              what="find its home folder")
        lines = [ln for ln in body.splitlines() if ln.startswith("/")]
        if code not in (EXIT_LOST, EXIT_KILLED):
            real = lines[-1] if code == 0 and lines else ""
            conn.real_home = real if real and posixpath.normpath(real) == real else ""
    return list(dict.fromkeys([home, *([conn.real_home] if conn.real_home else [])]))


# Credential folders and file types under a device home that the read route also refuses, beyond
# Hermes's own lists: other agents' and tools' sign-ins, the talaria daemon state (also under its name before the rename) (its
# control secret), and key files.
EXTRA_READ_DENIED_DIRS = (".config/talaria", ".config/hermes-device", ".claude", ".codex", ".terraform.d", ".config/hermes")
READ_DENIED_EXTS = (".key", ".pem", ".p12", ".pfx")


def _home_denial(home: str, path: str, read: bool) -> Optional[str]:
    """Why a home rule refuses ``path``: ``"approval"``, ``"credential"`` or None. Paths compare
    case-folded, since macOS file systems ignore case."""
    from agent import file_safety
    from agent.context_references import _SENSITIVE_HOME_FILES

    p, h = path.lower(), home.lower()
    denied, prefixes, approval = device_denylist(home)
    if p in {a.lower() for a in approval}:
        return "approval"
    if p in {d.lower() for d in denied} or any(p.startswith(x.lower()) or p + "/" == x.lower() for x in prefixes):
        return "credential"
    if not read:
        return None
    exact = {posixpath.join(h, str(x).lower()) for x in _SENSITIVE_HOME_FILES}
    dirs = [posixpath.join(h, d.lower()) for d in (*file_safety.HOME_CREDENTIAL_DIRS, *EXTRA_READ_DENIED_DIRS)]
    if p in exact or any(is_under(p, d) for d in dirs):
        return "credential"
    hermes = posixpath.join(h, ".hermes")
    hermes_homes = [hermes]
    profiles = posixpath.join(hermes, "profiles") + "/"
    if p.startswith(profiles) and "/" in p[len(profiles):]:
        hermes_homes.append(profiles + p[len(profiles):].split("/", 1)[0])
    names = [str(n).replace(os.sep, "/").lower() for n in file_safety._CREDENTIAL_FILE_NAMES]
    read_dirs = [d.lower() for d, _dir_msg, _file_msg in file_safety._READ_DENIED_DIRS] + ["skills/.hub"]
    for hh in hermes_homes:
        if p in {posixpath.join(hh, n) for n in names} or any(is_under(p, posixpath.join(hh, d)) for d in read_dirs):
            return "credential"
    return None


def _credential_denial(conn: DeviceConn, path: str, read: bool) -> Optional[str]:
    for home in device_homes(conn):
        why = _home_denial(home, path, read)
        if why:
            return why
    return None


def remove_for_session(session_id: str, path: str) -> Optional[bool]:
    """Remove ``path`` on the device that serves the session, with a ``file_remove`` request that needs no
    command and so no spool folder (it works when the disk is full). True: removed, or already gone. None: no
    device or no ``file_remove`` there (an older device, a session on the server): the caller runs a command
    instead. The caller has already checked the chat owns the path. Raises :class:`BindError` when the device
    refuses or fails; call from a worker thread."""
    try:
        res = upload_resolution(session_id)
    except BindError:
        return None
    conn = hub().device(res.binding.device_id)
    if conn is None or CAPABILITY_FILE_REMOVE not in getattr(conn, "capabilities", ()):
        return None
    return _load_sibling("hermes_device_files", "files.py").device_remove(conn, path)


def device_write_denial(conn: DeviceConn, path: str) -> Optional[str]:
    """Why a write to the absolute device ``path`` is refused, or None."""
    path = posixpath.normpath(path)
    if not conn.within_roots(path):
        return f"{path} is outside the device roots ({', '.join(conn.roots) or 'none'})"
    if not posixpath.isabs(conn.home or ""):
        return "the device did not report its home directory, so its credential paths cannot be checked"
    why = _credential_denial(conn, path, read=False)
    if why == "approval":
        return f"{path} needs approval on the device and file tools cannot ask for it here"
    if why:
        return f"{path} is a protected credential or system path"
    return None


# --- attachment uploads (section 9) ------------------------------------------------------------

MAX_UPLOAD_BYTES = 32 * 1024 * 1024
# Each upload holds its file several times over in the gateway's memory, so only a few run at once.
MAX_UPLOADS = 2
UPLOADS = threading.BoundedSemaphore(MAX_UPLOADS)
MAX_UPLOAD_NAME = 120
UPLOAD_DIR = (".hermes", "attachments")
UPLOAD_TIMEOUT_S = 300

_UPLOAD_DIR_SCRIPT = r"""
umask 077
pwd -P
c=.
for part in "$@"; do
  c=$c/$part
  if [ -L "$c" ]; then echo "${c#./} is a symbolic link" >&2; exit 4; fi
  if [ -e "$c" ] && [ ! -d "$c" ]; then echo "${c#./} is not a folder" >&2; exit 4; fi
  [ -d "$c" ] || mkdir -- "$c" || exit 3
done
cd -P -- "$c" || exit 3
pwd -P
"""

_UPLOAD_WRITE_SCRIPT = r"""
want=$1; name=$2; stem=$3; ext=$4
[ "$(pwd -P)" = "$want" ] || { echo "the attachments folder moved" >&2; exit 4; }
if [ "$(printf 'YQ==' | base64 -d 2>/dev/null)" = a ]; then dec() { base64 -d; }
elif [ "$(printf 'YQ==' | base64 -D 2>/dev/null)" = a ]; then dec() { base64 -D; }
elif [ "$(printf 'YQ==' | openssl base64 -d -A 2>/dev/null)" = a ]; then dec() { openssl base64 -d -A; }
else echo "the device has no base64 decoder" >&2; exit 5; fi
umask 077
n=$name; i=2
while [ -e "$n" ] || [ -L "$n" ]; do
  [ "$i" -le 999 ] || { echo "too many files named $name" >&2; exit 6; }
  n=$stem-$i$ext; i=$((i+1))
done
set -C
exec 3> "$n" || { echo "could not create $n" >&2; exit 6; }
set +C
dec >&3 || { rm -f -- "$n"; echo "could not write $n" >&2; exit 5; }
exec 3>&-
printf '%s\n' "$n"
"""

_UPLOAD_NAME_BAD = re.compile(r"[\x00-\x1f\x7f/\\]+")


def upload_name(name: str) -> str:
    """A file name that is safe on any device: the last path part, without control characters,
    slashes or leading dots, at most MAX_UPLOAD_NAME bytes of UTF-8, else ``attachment``."""
    base = str(name or "").replace("\\", "/").rsplit("/", 1)[-1]
    clean = _UPLOAD_NAME_BAD.sub("_", base).strip().lstrip(".").strip()
    encoded = clean.encode("utf-8", "ignore")
    if len(encoded) > MAX_UPLOAD_NAME:
        stem, dot, ext = clean.rpartition(".")
        ext = dot + ext if dot and len(ext.encode()) <= 16 else ""
        keep = MAX_UPLOAD_NAME - len(ext.encode())
        clean = (stem if ext else clean).encode("utf-8", "ignore")[:keep].decode("utf-8", "ignore").rstrip() + ext
    return clean or "attachment"


def upload_resolution(session_id: str) -> Resolution:
    """The binding that serves a session's uploads: its own or an ancestor's, or the sandbox for a
    never-bound session with ``fallback: device``. Raises :class:`BindError` when no device serves it."""
    res = hub().resolve(session_id)
    if res.state == STATE_NEVER_BOUND:
        if fallback() == "local":
            raise BindError(409, "runs_on_pod", f"session {session_id} runs on the Hermes server, not on a device")
        if fallback() != "device":
            raise BindError(409, "fail_closed", f"session {session_id} is not bound to a device and runs nowhere")
        res = sandbox_resolution(res)
    if res.state != STATE_BOUND or res.binding is None:
        raise BindError(409, "fail_closed", fail_closed_message(res))
    return res


def put_session_file(session_id: str, name: str, data: bytes) -> dict:
    """Write an attached file into ``.hermes/attachments`` of the session's device directory and
    return ``{"path", "name", "device_id", "bytes"}``. The folder and every part of it must be a
    real folder inside the binding directory, and the file must pass the write rules of file tools
    (device roots, credential denylist; the server's write-safe folders do not apply, since a script on the
    device writes it, not a file tool of the server). An existing file is never
    overwritten. Raises :class:`BindError`."""
    import base64

    if len(data) > MAX_UPLOAD_BYTES:
        raise BindError(413, "too_large", f"the file is larger than {MAX_UPLOAD_BYTES // (1024 * 1024)} MB")
    res = upload_resolution(session_id)
    b = res.binding
    conn = hub().device(b.device_id)
    if conn is None:
        raise BindError(409, "device_offline", f"device {b.device_id} is not connected")
    clean = upload_name(name)
    code, body, err = run_script(b.device_id, _UPLOAD_DIR_SCRIPT, UPLOAD_DIR, cwd=b.dir)
    if code == EXIT_LOST:
        raise BindError(409, "device_offline", err or f"device {b.device_id} is not connected")
    lines = [ln for ln in body.splitlines() if ln.startswith("/")]
    if code != 0 or len(lines) != 2:
        raise BindError(422, "write_refused", err or body.strip() or f"exit {code}")
    root, folder = (posixpath.normpath(ln) for ln in lines)
    if folder != posixpath.join(root, *UPLOAD_DIR):
        raise BindError(422, "write_refused", f"{folder} is not inside the session folder {b.dir}")
    target = posixpath.join(folder, clean)
    why = device_write_denial(conn, target)
    if why:
        raise BindError(422, "write_refused", why)
    stem, dot, ext = clean.rpartition(".")
    stem, ext = (stem, dot + ext) if dot and stem else (clean, "")
    code, body, err = run_script(b.device_id, _UPLOAD_WRITE_SCRIPT, [folder, clean, stem, ext], cwd=folder,
                                 timeout=UPLOAD_TIMEOUT_S, stdin=base64.b64encode(data).decode("ascii"))
    if code == EXIT_LOST:
        raise BindError(409, "device_offline", err or f"device {b.device_id} is not connected")
    written = body.strip().splitlines()[-1] if body.strip() else ""
    if code != 0 or not written or "/" in written:
        raise BindError(422, "write_refused", err or body.strip() or f"exit {code}")
    return {"path": posixpath.join(folder, written), "name": written, "device_id": b.device_id, "bytes": len(data)}


# --- file reads for the hub (section 9) --------------------------------------------------------

MAX_FILE_READ_BYTES = 32 * 1024 * 1024
# Each read holds its file about four times over in the gateway's memory at its peak (the output
# text, its payload, the payload as bytes and the decoded bytes), so only a few run at once. A
# slot stays taken until the answer is sent.
MAX_FILE_READS = 2
FILE_READS = threading.BoundedSemaphore(MAX_FILE_READS)
FILE_READ_TIMEOUT_S = 120
MAX_FILE_PATH = 4096

# Prints the real folder (pwd -P) and a NUL, one status line, then for a file its base64 on one
# line. It opens the file from the folder that pwd -P names. The name must not be a symbolic
# link or have other hard links, and both open descriptors must be the file the name holds.
_FILE_READ_SCRIPT = r"""
set -f
d=$1; b=$2; max=$3
cd -P -- "$d" 2>/dev/null || { printf '\0N\n'; exit 0; }
printf '%s\0' "$(pwd -P)"
if [ -L "$b" ]; then echo L; exit 0; fi
if [ ! -e "$b" ]; then echo N; exit 0; fi
if [ ! -f "$b" ]; then echo X; exit 0; fi
if [ ! -r "$b" ]; then echo U; exit 0; fi
exec 3< "$b" || { echo U; exit 0; }
exec 4< "$b" || { echo U; exit 0; }
if [ -L "$b" ] || [ ! "$b" -ef /dev/fd/3 ] || [ ! "$b" -ef /dev/fd/4 ]; then echo L; exit 0; fi
exec 4<&-
set -- $(ls -lnd -- "$b")
[ "$2" = 1 ] || { echo H; exit 0; }
n=$5
case $n in ''|*[!0-9]*) echo U; exit 0 ;; esac
if [ "$n" -gt "$max" ]; then echo "B $n"; exit 0; fi
if command -v base64 >/dev/null 2>&1; then enc() { base64; }
elif command -v openssl >/dev/null 2>&1; then enc() { openssl base64 -A; }
else echo E; exit 0; fi
echo "F $n"
head -c "$n" <&3 | enc | tr -d '\n'
"""

_FILE_READ_REFUSALS = {
    "L": "is a symbolic link, or changed while it was opened",
    "X": "is not a regular file",
    "H": "has more than one hard link",
    "U": "could not be opened",
    "E": "cannot be sent: the device has no base64 encoder",
}


def device_read_denial(conn: DeviceConn, path: str) -> Optional[str]:
    """Why the hub may not read the absolute device ``path``, or None: outside the device's roots,
    or a credential path of file tools rebuilt for the device's home (its reported and its real
    path, case-folded). That is the sensitive home files, credential folders and write denylist
    of section 8.6, Hermes's read denylist under ``<home>/.hermes`` and each of its profiles,
    EXTRA_READ_DENIED_DIRS, project ``.env`` files and key files (READ_DENIED_EXTS) anywhere."""
    path = posixpath.normpath(path)
    why = device_roots_denial(conn, path)
    if why:
        return why
    if device_secret(conn, path):
        return f"{path} is a protected credential path"
    return None


def device_roots_denial(conn: DeviceConn, path: str) -> Optional[str]:
    """Why ``path`` cannot be checked or read at all on the device (outside its roots, or no home to
    check credential paths against), or None. Not a secret rule."""
    path = posixpath.normpath(path)
    if not conn.within_roots(path):
        return f"{path} is outside the device roots ({', '.join(conn.roots) or 'none'})"
    if not posixpath.isabs(conn.home or ""):
        return "the device did not report its home directory, so its credential paths cannot be checked"
    return None


def secret_basename(path: str) -> bool:
    """A project ``.env`` file or a key file, by its last part, anywhere."""
    from agent import file_safety

    base = posixpath.basename(path).lower()
    return base in file_safety._BLOCKED_PROJECT_ENV_BASENAMES or base.endswith(READ_DENIED_EXTS)


def device_secret(conn: DeviceConn, path: str) -> bool:
    """Whether the absolute device ``path`` is a credential path by the read rules of
    :func:`device_read_denial`: the device home rules, ``.env`` files and key files."""
    path = posixpath.normpath(path)
    return bool(_credential_denial(conn, path, read=True)) or secret_basename(path)


def _clean_device_path(path: Any) -> Optional[str]:
    if not isinstance(path, str) or not path.startswith("/") or path.startswith("//") \
            or len(path.encode("utf-8", "replace")) > MAX_FILE_PATH:
        return None
    if posixpath.normpath(path) != path or any(ord(c) < 0x20 or ord(c) == 0x7f for c in path):
        return None
    return path if posixpath.basename(path) not in ("", ".", "..") else None


def get_session_file(session_id: str, path: Any, *, max_bytes: Optional[int] = None) -> tuple[str, bytes]:
    """Read a file of the device that serves a session, for the hub to show the user, and return
    ``(name, bytes)``. The session resolves as for uploads: its own binding, an ancestor's, or the
    sandbox. The path and its real path on the device must pass :func:`device_read_denial`. The
    file must be a regular file with one hard link whose last part is not a symbolic link, and at
    most MAX_FILE_READ_BYTES. Error messages never hold the device's output, which may be the
    file's contents, or the real path. Raises :class:`BindError`."""
    name, raw, _real = shell_read_file(session_id, path, max_bytes=max_bytes)
    return name, raw


def shell_read_file(session_id: str, path: Any, *, max_bytes: Optional[int] = None,
                    allow_secret: bool = False) -> tuple[str, bytes, str]:
    """:func:`get_session_file` that also returns the file's real path on the device. With
    ``allow_secret`` the credential rules are left to the caller (send_file's offers check the path
    and the real path themselves); the roots rules still apply."""
    import binascii

    max_bytes = MAX_FILE_READ_BYTES if max_bytes is None else max_bytes
    clean = _clean_device_path(path)
    if clean is None:
        raise BindError(400, "bad_path", "path must be an absolute, clean device path of a file")
    res = upload_resolution(session_id)
    b = res.binding
    conn = hub().device(b.device_id)
    if conn is None:
        raise BindError(409, "device_offline", f"device {b.device_id} is not connected")
    deny = device_roots_denial if allow_secret else device_read_denial
    why = deny(conn, clean)
    if why:
        raise BindError(422, "read_refused", why)
    folder, name = posixpath.split(clean)
    code, body, err = run_script(b.device_id, _FILE_READ_SCRIPT, [folder, name, str(max_bytes)],
                                 cwd=b.dir, timeout=FILE_READ_TIMEOUT_S, output_in_error=False)
    if code == EXIT_LOST:
        raise BindError(409, "device_offline", err or f"device {b.device_id} is not connected")
    nul = body.find("\0")
    eol = body.find("\n", nul + 1) if nul >= 0 else -1
    if code != 0 or nul < 0 or eol < 0:
        raise BindError(422, "read_failed", err or f"device {conn.name} could not read {clean} (exit {code})")
    real, status = body[:nul], body[nul + 1:eol]
    if status == "N" and not real:
        raise BindError(404, "not_found", f"{clean} does not exist on device {conn.name}")
    if not real.startswith("/") or posixpath.normpath(real) != real or "\ufffd" in real \
            or deny(conn, posixpath.join(real, name)):
        raise BindError(422, "read_refused", f"{clean} resolves to a path outside the device roots or to a "
                                             f"protected credential path")
    if status == "N":
        raise BindError(404, "not_found", f"{clean} does not exist on device {conn.name}")
    if status in _FILE_READ_REFUSALS:
        raise BindError(422, "read_refused", f"{clean} {_FILE_READ_REFUSALS[status]}")
    if status.startswith("B "):
        raise BindError(413, "too_large", f"{clean} is larger than {max_bytes // (1024 * 1024)} MB")
    if not status.startswith("F ") or not status[2:].isdigit():
        raise BindError(422, "read_failed", f"device {conn.name} sent an unreadable answer for {clean}")
    size = int(status[2:])
    try:
        payload = body[eol + 1:].rstrip().encode("ascii")
    except UnicodeEncodeError:
        payload = b""
    del body
    try:
        raw = binascii.a2b_base64(payload, strict_mode=True) if payload else b""
    except binascii.Error:
        raw = None
    del payload
    if raw is None or len(raw) != size:
        raise BindError(422, "read_failed", f"{clean} changed while it was read, or the device dropped output")
    return name, raw, posixpath.join(real, name)


# --- folder listing and diff for the hub (section 9) -------------------------------------------

MAX_LIST_ENTRIES = 1000
MAX_DIFF_BYTES = 1024 * 1024
MAX_DIFF_FILES = 500
MAX_DIFF_PATH_BYTES = 256 * 1024
MAX_UNTRACKED_BYTES = 256 * 1024
BROWSE_TIMEOUT_S = 60
# Listings and diffs are small, but each runs commands on the device, so only a few run at once.
MAX_BROWSES = 4
BROWSES = threading.BoundedSemaphore(MAX_BROWSES)

# Prints the real folder (pwd -P) and a NUL, one status line, then one NUL-ended record per entry:
# "<kind> <size> <name>". kind is d, f or o, with a leading l for a symbolic link (its target's
# kind). After MAX entries it prints a record "T" and stops.
_LIST_SCRIPT = r"""
d=$1; max=$2
cd -P -- "$d" 2>/dev/null || { printf '\0N\n'; exit 0; }
printf '%s\0' "$(pwd -P)"
if [ ! -r . ] || [ ! -x . ]; then echo U; exit 0; fi
echo D
n=0
for f in * .*; do
  set -f
  case $f in .|..) continue ;; esac
  [ -e "$f" ] || [ -L "$f" ] || continue
  if [ "$n" -ge "$max" ]; then printf 'T\0'; exit 0; fi
  n=$((n+1))
  l=; [ -L "$f" ] && l=l
  s=0
  if [ -d "$f" ]; then k=d
  elif [ -f "$f" ]; then
    k=f
    if [ -z "$l" ]; then set -- $(ls -lnd -- "$f" 2>/dev/null); s=${5:-0}; fi
  else k=o; fi
  case $s in ''|*[!0-9]*) s=0 ;; esac
  printf '%s %s %s\0' "$l$k" "$s" "$f"
done
exit 0
"""


def browse_resolution(session_id: str) -> tuple[Resolution, DeviceConn]:
    res = upload_resolution(session_id)
    conn = hub().device(res.binding.device_id)
    if conn is None:
        raise BindError(409, "device_offline", f"device {res.binding.device_id} is not connected")
    return res, conn


def _clean_device_dir(path: Any) -> Optional[str]:
    if path == "/":
        return path
    if not isinstance(path, str) or not path.startswith("/") or path.startswith("//") \
            or len(path.encode("utf-8", "replace")) > MAX_FILE_PATH:
        return None
    if posixpath.normpath(path) != path or any(ord(c) < 0x20 or ord(c) == 0x7f for c in path):
        return None
    return path


def _real_dir_refused(conn: DeviceConn, real: str) -> bool:
    return not real.startswith("/") or posixpath.normpath(real) != real or "\ufffd" in real \
        or device_read_denial(conn, real) is not None


def list_session_dir(session_id: str, path: Any) -> dict:
    """List a folder of the device that serves a session, for the hub's file viewer, and return
    ``{"path", "dir", "entries": [{"name", "kind", "link", "size"}], "truncated"}``. ``path``
    defaults to the session's folder (``dir``). The folder and its real path must pass
    :func:`device_read_denial`, and entries that do not pass it are left out. Raises
    :class:`BindError`."""
    res, conn = browse_resolution(session_id)
    b = res.binding
    clean = _clean_device_dir(path) if path else b.dir
    if clean is None:
        raise BindError(400, "bad_path", "path must be an absolute, clean device path of a folder")
    why = device_read_denial(conn, clean)
    if why:
        raise BindError(422, "read_refused", why)
    code, body, err = run_script(b.device_id, _LIST_SCRIPT, [clean, str(MAX_LIST_ENTRIES)], cwd=b.dir,
                                 timeout=BROWSE_TIMEOUT_S, output_in_error=False)
    if code == EXIT_LOST:
        raise BindError(409, "device_offline", err or f"device {b.device_id} is not connected")
    nul = body.find("\0")
    eol = body.find("\n", nul + 1) if nul >= 0 else -1
    if code != 0 or nul < 0 or eol < 0:
        raise BindError(422, "read_failed", err or f"device {conn.name} could not list {clean} (exit {code})")
    real, status = body[:nul], body[nul + 1:eol]
    if status == "N" and not real:
        raise BindError(404, "not_found", f"{clean} is not a folder on device {conn.name}")
    if _real_dir_refused(conn, real):
        raise BindError(422, "read_refused", f"{clean} resolves to a path outside the device roots or to a "
                                             f"protected credential path")
    if status == "U":
        raise BindError(422, "read_refused", f"{clean} cannot be opened")
    if status != "D":
        raise BindError(422, "read_failed", f"device {conn.name} sent an unreadable answer for {clean}")
    entries, truncated = [], False
    for rec in body[eol + 1:].split("\0"):
        if rec == "T":
            truncated = True
            continue
        kind, _, rest = rec.partition(" ")
        size, _, name = rest.partition(" ")
        if kind not in ("d", "f", "o", "ld", "lf", "lo") or not size.isdigit() or not name \
                or "/" in name or name in (".", "..") or "\ufffd" in name \
                or any(ord(c) < 0x20 or ord(c) == 0x7f for c in name):
            continue
        if device_read_denial(conn, posixpath.join(real, name)):
            continue
        entries.append({"name": name, "kind": {"d": "dir", "f": "file"}.get(kind[-1], "other"),
                        "link": kind.startswith("l"), "size": int(size)})
    entries.sort(key=lambda e: (e["kind"] != "dir", e["name"].lower(), e["name"]))
    return {"path": real, "dir": b.dir, "device_id": b.device_id, "entries": entries, "truncated": truncated}


# The git of the diff scripts: no pager, no fsmonitor hook, no hooks, no external diff or text
# conversion, submodules as one line, no implicit bare repositories, no optional locks (so it never
# writes the index), and no system config.
_DIFF_GIT = r"""
export GIT_OPTIONAL_LOCKS=0 GIT_TERMINAL_PROMPT=0 GIT_PAGER=cat PAGER=cat LC_ALL=C GIT_CONFIG_NOSYSTEM=1
unset GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE GIT_OBJECT_DIRECTORY GIT_ALTERNATE_OBJECT_DIRECTORIES GIT_COMMON_DIR
g() { git -c core.fsmonitor=false -c core.untrackedCache=false -c core.hooksPath=/dev/null -c diff.external= \
  -c core.pager=cat -c color.ui=false -c diff.submodule=short -c safe.bareRepository=explicit --no-pager "$@"; }
"""

# Prints the real folder and a NUL, then a status line: G (no git), R (not inside a work tree) or
# "B <base>", where base is HEAD or the empty tree. After B come the work tree's top, the git dir
# and the common git dir, each a real path ended by a NUL, then the --name-status -z list of
# changes in the folder against base (at most $2 bytes), a record "UNTRACKED", and the untracked
# files in it (at most $2 bytes), NUL-ended.
_DIFF_LIST_SCRIPT = _DIFF_GIT + r"""
d=$1; max=$2
cd -P -- "$d" 2>/dev/null || { printf '\0N\n'; exit 0; }
printf '%s\0' "$(pwd -P)"
command -v git >/dev/null 2>&1 || { echo G; exit 0; }
[ "$(g rev-parse --is-inside-work-tree 2>/dev/null)" = true ] || { echo R; exit 0; }
top=$(g rev-parse --show-toplevel 2>/dev/null) && [ -n "$top" ] || { echo R; exit 0; }
gd=$(g rev-parse --absolute-git-dir 2>/dev/null) && [ -n "$gd" ] || { echo R; exit 0; }
cd_=$(g rev-parse --git-common-dir 2>/dev/null) && [ -n "$cd_" ] || { echo R; exit 0; }
top=$(cd -P -- "$top" 2>/dev/null && pwd -P) || { echo R; exit 0; }
gd=$(cd -P -- "$gd" 2>/dev/null && pwd -P) || { echo R; exit 0; }
cd_=$(cd -P -- "$cd_" 2>/dev/null && pwd -P) || { echo R; exit 0; }
if g rev-parse -q --verify HEAD >/dev/null 2>&1; then base=HEAD
else base=$(g hash-object -t tree /dev/null) || exit 3; fi
echo "B $base"
printf '%s\0%s\0%s\0' "$top" "$gd" "$cd_"
g diff "$base" --name-status -z --no-renames --relative --no-ext-diff --ignore-submodules=dirty -- . | head -c "$max"
printf '\0UNTRACKED\0'
g ls-files -z --others --exclude-standard -- . 2>/dev/null | head -c "$max"
exit 0
"""

# Prints a line "K <n>" with how many of the given paths it skipped because they are regular files
# with more than one hard link, then the diff of the others against base, at most $5 bytes. git
# runs with the git dir and work tree that the list script reported and the plugin checked.
_DIFF_SCRIPT = _DIFF_GIT + r"""
want=$1; base=$2; GIT_DIR=$3; GIT_WORK_TREE=$4; max=$5; shift 5
export GIT_DIR GIT_WORK_TREE
cd -P -- "$want" 2>/dev/null || exit 4
[ "$(pwd -P)" = "$want" ] || { echo "the folder moved" >&2; exit 4; }
n=$#; i=0; skip=0
while [ "$i" -lt "$n" ]; do
  p=$1; shift; i=$((i+1))
  if [ -f "$p" ] && [ ! -L "$p" ]; then
    l=$(ls -lnd -- "$p" 2>/dev/null | awk '{print $2}')
    if [ "$l" != 1 ]; then skip=$((skip+1)); continue; fi
  fi
  set -- "$@" ":(literal)$p"
done
echo "K $skip"
[ "$#" -gt 0 ] || exit 0
g diff "$base" --no-renames --relative --no-ext-diff --no-textconv --no-color --submodule=short \
  --ignore-submodules=dirty -- "$@" | head -c "$max"
exit 0
"""

_DIFF_STATUS = {"A": "added", "M": "modified", "D": "deleted", "T": "modified", "U": "unmerged"}
_UNTRACKED = "UNTRACKED"
MAX_CHANGE_LIST_BYTES = MAX_UNTRACKED_BYTES


def _git_paths_ok(conn: DeviceConn, real: str, top: str, git_dir: str, common_dir: str) -> bool:
    """Whether git may run for the folder ``real``: its work tree's top holds the folder, and both
    git dirs are inside the device roots and pass :func:`device_read_denial`. So a ``.git`` file,
    ``core.worktree`` or ``GIT_DIR`` cannot point git at a repository or files elsewhere."""
    for p in (top, git_dir, common_dir):
        if not p.startswith("/") or posixpath.normpath(p) != p or "\ufffd" in p:
            return False
    return is_under(real, top) and not device_read_denial(conn, git_dir) and not device_read_denial(conn, common_dir)
_BASE_RE = re.compile(r"HEAD|[0-9a-f]{40}|[0-9a-f]{64}")


def _rel_ok(rel: str) -> bool:
    return bool(rel) and not rel.startswith("/") and posixpath.normpath(rel) == rel and rel != "." \
        and not rel.startswith("../") and "\ufffd" not in rel and not any(ord(c) < 0x20 or ord(c) == 0x7f for c in rel)


def session_diff(session_id: str) -> dict:
    """What changed in the session's folder by git: ``{"dir", "git", "files": [{"path", "status"}],
    "untracked": [<path>], "diff", "truncated", "hidden"}``. ``git`` is false when the folder is
    not in a git work tree or the device has no git. The diff is the work tree against HEAD (the
    empty tree before the first commit), limited to the folder, at most MAX_DIFF_BYTES. Paths that
    do not pass :func:`device_read_denial` are left out of the diff and the lists, and counted in
    ``hidden``. git runs read-only on the device. Raises :class:`BindError`."""
    res, conn = browse_resolution(session_id)
    b = res.binding
    why = device_read_denial(conn, b.dir)
    if why:
        raise BindError(422, "read_refused", why)
    code, body, err = run_script(b.device_id, _DIFF_LIST_SCRIPT, [b.dir, str(MAX_CHANGE_LIST_BYTES)], cwd=b.dir,
                                 timeout=BROWSE_TIMEOUT_S, output_in_error=False)
    if code == EXIT_LOST:
        raise BindError(409, "device_offline", err or f"device {b.device_id} is not connected")
    nul = body.find("\0")
    eol = body.find("\n", nul + 1) if nul >= 0 else -1
    if code != 0 or nul < 0 or eol < 0:
        raise BindError(422, "read_failed", err or f"device {conn.name} could not run git in {b.dir} (exit {code})")
    real, status = body[:nul], body[nul + 1:eol]
    if status == "N" and not real:
        raise BindError(404, "not_found", f"{b.dir} is not a folder on device {conn.name}")
    if _real_dir_refused(conn, real):
        raise BindError(422, "read_refused", f"{b.dir} resolves to a path outside the device roots or to a "
                                             f"protected credential path")
    out = {"dir": real, "device_id": b.device_id, "git": False, "files": [], "untracked": [], "diff": "",
           "truncated": False, "hidden": 0, "refused": False}
    if status in ("G", "R"):
        return out
    base = status[2:] if status.startswith("B ") else ""
    if not _BASE_RE.fullmatch(base):
        raise BindError(422, "read_failed", f"device {conn.name} sent an unreadable answer for {b.dir}")
    tokens = body[eol + 1:].split("\0")
    if len(tokens) < 4:
        raise BindError(422, "read_failed", f"device {conn.name} sent an unreadable answer for {b.dir}")
    top, git_dir, common_dir = tokens[:3]
    if not _git_paths_ok(conn, real, top, git_dir, common_dir):
        out["refused"] = True
        return out
    out["git"] = True
    tokens = tokens[3:]
    i, pairs = 0, []
    while i < len(tokens) and tokens[i] != _UNTRACKED:
        if not tokens[i]:
            i += 1
            continue
        pairs.append((tokens[i], tokens[i + 1] if i + 1 < len(tokens) and tokens[i + 1] != _UNTRACKED else ""))
        i += 2 if pairs[-1][1] else 1
    if i >= len(tokens):
        raise BindError(422, "read_failed", f"device {conn.name} sent an unreadable answer for {b.dir}")
    listed = "\0".join(tokens[:i])
    if len(listed.encode("utf-8", "replace")) >= MAX_CHANGE_LIST_BYTES and pairs:
        pairs.pop()
        out["truncated"] = True
    untracked = "\0".join(tokens[i + 1:])
    hidden, files = 0, []
    for st, rel in pairs:
        if not _rel_ok(rel) or st[:1] not in _DIFF_STATUS:
            continue
        if device_read_denial(conn, posixpath.join(real, rel)):
            hidden += 1
            continue
        files.append({"path": rel, "status": _DIFF_STATUS[st[:1]]})
    names = [r for r in untracked.split("\0") if r]
    if len(untracked.encode("utf-8", "replace")) >= MAX_UNTRACKED_BYTES and names:
        names.pop()
        out["truncated"] = True
    for rel in names:
        if not _rel_ok(rel):
            continue
        if device_read_denial(conn, posixpath.join(real, rel)):
            hidden += 1
            continue
        out["untracked"].append(rel)
    if len(files) > MAX_DIFF_FILES:
        files, out["truncated"] = files[:MAX_DIFF_FILES], True
    total, keep = 0, []
    for f in files:
        total += len(f["path"].encode("utf-8")) + 16
        if total > MAX_DIFF_PATH_BYTES:
            out["truncated"] = True
            break
        keep.append(f)
    out["files"], out["hidden"] = keep, hidden
    if not keep:
        return out
    code, diff, err = run_script(b.device_id, _DIFF_SCRIPT,
                                 [real, base, git_dir, top, str(MAX_DIFF_BYTES + 1), *(f["path"] for f in keep)],
                                 cwd=b.dir, timeout=BROWSE_TIMEOUT_S, output_in_error=False)
    if code == EXIT_LOST:
        raise BindError(409, "device_offline", err or f"device {b.device_id} is not connected")
    head, nl, diff = diff.partition("\n")
    if code != 0 or not nl or not head.startswith("K ") or not head[2:].isdigit():
        raise BindError(422, "read_failed", f"device {conn.name} could not run git diff in {b.dir} (exit {code})")
    out["hidden"] += int(head[2:])
    if len(diff.encode("utf-8", "replace")) > MAX_DIFF_BYTES:
        diff = diff.encode("utf-8", "replace")[:MAX_DIFF_BYTES].decode("utf-8", "ignore")
        diff = diff[:diff.rfind("\n") + 1]
        out["truncated"] = True
    out["diff"] = diff
    return out


# --- terminal backend (section 8.4) -----------------------------------------------------------

# The recorder of a background job's late trace, set while Hermes starts the job (spawn_via_env).
_LATE_RECORDER: contextvars.ContextVar[Optional[Callable[[dict], None]]] = contextvars.ContextVar(
    "hermes_device_late_recorder", default=None)
_EXEC_STATE: contextvars.ContextVar[Optional[dict]] = contextvars.ContextVar("hermes_device_exec", default=None)

from tools.environments.base import BaseEnvironment  # noqa: E402  (Hermes runtime import)


def _scope_terminal_cwd() -> str:
    try:
        from agent.runtime_cwd import scope_terminal_cwd
        return scope_terminal_cwd()
    except Exception:
        return ""


def _pod_paths(extra: Iterable[str] = ()) -> list[str]:
    out = []
    for p in (placeholder(), terminal_cwd(), _scope_terminal_cwd(), *extra):
        if isinstance(p, str) and p and posixpath.isabs(os.path.expanduser(p)):
            out.append(posixpath.normpath(os.path.expanduser(p)))
    return out


def is_pod_path(path: str, extra: Iterable[str] = ()) -> bool:
    """True for paths that name server directories (the placeholder, terminal.cwd, TERMINAL_CWD,
    the env's creation cwd), which must never be sent to a device."""
    if not path or not posixpath.isabs(path):
        return True
    candidates = {posixpath.normpath(path)}
    try:
        candidates.add(os.path.realpath(path))
    except (OSError, ValueError):
        pass
    return any(is_under(c, p) for c in candidates for p in _pod_paths(extra))


def windows_platform_ok(os_name: Any, shell: Any) -> bool:
    """A hello from Windows must name one of WINDOWS_SHELLS; other systems are not checked here."""
    return str(os_name or "").lower() != "windows" or shell in WINDOWS_SHELLS


def device_system_note(conn: Optional["DeviceConn"]) -> str:
    """What the agent must know to write commands for a Windows device: its OS, the language of the
    terminal tool and the form of its paths. "" for Linux and macOS, whose shell is bash."""
    if conn is None or str(conn.os or "").lower() != "windows":
        return ""
    where = f"{conn.name} ({conn.hostname})" if conn.hostname and conn.hostname != conn.name else conn.name
    if conn.shell == SHELL_POWERSHELL:
        return (f"This session's computer {where} runs Windows, and its terminal tool runs PowerShell: write "
                f"PowerShell commands (Get-ChildItem, Get-Location, Select-String, $env:NAME), not bash. Each "
                f"command runs in a new powershell process; Set-Location carries over to the next command. "
                f"Paths in the file tools (read_file, write_file, patch, search_files) are Git Bash paths: "
                f"C:\\Users\\x is /c/Users/x there.")
    if conn.shell == SHELL_WSL:
        return (f"This session's computer {where} runs Windows, and its terminal tool runs bash inside WSL "
                f"(Linux): write bash commands for Linux. The Windows drives are under /mnt (C:\\Users\\x is "
                f"/mnt/c/Users/x); Windows programs run as name.exe, such as explorer.exe or cmd.exe /c.")
    return (f"This session's computer {where} runs Windows, and its terminal tool runs Git Bash: write bash "
            f"commands. Windows paths are /c/Users/x for C:\\Users\\x; Windows programs run by name (git, "
            f"where.exe, cmd //c), and powershell -Command runs PowerShell when you need it.")


# The note pre_llm_call last gave each session. Hermes replays a turn's context with the turn, so a
# session needs it again only when its device or shell changes (or after a restart of this process).
_NOTED: dict[str, str] = {}
_NOTED_LOCK = threading.Lock()


def pre_llm_call(session_id: str = "", **_kwargs) -> Optional[dict]:
    """Tell the agent which OS and shell a Windows device uses, at the first turn of a session bound
    to one and when that changes, so that it writes commands in the right language. Nothing for
    sessions on Linux and macOS devices."""
    try:
        res = resolve_session(session_id) if session_id else resolve_current()
    except Exception:
        return None
    if res.state != STATE_BOUND or res.binding is None:
        return None
    note = device_system_note(hub().device(res.binding.device_id))
    with _NOTED_LOCK:
        if not note or _NOTED.get(res.session_id) == note:
            return None
        _NOTED[res.session_id] = note
    return {"context": note}


_PS_SCRIPT = """$ProgressPreference = 'SilentlyContinue'
[Console]::OutputEncoding = [System.Text.Encoding]::UTF8
$OutputEncoding = [System.Text.Encoding]::UTF8
try {
%s
} finally {
  if ($env:TALARIA_PS_CWD) { [System.IO.File]::WriteAllText($env:TALARIA_PS_CWD, (Get-Location).ProviderPath) }
}
if ($LASTEXITCODE) { exit $LASTEXITCODE }
"""


def powershell_command(command: str) -> str:
    """The bash line that runs the agent's PowerShell command on a powershell device: PowerShell 7
    when the device has it, else Windows PowerShell (the device exports TALARIA_POWERSHELL). The
    command is passed encoded, so no quoting reaches it, and the folder it ends in becomes bash's,
    so that Hermes tracks Set-Location like cd."""
    import base64
    encoded = base64.b64encode((_PS_SCRIPT % command).encode("utf-16-le")).decode("ascii")
    return ('__tal_cwd=$(mktemp) && TALARIA_PS_CWD=$(cygpath -w "$__tal_cwd") '
            '"${TALARIA_POWERSHELL:-powershell.exe}" -NoLogo -NoProfile -NonInteractive -ExecutionPolicy Bypass '
            f'-EncodedCommand {encoded}; __tal_rc=$?; __tal_dir=$(cat "$__tal_cwd" 2>/dev/null); rm -f "$__tal_cwd"; '
            '[ -n "$__tal_dir" ] && cd "$(cygpath -u "$__tal_dir")"; (exit $__tal_rc)')


def runs_powershell(device_id: str) -> bool:
    conn = hub().device(device_id)
    return conn is not None and str(conn.os or "").lower() == "windows" and conn.shell == SHELL_POWERSHELL


def exec_owner() -> Optional[dict]:
    """Who the command being started is for: the chat (the key every agent of it shares, which is also the
    key of the approval review), the agent (a subagent's id, else the chat key) and its session. None when no
    agent runs the command (a cron run, a probe of the plugin itself): the device then records no owner and
    nothing is proven for the command's processes."""
    try:
        from tools import created_paths
        agent = created_paths.current_agent()
        chat = created_paths.chat_key(agent) if agent is not None else ""
        if not chat:
            return None
        return {"chat": chat[:MAX_OWNER_FIELD], "by": created_paths.creator_id(agent)[:MAX_OWNER_FIELD],
                "session": str(current_session_id() or "")[:MAX_OWNER_FIELD]}
    except Exception:
        logger.debug("device: no owner for the command", exc_info=True)
        return None




class DeviceShell(BaseEnvironment):
    """Runs commands for one binding on its device, with Hermes's snapshot and cwd tracking."""

    # sudo with NOPASSWD on the device runs at once instead of asking the chat for a password.
    _passwordless_sudo_probe_supported = True

    def __init__(self, binding: Binding, conn: DeviceConn, timeout: int, pod_cwd: str = "",
                 session_id: str = ""):
        self._binding = binding
        # The agent session this shell belongs to: its snapshot file (env, shell options) and its
        # cwd are its own. binding.session_id is only the session the binding lives on, which
        # every subagent below it shares.
        self._owner = session_id or binding.session_id
        self.last_used = time.monotonic()
        self._device_tmp = conn.tmp_dir if posixpath.isabs(conn.tmp_dir or "") else "/tmp"  # no-tmp: ok — device-side
        self._conn_id = conn.conn_id
        self._pod_cwd = pod_cwd
        super().__init__(cwd=hub().device_cwd(binding, self._owner), timeout=timeout)
        self.init_session()

    @property
    def binding(self) -> Binding:
        return self._binding

    def get_temp_dir(self) -> str:
        return self._device_tmp

    def refresh(self, conn: DeviceConn) -> None:
        """A reconnected device may have lost the snapshot file: take a new one."""
        if conn.conn_id != self._conn_id:
            self._conn_id = conn.conn_id
            if posixpath.isabs(conn.tmp_dir or ""):
                self._device_tmp = conn.tmp_dir
                temp_dir = self._device_tmp.rstrip("/") or "/"
                self._snapshot_path = f"{temp_dir}/hermes-snap-{self._session_id}.sh"
                self._cwd_file = f"{temp_dir}/hermes-cwd-{self._session_id}.txt"
            self._snapshot_ready = False
            self._prefer_nonlogin = False
            self.init_session()

    def _safe_cwd(self) -> str:
        cwd = self.cwd or ""
        return self._binding.dir if is_pod_path(cwd, [self._pod_cwd]) else cwd

    def _is_unreachable_root(self, cwd: str) -> bool:
        """The filesystem root, when the device's roots do not hold it. Hermes runs its job probes
        (log reads, liveness, exit codes, the stop-time kill) there because they use absolute
        paths only; the device would refuse the folder and every probe would read as a job it
        cannot reach."""
        if posixpath.normpath(cwd) != "/":
            return False
        conn = hub().device(self._binding.device_id)
        return conn is None or not conn.within_roots("/")

    def map_cwd(self, cwd: str) -> str:
        if not cwd or is_pod_path(cwd, [self._pod_cwd]) or self._is_unreachable_root(cwd):
            return self._safe_cwd()
        return posixpath.normpath(cwd)

    def execute(self, command: str, cwd: str = "", **kwargs) -> dict:
        effective = self.map_cwd(cwd)
        # Only the terminal tool's own command (bounded_capture) is the agent's PowerShell; Hermes's
        # file tools and probes send bash, which Git Bash runs as it is.
        if kwargs.get("bounded_capture") and runs_powershell(self._binding.device_id):
            command = powershell_command(command)
        # A command in the session's own folder moves the session with its cd (an explicit other folder does not).
        moves = not cwd or effective == self.cwd
        result, proc = self._attempt(command, effective, kwargs)
        note = ""
        if proc is not None and proc.refused and is_missing_dir_refusal(proc.error):
            missing = effective
            for fallback in self._fallback_dirs(missing):
                result, proc = self._attempt(command, fallback, kwargs)
                if proc is None or not proc.refused:
                    note = f"[talaria: the folder {missing} no longer exists, so the command ran in {fallback}]\n"
                    effective = fallback
                    # Hermes after v0.23.1 moves the session only for a command in its own folder, and the
                    # fallback is not that folder; the session moves to where the command ended all the same.
                    if moves and isinstance(result, dict) and result.get("cwd_observed") and result.get("cwd"):
                        self.cwd = result["cwd"]
                    break
        if proc is not None and proc.refused:
            self.cwd = self._binding.dir
            result = self._refusal_result(result, proc, effective)
        elif note and isinstance(result, dict):
            result = {**result, "output": note + str(result.get("output") or "")}
        if proc is not None:
            result = with_trace(result, getattr(proc, "trace", None))
        self.cwd = self._safe_cwd()
        hub().set_device_cwd(self._binding, self.cwd, self._owner)
        self.last_used = time.monotonic()
        return result

    def _attempt(self, command: str, cwd: str, kwargs: dict) -> tuple[dict, Any]:
        state = {"cwd": cwd, "proc": None}
        token = _EXEC_STATE.set(state)
        try:
            result = super().execute(command, cwd, **kwargs)
        finally:
            _EXEC_STATE.reset(token)
        return result, state["proc"]

    def _fallback_dirs(self, missing: str) -> list[str]:
        """Where a command goes when the folder it was to run in is gone: the folder the chat is
        bound to, then the device's home (never for a sandbox, which stays in its own folder)."""
        conn = hub().device(self._binding.device_id)
        sandbox = hub().in_sandbox(self._binding.device_id, self._binding.dir)
        found: list[str] = []
        for d in (self._binding.dir, "" if sandbox or conn is None else conn.home):
            d = posixpath.normpath(d) if posixpath.isabs(d or "") else ""
            if d and d != posixpath.normpath(missing) and d not in found:
                found.append(d)
        return found

    def _refusal_result(self, result: dict, proc: Any, cwd: str) -> dict:
        """A refused command reports exit 1, not 126: Hermes explains 126 as a file that is not
        executable. A refusal for a folder outside the allowed roots says so and where the chat is now."""
        out = dict(result) if isinstance(result, dict) else {"output": str(result or "")}
        out["returncode"] = EXIT_REFUSAL_REPORTED
        directory = self._binding.dir
        if is_missing_dir_refusal(proc.error):
            out["output"] = (f"[talaria: the folder {cwd} no longer exists, and neither does the folder this chat "
                             f"is bound to, so the command did not run. Run it again with a workdir that exists.]")
            return out
        if ROOTS_REFUSAL in (proc.error or "") and posixpath.normpath(cwd) != posixpath.normpath(directory):
            out["output"] = (f"[talaria: the folder {cwd} is outside this computer's allowed folders, so the "
                             f"command did not run. The chat is back in {directory}. Run it again, or give a "
                             f"workdir inside an allowed folder.]")
        return out

    def _run_bash(self, cmd_string: str, *, login: bool = False, timeout: int = 120,
                  stdin_data: Optional[str] = None, note: str = ""):
        self.last_used = time.monotonic()
        state = _EXEC_STATE.get()
        cwd = state["cwd"] if state else self._safe_cwd()
        proc = hub().start(self._binding.device_id, cmd=cmd_string, cwd=cwd, login=login,
                           timeout=float(timeout), stdin=stdin_data, note=note, late=_LATE_RECORDER.get(),
                           owner=exec_owner())
        if state is not None:
            state["proc"] = proc
        return proc

    def cleanup(self):
        # Never waits on the device: Hermes calls this from finalizers and session hooks, on any
        # thread and under any lock that thread holds (a registry lock held across this send froze
        # the gateway for a minute). The removal goes to the cleanup worker.
        quoted = " ".join(shlex.quote(p) for p in (self._snapshot_path, self._cwd_file))
        _cleanup_worker.submit(self._binding.device_id, self._conn_id, f"rm -f {quoted}", self._binding.dir)


class _CleanupWorker:
    """One daemon thread that sends shells' snapshot removals, each with a short send timeout.
    ``submit`` never blocks; its caller can be a garbage-collector finalizer."""

    def __init__(self):
        self._queue: queue.SimpleQueue = queue.SimpleQueue()  # put() is reentrant (finalizers)
        self._lock = threading.Lock()
        self._thread: Optional[threading.Thread] = None

    def submit(self, device_id: str, conn_id: str, cmd: str, cwd: str) -> None:
        self._queue.put((device_id, conn_id, cmd, cwd))
        if self._thread is None or not self._thread.is_alive():
            # A non-blocking acquire: a finalizer that interrupts a start on this thread skips it,
            # and the start in progress serves its item.
            if self._lock.acquire(blocking=False):
                try:
                    if self._thread is None or not self._thread.is_alive():
                        self._thread = threading.Thread(target=self._run, name="device-cleanup", daemon=True)
                        self._thread.start()
                finally:
                    self._lock.release()

    def _run(self) -> None:
        while True:
            device_id, conn_id, cmd, cwd = self._queue.get()
            try:
                conn = hub().device(device_id)
                if conn is not None and conn.conn_id == conn_id:
                    hub().start(device_id, cmd=cmd, cwd=cwd, login=False, timeout=10, stdin=None,
                                send_timeout=CLEANUP_SEND_TIMEOUT_S, capture=True, expected=conn)
            except Exception:
                logger.debug("device: snapshot cleanup failed", exc_info=True)


_cleanup_worker = _CleanupWorker()


def _default_local_factory(cwd: str, timeout: int):
    from tools.environments.local import LocalEnvironment
    try:
        from tools.terminal_tool import _get_env_config
        persistent = _get_env_config().get("local_persistent", True)
    except Exception:
        persistent = True
    return LocalEnvironment(cwd=cwd, timeout=timeout, persistent=persistent)


# A shell of a session that is not the binding's own (a subagent, a cron run) is dropped when it
# has not run a command for this long; subagent_stop drops it sooner.
IDLE_SHELL_SECONDS = 6 * 3600.0
_ROUTERS: "weakref.WeakSet[DeviceRouterEnvironment]" = weakref.WeakSet()
_ROUTERS_LOCK = threading.Lock()


def forget_session_shells(session_id: str) -> None:
    with _ROUTERS_LOCK:
        routers = list(_ROUTERS)
    for router in routers:
        try:
            router.forget_session(session_id)
        except Exception:
            logger.debug("device: could not drop the shell of session %s", session_id, exc_info=True)


def subagent_stop(child_session_id: Optional[str] = None, **_kwargs) -> None:
    """Hook: a subagent finished, so its shell and snapshot files go. Its cwd is kept, so that a
    subagent that is woken again continues where it was (its exported variables are not)."""
    if child_session_id:
        forget_session_shells(str(child_session_id))


def session_finalize(session_id: Optional[str] = None, **_kwargs) -> None:
    """Hook: a session was reset or expired, so its shell and snapshot files go."""
    if session_id:
        forget_session_shells(str(session_id))


class KernelChannel:
    def __init__(self, router, binding, proc):
        self.router = router
        self.binding = binding
        self.proc = proc
        self.stdout = proc.stdout

    def poll(self):
        return self.proc.poll()

    def send(self, data: str, *, timeout: float) -> None:
        deadline = time.monotonic() + timeout
        conn = self.router._kernel_connection(self.binding, timeout)
        rid = self.proc.request_id
        with conn.lock:
            if conn.pending.get(rid) is not self.proc:
                raise DeviceError("kernel command is no longer connected")
        timeout = deadline - time.monotonic()
        if timeout <= 0:
            raise TimeoutError("kernel input deadline passed")
        conn.send({"type": TYPE_KERNEL_INPUT, "id": rid, "data": data},
                  timeout=min(timeout, SEND_TIMEOUT_S))

    def close(self) -> None:
        if not self.stdout.closed:
            if self.poll() is None:
                self.proc.kill()
            self.stdout.close()


class DeviceRouterEnvironment(BaseEnvironment):
    """The ``device`` terminal backend (section 8.4). Each command goes to the child that the
    session's binding resolution picks: a device shell for a bound session, a lazily created
    Hermes LocalEnvironment for a never-bound one, or a refusal.

    The class name avoids the backend hints of tools/file_tools_paths.py, so Hermes identifies
    it by its stamped backend name.
    """

    def __init__(self, cwd: str, timeout: int, task_id: str = "default",
                 local_factory: Optional[Callable[[str, int], Any]] = None):
        self._ready = False
        self._pod_cwd = cwd
        self._local = None
        self._local_lock = threading.Lock()
        # (agent session, binding generation) -> shell. One per agent session, never per binding:
        # a chat and its subagents share a binding but not a shell.
        self._shells: dict[tuple[str, str], DeviceShell] = {}
        self._shells_lock = threading.Lock()
        with _ROUTERS_LOCK:
            _ROUTERS.add(self)
        self._local_factory = local_factory or _default_local_factory
        self.task_id = task_id
        super().__init__(cwd=cwd, timeout=timeout)
        self._ready = True

    def _resolve(self) -> Resolution:
        return resolve_current()

    def kernel_binding(self, timeout=0):
        res = self._resolve()
        if res.state != STATE_BOUND:
            return None
        b = res.binding
        conn = hub().device(b.device_id)
        if conn is None and timeout > 0:
            hub().await_device(b.device_id, timeout=min(timeout, reconnect_wait_seconds()),
                               known=True, mark_waited_out=False)
            return self.kernel_binding()
        if conn is None or conn.version < RESUME_VERSION or CAPABILITY_KERNEL_INPUT not in conn.capabilities:
            return None
        return res.session_id, b.generation, b.device_id, conn.user

    def _kernel_connection(self, binding, timeout=0):
        conn, _ = hub().await_device(binding[2], timeout=min(timeout, reconnect_wait_seconds()),
                                     known=True, mark_waited_out=False)
        if conn is None or self.kernel_binding() != binding:
            raise DeviceError("kernel device binding changed")
        return conn

    def open_process_watch(self, files, offset, wake):
        binding = self.kernel_binding()
        if binding is None:
            return None
        conn = self._kernel_connection(binding)
        if conn.os != "linux":
            return None
        channel = self.open_kernel_channel(job_watch.COMMAND, binding)
        try:
            return job_watch.JobWatch(channel, files, offset, wake)
        except Exception:
            channel.close()
            raise

    def open_kernel_channel(self, command: str, binding) -> KernelChannel:
        res = self._resolve()
        if res.state != STATE_BOUND or (res.session_id, res.binding.generation, res.binding.device_id) != binding[:3]:
            raise DeviceError("kernel device binding changed")
        shell = self._shell(res)
        if isinstance(shell, dict):
            raise DeviceError("kernel device is not connected")
        conn = self._kernel_connection(binding)
        cwd = shell._safe_cwd()
        proc = hub().start(conn.device_id, cmd=shell._wrap_command(command, cwd), cwd=cwd,
                           login=not shell._snapshot_ready and not shell._prefer_nonlogin,
                           timeout=0, stdin=None, kernel_input=True, expected=conn,
                           owner=exec_owner(), late=_LATE_RECORDER.get())
        return KernelChannel(self, binding, proc)

    def _local_env(self):
        with self._local_lock:
            if self._local is None:
                self._local = self._local_factory(self._pod_cwd, self.timeout)
            return self._local

    def _shell(self, res: Resolution) -> DeviceShell | dict:
        b = res.binding
        conn, _ = hub().await_device(b.device_id)
        if conn is None:
            if res.sandbox:
                return {"output": f"[the sandbox device {b.device_id} is not connected; session {res.session_id} "
                                  f"runs there ({b.dir}), so the command did not run. It never runs on the "
                                  f"server.]", "returncode": EXIT_LOST, "not_run": NOT_RUN_DEVICE_OFFLINE}
            return {"output": f"[device {b.device_id} is not connected; session {res.session_id} is bound to it "
                              f"({b.dir}), so the command did not run]", "returncode": EXIT_LOST,
                          "not_run": NOT_RUN_DEVICE_OFFLINE}
        key = (res.session_id, b.generation)
        stale: list[DeviceShell] = []
        with self._shells_lock:
            shell = self._shells.get(key)
            if shell is None:
                for k in [k for k in self._shells if k[0] == res.session_id]:
                    stale.append(self._shells.pop(k))
                shell = DeviceShell(b, conn, self.timeout, pod_cwd=self._pod_cwd, session_id=res.session_id)
                self._shells[key] = shell
            else:
                shell.refresh(conn)
            now = time.monotonic()
            for k in [k for k, v in self._shells.items()
                      if k[0] not in (res.session_id, b.session_id) and now - v.last_used > IDLE_SHELL_SECONDS]:
                stale.append(self._shells.pop(k))
        for old in stale:
            old.cleanup()
        return shell

    def process_owners(self, pids: list) -> Optional[dict]:
        """PID -> (scope, chat, agent, session) as the bound device reports it from its command records
        (/proc/<pid>/cgroup and the owner each command's scope was started with), or None when no device
        answers: not bound, away, an older device, no answer in time. Never reads this server's /proc."""
        res = self._resolve()
        if res.state != STATE_BOUND:
            return None
        conn = hub().device(res.binding.device_id)
        if conn is None:
            return None
        return _load_sibling("hermes_device_files", "files.py").device_proc_owners(conn, pids)

    def forget_session(self, session_id: str) -> None:
        """A session has finished: drop its shell and remove its snapshot files from the device."""
        with self._shells_lock:
            gone = [self._shells.pop(k) for k in [k for k in self._shells if k[0] == session_id]]
        for shell in gone:
            shell.cleanup()

    @property
    def cwd(self) -> str:
        if not getattr(self, "_ready", False):
            return getattr(self, "_pod_cwd", "")
        res = self._resolve()
        if res.state == STATE_BOUND:
            return hub().device_cwd(res.binding, res.session_id)
        if runs_on_pod(res) and self._local is not None:
            return self._local.cwd
        return self._pod_cwd

    @cwd.setter
    def cwd(self, value: str) -> None:
        if not getattr(self, "_ready", False):
            self._pod_cwd = value
            return
        res = self._resolve()
        if res.state == STATE_BOUND:
            if isinstance(value, str) and posixpath.isabs(value) and not is_pod_path(value, [self._pod_cwd]):
                hub().set_device_cwd(res.binding, posixpath.normpath(value), res.session_id)
        elif runs_on_pod(res) and self._local is not None:
            self._local.cwd = value
        else:
            self._pod_cwd = value

    @property
    def uses_host_filesystem(self) -> bool:
        if not getattr(self, "_ready", False):
            return False
        from tools.environments.local import LocalEnvironment
        return runs_on_pod(self._resolve()) and LocalEnvironment.uses_host_filesystem is True

    @property
    def is_local(self) -> bool:
        return self.uses_host_filesystem

    def get_temp_dir(self) -> str:
        if not getattr(self, "_ready", False):
            return tempfile.gettempdir()
        res = self._resolve()
        if res.state == STATE_BOUND:
            conn = hub().device(res.binding.device_id)
            if conn is not None and posixpath.isabs(conn.tmp_dir or ""):
                return conn.tmp_dir
            return "/tmp"  # no-tmp: ok — device-side
        if runs_on_pod(res) and self._local is not None:
            return self._local.get_temp_dir()
        return tempfile.gettempdir()

    def init_session(self):
        return None

    def _await(self) -> tuple[Resolution, str]:
        """The resolution, after waiting for a reconnecting device, and the status line to put
        before the command's output when the call (or its guard) waited a second or more."""
        res, waited = await_resolution(self._resolve())
        waited += take_waited(res.session_id)
        if waited < 1 or res.state != STATE_BOUND:
            return res, ""
        return res, reconnect_note(res.binding.device_id, waited)

    def execute(self, command: str, cwd: str = "", **kwargs) -> dict:
        res, note = self._await()
        if res.state == STATE_BOUND:
            child = self._shell(res)
            result = child if isinstance(child, dict) else child.execute(command, cwd, **kwargs)
            if _LATE_RECORDER.get() is not None:
                _LATE_RECORDER.set(None)
            if note and isinstance(result, dict):
                result = {**result, "output": note + str(result.get("output") or "")}
            return result
        if runs_on_pod(res):
            return self._local_env().execute(command, cwd, **kwargs)
        return {"output": refusal_message(res), "returncode": 1}

    def _run_bash(self, cmd_string: str, *, login: bool = False, timeout: int = 120,
                  stdin_data: Optional[str] = None):
        res, note = self._await()
        if res.state == STATE_BOUND:
            child = self._shell(res)
            if isinstance(child, dict):
                return finished_process(child["returncode"], note + child["output"], not_run=child.get("not_run", ""))
            return child._run_bash(cmd_string, login=login, timeout=timeout, stdin_data=stdin_data, note=note)
        if runs_on_pod(res):
            return self._local_env()._run_bash(cmd_string, login=login, timeout=timeout, stdin_data=stdin_data)
        return finished_process(1, refusal_message(res))

    def cleanup(self):
        with self._shells_lock:
            shells = list(self._shells.values())
            self._shells.clear()
        for shell in shells:
            shell.cleanup()
        if self._local is not None:
            self._local.cleanup()


# --- server-side readers (section 8.5) ----------------------------------------------------------

def read_text_for_edit(res: Resolution, path: str) -> Optional[str]:
    """``_read_text_if_exists`` for a bound session: None when missing, raises OSError when the
    path is not a file or the device cannot be read."""
    try:
        active_conn(res)
        f = read_device_file(res, device_abs_path(res, path))
    except DeviceError as exc:
        raise OSError(f"talaria: cannot read {path} on the device: {exc}") from exc
    if f.kind == "missing":
        return None
    if f.kind != "file":
        raise OSError(f"Cannot edit non-file path: {path}")
    if f.size > MAX_READ_BYTES:
        raise OSError(f"talaria: {path} is larger than {MAX_READ_BYTES} bytes")
    return f.text[1:] if f.text.startswith(_BOM) else f.text


def _sensitive_device_path(conn: DeviceConn, path: str) -> bool:
    return _credential_denial(conn, path, read=True) is not None


_FENCE = {".py": "python", ".js": "javascript", ".ts": "typescript", ".tsx": "tsx", ".jsx": "jsx",
          ".json": "json", ".md": "markdown", ".sh": "bash", ".yml": "yaml", ".yaml": "yaml", ".toml": "toml"}


def _tokens(text: str) -> int:
    from agent.model_metadata import estimate_tokens_rough
    return estimate_tokens_rough(text)


def _chars_per_token() -> int:
    from agent.model_metadata import CHARS_PER_TOKEN
    return CHARS_PER_TOKEN


_LISTING = r"""
find "$1" -mindepth 1 -maxdepth 3 -name .git -prune -o -print 2>/dev/null | head -n "$2" | while IFS= read -r f; do
  if [ -d "$f" ]; then printf 'd %s\n' "$f"; else printf 'f %s\n' "$f"; fi
done
"""


def device_folder_listing(res: Resolution, path: str, limit: int = 200) -> str:
    code, body, err = run_script(res.binding.device_id, _LISTING, [path, str(limit)], cwd=res.binding.dir)
    if code != 0:
        raise DeviceError(err or f"device listing of {path} failed (exit {code})")
    lines = [f"{path}/"]
    entries = sorted(ln for ln in body.splitlines() if ln[:2] in ("d ", "f "))
    for ln in entries:
        kind, full = ln[0], ln[2:]
        depth = posixpath.relpath(full, path).count("/")
        name = posixpath.basename(full)
        lines.append(f"{'  ' * depth}- {name}/" if kind == "d" else f"{'  ' * depth}- {name}")
    if len(entries) >= limit:
        lines.append("- ...")
    return "\n".join(lines)


def expand_device_path(res: Resolution, raw: str, kind: str, target: str, line_start: Optional[int] = None,
                       line_end: Optional[int] = None,
                       max_inline_tokens: Optional[int] = None) -> tuple[Optional[str], Optional[str]]:
    """``(warning, block)`` for a file or folder reference read from the device. ``kind`` is
    file, folder or any (``@device:``)."""
    conn = active_conn(res)
    root = res.binding.dir
    path = device_abs_path(res, target)
    real = device_realpaths(res, [path])[0]
    if not is_under(real, root):
        return f"{raw}: {path} is outside the session's device directory {root}", None
    if _sensitive_device_path(conn, real):
        return f"{raw}: path is a sensitive credential path and cannot be attached", None
    cap = MAX_READ_BYTES if max_inline_tokens is None else max_inline_tokens * _chars_per_token() + 1
    f = read_device_file(res, real, max_bytes=cap)
    if f.kind == "missing":
        return f"{raw}: {'file' if kind == 'any' else kind} not found on the device", None
    if kind == "folder" or (kind == "any" and f.kind == "dir"):
        if f.kind != "dir":
            return f"{raw}: path is not a folder", None
        listing = device_folder_listing(res, real)
        return None, f"📁 {raw} ({_tokens(listing)} tokens)\n{listing}"
    if f.kind != "file":
        return f"{raw}: path is not a file", None
    binary = "\x00" in f.text[:8192]
    if f.size > cap or binary:
        why = "binary" if binary else f"too large to inline ({f.size} bytes)"
        return None, (f"📄 {raw}: {why}; it is on the device at {real}, where the agent's tools run. "
                      f"Read it with the file tools instead.")
    text = f.text[1:] if f.text.startswith(_BOM) else f.text
    if line_start is not None:
        lines = text.splitlines(keepends=True)
        text = "".join(lines[max(line_start - 1, 0):(line_end or line_start)])
    tokens = _tokens(text)
    if max_inline_tokens is not None and tokens > max_inline_tokens:
        return None, (f"📄 {raw}: {tokens} tokens, too large to inline; it is on the device at {real}. "
                      f"Read it with the file tools instead.")
    lang = _FENCE.get(posixpath.splitext(real)[1].lower(), "")
    return None, f"📄 {raw} ({tokens} tokens)\n```{lang}\n{text}\n```"


_GIT = r"""
{ env GIT_TERMINAL_PROMPT=0 GIT_PAGER=cat PAGER=cat GIT_CONFIG_NOSYSTEM=1 GCM_INTERACTIVE=Never \
    git -c core.fsmonitor=false -c core.hooksPath=/dev/null --no-pager "$@" 2>&1; echo "__RC__$?"; } | head -c 4194400
"""


def _expand_device_git(res: Resolution, raw: str, args: list[str], label: str) -> tuple[Optional[str], Optional[str]]:
    from hermes_cli._subprocess_compat import harden_git_argv
    cwd = hub().device_cwd(res.binding, res.session_id)
    code, body, err = run_script(res.binding.device_id, _GIT, harden_git_argv(args), cwd=cwd, timeout=30)
    if code != 0 and "__RC__" not in body:
        return f"{raw}: {err or 'git command failed on the device'}", None
    out, sep, rc = body.rpartition("__RC__")
    if not sep:
        return f"{raw}: git output on the device is larger than 4 MiB", None
    if rc.strip() != "0":
        return f"{raw}: {out.strip() or 'git command failed'}", None
    content = out.strip() or "(no output)"
    return None, f"🧾 {label} ({_tokens(content)} tokens)\n```diff\n{content}\n```"


def expand_reference_on_device(res: Resolution, ref: Any, max_inline_tokens: Optional[int]):
    """A built-in ``@file``/``@folder``/``@diff``/``@staged``/``@git`` reference served from the
    device of a bound session."""
    try:
        if ref.kind in ("file", "folder"):
            return expand_device_path(res, ref.raw, ref.kind, ref.target, ref.line_start, ref.line_end,
                                      max_inline_tokens)
        from agent.context_references import _GIT_REFERENCE_ARGS
        args = _GIT_REFERENCE_ARGS[ref.kind](ref)
        return _expand_device_git(res, ref.raw, args, "git " + " ".join(args))
    except Exception as exc:
        return f"{ref.raw}: {exc}", None


# --- Hermes hook installation -------------------------------------------------------------------

_WRAPPED_MARK = "__hermes_device_original__"
DEVICE_REFERENCE_KINDS = ("file", "folder", "diff", "staged", "git")


def _wrap(owner: Any, name: str, make: Callable[[Callable], Callable]) -> bool:
    original = getattr(owner, name)
    if getattr(original, _WRAPPED_MARK, None) is not None:
        return False
    wrapped = make(original)
    setattr(wrapped, _WRAPPED_MARK, original)
    wrapped.__name__ = getattr(original, "__name__", name)
    wrapped.__qualname__ = getattr(original, "__qualname__", name)
    wrapped.__doc__ = getattr(original, "__doc__", None)
    setattr(owner, name, wrapped)
    return True


def _make_expand_reference(original):
    async def _expand_reference(ref, cwd, *args, **kwargs):
        if getattr(ref, "kind", None) not in DEVICE_REFERENCE_KINDS:
            return await original(ref, cwd, *args, **kwargs)
        res = await asyncio.to_thread(resolve_session, current_session_id(), str(cwd))
        if runs_on_pod(res):
            return await original(ref, cwd, *args, **kwargs)
        if res.state != STATE_BOUND:
            return f"{ref.raw}: {refusal_message(res)}", None
        return await asyncio.to_thread(expand_reference_on_device, res, ref, kwargs.get("max_inline_tokens"))
    return _expand_reference


def _inbound_session_id(runner, source, session_key) -> str:
    try:
        from gateway.config import Platform
        if source is not None and source.platform == Platform.LOCAL:
            return str(source.chat_id or "")
    except Exception:
        logger.debug("device: LOCAL check failed", exc_info=True)
    try:
        return str(runner.session_store.peek_session_id(session_key) or "")
    except Exception:
        logger.debug("device: session id for %s not found", session_key, exc_info=True)
        return ""


def _make_inbound_references(original):
    async def inbound_references(runner, source, session_key, text):
        token = SESSION_OVERRIDE.set(_inbound_session_id(runner, source, session_key))
        try:
            return await original(runner, source, session_key, text)
        finally:
            SESSION_OVERRIDE.reset(token)
    return inbound_references


def _make_managed_turn_text(original):
    async def managed_turn_text(authority, row, policy):
        sid = str((row or {}).get("target_session_id") or "")
        token = SESSION_OVERRIDE.set(sid)
        try:
            if getattr(policy, "ignore_user_config", False):
                res = await asyncio.to_thread(resolve_session, sid, str(getattr(policy, "cwd", "") or ""))
                if not runs_on_pod(res):
                    head = (f"talaria: session {sid} {where(res)}, so this does not run on the server."
                            if res.state == STATE_BOUND else refusal_message(res))
                    return None, (f"{head} Safe-mode and config-bypass sessions do not load the "
                                  f"device plugin, so they cannot serve device sessions.")
            return await original(authority, row, policy)
        finally:
            SESSION_OVERRIDE.reset(token)
    return managed_turn_text


def _make_required_path(original):
    def _required_path(arguments):
        res = resolve_current()
        if runs_on_pod(res):
            return original(arguments)
        path = str((arguments or {}).get("path") or "")
        if not path:
            raise ValueError("path required")
        if res.state != STATE_BOUND:
            raise ValueError(refusal_message(res))
        try:
            return device_abs_path(res, path)
        except DeviceError as exc:
            raise ValueError(str(exc)) from exc
    return _required_path


def _make_read_text_if_exists(original):
    def _read_text_if_exists(path):
        res = resolve_current()
        if runs_on_pod(res):
            return original(path)
        if res.state != STATE_BOUND:
            raise OSError(refusal_message(res))
        return read_text_for_edit(res, str(path))
    return _read_text_if_exists


def _make_ensure_checkpoint(original):
    def ensure_checkpoint(self, working_dir, reason="auto"):
        if not runs_on_pod(resolve_current()):
            return False
        return original(self, working_dir, reason)
    return ensure_checkpoint


def _make_init_session_state(original):
    def _init_session_state(agent, session_id, session_db, parent_session_id, *args, **kwargs):
        result = original(agent, session_id, session_db, parent_session_id, *args, **kwargs)
        try:
            hub().note_parent(str(getattr(agent, "session_id", "") or ""),
                              str(parent_session_id) if parent_session_id else None)
        except Exception:
            logger.debug("device: could not record a parent link", exc_info=True)
        return result
    return _init_session_state


def _make_side_spawn(original):
    def _spawn(authority, ref, task_id, *args, **kwargs):
        _link_side_agent(task_id, lambda: _physical_session(authority, ref))
        return original(authority, ref, task_id, *args, **kwargs)
    return _spawn


def _physical_session(authority, ref) -> str:
    try:
        return str(authority.physical_target(ref) or ref.session_id)
    except Exception:
        return str(getattr(ref, "session_id", "") or "")


def _link_side_agent(task_id: str, parent: Callable[[], str]) -> None:
    """Record that side agent ``task_id`` belongs to the session that started it; when that
    session cannot be found, the side agent fails closed."""
    try:
        parent_id = parent()
    except Exception:
        logger.debug("device: starting session of %s not found", task_id, exc_info=True)
        parent_id = ""
    if parent_id:
        hub().note_parent(str(task_id), parent_id)
    else:
        hub().note_orphan(str(task_id), "is a background task whose starting session could not be found")


def _make_run_background_task(original):
    async def _run_background_task(self, prompt, source, task_id, *args, **kwargs):
        _link_side_agent(task_id, lambda: _inbound_session_id(self, source, self._session_key_for_source(source)))
        return await original(self, prompt, source, task_id, *args, **kwargs)
    return _run_background_task


# --- background handoff (section 8.4) ------------------------------------------------------------

# The terminal backend name Hermes gives this plugin's environment.
BACKEND_NAME = "device"
# How long a kill of an adopted device command waits for the device's exit.
DEVICE_KILL_WAIT_S = 5.0


def adopt_device_process(proc: DeviceProcess, *, command: str, cwd: Optional[str], task_id: str,
                         owner_task_id: str, session_key: str, output_so_far: str) -> Optional[dict]:
    """Hand a running device command to Hermes's process registry as a notify-on-complete
    background process, the way Hermes adopts a local foreground command. The device first lifts
    its own timeout (``detach``); when it cannot, this declines (None) and the foreground wait
    goes on."""
    from tools.process_registry import process_registry
    from tools.terminal_tool_background import _stamp_routing_if_gateway
    if not proc.detach():
        return None
    session = process_registry.adopt_local(proc, command=command, cwd=cwd, task_id=task_id, owner_task_id=owner_task_id,
                    session_key=session_key, output_so_far=output_so_far)
    _stamp_routing_if_gateway(process_registry, session, session_key)
    logger.info("device: command %s moved to the background as %s", proc.request_id, session.id)
    return {"output": output_so_far, "returncode": None, "yielded_session_id": session.id, "pid": None}


def _make_yield_to_background_handler(original):
    def yield_to_background_handler(*, command: str, env_type: str, cwd: Optional[str], effective_task_id: str,
                                    task_id: Optional[str], session_key: str, **kwargs):
        handler = original(command=command, env_type=env_type, cwd=cwd, effective_task_id=effective_task_id,
                           task_id=task_id, session_key=session_key, **kwargs)
        if handler is not None or env_type != BACKEND_NAME:
            return handler
        # A never-bound session that runs on the pod gets a local Popen: Hermes's own handoff.
        local = original(command=command, env_type="local", cwd=cwd, effective_task_id=effective_task_id,
                         task_id=task_id, session_key=session_key, **kwargs)

        def handoff(proc, output_so_far: str):
            if isinstance(proc, DeviceProcess):
                return adopt_device_process(proc, command=command, cwd=cwd, task_id=effective_task_id,
                                            owner_task_id=task_id or effective_task_id, session_key=session_key,
                                            output_so_far=output_so_far)
            return local(proc, output_so_far) if local is not None else None
        return handoff
    return yield_to_background_handler


@dataclass(frozen=True)
class LateRecorder:
    record: Callable[[dict], None]
    route: Callable[[str], Optional[dict]]

    def __call__(self, trace: dict) -> None:
        self.record(trace)


def late_recorder(agent: Any, env: Any, command: str, cwd: Optional[str], bound: Optional[str]) -> Callable[[dict], None]:
    """What a background job's trace, which comes after the start command's exit, records for ``agent``: the same
    traced paths a foreground terminal command records (tools/created_paths.py ``record_command``)."""
    # The recorder runs on a thread of the device leg, after the start command's exit, and asks the device (the
    # home folder) as the chat that started the job: it runs in the context of the start.
    context = contextvars.copy_context()

    def record(trace: dict) -> None:
        # A copy per call: a Context cannot be entered twice at once, and every command the terminal tool runs
        # around the job (its snapshot, its cwd probe) hands this same recorder its own late trace.
        context.copy().run(_record, trace)

    def _record(trace: dict) -> None:
        from tools import created_paths
        probe = created_paths.CommandProbe(command, cwd, created_paths.env_run(env, cwd), bound)
        result = {"created_paths": [{**c, "source": "trace"} for c in trace["created"]],
                  "vanished_paths": [{**v, "source": "trace"} for v in trace.get("vanished") or ()]}
        found = created_paths.traced_items(result, probe)
        if found:
            created_paths.record(agent, found, "terminal", command, source="trace")
        record_vanished = getattr(created_paths, "record_vanished", None)  # a Hermes older than this has none
        if record_vanished is not None:
            record_vanished(agent, command, result, probe)
    def route(home: str) -> Optional[dict]:
        from tools import created_paths
        chat = created_paths.chat_key(agent)
        if not chat:
            return None
        return {"chat": chat, "by": created_paths.creator_id(agent),
                "parent": getattr(agent, "_parent_subagent_id", None), "task": created_paths.task_name(agent),
                "command": command, "cwd": cwd, "bound": bound, "home": home}

    return LateRecorder(record, route)


def _current_late_recorder(env: Any, command: str, cwd: Optional[str]) -> Optional[Callable[[dict], None]]:
    """The recorder for a background job started by the current agent, None when there is no agent to credit."""
    try:
        from tools import created_paths
        agent = created_paths.current_agent()
        if agent is None:
            return None
        res = resolve_current()
        bound = res.binding.dir if res.state == STATE_BOUND else None
        return late_recorder(agent, env, command, cwd, bound)
    except Exception:
        logger.debug("device: no late trace recorder", exc_info=True)
        return None


def _make_spawn_via_env(original):
    """A background terminal command on a powershell device is the agent's PowerShell too. A device command's
    trace that follows its exit is what the job's own processes created (Hermes records only foreground ones)."""
    def spawn_via_env(self, env: Any, command: str, *args, **kwargs):
        late = None
        shown = command
        if isinstance(env, DeviceRouterEnvironment):
            res = resolve_current()
            if res.state == STATE_BOUND and runs_powershell(res.binding.device_id):
                command = powershell_command(command)
            late = _current_late_recorder(env, shown, kwargs.get("cwd") or (args[0] if args else None))
        token = _LATE_RECORDER.set(late)
        try:
            return original(self, env, command, *args, **kwargs)
        finally:
            _LATE_RECORDER.reset(token)
    return spawn_via_env


def _make_signal_kill(original):
    def _signal_kill(self, session, *args, **kwargs):
        proc = getattr(session, "process", None)
        if not isinstance(proc, DeviceProcess):
            return original(self, session, *args, **kwargs)
        proc.kill()
        proc.wait(DEVICE_KILL_WAIT_S)
        return None
    return _signal_kill


HOOK_POINTS: tuple[tuple[str, str, str, Callable], ...] = (
    ("agent.context_references", "", "_expand_reference", _make_expand_reference),
    ("gateway.session_context_refs", "", "inbound_references", _make_inbound_references),
    ("gateway.session_context_refs", "", "managed_turn_text", _make_managed_turn_text),
    ("acp_adapter.edit_approval", "", "_required_path", _make_required_path),
    ("acp_adapter.edit_approval", "", "_read_text_if_exists", _make_read_text_if_exists),
    # Upstream moved the checkpoint manager to agent.checkpoints.manager after v0.23.1.
    ("agent.checkpoints.manager|tools.checkpoint_manager", "CheckpointManager", "ensure_checkpoint",
     _make_ensure_checkpoint),
    ("agent.agent_init", "", "_init_session_state", _make_init_session_state),
    ("gateway.session_tui_side", "", "_spawn", _make_side_spawn),
    ("gateway.run_background", "GatewayBackgroundMixin", "_run_background_task", _make_run_background_task),
    ("tools.terminal_tool", "", "yield_to_background_handler", _make_yield_to_background_handler),
    ("tools.process_registry", "ProcessRegistry", "_signal_kill", _make_signal_kill),
    ("tools.process_registry", "ProcessRegistry", "spawn_via_env", _make_spawn_via_env),
)


def hook_owner(point: tuple[str, str, str, Callable]) -> Any:
    """The module or class that holds a :data:`HOOK_POINTS` entry's function. The entry's module may list
    places separated by ``|``: the first that this Hermes has and that holds the class is used."""
    import importlib
    module_names, cls, _name, _make = point
    candidates = module_names.split("|")
    for i, module_name in enumerate(candidates):
        try:
            owner = importlib.import_module(module_name)
        except ModuleNotFoundError as exc:
            if i + 1 < len(candidates) and exc.name and module_name.startswith(exc.name):
                continue
            raise
        if cls:
            if not hasattr(owner, cls) and i + 1 < len(candidates):
                continue
            owner = getattr(owner, cls)
        return owner
    raise ModuleNotFoundError(module_names)


def install_hooks() -> list[str]:
    """Wrap the Hermes internals in :data:`HOOK_POINTS`. Returns the names it could not wrap."""
    missing = []
    for point in HOOK_POINTS:
        module_name, cls, name, make = point
        label = f"{module_name}.{cls + '.' if cls else ''}{name}"
        try:
            _wrap(hook_owner(point), name, make)
        except Exception:
            logger.error("device: cannot wrap %s; device sessions may read server files there", label,
                         exc_info=True)
            missing.append(label)
    return missing


# --- pre_tool_call guard (section 8.6) ----------------------------------------------------------

_V4A_HEADER = re.compile(r"^(\*\*\*\s*(?:Update|Add|Delete)\s+File:\s*)(.+?)(\s*)$")
_V4A_MOVE = re.compile(r"^(\*\*\*\s*Move\s+File:\s*)(.+?)(\s*->\s*)(.+?)(\s*)$")


def _v4a_paths(body: str) -> Optional[list[str]]:
    """The paths a V4A patch touches, as Hermes's own parser reads them; None on a parse error."""
    from tools.patch_parser import parse_v4a_patch
    ops, error = parse_v4a_patch(body)
    if error:
        return None
    paths = []
    for op in ops:
        paths.append(op.file_path)
        if op.new_path:
            paths.append(op.new_path)
    return paths


def _rewrite_v4a(body: str, mapping: dict[str, str]) -> str:
    """``body`` with each file header's path replaced through ``mapping``."""
    out = []
    for line in body.split("\n"):
        m = _V4A_MOVE.match(line)
        if m and m.group(2).strip() in mapping and m.group(4).strip() in mapping:
            line = f"{m.group(1)}{mapping[m.group(2).strip()]}{m.group(3)}{mapping[m.group(4).strip()]}{m.group(5)}"
        else:
            m = _V4A_HEADER.match(line)
            if m and m.group(2).strip() in mapping:
                line = f"{m.group(1)}{mapping[m.group(2).strip()]}{m.group(3)}"
        out.append(line)
    return "\n".join(out)


def _record_cwd(task_id: str, cwd: str) -> None:
    from tools.terminal_tool import get_session_cwd, record_session_cwd
    keys = {task_id or "default"}
    try:
        from tools.approval import get_current_session_key
        key = get_current_session_key(default="")
        if key:
            keys.add(key)
    except Exception:
        logger.debug("device: no session key", exc_info=True)
    for key in keys:
        if get_session_cwd(key) != cwd:
            record_session_cwd(key, cwd)


def device_job_run(session_id: str) -> str:
    """The job id when the session is a run of a scheduled job that a device or sandbox session
    created (docs/protocol.md section 8.3 rule 6), else "". Such a job must never run commands on
    the pod, also after ``fallback`` changed from ``device``."""
    br = sys.modules.get("hermes_device_browser")
    if br is None:
        return ""
    job_id = br.cron_job_id(session_id)
    return job_id if job_id and br.choices().device_job(job_id) else ""


def _block(message: str) -> dict:
    return {"action": "block", "message": message}


def pre_tool_call(tool_name: str = "", args: Optional[dict] = None, task_id: str = "", session_id: str = "",
                  **_kwargs) -> Optional[dict]:
    """The section 8.6 guard. Any exception blocks the call: Hermes runs a tool whose hook raised."""
    token = _GUARD.set(GuardBudget.start())
    try:
        return _guard(tool_name, args if isinstance(args, dict) else {}, task_id)
    except Exception as exc:
        logger.warning("device: pre_tool_call guard failed for %s", tool_name, exc_info=True)
        return _block(f"talaria: {tool_name} refused because the device check failed: {exc}")
    finally:
        _GUARD.reset(token)


def _guard(tool_name: str, args: dict, task_id: str) -> Optional[dict]:
    res = resolve_current()
    if tool_name in FILE_AND_COMMAND_TOOLS:
        res, waited = await_resolution(res)
        if tool_name == "terminal":
            note_waited(res.session_id, waited)
    if runs_on_pod(res):
        job_id = device_job_run(res.session_id)
        if job_id:
            return _block(f"talaria: scheduled job {job_id} was created or changed in a session that runs on a "
                          f"device or the sandbox, and this server now runs sessions that are not bound on the server "
                          f"itself (fallback: {fallback()}), so its runs may not use tools.")
        return None
    if res.state != STATE_BOUND:
        if tool_name in FILE_AND_COMMAND_TOOLS or tool_name in POD_ONLY_TOOLS:
            return _block(refusal_message(res))
        return None
    b = res.binding
    if tool_name == CRON_TOOL and (res.sandbox or fallback() == "device"):
        pod_args = [k for k in CRON_POD_ARGS if args.get(k) not in (None, "", False)]
        if pod_args:
            return _block(f"talaria: session {res.session_id} {where(res)}; cronjob_manage "
                          f"{', '.join(pod_args)} would run on the server, so it is refused. Schedule a "
                          f"prompt-only job; to run it on one of your computers, give cronjob_manage device "
                          f"(and device_dir) instead of workdir.")
        action = str(args.get("action") or "").strip().lower()
        job_id = args.get("job_id")
        if job_id and action not in CRON_SAFE_ACTIONS:
            from cron.jobs import resolve_job_ref
            job = resolve_job_ref(str(job_id)) or {}
            stored = [k for k in CRON_JOB_POD_FIELDS if job.get(k) not in (None, "", False)]
            if stored:
                return _block(f"talaria: session {res.session_id} {where(res)}; scheduled job {job_id} has "
                              f"{', '.join(stored)}, which run on the server, so cronjob_manage {action} is refused "
                              f"here. Change that job on the server itself.")
            br = sys.modules.get("hermes_device_browser")
            if action == "update" and job.get("id") and br is not None:
                br.choices().mark_device_job(str(job["id"]), res.session_id)
    elif tool_name in POD_ONLY_TOOLS:
        return _block(f"talaria: session {res.session_id} {where(res)}; {tool_name} "
                      f"creates work that runs on the server, so it is refused for device sessions.")
    from tools.file_tools_paths import _terminal_env_type_for_task
    env_type = _terminal_env_type_for_task(task_id or "default")
    if env_type != PLUGIN_ID:
        return _block(f"talaria: session {res.session_id} {where(res)}, but its terminal "
                      f"backend is {env_type!r}, not {PLUGIN_ID!r}, so tools would run on the server. Start a new "
                      f"session with terminal.backend: {PLUGIN_ID}.")
    cwd = hub().device_cwd(b, res.session_id)
    _record_cwd(task_id, cwd)
    if tool_name not in FILE_PATH_TOOLS:
        return None
    v4a = tool_name == "patch" and args.get("mode", "replace") == "patch"
    if v4a:
        body = args.get("patch")
        paths = _v4a_paths(body) if isinstance(body, str) else None
        if paths is None:
            return None
    elif tool_name == "search_files" and not str(args.get("path") or "").strip():
        paths = ["."]
    else:
        paths = [str(args.get("path") or "")]
    paths = [p.strip() for p in paths if isinstance(p, str) and p.strip()]
    if not paths:
        return None
    conn = active_conn(res)
    try:
        absolute = {p: device_abs_path(res, p, cwd=cwd) for p in paths}
    except DeviceError as exc:
        return _block(f"talaria: {tool_name} refused: {exc}")
    if tool_name in ("write_file", "patch"):
        targets = list(dict.fromkeys(absolute.values()))
        resolved = device_realpaths(res, targets)
        for a, r in zip(targets, resolved):
            for candidate in dict.fromkeys((a, r)):
                reason = device_write_denial(conn, candidate)
                if reason:
                    return _block(f"talaria: {tool_name} to {a} refused on device {conn.name}: {reason}")
    if v4a:
        rewritten = _rewrite_v4a(args["patch"], absolute)
        if _v4a_paths(rewritten) != [absolute[p] for p in paths]:
            return _block("talaria: could not rewrite the V4A patch paths to device paths; use absolute "
                          "device paths in the patch.")
        return None if rewritten == args["patch"] else {"action": "modify", "args": {"patch": rewritten}}
    new_path = absolute[paths[0]]
    return None if new_path == args.get("path") else {"action": "modify", "args": {"path": new_path}}


# --- HERMES_WRITE_SAFE_ROOT (section 8.7) -------------------------------------------------------

def pod_writable_paths() -> list[str]:
    paths = ["/opt/data", str(hermes_home()), tempfile.gettempdir(),
             "/tmp", "/var/tmp", "/dev/shm",  # no-tmp: ok — server paths compared, not written
             placeholder(), terminal_cwd()]
    out: list[str] = []
    for p in paths:
        if not p or not posixpath.isabs(os.path.expanduser(p)):
            continue
        for q in (posixpath.normpath(os.path.expanduser(p)), os.path.realpath(os.path.expanduser(p))):
            if q not in out:
                out.append(q)
    return out


_SAFE_ROOT = "HERMES_WRITE_SAFE_ROOT"
# What no write can match, for a variable that would otherwise be empty (an empty one means no limit).
_SAFE_ROOT_NONE = "/nonexistent/talaria-no-write-root"
_safe_lock = threading.Lock()
_safe_added: dict[int, set] = {}


def sync_device_safe_roots(environ=None) -> list[str]:
    """Keep the roots of the connected devices in HERMES_WRITE_SAFE_ROOT, so that the file tools of a
    session bound to a device can write in the folders the device allows, with no setting by the
    operator. Only when the variable is set (unset means no limit); entries that equal, contain or lie
    inside a server-writable path stay out, as in :func:`apply_safe_root_policy`. Returns the roots added."""
    environ = os.environ if environ is None else environ
    with _safe_lock:
        added = _safe_added.setdefault(id(environ), set())
        raw = environ.get(_SAFE_ROOT, "")
        if not raw:
            return []
        base = [e for e in raw.split(os.pathsep) if e and e not in added and e != _SAFE_ROOT_NONE]
        pod = pod_writable_paths()
        want: list[str] = []
        for conn in hub().devices():
            for root in conn.roots:
                norm = device_path(root)
                if norm in base or norm in want or not posixpath.isabs(norm):
                    continue
                if any(is_under(norm, p) or is_under(p, norm) for p in pod):
                    continue
                want.append(norm)
        added.clear()
        added.update(want)
        environ[_SAFE_ROOT] = os.pathsep.join([*base, *want]) or _SAFE_ROOT_NONE
        return want


def apply_safe_root_policy(environ=None) -> list[str]:
    """Remove from HERMES_WRITE_SAFE_ROOT every device_write_roots entry that equals, contains or
    lies inside a pod-writable path. Returns the removed entries."""
    environ = os.environ if environ is None else environ
    raw = environ.get("HERMES_WRITE_SAFE_ROOT", "")
    if not raw:
        return []
    pod = pod_writable_paths()
    bad = set()
    roots = device_write_roots()
    if fallback() == "device" and fallback_root():
        roots.append(fallback_root())
    for root in roots:
        norm = posixpath.normpath(os.path.expanduser(root))
        hit = next((p for p in pod if is_under(norm, p) or is_under(p, norm)), None)
        if hit:
            logger.error("device: device_write_roots entry %s overlaps the server path %s; removed from "
                         "HERMES_WRITE_SAFE_ROOT so server sessions cannot write there", root, hit)
            bad.add(norm)
    if not bad:
        return []
    kept, removed = [], []
    for entry in raw.split(os.pathsep):
        if entry and posixpath.normpath(os.path.expanduser(entry)) in bad:
            removed.append(entry)
        else:
            kept.append(entry)
    environ["HERMES_WRITE_SAFE_ROOT"] = os.pathsep.join(kept)
    return removed


# --- /device command (section 8.8) --------------------------------------------------------------

USAGE = ("Usage: /device shows this session's binding; /device <device name or id> <dir> binds it; "
         "/device off unbinds it; /device list lists connected devices.")


def device_command(raw_args: str = "", session_id: str = "", **_kwargs) -> str:
    h = hub()
    sid = session_id or current_session_id()
    args = (raw_args or "").strip().split(maxsplit=1)
    if not args:
        res = h.resolve(sid)
        if res.state == STATE_NEVER_BOUND and fallback() == "device":
            res = resolve_session(sid)
            if res.state == STATE_BOUND and res.sandbox:
                conn = h.device(res.binding.device_id)
                return (f"Session {sid} is not bound to a device, so it runs in the sandbox device "
                        f"{conn.name if conn else '?'} [{res.binding.device_id}] in {res.binding.dir}. Bind it to "
                        f"one of your devices with /device <device> <dir>.")
        if res.state == STATE_BOUND:
            b = res.binding
            conn = h.device(b.device_id)
            state = f"connected as {conn.name}" if conn else "offline"
            via = "" if res.via == sid else f" (inherited from session {res.via})"
            return f"Session {sid} runs on device {b.device_id} ({state}) in {b.dir}{via}."
        if res.state == STATE_FAIL_CLOSED:
            return fail_closed_message(res)
        return f"Session {sid or '(none)'} is not bound to a device. {USAGE}"
    if args[0] == "list" and len(args) == 1:
        conns = h.devices()
        if not conns:
            return "No devices are connected."
        return "\n".join(f"{c.name} [{c.device_id}] on {c.hostname or '?'} ({c.os}/{c.arch}"
                         f"{', ' + c.shell if str(c.os).lower() == 'windows' and c.shell else ''}), roots: "
                         f"{', '.join(c.roots) or 'none'}" for c in sorted(conns, key=lambda c: c.name))
    if args[0] == "off" and len(args) == 1:
        res = h.resolve(sid)
        target = res.via if res.state == STATE_BOUND else sid
        try:
            removed = h.unbind(target) if target else False
        except DeviceError as exc:
            return f"Not unbound: {exc}"
        if not removed:
            if res.state == STATE_NEVER_BOUND and fallback() == "device":
                return "No device was bound. This session runs in the sandbox device until you bind it."
            return "No device was bound."
        return (f"Device binding of session {target} removed. This session now fails closed until you bind it "
                f"again with /device <device> <dir>.")
    if len(args) != 2:
        return USAGE
    if not sid:
        return "Not bound: this surface did not give a session id."
    try:
        conn = h.find_device(args[0])
        refused = _other_user(h, sid, conn)
        if refused:
            return f"Not bound: {refused}"
        b = h.bind(sid, conn.device_id, args[1].strip(), operator=True)
    except DeviceError as exc:
        return f"Not bound: {exc}"
    return f"Session {sid} now runs commands on {conn.name} [{b.device_id}] in {b.dir}."


def _other_user(h: "Hub", sid: str, conn: "DeviceConn") -> str:
    """Why /device may not bind session sid to conn, or "". Every chat reaches Hermes through the
    hub's one login, so the command cannot tell who typed it. The session's user is the user of
    the computer it is bound to, else the plugin setting ``user``, else the one hub user whose
    computers are connected. A computer of another user, or of an unknown one, is refused. The
    sandbox device runs commands for everyone, as the fallback does."""
    if conn.user == SERVICE_USER:
        return ""
    res = h.resolve(sid)
    cur = h.device(res.binding.device_id) if res.state == STATE_BOUND else None
    owner: Optional[str] = cur.user if cur is not None and cur.user != SERVICE_USER else None
    if owner is None:
        value = settings().get("user")
        owner = value.strip() if isinstance(value, str) and value.strip() else None
    if owner is None:
        users = {c.user for c in h.devices() if c.user != SERVICE_USER}
        if len(users) == 1:
            owner = users.pop()
    if owner is None:
        return ("computers of more than one hub user are connected, so /device cannot tell whose this session is; "
                "move the chat on the hub instead")
    if conn.user != owner:
        return f"device {conn.name} [{conn.device_id}] belongs to another hub user than this session"
    return ""
