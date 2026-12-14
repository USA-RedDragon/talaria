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
