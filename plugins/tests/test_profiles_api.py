"""The Model profiles routes the hub calls: shared routes, profiles and one chat's profile and overrides."""
import pytest
from fastapi import FastAPI
from fastapi.testclient import TestClient

from conftest import load
from test_routes import CONFIG

BASE = "/api/plugins/subagent-routes"
FENCED = {"name": "Open models", "match": {"providers": ["deepinfra"]},
          "settings": {"fence": True, "subagent_routes": ["local"]}}


@pytest.fixture
def mains(routes, monkeypatch):
    found = {}
    monkeypatch.setattr(routes, "chat_main", lambda sid: found.get(sid, ("acme", "m-1")))
    return found


@pytest.fixture
def client(routes, hermes_home, monkeypatch, mains):
    monkeypatch.setattr(routes, "tip", lambda sid: sid)
    monkeypatch.setattr(routes, "lineage", lambda sid: [sid] if sid else [])
    routes._cache.update(key=None, data={})
    api = load("subagent-routes/dashboard", "plugin_api.py", "subagent_routes_plugin_api")
    monkeypatch.setattr("hermes_cli.config.load_config_readonly",
                        lambda: {"delegation": CONFIG, "model_profiles": [FENCED]})
    app = FastAPI()
    app.include_router(api.router, prefix=BASE)
    return TestClient(app)


def _route(body, name):
    return next(r for r in body["routes"] if r["name"] == name)


def test_settings_lists_routes_and_profiles(client):
    body = client.get(f"{BASE}/settings").json()
    assert [r["name"] for r in body["routes"]] == ["cheap", "mid", "strong", "local", "paid"]
    assert _route(body, "cheap") == {"name": "cheap", "title": "Cheap One", "model": "m-1", "provider": "acme",
                                     "base_url": "", "description": "Fast.", "auto": True, "helper": False,
                                     "source": "deployment", "description_at": 0}
    assert [(p["id"], p["source"], p["fence"], p["read_only"]) for p in body["profiles"]] == [
        ("d_Open models", "deployment", True, True), ("default", "default", False, False)]
    assert body["profiles"][1]["shared_changed"] == []


def test_add_edit_rename_delete_a_hub_route(client):
    new = {"name": "new", "title": "New", "description": "N.", "provider": "zed", "model": "z-1"}
    r = client.post(f"{BASE}/routes", json=new)
    assert r.status_code == 200 and _route(r.json(), "new")["source"] == "hub"
    assert client.post(f"{BASE}/routes", json=new).status_code == 409
    r = client.put(f"{BASE}/routes/new", json={"name": "newer", "auto": False})
    body = r.json()
    assert "new" not in [x["name"] for x in body["routes"]] and _route(body, "newer")["auto"] is False
    assert _route(body, "newer")["model"] == "z-1"
    r = client.delete(f"{BASE}/routes/newer")
    assert "newer" not in [x["name"] for x in r.json()["routes"]]
    assert client.delete(f"{BASE}/routes/newer").status_code == 404


def test_edit_a_deployment_route_text_stamps_description_at(client):
    body = client.put(f"{BASE}/routes/mid", json={"description": "Normal, better.", "helper": True}).json()
    mid = _route(body, "mid")
    assert mid["description"] == "Normal, better." and mid["helper"] is True and mid["description_at"] > 0
    stamp = mid["description_at"]
    mid = _route(client.put(f"{BASE}/routes/mid", json={"title": "Middle"}).json(), "mid")
    assert mid["description_at"] == stamp and mid["title"] == "Middle"


@pytest.mark.parametrize("body", [{"model": "other"}, {"provider": "evil"}, {"name": "renamed"}])
def test_a_deployment_route_keeps_name_and_connection(client, body):
    r = client.put(f"{BASE}/routes/cheap", json=body)
    assert r.status_code == 400 and r.json()["error"] == "read_only"


def test_deleting_a_deployment_route_hides_it(client):
    body = client.delete(f"{BASE}/routes/paid").json()
    assert "paid" not in [r["name"] for r in body["routes"]]


