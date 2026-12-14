"""subagent-routes routes for hermes-hub, mounted at /api/plugins/subagent-routes/ behind dashboard sign-in: the
shared subagent routes and the model profiles (``/settings``, ``/routes``, ``/profiles``) and one chat's Subagents
choice, profile and overrides (``/sessions/{id}``). They write ``$HERMES_HOME/model-profiles.json``; the hub checks
who may call which (route writes: admins)."""
from __future__ import annotations

import asyncio
import importlib.util
import sys
from pathlib import Path
from typing import Any

from fastapi import APIRouter, Request
from fastapi.responses import JSONResponse

router = APIRouter()
_CORE = "hermes_subagent_routes_core"


def _core():
    module = sys.modules.get(_CORE)
    if module is None:
        spec = importlib.util.spec_from_file_location(_CORE, Path(__file__).parent.parent / "routes.py")
        module = importlib.util.module_from_spec(spec)
        sys.modules[_CORE] = module
        spec.loader.exec_module(module)
    return module


def _config() -> dict:
    from hermes_cli.config import load_config_readonly
    cfg = load_config_readonly()
    cfg = cfg if isinstance(cfg, dict) else {}
    delegation = cfg.get("delegation")
    return {**cfg, "delegation": delegation if isinstance(delegation, dict) else {}}


def _error(exc) -> JSONResponse:
    return JSONResponse({"error": exc.code, "message": exc.message}, status_code=exc.status)


async def _body(request: Request) -> Any:
    try:
        return await request.json()
    except Exception:
        return None


def _settings() -> dict:
    core = _core()
    cfg, data = _config(), core.load_profiles()
    return {"routes": core.route_rows(cfg, data), "profiles": core.profile_rows(cfg, data)}


async def _edit(edit) -> Any:
    """Run ``edit(store, config)`` under the store lock; a StoreError becomes the error answer."""
    core = _core()
    cfg = _config()
    try:
        return await asyncio.to_thread(core.update_profiles, lambda data: edit(data, cfg))
    except core.StoreError as exc:
        return _error(exc)


# --- shared routes and profiles ---

@router.get("/settings")
def get_settings() -> dict:
    return _settings()


@router.post("/routes")
async def add_route(request: Request):
    body = await _body(request)
    done = await _edit(lambda data, cfg: _core().save_route(data, cfg, None, body))
    return done if isinstance(done, JSONResponse) else _settings()


@router.put("/routes/{name}")
async def edit_route(name: str, request: Request):
    body = await _body(request)
    done = await _edit(lambda data, cfg: _core().save_route(data, cfg, name, body))
    return done if isinstance(done, JSONResponse) else _settings()


@router.delete("/routes/{name}")
async def remove_route(name: str):
    done = await _edit(lambda data, cfg: _core().delete_route(data, cfg, name))
    return done if isinstance(done, JSONResponse) else _settings()


def _profile(pid: str) -> dict:
    core = _core()
    return core.profile_row(_config(), core.load_profiles(), pid)


@router.post("/profiles")
async def add_profile(request: Request):
    body = await _body(request)
    done = await _edit(lambda data, cfg: _core().save_profile(data, cfg, None, body))
    return done if isinstance(done, JSONResponse) else _profile(done)


@router.put("/profiles/{pid}")
async def edit_profile(pid: str, request: Request):
    body = await _body(request)
    done = await _edit(lambda data, cfg: _core().save_profile(data, cfg, pid, body))
    return done if isinstance(done, JSONResponse) else _profile(done)


@router.delete("/profiles/{pid}")
async def remove_profile(pid: str):
    done = await _edit(lambda data, cfg: _core().delete_profile(data, cfg, pid))
    return done if isinstance(done, JSONResponse) else _settings()


# --- one chat ---

def _answer(session_id: str) -> dict:
    return _core().session_answer(session_id, _config())


@router.get("/sessions/{session_id}")
def get_choice(session_id: str) -> dict:
    return _answer(session_id)


@router.put("/sessions/{session_id}")
async def put_choice(session_id: str, request: Request):
    """Any of ``{choice}``, ``{profile}``, ``{route_auto}``, ``{route_descriptions}``, ``{auxiliary}``."""
    body = await _body(request)
    core = _core()
    if isinstance(body, dict) and set(body) == {"choice"}:
        # the Subagents choice alone is kept in the choices file only, as before
        state = await asyncio.to_thread(core.chat_state, session_id, _config())
        if not isinstance(body["choice"], str) or body["choice"] not in {c["id"] for c in core.chat_choices(state)}:
            return JSONResponse({"error": "bad_choice", "message": "That is not a Subagents choice here."},
                                status_code=400)
        await asyncio.to_thread(core.set_choice, session_id, body["choice"])
        return _answer(session_id)
    done = await _edit(lambda data, cfg: core.edit_chat(data, cfg, session_id, body))
    if isinstance(done, JSONResponse):
        return done
    if done["clear_choice"]:
        await asyncio.to_thread(core.clear_choice, session_id)
    if isinstance(done["choice"], str):
        await asyncio.to_thread(core.set_choice, session_id, done["choice"])
    return _answer(session_id)
