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


FENCED = {"name": "Open models", "match": {"providers": ["deepinfra"]},
          "settings": {"fence": True, "subagent_routes": ["local"]}}
FULL = {"delegation": CONFIG, "model_profiles": [FENCED, {"name": "Default", "match": {"providers": ["*"]},
                                                          "settings": {"reasoning_effort": "low"}}]}


def _hub_profile(pid="p_1", name="Security", match=None, **settings):
    return {"id": pid, "name": name, "match": match or {"providers": [], "models": []}, "settings": settings}


def test_profile_list_orders_deployment_hub_default(routes):
    store = {"profiles": [_hub_profile(match={"providers": ["acme"]})], "default": {"settings": {"approvals": "off"}}}
    rows = routes.profile_list(FULL, store)
    assert [(p["id"], p["source"], p["read_only"], p["fence"]) for p in rows] == [
        ("d_Open models", "deployment", True, True), ("p_1", "hub", False, False), ("default", "default", False, False)]
    assert rows[2]["name"] == "Default" and rows[2]["match"] == {"providers": ["*"], "models": []}
    assert rows[2]["settings"] == {"reasoning_effort": "low", "approvals": "off"}


def test_profile_list_without_config_has_default_only(routes):
    rows = routes.profile_list({}, {})
    assert [(p["id"], p["settings"]) for p in rows] == [("default", {})]


@pytest.fixture
def chat(pstore, monkeypatch):
    mains = {}
    monkeypatch.setattr(pstore, "chat_main", lambda sid: mains.get(sid, ("", "")))
    return mains


def test_chat_takes_its_first_matching_profile(pstore, chat):
    chat["s1"] = ("acme", "m-9")
    store = {"profiles": [_hub_profile(match={"providers": ["acme"]}, subagent_routes=["mid"])]}
    state = pstore.chat_state("s1", FULL, store)
    assert state["profile"]["id"] == "p_1" and state["locked"] is False and state["picked"] is None
    chat["s2"] = ("other", "x")
    assert pstore.chat_state("s2", FULL, store)["profile"]["id"] == "default"


def test_picked_profile_wins_but_a_fence_wins_over_it(pstore, chat):
    store = {"profiles": [_hub_profile()], "chats": {"s1": {"profile": "p_1", "overrides": {}}, "s2": {"profile": "p_1"}}}
    chat["s1"] = ("acme", "m-1")
    assert pstore.chat_state("s1", FULL, store)["profile"]["id"] == "p_1"
    chat["s2"] = ("deepinfra", "k")
    state = pstore.chat_state("s2", FULL, store)
    assert state["profile"]["id"] == "d_Open models" and state["locked"] is True
    assert [p["id"] for p in state["offered"]] == ["d_Open models"]


def test_auto_set_profile_routes_first_then_chat_and_profile_switches(pstore, chat):
    chat["s1"] = ("acme", "m-1")
    store = {"profiles": [_hub_profile(subagent_routes=["strong", "mid"], route_auto={"mid": False, "paid": True})],
             "chats": {"s1": {"profile": "p_1", "overrides": {"route_auto": {"strong": False, "cheap": False}}}}}
    state = pstore.chat_state("s1", FULL, store)
    assert state["profile_routes"] == ["mid", "strong"]
    assert state["order"] == ["mid", "strong", "cheap", "local", "paid"]
    assert state["auto"] == ["local", "paid"]


def test_descriptions_chat_over_profile_over_shared(pstore, chat):
    chat["s1"] = ("acme", "m-1")
    store = {"profiles": [_hub_profile(route_descriptions={"mid": {"text": "Profile mid.", "base_at": 0},
                                                           "cheap": {"text": "Profile cheap.", "base_at": 0}})],
             "chats": {"s1": {"profile": "p_1", "overrides": {"route_descriptions": {"cheap": "Chat cheap."}}}}}
    d = pstore.chat_state("s1", FULL, store)["descriptions"]
    assert d["cheap"] == "Chat cheap." and d["mid"] == "Profile mid." and d["strong"] == "Hard."