@pytest.mark.parametrize("body", [
    {"name": "x", "description": "d", "model": "m"},  # no connection
    {"name": "auto", "description": "d", "model": "m", "provider": "p"},
    {"name": "help-x", "description": "d", "model": "m", "provider": "p"},
    {"name": "bad name", "description": "d", "model": "m", "provider": "p"},
    {"name": "x", "description": "d", "model": "m", "provider": "p", "auto": "yes"},
    {"name": "x", "description": 3, "model": "m", "provider": "p"},
    [1],
])
def test_bad_routes_are_refused(client, body):
    r = client.post(f"{BASE}/routes", json=body)
    assert r.status_code == 400 and set(r.json()) == {"error", "message"}


SETTINGS = {"main": {"provider": "acme", "model": "m-3"}, "reasoning_effort": "high", "approvals": "ask",
            "auxiliary": {"compression": {"provider": "acme", "model": "m-1"}}, "subagents": "help-strong",
            "subagent_routes": ["strong", "mid"], "route_auto": {"mid": False},
            "route_descriptions": {"mid": {"text": "Mid for us."}}, "max_spawn_depth": 2,
            "max_concurrent_children": 3}


def test_create_edit_delete_a_profile(client):
    r = client.post(f"{BASE}/profiles", json={"name": "Security", "match": {"providers": ["acme"]},
                                               "settings": SETTINGS})
    assert r.status_code == 200
    made = r.json()
    pid = made["id"]
    assert pid.startswith("p_") and made["settings"]["subagents"] == "help-strong"
    assert made["settings"]["route_descriptions"]["mid"] == {"text": "Mid for us.", "base_at": 0}
    rows = client.get(f"{BASE}/settings").json()["profiles"]
    assert [p["id"] for p in rows] == ["d_Open models", pid, "default"]
    assert rows[1]["match"] == {"providers": ["acme"], "models": []} and rows[1]["source"] == "hub"
    r = client.put(f"{BASE}/profiles/{pid}", json={"name": "Sec", "settings": {"reasoning_effort": "low"}})
    assert r.json()["name"] == "Sec" and r.json()["settings"] == {"reasoning_effort": "low"}
    assert client.delete(f"{BASE}/profiles/{pid}").status_code == 200
    assert [p["id"] for p in client.get(f"{BASE}/settings").json()["profiles"]] == ["d_Open models", "default"]
    assert client.delete(f"{BASE}/profiles/{pid}").status_code == 404


def test_default_settings_are_editable_but_not_deletable(client):
    r = client.put(f"{BASE}/profiles/default", json={"settings": {"subagents": "none"}})
    assert r.status_code == 200 and r.json()["settings"] == {"subagents": "none"}
    r = client.delete(f"{BASE}/profiles/default")
    assert r.status_code == 400 and r.json()["error"] == "read_only"


def test_deployment_profiles_are_read_only(client):
    for r in (client.put(f"{BASE}/profiles/d_Open models", json={"settings": {}}),
              client.delete(f"{BASE}/profiles/d_Open models")):
        assert r.status_code == 400 and r.json()["error"] == "read_only"


def test_shared_text_changed_after_a_profile_reworded_it(client):
    pid = client.post(f"{BASE}/profiles", json={"name": "P", "settings": {
        "route_descriptions": {"mid": {"text": "Ours."}}}}).json()["id"]
    profile = lambda: next(p for p in client.get(f"{BASE}/settings").json()["profiles"] if p["id"] == pid)  # noqa: E731
    assert profile()["shared_changed"] == []
    client.put(f"{BASE}/routes/mid", json={"description": "Shared, newer."})
    assert profile()["shared_changed"] == ["mid"]


@pytest.mark.parametrize("body", [
    {"name": ""}, {"name": 3}, {"name": "P", "match": {"providers": "acme"}},
    {"name": "P", "settings": {"fence": True}}, {"name": "P", "settings": {"subagents": "nope"}},
    {"name": "P", "settings": {"route_auto": {"mid": "yes"}}}, {"name": "P", "settings": {"max_spawn_depth": "2"}},
    {"name": "P", "settings": {"auxiliary": {"compression": {"provider": 1}}}},
    {"name": "P", "settings": {"subagent_routes": ["nope"]}}, [1],
    {"name": "P", "settings": {"rule_extractor_routes": ["nope"]}},
    {"name": "P", "settings": {"rule_extractor_routes": "mid"}},
    {"name": "P", "settings": {"rule_extractor_routes": [1]}},
])
def test_bad_profiles_are_refused(client, body):
    r = client.post(f"{BASE}/profiles", json=body)
    assert r.status_code == 400 and set(r.json()) == {"error", "message"}


