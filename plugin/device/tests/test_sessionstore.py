"""The plugin's session store reads (sessionstore.py) against a real Hermes store in a throwaway home, through the
handle Hermes's goals module hands out: a storage-interface handle on a Hermes that has one (``persistence_assembly``),
a SessionDB on one that does not. Run inside the Hermes runtime with scripts/test-plugin.sh."""
from __future__ import annotations

import os
import sys
import tempfile
import unittest
from pathlib import Path
from unittest import mock

sys.path.insert(0, str(Path(__file__).resolve().parent))
from test_core import core  # noqa: E402
from test_insights import STORAGE_INTERFACE, LegacySeed, StoreSeed  # noqa: E402

sessionstore = core._load_sibling("hermes_device_sessionstore", "sessionstore.py")
files = core._load_sibling("hermes_device_files", "files.py")
leftovers = core._load_sibling("hermes_device_leftovers", "leftovers.py")


class SessionStoreTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory(dir=os.environ.get("TMPDIR"))
        self.addCleanup(self.tmp.cleanup)
        self.seed = (StoreSeed if STORAGE_INTERFACE else LegacySeed)(Path(self.tmp.name))
        self.addCleanup(self.seed.close)
        from hermes_cli import goals
        p = mock.patch.object(goals, "_get_session_db", lambda: self.seed.db)
        p.start()
        self.addCleanup(p.stop)
        # root (compressed) -> tip; a subagent under the tip; a branch of the root
        self.seed.chat("root", "Chat")
        self.seed.append("root", "user", "first question")
        self.seed.append("root", "assistant", "first answer")
        self.seed.end("root", "compression")
        self.seed.chat("tip", "Chat 2", parent_session_id="root")
        self.seed.append("tip", "user", "second question")
        self.seed.chat("sub", "", source="subagent", parent_session_id="tip")
        self.seed.append("sub", "user", "the parent's goal")

    def test_the_goals_handle_is_read_with_the_matching_reads(self):
        reads = sessionstore.reads()
        self.assertIsInstance(reads, sessionstore.StoreReads if STORAGE_INTERFACE else sessionstore.LegacyReads)
        self.assertIs(reads.db if not STORAGE_INTERFACE else reads.store, self.seed.db)

    def test_session_lineage_and_messages(self):
        reads = sessionstore.reads()
        self.assertEqual(reads.get_session("tip")["parent_session_id"], "root")
        self.assertIsNone(reads.get_session("missing"))
        self.assertEqual(reads.compression_tip("root"), "tip")
        self.assertEqual(reads.compression_tip("missing"), "missing")
        self.assertEqual(reads.compression_lineage("tip"), ["root", "tip"])
        rows = reads.latest_messages("root", 1)
        self.assertEqual([(r["role"], r["content"]) for r in rows], [("assistant", "first answer")])

    @unittest.skipUnless(STORAGE_INTERFACE, "this Hermes has no storage interface")
    def test_every_row_read_is_paged(self):
        call = {"id": "c", "type": "function", "function": {"name": "write_file", "arguments": "{\"path\": \"/a\"}"}}
        ids = [self.seed.append("tip", "assistant", "", tool_calls=[call]) for _ in range(5)]
        with mock.patch.object(sessionstore.StoreReads, "PAGE", 2):
            calls = sessionstore.reads().written_calls("tip")
        self.assertEqual([c[0] for c in calls], ids)
        self.assertTrue(all(isinstance(c[2], list) for c in calls))

    def test_parent_lookup(self):
        self.assertEqual(core.db_parent_lookup("tip"), (True, "root"))
        self.assertEqual(core.db_parent_lookup("root"), (True, None))
        self.assertEqual(core.db_parent_lookup("missing"), (False, None))

    def test_parent_lookup_without_a_store(self):
        from hermes_cli import goals
        with mock.patch.object(goals, "_get_session_db", lambda: None), self.assertRaises(core.LineageError):
            core.db_parent_lookup("tip")

    def test_stored_user_messages_skip_subagents(self):
        out = files._db_messages("sub")
        self.assertEqual(sorted(r["content"] for r in out), ["first question", "second question"])
        self.assertTrue(all(r["role"] == "user" for r in out))

    def test_leftovers_chat_facts(self):
        self.assertEqual(leftovers._chat_facts(leftovers._db(), "root"), ("tip", "Chat 2"))
        self.assertEqual(leftovers._chat_facts(None, "root"), ("root", ""))
        self.assertEqual(leftovers._session_chat(leftovers._db(), "tip"), "root")
        self.assertEqual(leftovers._session_chat(leftovers._db(), "sub"), "sub")
        self.assertEqual(leftovers._session_chat(None, "tip"), "tip")

    def test_titles_of_many_sessions_in_one_read(self):
        reads = sessionstore.reads()
        with mock.patch.object(type(reads), "get_session", side_effect=AssertionError("full session read")):
            self.assertEqual(reads.titles(["root", "tip", "sub", "missing"]), {"root": "Chat", "tip": "Chat 2"})
            self.assertEqual(reads.titles([]), {})
            self.assertEqual(leftovers._chats_facts(reads, ["root", "sub"]),
                             {"root": ("tip", "Chat 2"), "sub": ("sub", "")})


if __name__ == "__main__":
    unittest.main()