def test_fenced_chat_sees_only_its_profile_routes(pstore, chat):
    chat["s1"] = ("deepinfra", "k")
    state = pstore.chat_state("s1", FULL, {})
    assert state["order"] == ["local"] and state["auto"] == ["local"]


def test_profile_subagents_is_the_choice_of_a_chat_without_one(pstore, chat):
    chat["s1"] = ("acme", "m-1")
    store = {"profiles": [_hub_profile(match={"providers": ["acme"]}, subagents="help-strong")]}
    assert pstore.chat_state("s1", FULL, store)["choice"] == "help-strong"
    pstore.set_choice("s1", "cheap")
    assert pstore.chat_state("s1", FULL, store)["choice"] == "cheap"


def test_chat_entry_follows_compression_lineage(pstore, chat, monkeypatch):
    monkeypatch.setattr(pstore, "lineage", lambda sid: ["child", "parent"] if sid == "child" else [sid])
    store = {"profiles": [_hub_profile()], "chats": {"parent": {"profile": "p_1"}}}
    assert pstore.chat_state("child", FULL, store)["picked"] == "p_1"


def test_chat_main_reads_the_session_row(routes, monkeypatch):
    import contextlib

    rows = {"a": {"model": "m-1", "billing_provider": "acme"}, "b": {"model": "k", "billing_provider": None}}

    class Reads:
        def get_session(self, sid):
            return rows.get(sid)

    monkeypatch.setattr(routes, "_db", lambda: contextlib.nullcontext(Reads()))
    assert routes.chat_main("a") == ("acme", "m-1")
    assert routes.chat_main("b") == ("", "k")
    assert routes.chat_main("missing") == ("", "")


def _row_reads(routes, monkeypatch, row):
    import contextlib

    class Reads:
        def get_session(self, sid):
            return row

    monkeypatch.setattr(routes, "_db", lambda: contextlib.nullcontext(Reads()))


JUDGE = {"id": "s", "model": "judge-1", "billing_provider": "custom", "billing_base_url": "http://judge:8080/v1"}


def test_chat_main_names_the_configured_custom_provider(routes, monkeypatch):
    import hermes_cli.runtime_provider_custom as custom

    seen = []

    def identity(provider, requested, base_url, model=None, **kw):
        seen.append((provider, requested, base_url, model))
        return "local-judge"

    monkeypatch.setattr(custom, "session_provider_identity", identity)
    _row_reads(routes, monkeypatch, {**JUDGE, "model_config": '{"provider": "local-judge"}'})
    main = routes.chat_main("s")
    assert main == ("local-judge", "judge-1")
    assert seen == [("custom", "local-judge", "http://judge:8080/v1", "judge-1")]
    profile = {"match": {"providers": ["local-judge"]}}
    assert routes.matches(profile, *main)


def test_chat_main_falls_back_to_the_config_entry_with_that_base_url(routes, monkeypatch):
    monkeypatch.setitem(__import__("sys").modules, "hermes_cli.runtime_provider_custom", None)  # not importable
    cfg = {"custom_providers": [{"name": "other", "base_url": "http://x/v1"},
                                {"name": "local-judge", "base_url": "http://judge:8080/v1/"}]}
    monkeypatch.setattr("hermes_cli.config.load_config_readonly", lambda: cfg)
    _row_reads(routes, monkeypatch, JUDGE)
    assert routes.chat_main("s") == ("local-judge", "judge-1")


def test_chat_main_keeps_custom_when_no_entry_owns_the_url(routes, monkeypatch):
    monkeypatch.setitem(__import__("sys").modules, "hermes_cli.runtime_provider_custom", None)
    monkeypatch.setattr("hermes_cli.config.load_config_readonly", lambda: {})
    _row_reads(routes, monkeypatch, JUDGE)
    assert routes.chat_main("s") == ("custom", "judge-1")
