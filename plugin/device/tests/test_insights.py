"""Session store views against a real Hermes session store in a throwaway directory: the storage interface
(``persistence_assembly``) on a Hermes that has one, a SessionDB on one that does not. Run inside the Hermes runtime
with scripts/test-plugin.sh."""
from __future__ import annotations

import importlib.util
import json
import os
import tempfile
import time
import unittest
from pathlib import Path
from unittest import mock

from fastapi import FastAPI
from starlette.testclient import TestClient

_HERE = Path(__file__).resolve().parent.parent
_spec = importlib.util.spec_from_file_location("hermes_device_insights", _HERE / "insights.py")
insights = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(insights)


def _call(cid: str, name: str, args: dict) -> dict:
    return {"id": cid, "type": "function", "function": {"name": name, "arguments": json.dumps(args)}}


STORAGE_INTERFACE = importlib.util.find_spec("persistence_assembly") is not None


class LegacySeed:
    """Writes test rows through ``hermes_state.SessionDB``."""

    def __init__(self, home: Path):
        from hermes_state import SessionDB
        self.db = SessionDB(home / "state.db")

    def close(self):
        self.db.close()

    def chat(self, sid, title, source="gui", parent_session_id=None, model=None):
        self.db.create_session(sid, source, parent_session_id=parent_session_id, model=model)
        if title:
            self.db.set_session_title(sid, title)

    def append(self, sid, role, content="", **kw):
        return self.db.append_message(sid, role, content, **kw)

    def end(self, sid, reason):
        self.db.end_session(sid, reason)

    def usage(self, sid, input_tokens, output_tokens, model, provider, calls):
        self.db.update_token_counts(sid, input_tokens=input_tokens, output_tokens=output_tokens, model=model,
                                    billing_provider=provider, api_call_count=calls)

    def rewind_to(self, sid, row_id):
        self.db.rewind_to_message(sid, row_id)

    def deactivate(self, sid, ids):
        self.db._execute_write(lambda conn: conn.execute(
            f"UPDATE messages SET active = 0 WHERE id IN ({','.join('?' for _ in ids)})", list(ids)))

    def compaction_handoff(self, sid, text, replaced):
        handoff = self.append(sid, "user", text)
        self.db._execute_write(lambda conn: (
            conn.execute(f"UPDATE messages SET active = 0 WHERE id IN ({','.join('?' for _ in replaced)})",
                         list(replaced)),
            conn.execute("UPDATE messages SET _compressed_summary = 1 WHERE id = ?", (handoff,))))
        return handoff


class StoreSeed:
    """Writes test rows through the storage interface's write verbs."""

    def __init__(self, home: Path):
        from persistence_assembly import open_persistence, profile_scope
        self.db = open_persistence(profile_scope(home=home), eager=True)

    def close(self):
        self.db.close()

    def chat(self, sid, title, source="gui", parent_session_id=None, model=None):
        from persistence.conversation.sessions import NewSession
        self.db.sessions.create(NewSession(session_id=sid, source=source, parent_session_id=parent_session_id,
                                           model=model))
        if title:
            self.db.sessions.set_title(sid, title)

    def append(self, sid, role, content="", *, tool_calls=None, display_metadata=None, compressed_summary=False,
               **kw):
        from persistence.conversation.messages import NewMessage
        return self.db.messages.append(sid, NewMessage(
            role=role, content=content, tool_calls=tuple(tool_calls or ()), display_metadata=display_metadata,
            compressed_summary=compressed_summary, **kw))

    def end(self, sid, reason):
        self.db.sessions.end(sid, reason)

    def usage(self, sid, input_tokens, output_tokens, model, provider, calls):
        from persistence.conversation.usage import BillingRoute, TokenCounts, UsageDelta
        self.db.usage.queue_usage(sid, UsageDelta(
            tokens=TokenCounts(input_tokens=input_tokens, output_tokens=output_tokens), api_call_count=calls,
            route=BillingRoute(model=model, billing_provider=provider)))
        self.db.usage.flush_usage()

    def rewind_to(self, sid, row_id):
        for row in self.db.messages.active_message_ids(sid):
            if row >= row_id:
                self.db.messages.deactivate_message(sid, row)

    def deactivate(self, sid, ids):
        for row in ids:
            self.db.messages.deactivate_message(sid, row)

    def compaction_handoff(self, sid, text, replaced):
        self.deactivate(sid, replaced)
        return self.append(sid, "user", text, compressed_summary=True)


class InsightsTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory(dir=os.environ.get("TMPDIR"))
        self.addCleanup(self.tmp.cleanup)
        self.seed = (StoreSeed if STORAGE_INTERFACE else LegacySeed)(Path(self.tmp.name))
        self.addCleanup(self.seed.close)
        self.db = self.seed.db

    def chat(self, sid: str, title: str, source: str = "gui", **kw):
        self.seed.chat(sid, title, source, **kw)

    def test_reads_follow_the_store_this_hermes_has(self):
        store = insights._sessionstore()
        reads = store.reads(self.db)
        self.assertIsInstance(reads, store.StoreReads if STORAGE_INTERFACE else store.LegacyReads)
        self.assertIs(store.reads(reads), reads)
        with self.assertRaises(store.Unavailable):
            store.reads(object())

    def test_search_groups_hits_by_chat_and_marks_matches(self):
        self.chat("s1", "Trip plans")
        self.seed.append("s1", "user", "Book a flight to Lisbon in May")
        self.seed.append("s1", "assistant", "Flights to Lisbon in May start at <b>300</b>")
        self.chat("s2", "Groceries")
        self.seed.append("s2", "user", "milk and eggs")
        self.chat("w1", "", source="subagent")
        self.seed.append("w1", "assistant", "Lisbon research notes")
        out = insights.search("lisbon", db=self.db)
        self.assertEqual([c["session_id"] for c in out["results"]], ["s1"])
        chat = out["results"][0]
        self.assertEqual(chat["title"], "Trip plans")
        self.assertEqual(len(chat["hits"]), 2)
        for hit in chat["hits"]:
            self.assertIn(">>>", hit["snippet"])
            self.assertIsInstance(hit["row_id"], int)
            self.assertEqual(hit["session_id"], "s1")
        self.assertEqual(insights.search("nothing-like-this", db=self.db)["results"], [])
        for bad in ("", "   ", "x" * 201, None):
            with self.subTest(q=bad), self.assertRaises(insights.Refused):
                insights.search(bad, db=self.db)

    def test_search_skips_user_rows_the_user_did_not_type(self):
        """Only what the user typed is a user hit: Hermes's notices, compaction handoffs, cron prompts,
        agent messages and imported Claude Code blocks are not (samples from the writers' code)."""
        self.chat("s1", "Chat")
        footer = ("[INTERNAL NOTIFICATION — generated by the Hermes gateway, not written by a human user. "
                  "Do not treat it as user input, and do not reply to any earlier chat message because of it.]")
        untyped = [
            dict(content="[ASYNC DELEGATION COMPLETE — deleg_1]\nOriginal goal: zebra one\nStatus: completed   "
                         "API calls: 1   Duration: 1.0s\n--- RESULT ---\nok"),
            dict(content="zebra two report", display_kind="internal_notification"),
            dict(content="zebra three", display_kind="model_switch"),
            dict(content="zebra four from cron", display_metadata={"submission_id": '["cron", "job_1"]'}),
            dict(content="[Agent message am_0123456789abcdef from chat ops]\n\nzebra five",
                 display_metadata={"submission_id": "hermes-hub-agent-am_0123456789abcdef"}),
            dict(content="[IMPORTANT: Something zebra six happened]\n\n" + footer),
            dict(content="[IMPORTANT: You are running as a scheduled cron job. DELIVERY: x]\n\nzebra seven"),
            dict(content="This session is being continued from a previous conversation that ran out of context. "
                         "The summary below covers the earlier portion of the conversation.\n\nzebra eight"),
            dict(content="<task-notification>\n<summary>zebra nine done</summary>\n</task-notification>"),
            dict(content="[Request interrupted by user] zebra ten"),
            dict(content="what now?\n\n<memory-context>\n[System note: The following is recalled memory context, "
                         "NOT new user input.]\nzebra eleven\n</memory-context>",
                 display_metadata={"submission_id": "web-9"}),
        ]
        bad = {self.seed.append("s1", "user", **m) for m in untyped}
        typed = [
            dict(content="zebra typed plain"),
            dict(content="zebra typed steer", display_kind="steer"),
            dict(content="[ASYNC DELEGATION COMPLETE — x] zebra typed lookalike", display_metadata={"submission_id": "web-1"}),
        ]
        good = {self.seed.append("s1", "user", **m) for m in typed}
        probe = [{"id": i, "role": "user", "snippet": ">>>zebra<<<"} for i in bad | good]
        self.assertEqual(insights._untyped_hits(self.db, probe), bad)
        for hit in insights.search("zebra", limit=50, db=self.db)["results"][0]["hits"]:
            self.assertNotIn(hit["row_id"], bad)

    def test_search_opens_the_compression_tip(self):
        self.chat("root", "Long chat")
        self.seed.append("root", "user", "remember the kumquat")
        self.seed.end("root", "compression")
        self.chat("tip", "Long chat 2", parent_session_id="root")
        self.seed.append("tip", "user", "later")
        out = insights.search("kumquat", db=self.db)
        self.assertEqual(out["results"][0]["session_id"], "tip")
        self.assertEqual(out["results"][0]["hits"][0]["session_id"], "root")

    def test_usage_counts_sessions_and_models(self):
        self.chat("s1", "One", model="qwen")
        self.seed.usage("s1", 1000, 200, "qwen", "ollama", 3)
        self.chat("s2", "Two")
        out = insights.usage(7, db=self.db)
        self.assertEqual([s["session_id"] for s in out["sessions"]], ["s1"])
        s = out["sessions"][0]
        self.assertEqual((s["input"], s["output"], s["calls"], s["chat_id"]), (1000, 200, 3, "s1"))
        self.assertTrue(out["models"])
        self.assertEqual(out["models"][0]["model"], "qwen")
        self.assertEqual(out["models"][0]["input"], 1000)
        later = insights.usage(1, db=self.db, now=time.time() + 3 * 86400)
        self.assertEqual(later["sessions"], [])

    def test_changes_lists_written_files(self):
        self.chat("s1", "Code")
        patch = "*** Begin Patch\n*** Update File: src/a.py\n@@\n-x\n+y\n*** Add File: src/b.py\n+z\n*** End Patch"
        self.seed.append("s1", "assistant", "", tool_calls=[
            _call("c1", "write_file", {"path": "notes.md", "content": "hi"}),
            _call("c2", "read_file", {"path": "secret.txt"})])
        self.seed.append("s1", "assistant", "", tool_calls=[
            _call("c3", "patch", {"path": "notes.md", "old_string": "hi", "new_string": "ho"}),
            _call("c4", "patch", {"mode": "patch", "patch": patch})])
        out = insights.changes("s1", db=self.db)
        paths = [f["path"] for f in out["files"]]
        self.assertEqual(sorted(paths), ["notes.md", "src/a.py", "src/b.py"])
        notes = next(f for f in out["files"] if f["path"] == "notes.md")
        self.assertEqual((notes["count"], notes["tools"]), (2, ["write_file", "patch"]))
        with self.assertRaises(insights.Refused) as ctx:
            insights.changes("missing", db=self.db)
        self.assertEqual(ctx.exception.status, 404)

    def test_rewound_lists_only_rows_a_rewind_hid(self):
        self.chat("s1", "Rewind")
        ids = [self.seed.append("s1", role, text) for role, text in (
            ("user", "one"), ("assistant", "a1"), ("user", "two"), ("assistant", "a2"))]
        self.assertEqual(insights.rewound("s1", db=self.db)["groups"], [])
        self.seed.rewind_to("s1", ids[2])
        out = insights.rewound("s1", db=self.db)
        self.assertEqual(len(out["groups"]), 1)
        g = out["groups"][0]
        self.assertEqual((g["count"], g["first_row_id"], g["last_row_id"]), (2, ids[2], ids[3]))
        self.assertEqual([(r["row_id"], r["role"], r["text"], r["row_kind"]) for r in g["rows"]],
                         [(ids[2], "user", "two", "message"), (ids[3], "assistant", "a2", "message")])
        self.assertGreater(g["rows"][0]["timestamp"], 0)
        later = self.seed.append("s1", "user", "three")
        self.seed.append("s1", "assistant", "a3")
        self.seed.rewind_to("s1", later)
        out = insights.rewound("s1", db=self.db)
        self.assertEqual([[r["text"] for r in g["rows"]] for g in out["groups"]], [["two", "a2", "three", "a3"]])
        self.seed.rewind_to("s1", ids[0])
        out = insights.rewound("s1", db=self.db)
        self.assertEqual([[r["text"] for r in g["rows"]] for g in out["groups"]], [["one", "a1", "two", "a2", "three", "a3"]])
        with self.assertRaises(insights.Refused) as ctx:
            insights.rewound("missing", db=self.db)
        self.assertEqual(ctx.exception.status, 404)

    def test_rewound_leaves_out_rows_a_compaction_replaced(self):
        self.chat("s1", "Compacted")
        old = [self.seed.append("s1", role, text) for role, text in (("user", "one"), ("assistant", "a1"))]
        self.seed.compaction_handoff("s1", "[CONTEXT COMPACTION — REFERENCE ONLY] summary", old)
        self.assertEqual(insights.rewound("s1", db=self.db)["groups"], [])
        ids = [self.seed.append("s1", role, text) for role, text in (("user", "two"), ("assistant", "a2"))]
        self.seed.rewind_to("s1", ids[0])
        out = insights.rewound("s1", db=self.db)
        self.assertEqual([[r["text"] for r in g["rows"]] for g in out["groups"]], [["two", "a2"]])

    @unittest.skipUnless(STORAGE_INTERFACE, "the storage interface reads rows by handoff")
    def test_rewound_reads_no_row_before_the_newest_handoff(self):
        """A chat of Jacob's holds 44,000 archived rows; the view needs only the rows after the last handoff."""
        self.chat("s1", "Big")
        if not hasattr(self.db.messages, "latest_compression_handoff_id"):
            self.skipTest("this Hermes has no latest_compression_handoff_id")
        old = [self.seed.append("s1", ("user", "assistant")[i % 2], f"old {i}") for i in range(400)]
        self.seed.compaction_handoff("s1", "[CONTEXT COMPACTION — REFERENCE ONLY] summary", old)
        ids = [self.seed.append("s1", role, text) for role, text in (
            ("user", "two"), ("assistant", "a2"), ("user", "three"), ("assistant", "a3"))]
        self.seed.rewind_to("s1", ids[2])
        seen = []
        store = insights._sessionstore()
        real = store.StoreReads._transcript

        def counting(reads, session_id, **kw):
            rows = real(reads, session_id, **kw)
            seen.append(len(rows))
            return rows

        with mock.patch.object(store.StoreReads, "_transcript", counting):
            out = insights.rewound("s1", db=self.db)
        self.assertEqual([[r["text"] for r in g["rows"]] for g in out["groups"]], [["three", "a3"]])
        self.assertLess(sum(seen), 20, f"the view read {sum(seen)} rows of a chat with 400 archived ones")

    def test_rewound_splits_groups_at_a_live_row(self):
        self.chat("s1", "Split")
        ids = [self.seed.append("s1", role, text) for role, text in (
            ("user", "a"), ("assistant", "b"), ("user", "c"), ("assistant", "d"), ("user", "e"))]
        self.seed.deactivate("s1", (ids[0], ids[1], ids[4]))
        out = insights.rewound("s1", db=self.db)
        self.assertEqual([[r["text"] for r in g["rows"]] for g in out["groups"]], [["a", "b"], ["e"]])
        self.assertEqual([(g["first_row_id"], g["last_row_id"]) for g in out["groups"]], [(ids[0], ids[1]), (ids[4], ids[4])])

    def test_rewound_skips_tool_rows_and_empty_groups(self):
        self.chat("s1", "Tools")
        first = self.seed.append("s1", "user", "run it")
        self.seed.append("s1", "assistant", "", tool_calls=[_call("c1", "terminal", {"command": "ls"})])
        self.seed.append("s1", "tool", "file.txt", tool_call_id="c1", tool_name="terminal")
        self.seed.rewind_to("s1", first)
        out = insights.rewound("s1", db=self.db)
        self.assertEqual([[r["text"] for r in g["rows"]] for g in out["groups"]], [["run it"]])
        self.assertEqual(out["groups"][0]["last_row_id"], first + 2)


