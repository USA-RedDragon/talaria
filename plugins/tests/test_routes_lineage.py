"""The compression lineage and tip read from a real Hermes session store: through the storage interface on a Hermes
that has one (``persistence_assembly``), through ``hermes_state.SessionDB`` on one that does not."""
import importlib.util

import pytest

STORAGE_INTERFACE = importlib.util.find_spec("persistence_assembly") is not None


def _seed_store(home):
    """root (ended by compression) -> child -> grandchild, plus a branch off the child."""
    from persistence.conversation.sessions import NewSession, SessionLineageKind
    from persistence_assembly import open_persistence, profile_scope

    store = open_persistence(profile_scope(home=home), eager=True)
    try:
        store.sessions.create(NewSession(session_id="root", source="cli"))
        store.sessions.end("root", "compression")
        store.sessions.create(NewSession(session_id="child", source="cli", parent_session_id="root"))
        store.sessions.end("child", "compression")
        store.sessions.create(NewSession(session_id="grandchild", source="cli", parent_session_id="child"))
        store.sessions.create(NewSession(session_id="branch", source="cli", parent_session_id="child",
                                         lineage_kind=SessionLineageKind.BRANCH))
    finally:
        store.close()


def _seed_legacy(home):
    from hermes_state import SessionDB

    db = SessionDB(home / "state.db")
    try:
        db.create_session("root", "cli")
        db.end_session("root", "compression")
        db.create_session("child", "cli", parent_session_id="root")
        db.end_session("child", "compression")
        db.create_session("grandchild", "cli", parent_session_id="child")
        db.create_session("branch", "cli", parent_session_id="child", model_config={"_branched_from": "child"})
    finally:
        db.close()


def _check(routes):
    assert routes.lineage("grandchild") == ["grandchild", "child", "root"]
    assert routes.lineage("child") == ["child", "root"]
    assert routes.lineage("root") == ["root"]
    assert routes.lineage("branch") == ["branch"]
    assert routes.lineage("missing") == ["missing"]
    assert routes.tip("root") == "grandchild"
    assert routes.tip("child") == "grandchild"
    assert routes.tip("branch") == "branch"
    assert routes.tip("missing") == "missing"


@pytest.mark.skipif(not STORAGE_INTERFACE, reason="this Hermes has no storage interface")
def test_lineage_through_the_storage_interface(routes, hermes_home):
    _seed_store(hermes_home)
    with routes._db() as db:
        assert isinstance(db, routes._StoreReads)
    _check(routes)


@pytest.mark.skipif(STORAGE_INTERFACE, reason="this Hermes reads sessions through the storage interface")
def test_lineage_through_sessiondb(routes, hermes_home):
    _seed_legacy(hermes_home)
    with routes._db() as db:
        assert isinstance(db, routes._LegacyReads)
    _check(routes)


def test_choice_follows_a_real_compression_chain(routes, hermes_home, monkeypatch):
    (_seed_store if STORAGE_INTERFACE else _seed_legacy)(hermes_home)
    monkeypatch.setattr("hermes_cli.config.load_config_readonly", lambda: {})
    routes._write("root", "cheap")
    assert routes.stored_choice("grandchild") == ("cheap", ["grandchild", "child", "root"])
    assert routes.stored_choice("branch") == (None, ["branch"])
