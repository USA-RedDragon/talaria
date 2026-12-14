"""Model profiles: the shared-route overlay, the profiles and the per-chat settings in model-profiles.json."""
import pytest

from test_routes import CONFIG


def test_overlay_edits_adds_deletes_and_orders_routes(routes):
    store = {"routes": {"mid": {"title": "Middle", "description": "Normal, edited.", "description_at": 5},
                        "new": {"title": "New", "description": "N.", "provider": "zed", "model": "z-1"},
                        "paid": {"deleted": True}},
             "route_order": ["new", "strong"]}
    opts = routes.options(CONFIG, store)
    assert list(opts) == ["new", "strong", "cheap", "mid", "local"]
    assert opts["mid"]["description"] == "Normal, edited." and opts["mid"]["title"] == "Middle"
    assert opts["mid"]["description_at"] == 5 and opts["mid"]["source"] == "deployment"
    assert opts["mid"]["route"] == {"provider": "acme", "model": "m-2"}
    assert opts["new"]["source"] == "hub" and opts["new"]["route"] == {"provider": "zed", "model": "z-1"}
    assert opts["new"]["auto"] is True and opts["cheap"]["description_at"] == 0


def test_overlay_keeps_a_deployment_route_connection(routes):
    store = {"routes": {"cheap": {"provider": "evil", "model": "x", "base_url": "http://evil"}}}
    assert routes.options(CONFIG, store)["cheap"]["route"] == {"provider": "acme", "model": "m-1"}


def test_overlay_skips_incomplete_hub_routes(routes):
    store = {"routes": {"half": {"title": "Half", "description": "d"}, "help-x": {"description": "d", "model": "m",
                                                                                   "provider": "p"}}}
    assert list(routes.options(CONFIG, store)) == ["cheap", "mid", "strong", "local", "paid"]


@pytest.fixture
def pstore(routes, hermes_home, monkeypatch):
    monkeypatch.setattr(routes, "tip", lambda sid: sid)
    monkeypatch.setattr(routes, "lineage", lambda sid: [sid] if sid else [])
    routes._cache.update(key=None, data={})
    return routes


def test_profile_store_roundtrip_is_private(pstore, hermes_home):
    assert pstore.load_profiles() == {"version": 1, "routes": {}, "route_order": [], "default": {"settings": {}},
                                      "profiles": [], "chats": {}}

    def edit(data):
        data["routes"]["new"] = {"title": "New"}

    pstore.update_profiles(edit)
    path = hermes_home / "model-profiles.json"
    assert oct(path.stat().st_mode & 0o777) == "0o600"
    assert pstore.load_profiles()["routes"] == {"new": {"title": "New"}}
    assert (hermes_home / "model-profiles.lock").exists()
