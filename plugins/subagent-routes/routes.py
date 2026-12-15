"""Shared core of subagent-routes: the model routes, the per-chat choices and where they are kept.

The routes are ``delegation.backends.model_map.options`` in config.yaml, the same entries the advanced-delegation
plugin's model_map backend reads, plus display fields for hermes-hub (``title``; ``helper: true`` offers the route
as "<name> when stuck"; ``via`` names what serves it in the picker line; ``line`` and ``emphasis`` replace that
line and its bold part; ``auto: false`` keeps Auto from picking it). ``$HERMES_HOME/model-profiles.json`` (written
by the dashboard API) overlays those routes and holds the model profiles and each chat's profile and overrides; the
texts on Auto (picker line, note) are built from the routes' titles and descriptions. Nothing here names a model or a provider. A chat's choice is one of ``auto``, a route name, ``help-<route>`` or ``none``. Choices
live in ``$HERMES_HOME/subagent-routes/choices.json``, keyed by session id. A write goes to the tip of the
session's compression chain, and a read walks from a session up its compression parents, so a choice follows the
chat across context compression. The gateway (routing) and the dashboard (the hub's routes) are separate
processes; both read and write that one file.
"""

from __future__ import annotations

import contextlib
import fcntl
import json
import logging
import os
import threading
import time
from pathlib import Path
from typing import Any, Mapping, Optional

logger = logging.getLogger("subagent_routes")

BACKEND = "model_map"
AUTO, NONE, HELP = "auto", "none", "help-"
ROUTE_FIELDS = ("provider", "model", "base_url", "api_key", "api_mode", "reasoning_effort", "service_tier")
#: How long a helper the router allowed counts as running before its subagent shows in the registry.
HELPER_START_GRACE = 120.0
_LINEAGE_CAP = 64


def _text(entry: Mapping[str, Any], key: str) -> str:
    value = entry.get(key)
    return " ".join(value.split()) if isinstance(value, str) else ""


#: The fields of a route the store may change; a deployment route keeps its connection (``CONNECTION_FIELDS``).
EDIT_FIELDS = ("title", "description", "provider", "model", "base_url", "auto", "helper", "description_at")
CONNECTION_FIELDS = ("provider", "model", "base_url")


def _option(name: str, entry: Mapping[str, Any], source: str) -> Optional[dict[str, Any]]:
    description, model = _text(entry, "description"), _text(entry, "model")
    if not (name and description and model and (_text(entry, "provider") or _text(entry, "base_url"))):
        return None
    if name.startswith(HELP) or name in (AUTO, NONE):
        return None
    route = {k: entry[k].strip() for k in ROUTE_FIELDS if isinstance(entry.get(k), str) and entry[k].strip()}
    if isinstance(entry.get("fallback_providers"), list):
        route["fallback_providers"] = list(entry["fallback_providers"])
    at = entry.get("description_at")
    return {"name": name, "description": description, "route": route, "model": model,
            "title": _text(entry, "title") or model, "helper": entry.get("helper") is True,
            "provider": _text(entry, "provider"), "base_url": _text(entry, "base_url"), "via": _text(entry, "via"),
            "line": _text(entry, "line"), "emphasis": _text(entry, "emphasis"),
            "auto": entry.get("auto") is not False, "source": source,
            "description_at": at if isinstance(at, int) and not isinstance(at, bool) else 0}


def options(delegation: Mapping[str, Any], store: Optional[Mapping[str, Any]] = None) -> dict[str, dict[str, Any]]:
    """``{name: option}`` from ``delegation.backends.model_map.options`` in config order, with the store's
    ``routes`` overlay (model-profiles.json) on top when ``store`` is given: an entry edits a deployment route's
    text and switches (never its connection), adds a hub route, or removes a route (``deleted``); ``route_order``
    puts the names it lists first. An entry without a name, description, model, or provider/base_url, or with a
    repeated name, is skipped."""
    backends = delegation.get("backends") if isinstance(delegation, Mapping) else None
    settings = backends.get(BACKEND) if isinstance(backends, Mapping) else None
    raw = settings.get("options") if isinstance(settings, Mapping) else None
    config: dict[str, Mapping[str, Any]] = {}
    for entry in raw if isinstance(raw, list) else []:
        if isinstance(entry, Mapping) and _text(entry, "name") and _text(entry, "name") not in config:
            config[_text(entry, "name")] = entry
    overlay = (store or {}).get("routes") if isinstance(store, Mapping) else None
    overlay = {k: v for k, v in overlay.items() if isinstance(v, Mapping)} if isinstance(overlay, Mapping) else {}
    out: dict[str, dict[str, Any]] = {}
    for name in [*config, *(n for n in overlay if n not in config)]:
        edit = overlay.get(name) or {}
        if edit.get("deleted") is True:
            continue
        if name in config:
            merged = {**config[name], **{k: v for k, v in edit.items() if k in EDIT_FIELDS
                                         and k not in CONNECTION_FIELDS}}
            option = _option(name, merged, "deployment")
        else:
            option = _option(name, {k: v for k, v in edit.items() if k in EDIT_FIELDS}, "hub")
        if option is not None:
            out[name] = option
    order = (store or {}).get("route_order") if isinstance(store, Mapping) else None
    first = [n for n in order if isinstance(n, str) and n in out] if isinstance(order, list) else []
    return {n: out[n] for n in dict.fromkeys([*first, *out])}


def default_route(delegation: Mapping[str, Any], opts: Mapping[str, dict]) -> str:
    backends = delegation.get("backends") if isinstance(delegation, Mapping) else None
    settings = backends.get(BACKEND) if isinstance(backends, Mapping) else None
    value = settings.get("default") if isinstance(settings, Mapping) else None
    value = value.strip() if isinstance(value, str) else ""
    return value if value in opts else ""


def valid_choice(choice: str, opts: Mapping[str, dict]) -> bool:
    if choice in (AUTO, NONE) or choice in opts:
        return True
    return choice.startswith(HELP) and opts.get(choice[len(HELP):], {}).get("helper") is True


