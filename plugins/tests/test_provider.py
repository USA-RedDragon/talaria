"""The delegation provider and the hooks, against Hermes's own base classes."""
import pytest

from agent.delegation_provider import DelegationRouteError
from conftest import load
from test_routes import CONFIG


@pytest.fixture
def plugin(routes, hermes_home, monkeypatch):
    mod = load("subagent-routes", "__init__.py", "hermes_subagent_routes_plugin")
    monkeypatch.setattr(routes, "tip", lambda sid: sid)
    monkeypatch.setattr(routes, "lineage", lambda sid: [sid] if sid else [])
    routes._cache.update(key=None, data={})
    monkeypatch.setattr(mod, "_session_id", lambda: "chat-1")
    return mod


@pytest.fixture
def provider(plugin):
    return plugin._provider()


def test_schema_lists_the_configured_routes(provider):
    params = provider.task_parameters(CONFIG)
    assert params["option"]["enum"] == ["cheap", "mid", "strong", "local", "paid"]
    text = params["option"]["description"]
    assert "cheap: Fast." in text
    assert "paid: Pay per token. Only when the user pins" in text
    assert provider.task_parameters({}) == {}


def test_description_is_the_fixed_sentences(provider):
    assert provider.description(CONFIG) == (
        "Each task may set `option` to run that subagent on one of the listed routes. The user can pin a chat's "
        "subagents to one route, allow only one helper, or turn subagents off; a note in the user's message then "
        "says so, and that rule wins.")
    assert provider.description({}) == ""


def test_auto_uses_option_or_default(provider):
    assert provider.route_task({"option": "cheap"}, CONFIG)["label"] == "cheap"
    assert provider.route_task({}, CONFIG)["model"] == "m-2"  # the configured default
    with pytest.raises(DelegationRouteError):
        provider.route_task({"option": "paid"}, CONFIG)  # pinned use only


def test_pinned_route_wins_over_option(provider, routes):
    routes.set_choice("chat-1", "strong")
    assert provider.route_task({"option": "cheap"}, CONFIG)["model"] == "m-3"


def test_none_refuses(provider, routes):
    routes.set_choice("chat-1", "none")
    with pytest.raises(DelegationRouteError):
        provider.route_task({}, CONFIG)


def test_help_route_allows_one_helper(provider, routes):
    routes.set_choice("chat-1", "help-strong")
    assert provider.route_task({}, CONFIG) == {}
    with pytest.raises(DelegationRouteError):
        provider.route_task({"option": "cheap"}, CONFIG)
    first = provider.route_task({"option": "strong"}, CONFIG)
    assert first["label"] == "strong (help)"
    with pytest.raises(DelegationRouteError):  # the first helper is still starting
        provider.route_task({"option": "strong"}, CONFIG)


def test_hooks_and_sleep_guard(plugin, routes, monkeypatch):
    registered = {}

    class Ctx:
        def register_delegation_provider(self, p):
            registered["provider"] = p

        def register_hook(self, name, fn):
            registered[name] = fn

        def get_config(self, key, default=None):
            return {"wait_guidance": True, "sleep_guard": True}.get(key, default)

    plugin.register(Ctx())
    assert set(registered) == {"provider", "pre_llm_call", "pre_tool_call", "subagent_stop", "on_session_delete"}
    block = registered["pre_tool_call"]("terminal", {"command": "sleep 120"})
    assert block["action"] == "block"
    assert registered["pre_tool_call"]("terminal", {"command": "ls"}) is None
    ctx = registered["pre_llm_call"](session_id="x", platform="subagent")
    assert "Never use sleep" in ctx["context"]
    routes.set_choice("chat-2", "strong")
    monkeypatch.setattr("tools.delegate_tool_config._load_config", lambda: CONFIG)
    ctx = registered["pre_llm_call"](session_id="chat-2", platform="cli", conversation_history=[])
    assert "route `strong`" in ctx["context"] and "Never use sleep" in ctx["context"]
    registered["on_session_delete"](session_id="chat-2")
    assert routes.stored_choice("chat-2")[0] is None


