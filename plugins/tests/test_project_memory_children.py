"""is_child reads a session's source from the store Hermes's goals module hands out: a storage-interface handle on a
Hermes that has one (``persistence_assembly``), a SessionDB on one that does not."""
import importlib.util

import pytest

STORAGE_INTERFACE = importlib.util.find_spec("persistence_assembly") is not None


@pytest.fixture
def goals_store(hermes_home, monkeypatch):
    """The goals module's store for a fresh home, with a chat session and a subagent session in it."""
    from hermes_cli import goals

    monkeypatch.setattr(goals, "_DB_CACHE", {})
    if STORAGE_INTERFACE:
        from persistence.conversation.sessions import NewSession
        from persistence_assembly import open_persistence, profile_scope

        store = open_persistence(profile_scope(home=hermes_home), eager=True)
        store.sessions.create(NewSession(session_id="chat", source="cli"))
        store.sessions.create(NewSession(session_id="sub", source="subagent", parent_session_id="chat"))
    else:
        from hermes_state import SessionDB

        store = SessionDB(hermes_home / "state.db")
        store.create_session("chat", "cli")
        store.create_session("sub", "subagent", parent_session_id="chat")
    monkeypatch.setattr(goals, "_get_session_db", lambda: store)
    yield store
    store.close()


def _check(pm):
    assert pm.is_child("sub") is True
    assert pm.is_child("chat") is False
    assert pm.is_child("missing") is False


@pytest.mark.skipif(not STORAGE_INTERFACE, reason="this Hermes has no storage interface")
def test_is_child_through_the_storage_interface(pm, goals_store):
    assert not hasattr(goals_store, "get_session")
    _check(pm)


@pytest.mark.skipif(STORAGE_INTERFACE, reason="this Hermes reads sessions through the storage interface")
def test_is_child_through_sessiondb(pm, goals_store):
    assert hasattr(goals_store, "get_session")
    _check(pm)


def test_is_child_fails_closed_without_a_store(pm, monkeypatch):
    from hermes_cli import goals

    def broken():
        raise RuntimeError("no store")

    monkeypatch.setattr(goals, "_get_session_db", broken)
    assert pm.is_child("anything") is True