def _short(title: str) -> str:
    return title.split()[0] if title.split() else title


def _auto_names(opts: Mapping[str, dict], auto: Optional[list[str]]) -> list[str]:
    """The routes Auto may pick, in order: ``auto`` (a chat's resolved set) or every route with ``auto`` on."""
    if auto is None:
        return [name for name, o in opts.items() if o["auto"]]
    return [name for name in auto if name in opts]


def pick_list(titles: list[str]) -> str:
    """``A``, ``A or B``, ``A, B or C``."""
    return titles[0] if len(titles) == 1 else ", ".join(titles[:-1]) + (" or " + titles[-1] if titles else "")


def picker_line(titles: list[str]) -> str:
    """The line under the hub's picker on Auto, from the titles of the routes Auto may pick."""
    return f"The model picks a route for each subagent: {pick_list(titles)}."


def _route_choice(o: Mapping[str, Any], group: str) -> dict[str, Any]:
    if o["line"]:
        line, em = o["line"], o["emphasis"]
    elif o["via"]:
        line, em = f"Every subagent runs on {o['title']}, through {o['via']}.", o["title"]
    elif o["provider"]:
        line, em = f"Every subagent runs on {o['title']}, through {o['provider']}.", o["title"]
    else:
        line, em = f"Every subagent runs on {o['title']}.", o["title"]
    return {"id": o["name"], "label": o["title"], "group": group, "line": line, "em": em}


OTHER_GROUP = "Other routes, every subagent on"


def choices(opts: Mapping[str, dict], auto: Optional[list[str]] = None, profile_routes: Optional[list[str]] = None,
            others: bool = True) -> list[dict[str, Any]]:
    """What the hub's Subagents picker offers, in order, each with the line it shows under the pickers. ``em`` is
    the part of the line the hub shows in bold. A route's own ``line`` and ``emphasis`` replace both. ``auto`` is
    the chat's routes Auto may pick, in the chat's order (default: every route with ``auto`` on). The profile's
    routes (``profile_routes``, default all) come first; the other routes follow ``No subagents`` in their own
    group, the first with ``sep`` (the hub draws a line before it); ``others=False`` (a fenced chat) leaves them out."""
    titles = [opts[name]["title"] for name in _auto_names(opts, auto)]
    out = [{"id": AUTO, "label": "Auto (model chooses)", "group": "", "line": picker_line(titles), "em": ""}]
    mine = [n for n in opts if profile_routes is None or n in profile_routes]
    for name in mine:
        out.append(_route_choice(opts[name], "Every subagent on"))
    for o in (opts[n] for n in mine):
        if o["helper"]:
            out.append({"id": HELP + o["name"], "label": f"{_short(o['title'])} when stuck", "group": "Ask for help",
                        "line": f"Subagents run on the chat's own model; when stuck, it may ask {o['title']} for help, "
                                f"at most one at a time.", "em": o["title"]})
    out.append({"id": NONE, "label": "No subagents", "group": "", "line": "This chat does not start subagents.",
                "em": ""})
    rest = [_route_choice(o, OTHER_GROUP) for n, o in opts.items() if n not in mine] if others else []
    if rest:
        rest[0]["sep"] = True
    return out + rest


def note(choice: str, opts: Mapping[str, dict], auto: Optional[list[str]] = None,
         descriptions: Optional[Mapping[str, str]] = None) -> str:
    """The line the model reads in the user's message while a chat has a choice set. The newest one is the rule.
    On Auto it lists the routes Auto may pick (``auto``, the chat's resolved set in its order) with the description
    in force for this chat (``descriptions``, else the route's own)."""
    if choice == NONE:
        return ("[Subagents in this chat (this replaces any earlier subagent note): off. The user turned subagents off for this chat, so do not call "
                "delegate_task; do the work yourself.]")
    if choice in opts:
        o = opts[choice]
        return (f"[Subagents in this chat (this replaces any earlier subagent note): every subagent runs on {o['title']} (route `{choice}`), whatever `option` "
                f"says, so leave `option` out.]")
    if choice.startswith(HELP) and choice[len(HELP):] in opts:
        name = choice[len(HELP):]
        return (f"[Subagents in this chat (this replaces any earlier subagent note): subagents run on your own model, so leave `option` out. Only when you "
                f"are stuck, you may start one subagent with option `{name}` ({opts[name]['title']}) to help; only one "
                f"such helper runs at a time.]")
    lines = "".join(f"\n- {name}: {(descriptions or {}).get(name) or opts[name]['description']}"
                    for name in _auto_names(opts, auto))
    return ("[Subagents in this chat (this replaces any earlier subagent note): auto. Pick each subagent's `option` "
            f"from the routes Auto may pick:{lines}]")


# --- the choices file ---

_cache_lock = threading.Lock()
_cache: dict[str, Any] = {"key": None, "data": {}}


def store_path() -> Path:
    from hermes_constants import get_hermes_home
    return Path(get_hermes_home()) / "subagent-routes" / "choices.json"


def _read(*, strict: bool = False) -> dict[str, dict[str, Any]]:
    path = store_path()
    try:
        st = path.stat()
    except FileNotFoundError:
        return {}
    key = (st.st_mtime_ns, st.st_size, st.st_ino)
    with _cache_lock:
        if _cache["key"] == key:
            return _cache["data"]
    try:
        data = json.loads(path.read_text())
    except (OSError, ValueError):
        if strict:
            raise
        logger.warning("subagent-routes: %s is unreadable", path)
        return {}
    sessions = data.get("sessions") if isinstance(data, dict) else None
    if not isinstance(sessions, dict):
        if strict:
            raise ValueError("Invalid choices file")
        return {}
    sessions = {k: v for k, v in sessions.items() if isinstance(v, dict) and isinstance(v.get("choice"), str)}
    with _cache_lock:
        _cache.update(key=key, data=sessions)
    return sessions