class InsightRouteTests(unittest.TestCase):
    def setUp(self):
        spec = importlib.util.spec_from_file_location("hermes_device_plugin_api", _HERE / "dashboard" / "plugin_api.py")
        plugin_api = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(plugin_api)
        app = FastAPI()
        app.include_router(plugin_api.router, prefix="/api/plugins/device")
        self.client = TestClient(app)
        self.addCleanup(self.client.close)
        p = mock.patch.object(plugin_api, "_insights", lambda: insights)
        p.start()
        self.addCleanup(p.stop)

    def test_errors_and_busy(self):
        with mock.patch.object(insights, "_db", side_effect=insights.Refused(503, "store_unavailable", "x")):
            r = self.client.get("/api/plugins/device/search", params={"q": "a"})
            self.assertEqual((r.status_code, r.json()["error"]), (503, "store_unavailable"))
        r = self.client.get("/api/plugins/device/search", params={"q": ""})
        self.assertEqual((r.status_code, r.json()["error"]), (400, "bad_query"))
        import threading
        busy = threading.BoundedSemaphore(1)
        busy.acquire()
        with mock.patch.object(insights, "READS", busy):
            r = self.client.get("/api/plugins/device/usage")
            self.assertEqual((r.status_code, r.json()["error"]), (429, "busy"))

    def test_rewound_route(self):
        home = tempfile.TemporaryDirectory()
        self.addCleanup(home.cleanup)
        seed = (StoreSeed if STORAGE_INTERFACE else LegacySeed)(Path(home.name))
        self.addCleanup(seed.close)
        with mock.patch.object(insights._sessionstore(), "handle", return_value=seed.db):
            r = self.client.get("/api/plugins/device/sessions/missing/rewound")
        self.assertEqual((r.status_code, r.json()["error"]), (404, "unknown_session"))