FULL = {"delegation": CONFIG, "model_profiles": []}


@pytest.fixture
def profiled(plugin, routes, monkeypatch):
    """A store with one hub profile picked by chat-1, whose switches the tests set."""
    monkeypatch.setattr(routes, "chat_main", lambda sid: ("acme", "m-1"))
    monkeypatch.setattr(plugin, "_full_config", lambda: FULL)
    monkeypatch.setattr(plugin, "_CTX", None)  # no wait guidance
    monkeypatch.setattr("tools.delegate_tool_config._load_config", lambda: CONFIG)

    def setup(profile_auto=None, chat_auto=None, chat_text=None, **settings):
        def edit(data):
            data["profiles"] = [{"id": "p_1", "name": "P", "match": {}, "settings": {
                "route_auto": profile_auto or {}, **settings}}]
            data["chats"] = {"chat-1": {"profile": "p_1", "overrides": {
                "route_auto": chat_auto or {}, "route_descriptions": chat_text or {}}}}
        routes.update_profiles(edit)
    return setup


def test_auto_refuses_a_route_the_profile_switched_off(provider, profiled):
    profiled(profile_auto={"cheap": False})
    with pytest.raises(DelegationRouteError) as err:
        provider.route_task({"option": "cheap"}, CONFIG)
    assert str(err.value) == ("Route `cheap` is switched off for Auto in this chat. Pick one of `mid`, `strong`, "
                              "`local`, or leave `option` out.")
    assert provider.route_task({"option": "mid"}, CONFIG)["label"] == "mid"
    assert provider.route_task({}, CONFIG)["label"] == "mid"  # the default route, as before


def test_auto_refuses_a_route_the_chat_switched_off(provider, profiled):
    profiled(chat_auto={"strong": False})
    with pytest.raises(DelegationRouteError, match="`strong` is switched off"):
        provider.route_task({"option": "strong"}, CONFIG)


def test_a_chat_may_switch_on_a_pinned_only_route(provider, profiled):
    profiled(chat_auto={"paid": True})
    assert provider.route_task({"option": "paid"}, CONFIG)["label"] == "paid"


def test_a_pinned_choice_still_wins(provider, profiled, routes):
    profiled(profile_auto={"strong": False})
    routes.set_choice("chat-1", "strong")
    assert provider.route_task({"option": "cheap"}, CONFIG)["label"] == "strong"


def test_note_and_picker_omit_routes_switched_off(plugin, profiled, routes):
    profiled(profile_auto={"cheap": False}, chat_auto={"local": False}, chat_text={"mid": "Chat words."},
             subagent_routes=["strong", "mid"])
    ctx = plugin._on_pre_llm_call(session_id="chat-1", platform="cli", conversation_history=[])
    assert ctx["context"] == ("[Subagents in this chat (this replaces any earlier subagent note): auto. Pick each "
                              "subagent's `option` from the routes Auto may pick:\n- mid: Chat words.\n- strong: Hard.]")
    state = routes.chat_state("chat-1", FULL)
    auto_line = routes.choices(state["opts"], state["auto"])[0]["line"]
    assert auto_line == "The model picks a route for each subagent: Mid or Strong."


def test_empty_store_adds_no_note(plugin, profiled, routes):
    monkeypatch_free = plugin._on_pre_llm_call(session_id="chat-9", platform="cli", conversation_history=[])
    assert monkeypatch_free is None


def test_schema_lists_store_routes_and_edits(provider, routes):
    def edit(data):
        data["routes"] = {"new": {"title": "New", "description": "Brand new.", "provider": "z", "model": "z-1"},
                          "cheap": {"description": "Fast, edited."}, "paid": {"deleted": True}}
    routes.update_profiles(edit)
    params = provider.task_parameters(CONFIG)
    assert params["option"]["enum"] == ["cheap", "mid", "strong", "local", "new"]
    assert "cheap: Fast, edited." in params["option"]["description"]
    assert provider.route_task({"option": "new"}, CONFIG)["model"] == "z-1"