@contextlib.contextmanager
def _locked():
    path = store_path()
    path.parent.mkdir(mode=0o700, parents=True, exist_ok=True)
    with open(path.with_suffix(".lock"), "a") as lock:
        fcntl.flock(lock, fcntl.LOCK_EX)
        try:
            yield path
        finally:
            fcntl.flock(lock, fcntl.LOCK_UN)


def _write(session_id: str, choice: Optional[str]) -> None:
    with _locked() as path:
        sessions = dict(_read())
        if choice is None:
            sessions.pop(session_id, None)
        else:
            sessions[session_id] = {"choice": choice, "at": int(time.time())}
        tmp = path.with_suffix(".tmp")
        tmp.write_text(json.dumps({"sessions": sessions}, sort_keys=True))
        os.chmod(tmp, 0o600)
        os.replace(tmp, path)


def rename_choice(old: str, new: str) -> None:
    """Point every chat pinned to route ``old`` (``old`` or ``help-old``) at ``new``."""
    renamed = {old: new, HELP + old: HELP + new}
    with _locked() as path:
        sessions = dict(_read())
        moved = {sid: {**v, "choice": renamed[v["choice"]]} for sid, v in sessions.items() if v["choice"] in renamed}
        if not moved:
            return
        tmp = path.with_suffix(".tmp")
        tmp.write_text(json.dumps({"sessions": {**sessions, **moved}}, sort_keys=True))
        os.chmod(tmp, 0o600)
        os.replace(tmp, path)


# --- the model profiles store ---

_pcache_lock = threading.Lock()
_pcache: dict[str, Any] = {"key": None, "data": None}


def profiles_path() -> Path:
    from hermes_constants import get_hermes_home
    return Path(get_hermes_home()) / "model-profiles.json"


def _empty_store() -> dict[str, Any]:
    return {"version": 1, "routes": {}, "route_order": [], "default": {"settings": {}}, "profiles": [], "chats": {}}


def _clean_store(data: Any) -> dict[str, Any]:
    out = _empty_store()
    if not isinstance(data, dict):
        return out
    for key, kind in (("routes", dict), ("route_order", list), ("profiles", list), ("chats", dict)):
        if isinstance(data.get(key), kind):
            out[key] = data[key]
    default = data.get("default")
    if isinstance(default, dict) and isinstance(default.get("settings"), dict):
        out["default"] = {"settings": default["settings"]}
    out["profiles"] = [p for p in out["profiles"] if isinstance(p, dict) and isinstance(p.get("id"), str)]
    out["chats"] = {k: v for k, v in out["chats"].items() if isinstance(v, dict)}
    return out


def load_profiles() -> dict[str, Any]:
    """``$HERMES_HOME/model-profiles.json`` (a fresh copy; an empty store when it is missing or unreadable)."""
    path = profiles_path()
    try:
        st = path.stat()
    except FileNotFoundError:
        return _empty_store()
    key = (st.st_mtime_ns, st.st_size, st.st_ino)
    with _pcache_lock:
        if _pcache["key"] == key:
            return json.loads(_pcache["data"])
    try:
        data = _clean_store(json.loads(path.read_text()))
    except (OSError, ValueError):
        logger.warning("subagent-routes: %s is unreadable; using the deployment config only", path)
        data = _empty_store()
    text = json.dumps(data)
    with _pcache_lock:
        _pcache.update(key=key, data=text)
    return json.loads(text)


def update_profiles(edit) -> Any:
    """Run ``edit(store)`` on the store under ``model-profiles.lock`` and write the result atomically (0600).
    Returns what ``edit`` returns."""
    path = profiles_path()
    path.parent.mkdir(mode=0o700, parents=True, exist_ok=True)
    with open(path.with_suffix(".lock"), "a") as lock:
        fcntl.flock(lock, fcntl.LOCK_EX)
        try:
            data = load_profiles()
            result = edit(data)
            tmp = path.with_suffix(".tmp")
            fd = os.open(tmp, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600)
            with os.fdopen(fd, "w") as fh:
                fh.write(json.dumps(data, sort_keys=True, indent=1))
            os.chmod(tmp, 0o600)
            os.replace(tmp, path)
        finally:
            fcntl.flock(lock, fcntl.LOCK_UN)
    return result


# --- profiles and a chat's resolved settings ---

DEFAULT_ID = "default"
DEFAULT_NAME = "Default"
DEPLOYMENT_PREFIX = "d_"


def _names(value: Any) -> list[str]:
    if isinstance(value, str):
        value = [value]
    return [v.strip() for v in value if isinstance(v, str) and v.strip()] if isinstance(value, list) else []


def _match(raw: Any) -> dict[str, list[str]]:
    raw = raw if isinstance(raw, Mapping) else {}
    return {"providers": _names(raw.get("providers")), "models": _names(raw.get("models"))}


def profile_list(cfg: Mapping[str, Any], store: Mapping[str, Any]) -> list[dict[str, Any]]:
    """Every profile in match order: the deployment's ``model_profiles`` (read-only), the store's, then Default
    (the deployment's entry named Default, if any, with the store's ``default.settings`` on top)."""
    deployment = cfg.get("model_profiles") if isinstance(cfg, Mapping) else None
    out: list[dict[str, Any]] = []
    default = {"id": DEFAULT_ID, "name": DEFAULT_NAME, "source": "default", "match": {"providers": ["*"], "models": []},
               "settings": {}, "fence": False, "read_only": False}
    for entry in deployment if isinstance(deployment, list) else []:
        name = _text(entry, "name") if isinstance(entry, Mapping) else ""
        if not name:
            continue
        settings = dict(entry.get("settings")) if isinstance(entry.get("settings"), Mapping) else {}
        if name == DEFAULT_NAME:
            default.update(match=_match(entry.get("match")), settings=settings)
            continue
        out.append({"id": DEPLOYMENT_PREFIX + name, "name": name, "source": "deployment",
                    "match": _match(entry.get("match")), "settings": settings,
                    "fence": settings.get("fence") is True, "read_only": True})
    for entry in (store or {}).get("profiles") or []:
        if isinstance(entry, Mapping) and isinstance(entry.get("id"), str):
            settings = dict(entry.get("settings")) if isinstance(entry.get("settings"), Mapping) else {}
            out.append({"id": entry["id"], "name": _text(entry, "name") or entry["id"], "source": "hub",
                        "match": _match(entry.get("match")), "settings": settings, "fence": False,
                        "read_only": False})
    stored_default = ((store or {}).get("default") or {}).get("settings")
    if isinstance(stored_default, Mapping):
        default["settings"] = {**default["settings"], **stored_default}
    out.append(default)
    return out


