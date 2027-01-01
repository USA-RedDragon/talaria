"""The Leftovers routes (docs/protocol.md section 9.4): what a chat's agents created and still exists, deleted or
kept by the user. Run inside the Hermes runtime with scripts/test-plugin.sh; needs Talaria Hermes patch 0201."""
from __future__ import annotations

import importlib.util
import os
import sys
import tempfile
import types
import unittest
from pathlib import Path
from unittest import mock

from fastapi import FastAPI
from starlette.testclient import TestClient

sys.path.insert(0, str(Path(__file__).resolve().parent))
from test_core import core  # noqa: E402

_HERE = Path(__file__).resolve().parent.parent
_spec = importlib.util.spec_from_file_location("hermes_device_plugin_api_left", _HERE / "dashboard" / "plugin_api.py")
plugin_api = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(plugin_api)

try:
    from tools import created_paths as cp
except ImportError:
    cp = None


def _agent(subagent_id=None, goal="", chat="chat-1"):
    return types.SimpleNamespace(session_id=chat, _inherited_conversation_id=chat, _subagent_id=subagent_id,
                                 _parent_subagent_id=None, _delegate_goal=goal)


@unittest.skipIf(cp is None, "Hermes without patch 0201")
class LeftoversTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory(dir=os.environ.get("TMPDIR"))
        self.addCleanup(self.tmp.cleanup)
        root = Path(self.tmp.name)
        self.work = root / "home" / ".cache"
        self.work.mkdir(parents=True)
        env = mock.patch.dict(os.environ, {"HERMES_HOME": str(root / "hermes")})
        env.start()
        self.addCleanup(env.stop)
        self.leftovers = core._load_sibling("hermes_device_leftovers", "leftovers.py")
        self.leftovers.wait_refreshed(10)
        self.leftovers._REFRESHED.clear()
        self.addCleanup(self.leftovers.wait_refreshed, 10)
        on_pod = mock.patch.object(core, "upload_resolution",
                                   side_effect=core.BindError(409, "runs_on_pod", "runs on the server"))
        on_pod.start()
        self.addCleanup(on_pod.stop)
        nodb = mock.patch.object(self.leftovers, "_db", lambda: None)
        nodb.start()
        self.addCleanup(nodb.stop)
        app = FastAPI()
        app.include_router(plugin_api.router, prefix="/api/plugins/device")
        self.client = TestClient(app)

    def make(self, name, size, who=None, goal="", chat="chat-1"):
        p = self.work / name
        p.mkdir()
        (p / "f").write_bytes(b"x" * size)
        cp.record(_agent(who, goal, chat), [{"path": str(p), "dir": True, "size": size}], "terminal", f"mkdir {p}")
        return str(p)

    def test_rollup_does_not_scan_every_sibling_for_every_path(self):
        entries = [{'path': f'/cache/{i}'} for i in range(100)]
        data = {'entries': entries + [{'path': '/cache/5/file'}, {'path': '/cache', 'exists': False}]}
        store = types.SimpleNamespace(uncovered_entries=mock.Mock(return_value=entries))
        self.assertEqual(self.leftovers._live(store, data), entries)
        store.uncovered_entries.assert_called_once_with(data['entries'][:-1])
        legacy = types.SimpleNamespace(_covered=cp._covered)
        self.assertEqual(self.leftovers._live(legacy, data), entries)

    def test_refresh_can_read_generation_without_materializing_history(self):
        store = types.SimpleNamespace(listing_generation=lambda chat: (chat, 3), _ledger=mock.Mock())
        self.assertEqual(self.leftovers._generation(store, "chat-1"), ("chat-1", 3))
        store._ledger.assert_not_called()
        del store.listing_generation
        store._ledger.return_value.stamp = ("chat-1", 4)
        self.assertEqual(self.leftovers._generation(store, "chat-1"), ("chat-1", 4))

    def test_listing_prefers_visible_rows_without_loading_the_ledger(self):
        path = self.make("small", 10)
        original = cp.load("chat-1")
        with mock.patch.object(cp, "load_listing", return_value=original, create=True) as listing, \
                mock.patch.object(cp, "load", side_effect=AssertionError("cloned ledger")):
            result = self.leftovers.list_items("chat-1", refresh=False)
        listing.assert_called_once_with("chat-1")
        self.assertEqual(result["items"][0]["path"], path)

    def test_only_returned_rows_are_rendered_but_all_live_chats_refresh(self):
        left = self.leftovers
        rows = {
            "first": [{"path": "/tie", "size": "2"}, {"path": "/tie", "size": 2}],
            "second": [{"path": "/tie", "size": 2}, {"path": "/z", "size": 10}, {"path": "/a", "size": 2}],
            "small": [{"path": "/b", "size": None}],
            "empty": [],
        }
        store = types.SimpleNamespace(chats=lambda: list(rows), load_listing=lambda chat: {"entries": rows[chat]})
        with (mock.patch.object(left, "_store", return_value=store),
              mock.patch.object(left, "MAX_ITEMS", 3),
              mock.patch.object(left, "_schedule_refresh") as refresh,
              mock.patch.object(left, "_Machine", wraps=left._Machine) as machine,
              mock.patch.object(left, "_item", wraps=left._item) as render):
            result = left.list_items()
        self.assertEqual([(it["chat"], it["path"]) for it in result["items"]],
                         [("second", "/z"), ("second", "/a"), ("first", "/tie")])
        self.assertEqual(result["total_size"], 14)
        refresh.assert_called_once_with(store, ["first", "second", "small"])
        self.assertEqual(render.call_count, 3)
        self.assertCountEqual(machine.call_args_list, [mock.call("first"), mock.call("second")])

    def test_list_is_biggest_first_with_task_names(self):
        small = self.make("small", 10)
        big = self.make("big", 50000, "sa-0-abc", "Build file tracking for the hub")
        gone = self.make("gone", 5)
        (Path(gone) / "f").unlink()
        Path(gone).rmdir()
        self.client.get("/api/plugins/device/leftovers")
        self.assertTrue(self.leftovers.wait_refreshed(10))
        got = self.client.get("/api/plugins/device/leftovers").json()
        self.assertEqual([it["path"] for it in got["items"]], [big, small])
        self.assertEqual(got["items"][0]["by_name"], "Build file tracking for the hub")
        self.assertEqual(got["items"][1]["by_name"], "")
        self.assertEqual(got["items"][0]["machine"], "the Hermes server")
        self.assertEqual(got["total_size"], sum(it["size"] for it in got["items"]))
        self.assertEqual(self.client.get("/api/plugins/device/leftovers?session=chat-1").json()["items"][0]["chat"],
                         "chat-1")

    def test_list_answers_from_the_record_while_sizes_refresh_in_the_background(self):
        """A size check (du on the chat's machine) never runs on the request: 220 GB of build trees took minutes
        and every hub poll timed out. The list answers from the record; one background worker refreshes sizes."""
        import threading
        import time
        paths = [self.make(f"d{i}", 100, chat=f"chat-{i}") for i in range(5)]
        started, release, calls, active, peak = threading.Event(), threading.Event(), [], [0], [0]
        real_stat = self.leftovers._stat

        def slow_stat(machine, wanted):
            calls.append(list(wanted))
            active[0] += 1
            peak[0] = max(peak[0], active[0])
            started.set()
            release.wait(10)
            active[0] -= 1
            return real_stat(machine, wanted)

        with mock.patch.object(self.leftovers, "_stat", slow_stat):
            for p in paths:
                (Path(p) / "f").write_bytes(b"x" * 5000)
            t0 = time.monotonic()
            first = self.client.get("/api/plugins/device/leftovers").json()
            second = self.client.get("/api/plugins/device/leftovers").json()
            elapsed = time.monotonic() - t0
            self.assertLess(elapsed, 0.3, "the list waited for a size check")
            self.assertEqual(sorted(it["path"] for it in first["items"]), sorted(paths))
            self.assertEqual({it["size"] for it in second["items"]}, {100}, "sizes come from the record")
            self.assertTrue(started.wait(5), "no background refresh started")
            release.set()
            self.assertTrue(self.leftovers.wait_refreshed(10))
        self.assertEqual(peak[0], 1, "refreshes ran concurrently")
        self.assertEqual(len(calls), 5, "each chat refreshed once")
        got = self.client.get("/api/plugins/device/leftovers").json()
        self.assertTrue(all(it["size"] >= 5000 for it in got["items"]), "the refresh did not land")

    def test_incomplete_stat_output_does_not_retire_live_paths(self):
        first = self.make("first", 10)
        second = self.make("second", 20)
        data = cp.load("chat-1")
        for output in ("", f"d\t10\t{first}\n", f"d\t10\t{first}\nd\tbad\t{second}\n"):
            with self.subTest(output=output), mock.patch.object(self.leftovers._Machine, "run", return_value=(0, output)):
                cp._save("chat-1", data)
                self.leftovers._REFRESHED.clear()
                self.leftovers._refresh(cp, "chat-1", data["entries"])
                self.assertEqual(cp.load("chat-1")["entries"], data["entries"])

    def test_failed_size_keeps_last_measurement_but_checks_other_paths(self):
        first = self.make("first", 10)
        second = self.make("second", 20)
        entries = cp.load("chat-1")["entries"]
        # A directory's du times out, but the device can confirm another path is gone.
        with mock.patch.object(self.leftovers._Machine, "run", return_value=(0, f"u\t0\t{first}\nm\t0\t{second}\n")):
            self.leftovers._refresh(cp, "chat-1", entries)
        fresh = cp.load("chat-1")["entries"]
        self.assertEqual(fresh[0], entries[0])
        self.assertFalse(fresh[1]["exists"])

    def test_refresh_writes_only_rows_whose_size_or_existence_changed(self):
        paths = [self.make(f"r{i}", 10) for i in range(4)]
        data = cp.load("chat-1")
        cp._save("chat-1", {**data, "entries": [{**e, "size": 4096} for e in data["entries"]]})

        def probe(changed):
            rows = [f"m\t0\t{p}" if p == changed.get("gone") else f"d\t{changed.get(p, 4096) // 1024}\t{p}"
                    for p in paths]
            return (0, "\n".join(rows) + "\n")

        before = {e["path"]: dict(e) for e in cp.load("chat-1")["entries"]}
        rewrites, rows = [], []
        real_write, real_commit = cp._write_base, cp._commit

        def write_base(*a, **kw):
            rewrites.append(a[0])
            return real_write(*a, **kw)

        def commit(key, edit, fd):
            rows.extend(edit.rows)
            return real_commit(key, edit, fd)

        with mock.patch.object(cp, "_write_base", side_effect=write_base), \
                mock.patch.object(cp, "_save", side_effect=AssertionError("full ledger rewrite")), \
                mock.patch.object(cp, "_commit", side_effect=commit):
            with mock.patch.object(self.leftovers._Machine, "run", return_value=probe({})):
                self.leftovers._REFRESHED.clear()
                self.leftovers._refresh(cp, "chat-1", cp.load("chat-1")["entries"])
            self.assertEqual((rewrites, rows), ([], []))
            self.assertEqual({e["path"]: e for e in cp.load("chat-1")["entries"]}, before)
            with mock.patch.object(self.leftovers._Machine, "run",
                                   return_value=probe({paths[1]: 8192, "gone": paths[2]})):
                self.leftovers._REFRESHED.clear()
                self.leftovers._refresh(cp, "chat-1", cp.load("chat-1")["entries"])
        self.assertEqual((rewrites, sorted(rows)), ([], sorted([paths[1], paths[2]])))
        after = {e["path"]: e for e in cp.load("chat-1")["entries"]}
        self.assertEqual(after[paths[1]]["size"], 8192)
        self.assertFalse(after[paths[2]]["exists"])
        self.assertEqual(after[paths[0]], before[paths[0]])
        self.assertEqual(after[paths[3]], before[paths[3]])

    def _many(self, n, chat="chat-1"):
        """``n`` recorded dirs of 4 KiB each, written as one record (no files: the probe is faked)."""
        rows = [{"path": str(self.work / f"m{i:05d}"), "dir": True, "size": 4096, "exists": True, "by": chat,
                 "time": 1.0e9 + i, "tool": "terminal", "command": "mkdir", "source": "command", "checked": 1.0e9} for i in range(n)]
        cp._save(chat, {"chat": chat, "entries": rows, "tree": {}, "names": {}})
        return [r["path"] for r in rows]

    def _probe(self, disk):
        """A fake machine whose stat sees ``disk`` (path -> KiB, None for gone); every call's paths are kept."""
        calls = []

        def run(machine, script, args, timeout):
            calls.append(list(args))
            return 0, "".join(f"m\t0\t{p}\n" if disk.get(p, 4) is None else f"d\t{disk.get(p, 4)}\t{p}\n"
                              for p in args)
        return calls, mock.patch.object(self.leftovers._Machine, "run", run)

    def _clock(self, start=1.0e9):
        now = [start]
        fake = types.SimpleNamespace(time=lambda: now[0], monotonic=__import__("time").monotonic,
                                     sleep=__import__("time").sleep)
        return now, mock.patch.object(self.leftovers, "time", fake)

    def _refresh_now(self, chat="chat-1"):
        self.leftovers._schedule_refresh(cp, [chat])
        self.assertTrue(self.leftovers.wait_refreshed(10))

    def test_refresh_selects_only_changed_paths_in_ledger_order(self):
        paths = self._many(1000)
        wanted = {paths[750], paths[3]}
        found = {paths[750]: {"size": 8192, "dir": True}}
        cp.load_listing("chat-1")
        apply = self.leftovers._apply_found
        with mock.patch.object(self.leftovers, "_apply_found", wraps=apply) as applied:
            written = self.leftovers._write_found(cp, "chat-1", wanted, found, 2e9)
        self.assertEqual(list(written), [paths[3], paths[750]])
        self.assertIsNone(written[paths[3]])
        self.assertEqual(written[paths[750]][1], 8192)
        self.assertEqual(len(applied.call_args.args[0]), 2)
        result = self.leftovers.list_items("chat-1", refresh=False)
        self.assertEqual(len(result["items"]), 999)
        self.assertEqual(result["items"][0]["path"], paths[750])

    def test_refresh_stats_only_new_or_edited_rows_and_a_bounded_sweep(self):
        """Production stat every tracked path on every refresh (1.97 s of gateway CPU on 20k rows). A refresh now
        stats the rows the ledger added or edited since the last one plus a bounded slice of a rolling sweep, and
        does nothing at all when the ledger is unchanged and no sweep is due."""
        paths = self._many(1200)
        calls, probe = self._probe({})
        now, clock = self._clock()
        with probe, clock:
            seen = set()
            for _ in range(3):
                n = len(calls)
                self._refresh_now()
                self.assertEqual(len(calls), n + 1)
                self.assertLessEqual(len(calls[-1]), 500, "a refresh stat every tracked path")
                seen.update(calls[-1])
                now[0] += 61
            self.assertEqual(seen, set(paths), "the sweep did not reach every row")
            with mock.patch.object(cp, "load", wraps=cp.load) as load:
                self._refresh_now()
            self.assertEqual(len(calls), 3, "an unchanged ledger was stat again before its sweep was due")
            self.assertEqual(load.call_count, 0, "an unchanged ledger was loaded")
            now[0] += 61
            made = self.make("new", 10)
            with cp._editing("chat-1") as edit:
                edit.row(next(e for e in cp._all_entries(edit.data) if e["path"] == paths[7]))["size"] = 1
            self._refresh_now()
            self.assertEqual(sorted(calls[-1]), sorted([made, paths[7]]))
            now[0] += 61
            self._refresh_now()
            self.assertEqual(len(calls), 4, "rows the refresh itself wrote were stat again")
            now[0] += 601
            self._refresh_now()
            self.assertEqual(len(calls), 5, "the next sweep never started")
            self.assertLessEqual(len(calls[-1]), 500)

    def test_rolling_sweep_lists_what_a_full_refresh_lists(self):
        paths = self._many(1200)
        disk = {paths[3]: 8, paths[600]: None, paths[1199]: 12, paths[1000]: None}
        original = cp.load("chat-1")
        _calls, probe = self._probe(disk)
        now, clock = self._clock()
        with probe, clock:
            for _ in range(3):
                self._refresh_now()
                now[0] += 61
            swept = self.leftovers.list_items(refresh=False)
            cp._save("chat-1", original)
            self.leftovers._REFRESHED.clear()
            with mock.patch.object(self.leftovers, "SWEEP_BATCH", 10 ** 6, create=True):
                self._refresh_now()
            full = self.leftovers.list_items(refresh=False)
        self.assertEqual(swept, full)
        self.assertEqual(len(full["items"]), 1198)

    def test_a_refresh_requested_while_that_chat_refreshes_is_merged_into_it(self):
        import threading
        self.make("one", 10)
        started, release, calls = threading.Event(), threading.Event(), []
        real = self.leftovers._refresh

        def slow(store, chat, *a, **kw):
            calls.append(chat)
            started.set()
            release.wait(10)
            return real(store, chat, *a, **kw)

        with mock.patch.object(self.leftovers, "_refresh", slow):
            self.leftovers._schedule_refresh(cp, ["chat-1"])
            self.assertTrue(started.wait(5))
            self.leftovers._schedule_refresh(cp, ["chat-1"])
            self.leftovers._schedule_refresh(cp, ["chat-1"])
            release.set()
            self.assertTrue(self.leftovers.wait_refreshed(10))
        self.assertEqual(calls, ["chat-1"])

    def test_list_reads_every_chats_title_in_one_batched_read(self):
        paths = {f"chat-{i}": self.make(f"t{i}", 10 * (i + 1), chat=f"chat-{i}") for i in range(3)}
        calls = []

        class Reads:
            def compression_tip(self, sid):
                return {"chat-1": "chat-1-tip"}.get(sid, sid)

            def get_session(self, sid):
                calls.append(("get_session", sid))
                return {"title": f"T {sid}"}

            def titles(self, sids):
                calls.append(("titles", sorted(sids)))
                return {s: f"T {s}" for s in sids if s != "chat-2"}

        with mock.patch.object(self.leftovers, "_db", lambda: Reads()):
            items = self.leftovers.list_items(refresh=False)["items"]
        self.assertEqual(calls, [("titles", ["chat-0", "chat-1", "chat-1-tip", "chat-2"])])
        self.assertEqual([(it["chat"], it["session_id"], it["chat_title"], it["path"]) for it in items], [
            ("chat-2", "chat-2", "", paths["chat-2"]), ("chat-1", "chat-1-tip", "T chat-1-tip", paths["chat-1"]),
            ("chat-0", "chat-0", "T chat-0", paths["chat-0"])])

    def test_a_chats_page_lists_only_its_own_chats_paths(self):
        """The hub's page for one chat never shows another chat's paths; the user's page of all chats shows both."""
        mine = self.make("mine", 10)
        theirs = self.make("theirs", 20, chat="chat-2")
        one = self.client.get("/api/plugins/device/leftovers?session=chat-1").json()["items"]
        two = self.client.get("/api/plugins/device/leftovers?session=chat-2").json()["items"]
        self.assertEqual([(it["chat"], it["path"]) for it in one], [("chat-1", mine)])
        self.assertEqual([(it["chat"], it["path"]) for it in two], [("chat-2", theirs)])
        every = self.client.get("/api/plugins/device/leftovers").json()["items"]
        self.assertEqual({it["path"] for it in every}, {mine, theirs})
        r = self.client.post("/api/plugins/device/leftovers/delete", json={"chat": "chat-1", "path": theirs})
        self.assertNotEqual(r.status_code, 200)
        self.assertTrue(Path(theirs).exists())

    def test_files_inside_a_recorded_dir_are_rolled_up(self):
        top = self.make("upload", 10)
        data = cp.load("chat-1")
        data["entries"].append({"path": top + "/f", "by": "chat-1", "exists": True, "size": 10})
        cp._save("chat-1", data)
        self.assertEqual([it["path"] for it in self.client.get("/api/plugins/device/leftovers").json()["items"]], [top])

    def test_delete_only_a_recorded_path(self):
        made = self.make("scratch", 10)
        r = self.client.post("/api/plugins/device/leftovers/delete", json={"chat": "chat-1", "path": str(self.work)})
        self.assertEqual((r.status_code, r.json()["error"]), (404, "unknown_path"))
        self.assertTrue(self.work.is_dir())
        r = self.client.post("/api/plugins/device/leftovers/delete", json={"chat": "chat-1", "path": made})
        self.assertEqual((r.status_code, r.json()), (200, {"deleted": True}))
        self.assertFalse(Path(made).exists())
        self.assertEqual(self.client.get("/api/plugins/device/leftovers").json()["items"], [])
        r = self.client.post("/api/plugins/device/leftovers/delete", json={"chat": "chat-1", "path": made})
        self.assertEqual((r.status_code, r.json()), (200, {"deleted": True}))
        r = self.client.post("/api/plugins/device/leftovers/delete", json={"chat": "chat-1", "path": "/never/recorded"})
        self.assertEqual(r.status_code, 404)

    def test_delete_of_a_path_the_agent_removed_itself_is_a_noop_success(self):
        import shutil
        made = self.make("selfrm", 10)
        shutil.rmtree(made)
        cp.refresh(_agent(), lambda script: (0, "DONE\n"), [e for e in cp.load("chat-1")["entries"] if e["path"] == made])
        r = self.client.post("/api/plugins/device/leftovers/delete", json={"chat": "chat-1", "path": made})
        self.assertEqual((r.status_code, r.json()), (200, {"deleted": True}))
        self.assertEqual(self.client.get("/api/plugins/device/leftovers").json()["items"], [])

    def test_tidy_asks_for_a_review_turn_of_an_injected_kind(self):
        r = self.client.post("/api/plugins/device/leftovers/tidy", json={"chat": "chat-1"})
        self.assertEqual((r.status_code, r.json()["error"]), (404, "nothing_to_review"))
        made = self.make("review", 10, "sa-0-abc", "Write the report")
        cp.decide(_agent("sa-0-abc", "Write the report"), [made], "keep", "the report")
        r = self.client.post("/api/plugins/device/leftovers/tidy", json={"chat": "chat-1"})
        self.assertEqual(r.status_code, 200)
        body = r.json()
        self.assertEqual((body["chat"], body["kind"]), ("chat-1", "leftovers_review"))
        self.assertIn(made, body["text"])
        self.assertIn("Write the report", body["text"])
        self.assertTrue(Path(made).exists())
        self.assertEqual(self.client.post("/api/plugins/device/leftovers/tidy", json={}).status_code, 400)

    def test_keep_marks_the_user_choice(self):
        made = self.make("kept", 10)
        r = self.client.post("/api/plugins/device/leftovers/keep", json={"chat": "chat-1", "paths": [made, "/nope"]})
        self.assertEqual(r.json(), {"kept": [made]})
        item = self.client.get("/api/plugins/device/leftovers").json()["items"][0]
        self.assertEqual(item["user"], "keep")
        self.assertEqual(self.client.post("/api/plugins/device/leftovers/keep", json={"chat": "chat-1"}).status_code,
                         400)

    def test_the_agents_keep_and_hand_over_are_told_apart(self):
        kept, handed = self.make("kept", 20), self.make("handed", 10)
        cp.decide(_agent(), [kept], "keep", "the user asked for this build")
        cp.decide(_agent(), [handed], "hand_over", "a cache the user may want")
        got = {it["path"]: it for it in self.client.get("/api/plugins/device/leftovers").json()["items"]}
        self.assertEqual(got[kept]["decision"], {"action": "keep", "reason": "the user asked for this build"})
        self.assertEqual(got[handed]["decision"], {"action": "hand_over", "reason": "a cache the user may want"})
        self.assertIsNone(got[kept]["user"])

    def test_device_delete_refuses_the_chats_folder_and_offline(self):
        made = self.make("on-device", 10)
        res = types.SimpleNamespace(binding=types.SimpleNamespace(device_id="d_1", dir=made + "/sub"))
        calls = []
        with mock.patch.object(core, "upload_resolution", return_value=res), \
                mock.patch.object(core.hub(), "device", return_value=None):
            r = self.client.post("/api/plugins/device/leftovers/delete", json={"chat": "chat-1", "path": made})
            self.assertEqual((r.status_code, r.json()["error"]), (409, "device_offline"))
        conn = types.SimpleNamespace(name="pc", within_roots=lambda p: True)
        with mock.patch.object(core, "upload_resolution", return_value=res), \
                mock.patch.object(core.hub(), "device", return_value=conn), \
                mock.patch.object(core, "device_write_denial", return_value=None), \
                mock.patch.object(core, "run_script", side_effect=lambda *a, **k: calls.append(a) or (0, "", "")):
            r = self.client.post("/api/plugins/device/leftovers/delete", json={"chat": "chat-1", "path": made})
            self.assertEqual((r.status_code, r.json()["error"]), (422, "delete_refused"))
            res.binding.dir = "/elsewhere"
            r = self.client.post("/api/plugins/device/leftovers/delete", json={"chat": "chat-1", "path": made})
            self.assertEqual(r.status_code, 200)
        self.assertEqual([c[0] for c in calls], ["d_1"])
        self.assertEqual(calls[0][2], [made])


if __name__ == "__main__":
    unittest.main()
