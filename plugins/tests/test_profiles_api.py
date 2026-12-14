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