def matches(profile: Mapping[str, Any], provider: str, model: str) -> bool:
    match = profile.get("match") or {}
    provs = [p.lower() for p in match.get("providers") or []]
    mods = [m.lower() for m in match.get("models") or []]
    provider, model = provider.lower(), model.lower()
    return "*" in provs or bool(provider and provider in provs) or bool(
        model and (model in mods or f"{provider}/{model}" in mods))


def chat_main(session_id: str) -> tuple[str, str]:
    """The chat's main provider and model, from its session row ("" when unknown)."""
    try:
        with _db() as db:
            row = db.get_session(session_id) or {}
    except Exception as exc:
        logger.warning("subagent-routes: could not read the session %s: %s", session_id, exc)
        return "", ""
    provider = row.get("billing_provider") if isinstance(row.get("billing_provider"), str) else ""
    try:
        config = json.loads(row.get("model_config") or "null")
    except (TypeError, ValueError):
        config = None
    config = config if isinstance(config, dict) else {}
    if not provider and isinstance(config.get("provider"), str):
        provider = config["provider"]
    model = row.get("model") if isinstance(row.get("model"), str) else ""
    provider, model = provider.strip(), model.strip()
    if provider.lower() == "custom":
        provider = _named_custom(provider, config, row.get("billing_base_url"), model) or provider
    return provider, model


def _named_custom(provider: str, config: Mapping[str, Any], base_url: Any, model: str) -> str:
    """The name of the configured custom provider a chat runs on ("" when none): the session row stores the bare
    class ``custom``, but profiles match the name the user gave it (``local-judge``)."""
    base_url = base_url.strip() if isinstance(base_url, str) else ""
    requested = next((config[k] for k in ("requested_provider", "provider") if isinstance(config.get(k), str)), "")
    try:
        from hermes_cli.runtime_provider_custom import session_provider_identity
        named = session_provider_identity(provider, requested, base_url, model).removeprefix("custom:")
        return "" if named.lower() == "custom" else named
    except Exception:
        pass
    if not base_url:
        return ""
    try:
        from hermes_cli.config import load_config_readonly
        cfg = load_config_readonly()
    except Exception:
        return ""
    want = base_url.rstrip("/").lower()
    entries = cfg.get("custom_providers") or []
    named = cfg.get("providers")
    if isinstance(named, Mapping):
        entries = [*entries, *({"name": k, **v} for k, v in named.items() if isinstance(v, Mapping))]
    for entry in entries if isinstance(entries, list) else []:
        url = entry.get("base_url") or entry.get("api") or entry.get("url") if isinstance(entry, Mapping) else None
        if isinstance(url, str) and url.rstrip("/").lower() == want and isinstance(entry.get("name"), str):
            return entry["name"].strip()
    return ""


def chat_entry(session_id: str, store: Mapping[str, Any]) -> tuple[Optional[dict[str, Any]], list[str]]:
    """The store's entry for the chat ``session_id`` belongs to (walking up its compression parents) and its ids."""
    chats = (store or {}).get("chats") or {}
    if not session_id:
        return None, []
    if not chats:
        return None, [session_id]
    ids = lineage(tip(session_id))
    for sid in ids:
        if isinstance(chats.get(sid), dict):
            return chats[sid], ids
    return None, ids


def _bool_map(value: Any) -> dict[str, bool]:
    return {k: v for k, v in value.items() if isinstance(v, bool)} if isinstance(value, Mapping) else {}


def chat_state(session_id: str, cfg: Mapping[str, Any], store: Optional[Mapping[str, Any]] = None,
               *, strict: bool = False) -> dict[str, Any]:
    """Everything a chat's subagents follow: its effective profile (a matching fenced deployment profile, else the
    picked one, else the first match), the routes in the chat's order (the profile's first; a fenced chat sees only
    its profile's), the ones Auto may pick (chat switch > profile switch > the route's ``auto``), the description in
    force per route (chat > profile > shared) and the Subagents choice (stored, else the profile's ``subagents``)."""
    store = load_profiles() if store is None else store
    delegation = cfg.get("delegation") if isinstance(cfg, Mapping) else None
    opts = options(delegation if isinstance(delegation, Mapping) else {}, store)
    profiles = profile_list(cfg, store)
    entry, _ = chat_entry(session_id, store)
    entry = entry or {}
    # with Default alone every chat has it, so the session row is not read
    provider, model = chat_main(session_id) if session_id and len(profiles) > 1 else ("", "")
    fence = next((p for p in profiles if p["fence"] and matches(p, provider, model)), None)
    picked = entry.get("profile") if isinstance(entry.get("profile"), str) else None
    by_id = {p["id"]: p for p in profiles}
    if fence is not None:
        profile = fence
    elif picked in by_id:
        profile = by_id[picked]
    else:
        profile = next((p for p in profiles if matches(p, provider, model)), profiles[-1])
    settings = profile["settings"]
    overrides = entry.get("overrides") if isinstance(entry.get("overrides"), Mapping) else {}
    listed = settings.get("subagent_routes")
    if isinstance(listed, list):
        wanted = set(_names(listed))
        profile_routes = [n for n in opts if n in wanted]
    else:
        profile_routes = list(opts)
    order = profile_routes + ([] if profile["fence"] else [n for n in opts if n not in profile_routes])
    chat_auto, profile_auto = _bool_map(overrides.get("route_auto")), _bool_map(settings.get("route_auto"))
    auto = [n for n in order if chat_auto.get(n, profile_auto.get(n, opts[n]["auto"]))]
    descriptions = {n: opts[n]["description"] for n in opts}
    profile_text = settings.get("route_descriptions") if isinstance(settings.get("route_descriptions"), Mapping) else {}
    for n, value in profile_text.items():
        text = _text(value, "text") if isinstance(value, Mapping) else ""
        if n in descriptions and text:
            descriptions[n] = text
    chat_text = overrides.get("route_descriptions") if isinstance(overrides.get("route_descriptions"), Mapping) else {}
    for n, value in chat_text.items():
        if n in descriptions and isinstance(value, str) and value.strip():
            descriptions[n] = " ".join(value.split())
    stored, ids = stored_choice(session_id, strict=strict)
    fallback = settings.get("subagents") if isinstance(settings.get("subagents"), str) else AUTO
    choice = stored if stored and valid_choice(stored, opts) else (
        AUTO if stored else (fallback if valid_choice(fallback, opts) else AUTO))
    return {"opts": opts, "profiles": profiles, "profile": profile, "picked": picked,
            "locked": fence is not None, "offered": [fence] if fence is not None else profiles,
            "entry": entry, "overrides": overrides, "settings": settings, "profile_routes": profile_routes,
            "order": order, "auto": auto, "descriptions": descriptions, "choice": choice,
            "stored_choice": stored, "invalid_pin": (stored or fallback) if not valid_choice(stored or fallback, opts) else None,
            "ids": ids or [session_id]}