def test_deleting_a_route_drops_it_from_profiles(client):
    pid = client.post(f"{BASE}/profiles", json={"name": "P", "settings": {
        "subagent_routes": ["mid", "strong"], "route_auto": {"mid": False},
        "route_descriptions": {"mid": {"text": "x"}}, "subagents": "mid"}}).json()["id"]
    client.delete(f"{BASE}/routes/mid")
    profile = next(p for p in client.get(f"{BASE}/settings").json()["profiles"] if p["id"] == pid)
    assert profile["settings"] == {"subagent_routes": ["strong"], "route_auto": {}, "route_descriptions": {}}
    assert client.put(f"{BASE}/profiles/{pid}", json={"settings": profile["settings"]}).status_code == 200


def test_rule_extractor_routes_are_kept_deduped_and_followed(client):
    pid = client.post(f"{BASE}/profiles", json={"name": "P", "settings": {
        "rule_extractor_routes": ["mid", "strong", "mid"]}}).json()["id"]

    def saved():
        return next(p for p in client.get(f"{BASE}/settings").json()["profiles"] if p["id"] == pid)["settings"]
    assert saved() == {"rule_extractor_routes": ["mid", "strong"]}
    client.delete(f"{BASE}/routes/mid")
    assert saved() == {"rule_extractor_routes": ["strong"]}


def _new_profile(client, **settings):
    return client.post(f"{BASE}/profiles", json={"name": "Sec", "settings": settings}).json()["id"]


def test_session_answer_with_only_default(client):
    body = client.get(f"{BASE}/sessions/s1").json()
    assert body["choice"] == "auto" and body["choice_profile"] == "auto"
    assert body["profile"] == {"id": "default", "name": "Default"}
    assert body["profiles"] == [{"id": "d_Open models", "name": "Open models"}, {"id": "default", "name": "Default"}]
    assert body["profile_locked"] is False and body["profile_settings"] == {}
    assert body["overrides"] == {"route_auto": {}, "route_descriptions": {}, "auxiliary": {}}
    assert body["routes"][0] == {"name": "cheap", "title": "Cheap One", "model": "m-1", "provider": "acme",
                                 "in_profile": True, "auto_profile": True, "auto": True,
                                 "description_profile": "Fast.", "description": "Fast."}
    assert [c["id"] for c in body["choices"]][-1] == "none"


def test_pick_a_profile_then_override_switches_and_texts(client):
    pid = _new_profile(client, subagent_routes=["strong", "mid"], route_auto={"mid": False},
                       route_descriptions={"strong": {"text": "Strong for us."}}, subagents="help-strong")
    url = f"{BASE}/sessions/s1"
    body = client.put(url, json={"profile": pid}).json()
    assert body["profile"] == {"id": pid, "name": "Sec"} and body["choice"] == "help-strong"
    assert body["choice_profile"] == "help-strong"
    assert [(r["name"], r["in_profile"], r["auto_profile"], r["auto"]) for r in body["routes"]] == [
        ("mid", True, False, False), ("strong", True, True, True), ("cheap", False, True, True),
        ("local", False, True, True), ("paid", False, False, False)]
    assert [c.get("sep", False) for c in body["choices"]].index(True) == 5
    body = client.put(url, json={"route_auto": {"mid": True, "cheap": False},
                                 "route_descriptions": {"strong": "Chat words."},
                                 "auxiliary": {"compression": {"provider": "acme", "model": "m-1"}}}).json()
    assert body["overrides"] == {"route_auto": {"mid": True, "cheap": False},
                                 "route_descriptions": {"strong": "Chat words."},
                                 "auxiliary": {"compression": {"provider": "acme", "model": "m-1"}}}
    strong = next(r for r in body["routes"] if r["name"] == "strong")
    assert strong["description_profile"] == "Strong for us." and strong["description"] == "Chat words."
    assert body["choices"][0]["line"] == "The model picks a route for each subagent: Mid, Strong or Local box."
    body = client.put(url, json={"route_auto": {"mid": None}, "route_descriptions": {"strong": None},
                                 "auxiliary": {"compression": None}}).json()
    assert body["overrides"] == {"route_auto": {"cheap": False}, "route_descriptions": {}, "auxiliary": {}}