# --- edits the dashboard API makes to the store ---

class StoreError(Exception):
    """A refused edit: ``code`` and ``message`` are the API's 400/404/409 answer."""

    def __init__(self, code: str, message: str, status: int = 400):
        super().__init__(message)
        self.code, self.message, self.status = code, message, status


_NAME_CHARS = set("abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_.")
ROUTE_TEXT_FIELDS = ("title", "description", "provider", "model", "base_url")
ROUTE_FLAGS = ("auto", "helper")


def _route_name(name: Any) -> str:
    if not isinstance(name, str) or not name or len(name) > 64 or not set(name) <= _NAME_CHARS:
        raise StoreError("bad_route", "A route name is 1-64 letters, digits, dots, dashes or underscores.")
    if name.startswith(HELP) or name in (AUTO, NONE):
        raise StoreError("bad_route", f"`{name}` is reserved for a Subagents choice.")
    return name


def _route_fields(body: Mapping[str, Any]) -> dict[str, Any]:
    fields: dict[str, Any] = {}
    for key in ROUTE_TEXT_FIELDS:
        if key in body:
            if not isinstance(body[key], str):
                raise StoreError("bad_route", f"`{key}` must be text.")
            fields[key] = " ".join(body[key].split())
    for key in ROUTE_FLAGS:
        if key in body:
            if not isinstance(body[key], bool):
                raise StoreError("bad_route", f"`{key}` must be true or false.")
            fields[key] = body[key]
    return fields


def _config_routes(cfg: Mapping[str, Any]) -> dict[str, dict[str, Any]]:
    delegation = cfg.get("delegation") if isinstance(cfg, Mapping) else None
    return options(delegation if isinstance(delegation, Mapping) else {})


def save_route(data: dict[str, Any], cfg: Mapping[str, Any], name: Optional[str], body: Any) -> str:
    """Add a hub route (``name`` None: ``body.name``) or edit route ``name`` (``body.name`` renames a hub route).
    A deployment route keeps its name and connection. A changed description stamps ``description_at``."""
    if not isinstance(body, Mapping):
        raise StoreError("bad_route", "Send the route as a JSON object.")
    fields = _route_fields(body)
    deployment = _config_routes(cfg)
    current = options(cfg.get("delegation") or {}, data) if isinstance(cfg, Mapping) else {}
    routes = data.setdefault("routes", {})
    now = int(time.time())
    if name is None:
        new = _route_name(body.get("name"))
        if new in current or new in deployment:
            raise StoreError("exists", f"A route named `{new}` already exists.", 409)
        entry = {**fields, "description_at": now, "deleted": False}
        if _option(new, entry, "hub") is None:
            raise StoreError("bad_route", "A route needs a description, a model and a connection or base URL.")
        routes[new] = entry
        return new
    if name not in current:
        raise StoreError("not_found", f"There is no route `{name}`.", 404)
    target = _route_name(body.get("name", name))
    if name in deployment:
        base = deployment[name]
        if target != name or any(k in fields and fields[k] != base.get(k, "") for k in CONNECTION_FIELDS):
            raise StoreError("read_only", "This route's name and connection are set in the deployment config.")
        fields = {k: v for k, v in fields.items() if k not in CONNECTION_FIELDS}
    entry = dict(routes.get(name) or {})
    if "description" in fields and fields["description"] != current[name]["description"]:
        fields["description_at"] = now
    entry.update(fields)
    if name not in deployment and _option(target, entry, "hub") is None:
        raise StoreError("bad_route", "A route needs a description, a model and a connection or base URL.")
    if target != name:
        if target in current or target in deployment:
            raise StoreError("exists", f"A route named `{target}` already exists.", 409)
        routes.pop(name, None)
        data["route_order"] = [target if n == name else n for n in data.get("route_order") or []]
        _rename_references(data, name, target)
        rename_choice(name, target)
    routes[target] = entry
    return target


def _holders(data: dict[str, Any]) -> list[dict[str, Any]]:
    """Every profile's settings and every chat's overrides in the store."""
    out = [data.get("default", {}).get("settings") or {}, *(p.get("settings") or {} for p in data.get("profiles") or [])]
    return out + [entry.get("overrides") or {} for entry in (data.get("chats") or {}).values()]


def _rename_references(data: dict[str, Any], old: str, new: str) -> None:
    for holder in _holders(data):
        for key in ROUTE_LISTS:
            if isinstance(holder.get(key), list):
                holder[key] = [new if n == old else n for n in holder[key]]
        for key in ("route_auto", "route_descriptions"):
            if isinstance(holder.get(key), dict) and old in holder[key]:
                holder[key] = {new if n == old else n: v for n, v in holder[key].items()}
        if holder.get("subagents") in (old, HELP + old):
            holder["subagents"] = new if holder["subagents"] == old else HELP + new


def delete_route(data: dict[str, Any], cfg: Mapping[str, Any], name: str) -> None:
    current = options(cfg.get("delegation") or {}, data) if isinstance(cfg, Mapping) else {}
    if name not in current:
        raise StoreError("not_found", f"There is no route `{name}`.", 404)
    routes = data.setdefault("routes", {})
    if name in _config_routes(cfg):
        routes[name] = {**(routes.get(name) or {}), "deleted": True}
    else:
        routes.pop(name, None)
    data["route_order"] = [n for n in data.get("route_order") or [] if n != name]
    for holder in _holders(data):
        _forget_route(holder, name)
        if holder.get("subagents") in (name, HELP + name):
            holder.pop("subagents")


def _forget_route(holder: dict[str, Any], name: str) -> None:
    for key in ROUTE_LISTS:
        if isinstance(holder.get(key), list):
            holder[key] = [n for n in holder[key] if n != name]
    for key in ("route_auto", "route_descriptions"):
        if isinstance(holder.get(key), dict):
            holder[key].pop(name, None)


def _bad(message: str) -> StoreError:
    return StoreError("bad_settings", message)


def _connection(value: Any, what: str) -> dict[str, str]:
    if not isinstance(value, Mapping) or set(value) - {"provider", "model"} or not all(
            isinstance(v, str) for v in value.values()):
        raise _bad(f"{what} is {{provider, model}} as text.")
    return {k: v.strip() for k, v in value.items()}


ROUTE_LISTS = ("subagent_routes", "rule_extractor_routes")


def validate_settings(value: Any, opts: Mapping[str, dict]) -> dict[str, Any]:
    """A profile's settings, checked key by key; a reworded description without ``base_at`` gets the route's
    ``description_at`` now (so it does not show "Shared text changed")."""
    if not isinstance(value, Mapping):
        raise _bad("Settings are a JSON object.")
    out: dict[str, Any] = {}
    for key, item in value.items():
        if key == "main":
            out[key] = _connection(item, "main")
        elif key in ("reasoning_effort", "approvals"):
            if not isinstance(item, str):
                raise _bad(f"`{key}` must be text.")
            out[key] = item.strip()
        elif key == "auxiliary":
            if not isinstance(item, Mapping):
                raise _bad("`auxiliary` is {task: {provider, model}}.")
            out[key] = {str(t): _connection(r, f"auxiliary.{t}") for t, r in item.items()}
        elif key == "subagents":
            if not isinstance(item, str) or not valid_choice(item, opts):
                raise _bad("`subagents` is auto, a route, help-<route> or none.")
            out[key] = item
        elif key in ROUTE_LISTS:
            if not isinstance(item, list) or not all(isinstance(n, str) and n in opts for n in item):
                raise _bad(f"`{key}` lists route names.")
            out[key] = list(dict.fromkeys(item))
        elif key == "route_auto":
            if not isinstance(item, Mapping) or not all(n in opts and isinstance(v, bool) for n, v in item.items()):
                raise _bad("`route_auto` is {route: true or false}.")
            out[key] = dict(item)
        elif key == "route_descriptions":
            if not isinstance(item, Mapping):
                raise _bad("`route_descriptions` is {route: {text}}.")
            texts = {}
            for n, v in item.items():
                if n not in opts or not isinstance(v, Mapping) or not isinstance(v.get("text"), str) or (
                        "base_at" in v and (not isinstance(v["base_at"], int) or isinstance(v["base_at"], bool))):
                    raise _bad("`route_descriptions` is {route: {text, base_at}}.")
                texts[n] = {"text": " ".join(v["text"].split()),
                            "base_at": v.get("base_at", opts[n]["description_at"])}
            out[key] = texts
        elif key in ("max_spawn_depth", "max_concurrent_children"):
            if not isinstance(item, int) or isinstance(item, bool) or item < 0:
                raise _bad(f"`{key}` is a whole number.")
            out[key] = item
        else:
            raise _bad(f"`{key}` is not a profile setting.")
    return out


def _profile_match(value: Any) -> dict[str, list[str]]:
    if value is None:
        return {"providers": [], "models": []}
    if not isinstance(value, Mapping) or set(value) - {"providers", "models"} or not all(
            isinstance(v, list) and all(isinstance(x, str) for x in v) for v in value.values()):
        raise _bad("`match` is {providers: [...], models: [...]}.")
    return _match(value)


def save_profile(data: dict[str, Any], cfg: Mapping[str, Any], pid: Optional[str], body: Any) -> str:
    """Add a profile (``pid`` None) or edit one; Default keeps its name and match, deployment ones are read-only."""
    if not isinstance(body, Mapping):
        raise _bad("Send the profile as a JSON object.")
    opts = options(cfg.get("delegation") or {}, data)
    if pid is not None:
        known = {p["id"]: p for p in profile_list(cfg, data)}
        if pid not in known:
            raise StoreError("not_found", "There is no such profile.", 404)
        if known[pid]["read_only"]:
            raise StoreError("read_only", "This profile is set in the deployment config.")
    if "name" in body or pid is None:
        if not isinstance(body.get("name"), str) or not body["name"].strip():
            raise _bad("A profile needs a name.")
    settings = validate_settings(body.get("settings", {}), opts) if "settings" in body or pid is None else None
    match = _profile_match(body.get("match")) if "match" in body or pid is None else None
    if pid == DEFAULT_ID:
        if settings is not None:
            data["default"] = {"settings": settings}
        return pid
    if pid is None:
        import secrets
        pid = "p_" + secrets.token_hex(6)
        data.setdefault("profiles", []).append({"id": pid, "name": "", "match": match, "settings": {}})
    entry = next(p for p in data["profiles"] if p.get("id") == pid)
    if "name" in body:
        entry["name"] = " ".join(body["name"].split())
    if match is not None:
        entry["match"] = match
    if settings is not None:
        entry["settings"] = settings
    return pid