def test_changing_profile_clears_overrides_and_choice(client):
    pid = _new_profile(client)
    url = f"{BASE}/sessions/s1"
    client.put(url, json={"route_auto": {"cheap": False}, "choice": "mid"})
    assert client.get(url).json()["choice"] == "mid"
    body = client.put(url, json={"profile": pid}).json()
    assert body["overrides"]["route_auto"] == {} and body["choice"] == "auto"
    body = client.put(url, json={"profile": pid, "route_auto": {"cheap": False}}).json()
    assert body["overrides"]["route_auto"] == {"cheap": False}
    assert client.put(url, json={"profile": pid}).json()["overrides"]["route_auto"] == {"cheap": False}


def test_a_fenced_chat_cannot_pick_another_profile(client, mains):
    mains["s9"] = ("deepinfra", "kimi")
    pid = _new_profile(client)
    url = f"{BASE}/sessions/s9"
    body = client.get(url).json()
    assert body["profile_locked"] is True and body["profiles"] == [{"id": "d_Open models", "name": "Open models"}]
    assert [r["name"] for r in body["routes"]] == ["local"]
    assert [c["id"] for c in body["choices"]] == ["auto", "local", "none"]
    r = client.put(url, json={"profile": pid})
    assert r.status_code == 400 and r.json()["error"] == "fenced"
    assert client.put(url, json={"choice": "cheap"}).status_code == 400
    assert client.put(url, json={"profile": "d_Open models"}).status_code == 200


@pytest.mark.parametrize("body", [
    {}, {"profile": "p_nope"}, {"route_auto": {"nope": True}}, {"route_auto": {"mid": "yes"}},
    {"route_descriptions": {"mid": 3}}, {"auxiliary": {"compression": {"provider": 3}}}, {"choice": "nope"},
])
def test_bad_session_edits_are_refused(client, body):
    r = client.put(f"{BASE}/sessions/s1", json=body)
    assert r.status_code == 400 and set(r.json()) == {"error", "message"}
    assert client.get(f"{BASE}/sessions/s1").json()["overrides"]["route_auto"] == {}


def test_session_delete_drops_the_chat_entry(client, routes, monkeypatch):
    client.put(f"{BASE}/sessions/s1", json={"route_auto": {"cheap": False}})
    plugin = load("subagent-routes", "__init__.py", "hermes_subagent_routes_plugin")
    plugin._on_session_delete(session_id="s1")
    assert "s1" not in routes.load_profiles()["chats"]


def test_renaming_a_route_carries_profile_and_chat_references(client, routes):
    client.post(f"{BASE}/routes", json={"name": "new", "description": "N.", "provider": "z", "model": "z-1"})
    pid = _new_profile(client, subagent_routes=["new"], route_auto={"new": False},
                       route_descriptions={"new": {"text": "Ours."}}, subagents="new")
    client.put(f"{BASE}/sessions/s1", json={"profile": pid, "route_auto": {"new": True}})
    client.put(f"{BASE}/routes/new", json={"name": "newer"})
    profile = next(p for p in client.get(f"{BASE}/settings").json()["profiles"] if p["id"] == pid)
    assert profile["settings"]["subagent_routes"] == ["newer"] and profile["settings"]["subagents"] == "newer"
    assert profile["settings"]["route_auto"] == {"newer": False}
    assert list(profile["settings"]["route_descriptions"]) == ["newer"]
    assert client.get(f"{BASE}/sessions/s1").json()["overrides"]["route_auto"] == {"newer": True}


def test_renaming_a_route_rewrites_the_chats_pinned_to_it(client, routes):
    new = {"name": "kimi", "title": "Kimi", "description": "K.", "provider": "zed", "model": "z-1"}
    assert client.post(f"{BASE}/routes", json=new).status_code == 200
    for sid, choice in (("a", "kimi"), ("b", "help-kimi"), ("c", "cheap")):
        routes.set_choice(sid, choice)
    assert client.put(f"{BASE}/routes/kimi", json={"name": "kimi2"}).status_code == 200
    assert {sid: routes.stored_choice(sid)[0] for sid in "abc"} == {"a": "kimi2", "b": "help-kimi2", "c": "cheap"}