def delete_profile(data: dict[str, Any], cfg: Mapping[str, Any], pid: str) -> None:
    known = {p["id"]: p for p in profile_list(cfg, data)}
    if pid not in known:
        raise StoreError("not_found", "There is no such profile.", 404)
    if known[pid]["source"] != "hub":
        raise StoreError("read_only", "Default and deployment profiles cannot be deleted.")
    data["profiles"] = [p for p in data["profiles"] if p.get("id") != pid]
    for entry in (data.get("chats") or {}).values():
        if entry.get("profile") == pid:
            entry.pop("profile", None)
            entry["overrides"] = {}


OVERRIDE_KEYS = ("route_auto", "route_descriptions", "auxiliary")


def chat_choices(state: Mapping[str, Any]) -> list[dict[str, Any]]:
    return choices(state["opts"], state["auto"], state["profile_routes"], others=not state["profile"]["fence"])


def session_answer(session_id: str, cfg: Mapping[str, Any], data: Optional[Mapping[str, Any]] = None) -> dict:
    """What the hub's chat strip and sheet show for one chat."""
    state = chat_state(session_id, cfg, data)
    opts, settings, profile = state["opts"], state["settings"], state["profile"]
    profile_auto = _bool_map(settings.get("route_auto"))
    profile_text = settings.get("route_descriptions") if isinstance(settings.get("route_descriptions"), Mapping) else {}
    rows = []
    for name in state["order"]:
        o = opts[name]
        own = profile_text.get(name)
        rows.append({"name": name, "title": o["title"], "model": o["model"], "provider": o["provider"],
                     "in_profile": name in state["profile_routes"], "auto_profile": profile_auto.get(name, o["auto"]),
                     "auto": name in state["auto"],
                     "description_profile": (_text(own, "text") if isinstance(own, Mapping) else "")
                     or o["description"], "description": state["descriptions"][name]})
    subagents = settings.get("subagents")
    overrides = state["overrides"]
    return {"choice": state["choice"], "choices": chat_choices(state),
            "choice_profile": subagents if isinstance(subagents, str) and valid_choice(subagents, opts) else AUTO,
            "profile": {"id": profile["id"], "name": profile["name"]},
            "profiles": [{"id": p["id"], "name": p["name"]} for p in state["offered"]],
            "profile_locked": state["locked"], "profile_settings": settings, "routes": rows,
            "overrides": {k: dict(overrides.get(k) or {}) for k in OVERRIDE_KEYS}}


def edit_chat(data: dict[str, Any], cfg: Mapping[str, Any], session_id: str, body: Any) -> dict[str, Any]:
    """Apply a hub edit of one chat to the store: ``profile`` (a change clears the chat's overrides and its stored
    choice), ``route_auto``, ``route_descriptions``, ``auxiliary`` (null = the profile's). Everything is checked
    before anything changes. Returns ``{clear_choice, choice}`` for the choices file, which the caller writes."""
    if not isinstance(body, Mapping) or not set(body) & {"choice", "profile", *OVERRIDE_KEYS}:
        raise StoreError("bad_choice", "Send choice, profile, route_auto, route_descriptions or auxiliary.")
    state = chat_state(session_id, cfg, data)
    opts = state["opts"]
    found, _ = chat_entry(session_id, data)
    entry = json.loads(json.dumps(found or {}))
    entry.setdefault("overrides", {})
    clear = False
    if "profile" in body:
        pid = body["profile"]
        known = {p["id"] for p in state["profiles"]}
        if not isinstance(pid, str) or pid not in known:
            raise StoreError("bad_profile", "There is no such profile.")
        if state["locked"] and pid != state["profile"]["id"]:
            raise StoreError("fenced", f"This chat runs on a model the {state['profile']['name']} profile fences, "
                                       "so it keeps that profile.")
        if pid != state["profile"]["id"] or entry.get("profile") not in (None, pid):
            entry["overrides"], clear = {}, True
        entry["profile"] = pid
    route_auto = body.get("route_auto", {})
    if not isinstance(route_auto, Mapping) or not all(
            n in opts and (v is None or isinstance(v, bool)) for n, v in route_auto.items()):
        raise StoreError("bad_route_auto", "`route_auto` is {route: true, false or null}.")
    texts = body.get("route_descriptions", {})
    if not isinstance(texts, Mapping) or not all(
            n in opts and (v is None or isinstance(v, str)) for n, v in texts.items()):
        raise StoreError("bad_route_descriptions", "`route_descriptions` is {route: text or null}.")
    aux = body.get("auxiliary", {})
    if not isinstance(aux, Mapping):
        raise StoreError("bad_auxiliary", "`auxiliary` is {task: {provider, model} or null}.")
    try:
        aux = {str(t): None if r is None else _connection(r, f"auxiliary.{t}") for t, r in aux.items()}
    except StoreError as exc:
        raise StoreError("bad_auxiliary", exc.message) from None
    for key, values in (("route_auto", route_auto), ("route_descriptions", texts), ("auxiliary", aux)):
        held = dict(entry["overrides"].get(key) or {})
        for name, value in values.items():
            if value is None or (isinstance(value, str) and not value.strip()):
                held.pop(name, None)
            else:
                held[name] = " ".join(value.split()) if isinstance(value, str) else value
        entry["overrides"][key] = held
    choice = body.get("choice")
    if "choice" in body:
        data_after = {**data, "chats": {**(data.get("chats") or {}), tip(session_id): entry}}
        offered = {c["id"] for c in chat_choices(chat_state(session_id, cfg, data_after))}
        if not isinstance(choice, str) or choice not in offered:
            raise StoreError("bad_choice", "That is not a Subagents choice here.")
    entry["at"] = int(time.time())
    data.setdefault("chats", {})[tip(session_id)] = entry
    return {"clear_choice": clear, "choice": choice}


def profile_row(cfg: Mapping[str, Any], data: Mapping[str, Any], pid: str) -> dict[str, Any]:
    return next(p for p in profile_rows(cfg, data) if p["id"] == pid)


def shared_changed(profile: Mapping[str, Any], opts: Mapping[str, dict]) -> list[str]:
    """Routes whose shared description changed after the profile reworded it."""
    texts = profile["settings"].get("route_descriptions")
    out = []
    for name, value in texts.items() if isinstance(texts, Mapping) else ():
        base = value.get("base_at") if isinstance(value, Mapping) else None
        if name in opts and isinstance(base, int) and opts[name]["description_at"] > base:
            out.append(name)
    return out


def profile_rows(cfg: Mapping[str, Any], data: Mapping[str, Any]) -> list[dict[str, Any]]:
    """The profiles as the hub's settings show them."""
    opts = options(cfg.get("delegation") or {}, data) if isinstance(cfg, Mapping) else {}
    return [{**p, "shared_changed": shared_changed(p, opts)} for p in profile_list(cfg, data)]


def route_rows(cfg: Mapping[str, Any], data: Mapping[str, Any]) -> list[dict[str, Any]]:
    """The routes as the hub's settings show them."""
    opts = options(cfg.get("delegation") or {}, data) if isinstance(cfg, Mapping) else {}
    return [{"name": n, "title": o["title"], "model": o["model"], "provider": o["provider"],
             "base_url": o["base_url"], "description": o["description"], "auto": o["auto"], "helper": o["helper"],
             "source": o["source"], "description_at": o["description_at"]} for n, o in opts.items()]


# --- session lineage ---

class _StoreReads:
    """The session reads this plugin needs, through the storage interface (Hermes with ``persistence_assembly``)."""

    def __init__(self, store):
        self._store = store

    def get_session(self, session_id: str) -> Optional[dict]:
        record = self._store.sessions.get(session_id)
        return record.as_session_row() if record is not None else None

    def continues_parent(self, row: Mapping[str, Any]) -> bool:
        record = self._store.sessions.get(row.get("id") or "")
        return record is not None and bool(self._store.lineage.is_compression_child(record))

    def compression_tip(self, session_id: str) -> str:
        return self._store.lineage.tip(session_id) or session_id


class _LegacyReads:
    """The same reads through ``hermes_state.SessionDB`` (Hermes before the storage interface)."""

    def __init__(self, db):
        self._db = db

    def get_session(self, session_id: str) -> Optional[dict]:
        return self._db.get_session(session_id)

    def continues_parent(self, row: Mapping[str, Any]) -> bool:
        return bool(self._db._is_compression_child_row(row))

    def compression_tip(self, session_id: str) -> str:
        return self._db.get_compression_tip(session_id) or session_id


def _storage_interface():
    """``persistence_assembly`` when this Hermes has the storage interface, else None."""
    try:
        import persistence_assembly
    except ImportError:
        return None
    return persistence_assembly if hasattr(persistence_assembly, "open_persistence_reader") else None


@contextlib.contextmanager
def _db():
    """A read-only view of the session store: ``get_session(id)`` (the row dict or None), ``continues_parent(row)``
    (whether the row is its parent's compression continuation) and ``compression_tip(id)``."""
    assembly = _storage_interface()
    if assembly is not None:
        with assembly.open_persistence_reader(assembly.profile_scope().profile_dir) as store:
            yield _StoreReads(store)
        return
    from hermes_state import SessionDB
    db = SessionDB(read_only=True)
    try:
        yield _LegacyReads(db)
    finally:
        with contextlib.suppress(Exception):
            db.close()


def lineage(session_id: str, *, strict: bool = False) -> list[str]:
    """``session_id`` and its compression parents, nearest first (a branch, reset or subagent child stops it)."""
    ids = [session_id] if session_id else []
    if not session_id:
        return ids
    try:
        with _db() as db:
            row = db.get_session(session_id)
            while row and len(ids) < _LINEAGE_CAP and db.continues_parent(row):
                parent = row.get("parent_session_id")
                if not parent or parent in ids:
                    break
                ids.append(parent)
                row = db.get_session(parent)
    except Exception as exc:
        if strict:
            raise
        logger.warning("subagent-routes: could not read the lineage of %s: %s", session_id, exc)
    return ids


def tip(session_id: str, *, strict: bool = False) -> str:
    try:
        with _db() as db:
            return db.compression_tip(session_id)
    except Exception as exc:
        if strict:
            raise
        logger.warning("subagent-routes: could not find the compression tip of %s: %s", session_id, exc)
        return session_id


def stored_choice(session_id: str, *, strict: bool = False) -> tuple[Optional[str], list[str]]:
    """The choice set for the chat ``session_id`` belongs to (None when none is) and the chat's ids from its
    compression tip back, the newest choice first."""
    sessions = _read(strict=strict)
    if not session_id:
        return None, []
    if not sessions:
        return None, [session_id]
    ids = lineage(tip(session_id, strict=True), strict=True) if strict else lineage(tip(session_id))
    for sid in ids:
        if sid in sessions:
            return sessions[sid]["choice"], ids
    return None, ids


def choice_for(session_id: str, opts: Mapping[str, dict]) -> str:
    choice, _ = stored_choice(session_id)
    return choice if choice and valid_choice(choice, opts) else AUTO


def forget(session_id: str) -> None:
    """Drop a deleted session's choice and its model profiles entry."""
    if session_id in _read():
        _write(session_id, None)
    if session_id in load_profiles()["chats"]:
        update_profiles(lambda data: data["chats"].pop(session_id, None))


def clear_choice(session_id: str) -> None:
    """Drop the stored choice of the chat ``session_id`` belongs to (every id of its chain), so its profile's
    ``subagents`` applies."""
    _, ids = stored_choice(session_id)
    for sid in ids:
        if sid in _read():
            _write(sid, None)


def set_choice(session_id: str, choice: str) -> str:
    """Keep ``choice`` for the chat ``session_id`` belongs to. Returns the id it was kept at. ``auto`` is kept too, so
    the model reads that the chat went back to auto."""
    at = tip(session_id)
    _write(at, choice)
    return at
