"""The device-browser tools against a real device client and a real, throwaway, headless Firefox.

internal/browser/firefoxtest starts Firefox, the broker and the device client, and runs this
module with HERMES_BROWSER_E2E_SOCKET set: a Unix socket that carries the exec leg as JSON lines,
the device's hello first. Skipped otherwise."""
from __future__ import annotations

import asyncio
import json
import os
import socket
import sys
import tempfile
import threading
import time
import unittest
from pathlib import Path
from unittest import mock

sys.path.insert(0, str(Path(__file__).resolve().parent))
from test_core import Store, core  # noqa: E402

browser = core._load_sibling("hermes_device_browser", "browser.py")
SOCK = os.environ.get("HERMES_BROWSER_E2E_SOCKET", "")
FORM = os.environ.get("HERMES_BROWSER_E2E_FORM_URL", "")
ROOT = os.environ.get("HERMES_BROWSER_E2E_ROOT", "")
PAGES = os.environ.get("HERMES_BROWSER_E2E_PAGES_URL", "")
LEAK = os.environ.get("HERMES_BROWSER_E2E_LEAK_URL", "")
SITE = os.environ.get("HERMES_BROWSER_E2E_SITE_URL", "")


@unittest.skipUnless(SOCK, "run by internal/browser/firefoxtest with HERMES_BROWSER_E2E=1")
class PluginEndToEnd(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory(dir=os.environ.get("TMPDIR"))
        self.addCleanup(self.tmp.cleanup)
        store = Store()
        store.rows["e2e"] = None
        self.hub = core.Hub(Path(self.tmp.name) / "bindings.json", parent_lookup=store.lookup)
        self.cfg = {"backend_id": "alice", "placeholder": self.tmp.name}
        for p in (mock.patch.object(core, "hub", lambda: self.hub), mock.patch.object(core, "settings", lambda: self.cfg),
                  mock.patch.object(core, "current_session_id", lambda: "e2e"),
                  mock.patch.object(core, "session_cwd", lambda: "")):
            p.start()
            self.addCleanup(p.stop)
        self.sock = socket.socket(socket.AF_UNIX)
        self.sock.connect(SOCK)
        self.addCleanup(self.sock.close)
        # makefile() below holds the descriptor open after sock.close(), and the read thread
        # blocks on it, so close() alone never ends the connection. Without a shutdown the Go
        # relay never saw this test end, the device kept its exec leg, and the next test's
        # connection waited forever for a hello on a leg that never came back.
        self.addCleanup(self.shutdown_socket)
        self.reader = self.sock.makefile("rb")
        hello = json.loads(self.reader.readline())
        self.loop = asyncio.new_event_loop()
        threading.Thread(target=self.loop.run_forever, daemon=True).start()
        self.addCleanup(lambda: self.loop.call_soon_threadsafe(self.loop.stop))
        self.wlock = threading.Lock()

        async def send_text(text: str) -> None:
            with self.wlock:
                self.sock.sendall(text.encode() + b"\n")

        self.conn = core.DeviceConn(device_id="d_e2e", name="desktop", send_text=send_text, loop=self.loop,
                                    roots=hello["roots"], tmp_dir=hello["tmp_dir"], home=hello["home"], version=3,
                                    capabilities=frozenset({core.CAPABILITY_BROWSER}))
        self.hub.attach(self.conn)
        threading.Thread(target=self.read, daemon=True).start()
        self.registry = self.register()

    def shutdown_socket(self):
        try:
            self.sock.shutdown(socket.SHUT_RDWR)
        except OSError:
            pass

    def read(self):
        for line in self.reader:
            msg = json.loads(line)
            if msg.get("type") == core.TYPE_PING:
                with self.wlock:
                    self.sock.sendall(json.dumps({"type": core.TYPE_PONG, "seq": msg["seq"]}).encode() + b"\n")
            else:
                self.hub.on_message(self.conn, msg)

    def register(self):
        from tools.registry import ToolRegistry
        reg = ToolRegistry()

        class Ctx:
            def register_tool(self, name, toolset, schema, handler, check_fn=None, description="", emoji=""):
                reg.register(name=name, toolset=toolset, schema=schema, handler=handler, check_fn=check_fn,
                             description=description, emoji=emoji)

            def register_hook(self, *_):
                pass

        browser.register(Ctx(), core)
        return reg

    def tool(self, name: str, expect: object = "", **args):
        """pre_tool_call then the handler; an approve counts as the user's yes. expect is the
        rule_key the call must ask for, None for no ask, "" to not check."""
        decision = browser.pre_tool_call(tool_name=name, args=args, session_id="e2e")
        if expect != "":
            self.assertEqual(decision["rule_key"] if decision else None, expect, f"{name} {args}")
        out = self.registry.dispatch(name, args, task_id="t", session_id="e2e")
        out = out if isinstance(out, dict) else json.loads(out)
        print(f"{name} {json.dumps(args)} -> {json.dumps(out)[:300]}")
        return out

    def ref(self, snapshot: str, role: str) -> str:
        line = [ln for ln in snapshot.splitlines() if ln.strip().startswith(f"- {role}")][-1]
        return line.rsplit("[ref=", 1)[1].rstrip("]")

    @unittest.skipUnless(os.environ.get("HERMES_BROWSER_E2E_DOWNLOAD"), "run by TestFirefoxDownloadPrompt")
    def test_download_prompt(self):
        self.hub.bind("e2e", "d_e2e", ROOT)
        folder = Path(ROOT) / "Downloads"
        folder.mkdir()

        def saved(result, key="downloaded"):
            self.assertNotIn("pending_download", result)
            path = Path(result[key])
            self.assertEqual(path.parent, folder)
            self.assertEqual(path.name, result["name"])
            self.assertEqual(path.read_bytes(), b"download prompt body 456")
            self.assertEqual(path.stat().st_size, result["size"])

        tab = self.tool("browser_navigate", url=FORM + "/page")["tab_id"]
        snap = self.tool("browser_snapshot", tab_id=tab, mode="interactive")["snapshot"]
        link = self.ref(snap, "link")
        floor = os.environ.get("TALARIA_E2E_PLUGIN_FLOOR")
        if floor:
            self.assertEqual(core.PLUGIN_VERSION, floor)
            for ref in (link, self.ref(next(line for line in snap.splitlines() if "get blob" in line), "button")):
                result = self.tool("browser_click", tab_id=tab, ref=ref)
                self.assertNotIn("error", result)
                self.assertNotIn("downloaded", result)
            return  # the Go observer must see both Firefox dialogs, not just missing paths
        saved(self.tool("browser_click", tab_id=tab, ref=link))
        # The same page and refs must be usable immediately, without a reload.
        for label in ("get button", "get blob", "get http"):
            line = next(line for line in snap.splitlines() if label in line)
            saved(self.tool("browser_click", tab_id=tab, ref=self.ref(line, "button")))
        saved(self.tool("browser_navigate", tab_id=tab, url=FORM + "/file.txt"))
        saved(self.tool("browser_click", tab_id=tab, ref=link))
        saved(self.tool("browser_navigate", new_tab=True, url=FORM + "/file.txt"))
        saved(self.tool("browser_navigate", tab_id=tab, url=FORM + "/file.bin"))
        for src in ('URL.createObjectURL(new Blob(["download prompt body 456"], {type:"text/plain"}))', '"/file.txt"'):
            self.tool("browser_navigate", tab_id=tab, url=FORM + "/page")
            saved(self.tool("browser_eval", tab_id=tab, allow_writes=True, script=
                            f'const a=document.createElement("a"); a.href={src}; a.download="script.txt"; a.click();'))
        self.tool("browser_navigate", tab_id=tab, url=FORM + "/page")
        saved(self.tool("browser_download", tab_id=tab, url=FORM + "/file.txt"), "path")

    @unittest.skipUnless(os.environ.get("HERMES_BROWSER_E2E_NAV_REDIRECT"), "run by the Firefox redirect fixture")
    def test_private_redirect_approval(self):
        self.hub.bind("e2e", "d_e2e", ROOT)
        cards = []

        def accept(message, _detail, **kwargs):
            cards.append((kwargs["remember_key"], message))
            return "accept"

        with (mock.patch("tools.approval_prompt.request_elicitation_consent", accept),
              mock.patch.object(browser, "no_user", return_value=False),
              mock.patch.object(browser, "bypass", return_value=False)):
            page = self.tool("browser_navigate", "browser:visit:navapp.test", url=FORM + "/", new_tab=True)
        self.assertEqual([rule for rule, _ in cards], [
            "plugin_rule:browser:allow-private:navapp.test",
            "plugin_rule:browser:allow-private:navidp.test",
        ], page)
        for rule, message in cards:
            self.assertIn(rule.rsplit(":", 1)[-1], message)
            self.assertIn("Allow in this chat (or always)", message)
        self.assertEqual((page["url"], page["title"]), (FORM + "/dashboard", "Signed in"))

    @unittest.skipUnless(os.environ.get("HERMES_BROWSER_E2E_NAV_REDIRECT"), "run by the Firefox redirect fixture")
    def test_private_redirect_denied(self):
        self.hub.bind("e2e", "d_e2e", ROOT)
        cards = []

        def deny_idp(_message, _detail, **kwargs):
            rule = kwargs["remember_key"]
            cards.append(rule)
            return "accept" if rule == "plugin_rule:browser:allow-private:navapp.test" else "decline"

        with (mock.patch("tools.approval_prompt.request_elicitation_consent", deny_idp),
              mock.patch.object(browser, "no_user", return_value=False),
              mock.patch.object(browser, "bypass", return_value=False)):
            old_url = FORM + "/dashboard"
            page = self.tool("browser_navigate", "browser:visit:navapp.test", url=old_url, new_tab=True)
            self.assertEqual(page["url"], old_url)
            result = self.tool("browser_navigate", None, url=FORM + "/", tab_id=page["tab_id"])
        self.assertEqual(cards, [
            "plugin_rule:browser:allow-private:navapp.test",
            "plugin_rule:browser:allow-private:navidp.test",
        ])
        self.assertIn("user did not allow", result["error"])
        self.assertNotIn("url", result)
        self.assertEqual(self.tool("browser_snapshot", tab_id=page["tab_id"])["url"], old_url)

    @unittest.skipUnless(os.environ.get("HERMES_BROWSER_E2E_NAV_REDIRECT"), "run by the Firefox redirect fixture")
    def test_reused_tab_no_document_is_error(self):
        self.hub.bind("e2e", "d_e2e", ROOT)
        old_url = PAGES + "/dashboard"
        page = self.tool("browser_navigate", "browser:visit:127.0.0.1", url=old_url, new_tab=True)
        self.assertEqual(page["url"], old_url)
        result = self.tool("browser_navigate", None, tab_id=page["tab_id"], url=PAGES + "/no-content")
        self.assertIn("error", result)
        self.assertNotIn("url", result)
        self.assertEqual(self.tool("browser_snapshot", tab_id=page["tab_id"])["url"], old_url)

    def test_tools_drive_firefox(self):
        deadline = threading.Event()
        for _ in range(100):
            if self.conn.browser.get("connected"):
                break
            deadline.wait(0.1)
        self.assertTrue(self.conn.browser.get("connected"), "no connected browser_status from the device")
        self.hub.bind("e2e", "d_e2e", ROOT)

        status = self.tool("browser_status")
        self.assertTrue(status["available"])
        self.assertTrue(status["browser"].startswith("Firefox"))
        self.tab_cleanup()

        page = self.tool("browser_navigate", "browser:visit:example.com", url="https://example.com/")
        self.assertEqual(page["title"], "Example Domain")
        tab = page["tab_id"]
        snap = self.tool("browser_snapshot", tab_id=tab, full_text=True)
        self.assertIn('- link "Learn more"', snap["snapshot"])
        self.assertIn("documentation examples", snap["text"])

        with mock.patch.object(browser, "_native_vision", lambda: True):
            shot = self.tool("browser_vision", tab_id=tab, question="What is the heading?")
        self.assertTrue(shot["_multimodal"])
        self.assertTrue(shot["content"][1]["image_url"]["url"].startswith("data:image/jpeg;base64,"))

        link = self.ref(snap["snapshot"], "link")
        moved = self.tool("browser_click", "browser:visit:iana.org", tab_id=tab, ref=link)
        self.assertNotEqual(moved["url"], "https://example.com/")
        self.assertEqual(self.tool("browser_back", tab_id=tab)["url"], "https://example.com/")

        self.tool("browser_navigate", "browser:visit:127.0.0.1", tab_id=tab, url=FORM + "/")
        snap = self.tool("browser_snapshot", tab_id=tab, interactive_only=True)
        self.tool("browser_type", None, tab_id=tab, ref=self.ref(snap["snapshot"], "textbox"), text="from the plugin")
        button = self.ref(snap["snapshot"], "button")
        unapproved = json.loads(self.registry.dispatch("browser_click", {"tab_id": tab, "ref": button},
                                                       task_id="t", session_id="e2e"))
        # The plugin's own gate now stops a submit nobody approved before it reaches the extension
        # (code approval); the extension's refusal of the same call is checked by the Go leg.
        self.assertIn(unapproved["code"], ("approval", "refused"), "a submit the user did not approve must be refused")
        self.tool("browser_click", "browser:submit:127.0.0.1", tab_id=tab, ref=button)
        self.assertIn("got: from the plugin", self.tool("browser_snapshot", tab_id=tab, full_text=True)["text"])

        self.tool("browser_navigate", None, tab_id=tab, url=FORM + "/login")
        snap = self.tool("browser_snapshot", tab_id=tab, interactive_only=True)
        field = self.ref(snap["snapshot"], "textbox")
        with mock.patch.object(browser, "_confirm", return_value=False) as asked:
            self.assertEqual(self.tool("browser_type", None, tab_id=tab, ref=field, text="alice")["code"], "declined")
        self.assertEqual(asked.call_count, 1)
        with mock.patch.object(browser, "_confirm", return_value=True) as asked:
            self.assertNotIn("error", self.tool("browser_type", None, tab_id=tab, ref=field, text="alice"))
            self.assertNotIn("error", self.tool("browser_type", None, tab_id=tab, ref=field, text="bob"))
        self.assertEqual(asked.call_count, 2)
        self.assertIn("one-time-code, password", asked.call_args.args[0])

        self.frames_and_scripts(tab)
        self.assertIn("closed", self.tool("browser_tabs", action="close", tab_id=tab))

    def test_batch_drives_firefox(self):
        for _ in range(100):
            if self.conn.browser.get("connected"):
                break
            threading.Event().wait(0.1)
        self.assertTrue(self.conn.browser.get("connected"))
        self.hub.bind("e2e", "d_e2e", ROOT)
        page = self.tool("browser_navigate", "browser:visit:127.0.0.1", url=FORM + "/two")
        self.batch_flow(page["tab_id"])
        self.tool("browser_tabs", action="close", tab_id=page["tab_id"])

    @unittest.skipUnless(LEAK, "run by TestFirefoxSkillScriptPageLoads, which serves the case page")
    def test_skill_script_keeps_page_loading(self):
        """The SEV-1 tracker's case read in a scheduled run: no user, only "always" rules, and a
        read-only script by script_ref that waits for a feed the page loads after the script
        started (TestFirefoxSkillScriptPageLoads serves the page and counts the requests)."""
        for _ in range(100):
            if self.conn.browser.get("connected"):
                break
            threading.Event().wait(0.1)
        self.assertTrue(self.conn.browser.get("connected"))
        self.hub.bind("e2e", "d_e2e", ROOT)
        skill = Path(os.environ["HERMES_HOME"]) / "skills" / "e2e-case"
        (skill / "scripts").mkdir(parents=True, exist_ok=True)
        (skill / "SKILL.md").write_text("---\nname: e2e-case\ndescription: \"Use in the e2e test.\"\n---\n\n# e2e\n")
        (skill / "scripts" / "feed.js").write_text(
            "let feed = '';\n"
            "for (const t0 = Date.now(); Date.now() - t0 < 8000; ) {\n"
            "  feed = document.getElementById('feed').textContent;\n"
            "  if (feed) break;\n"
            "  await new Promise((r) => setTimeout(r, 200));\n"
            "}\n"
            "let leaked = true;\n"
            "try { await fetch(ARGS.leak + '/leak', {mode: 'no-cors'}); } catch (e) { leaked = false; }\n"
            "return { feed, leaked };\n")
        always = {"browser:visit:127.0.0.1", "browser:script:127.0.0.1"}
        with mock.patch.object(browser, "no_user", lambda: True), \
                mock.patch.object(browser, "approved", lambda k: k in always):
            tab = self.tool("browser_navigate", "browser:visit:127.0.0.1", url=PAGES + "/case")["tab_id"]
            out = self.tool("browser_eval", "browser:script:127.0.0.1", tab_id=tab, script_ref={"skill": "e2e-case", "file": "scripts/feed.js"},
                            args={"leak": LEAK})
            self.tool("browser_tabs", action="close", tab_id=tab)
        self.assertEqual(out.get("result"), {"feed": "AURA-OK FEED-FROM-STATIC", "leaked": False}, out)
        notes = " ".join(out.get("blocked_requests_note") or [])
        self.assertNotIn("127.0.0.1", notes, "the page's own host was blocked")
        self.assertNotIn("127.0.0.2", notes, "the page's static host was blocked")

    @unittest.skipUnless(os.environ.get("HERMES_BROWSER_E2E_HUNG"), "run by TestFirefoxHungScriptHeals, which serves the page")
    def test_hung_script_page_heals(self):
        """The case page of 2026-12-08: an inline read-only script that never returns is stopped
        before the tool's own limit, the result says so, and the page loads again without the
        script's limits, so its own POSTs go through (TestFirefoxHungScriptHeals serves it)."""
        for _ in range(100):
            if self.conn.browser.get("connected"):
                break
            threading.Event().wait(0.1)
        self.assertTrue(self.conn.browser.get("connected"))
        self.hub.bind("e2e", "d_e2e", ROOT)
        always = {"browser:visit:127.0.0.1", "browser:script:127.0.0.1"}
        with mock.patch.object(browser, "no_user", lambda: True), \
                mock.patch.object(browser, "approved", lambda k: k in always):
            tab = self.tool("browser_navigate", "browser:visit:127.0.0.1", url=PAGES + "/poll")["tab_id"]
            seen = self.tool("browser_snapshot", "", tab_id=tab, mode="text", wait_for="aura AURA-OK", wait_seconds=15)
            self.assertIn("aura AURA-OK", seen.get("text", ""), seen)
            start = time.monotonic()
            out = self.tool("browser_eval", "browser:script:127.0.0.1", tab_id=tab,
                            script="await new Promise(() => {}); return 1;")
            took = time.monotonic() - start
            self.assertLess(took, browser.EVAL_TIMEOUT_S - 5, out)
            self.assertIn("did not return within", json.dumps(out), out)
            threading.Event().wait(3)
            now = self.tool("browser_snapshot", "", tab_id=tab, mode="text", wait_for="aura AURA-OK", wait_seconds=15)
            self.tool("browser_tabs", action="close", tab_id=tab)
        self.assertNotIn("own host blocked", now.get("text", ""), now)
        self.assertIn("aura AURA-OK", now.get("text", ""), now)

    @unittest.skipUnless(SITE, "run by TestFirefoxWriteScriptSiblingHost, which serves the form and its backend")
    def test_write_script_reaches_sibling_host(self):
        """The FTC report of 2026-11-30 with a user present: an inline script with allow_writes clicks
        Continue and the page posts to its backend on a sibling host of the same site. A host of
        another site stays blocked and asks the user for that host; once allowed in this chat, the
        next script reaches it (TestFirefoxWriteScriptSiblingHost counts the requests)."""
        for _ in range(100):
            if self.conn.browser.get("connected"):
                break
            threading.Event().wait(0.1)
        self.assertTrue(self.conn.browser.get("connected"))
        self.hub.bind("e2e", "d_e2e", ROOT)
        site = browser.site_of(SITE)
        leak_host = browser.site_of(LEAK)
        granted = {f"browser:visit:{site}", f"browser:script:{site}", f"browser:script-write:{site}"}
        asked: list[str] = []

        def ask(tool_name, reason, *, rule_key="", **_kw):
            asked.append(rule_key)
            return {"approved": False}

        script = ("document.getElementById('continueBtn').click();\n"
                  "let status = '';\n"
                  "for (const t0 = Date.now(); Date.now() - t0 < 8000 && !status; ) {\n"
                  "  await new Promise((r) => setTimeout(r, 200));\n"
                  "  status = document.getElementById('status').textContent;\n"
                  "}\n"
                  "let reached = true;\n"
                  "try { await fetch(%s, {mode: 'no-cors'}); } catch (e) { reached = false; }\n"
                  "return { status, reached };\n")
        with mock.patch.object(browser, "no_user", lambda: False), \
                mock.patch.object(browser, "approved", lambda k: k in granted), \
                mock.patch("tools.approval.request_tool_approval", ask):
            tab = self.tool("browser_navigate", "", url=SITE + "/report")["tab_id"]
            out = self.tool("browser_eval", "", tab_id=tab, allow_writes=True,
                            script=script % json.dumps(LEAK + "/leak"))
            self.assertEqual(out.get("result"), {"status": "confirmation: RECEIVED", "reached": False}, out)
            notes = " ".join(out.get("blocked_requests_note") or [])
            self.assertNotIn("sitetaint", notes, "a host of the page's own site was blocked")
            self.assertIn(leak_host, notes)
            self.assertEqual(asked, [f"browser:lift-taint:{leak_host}"], "the block must ask for that host")
            granted.add(f"browser:lift-taint:{leak_host}")
            out = self.tool("browser_eval", "", tab_id=tab, allow_writes=True,
                            script=script.replace("document.getElementById('continueBtn').click();\n", "")
                            % json.dumps(LEAK + "/allowed"))
            self.tool("browser_tabs", action="close", tab_id=tab)
        self.assertTrue((out.get("result") or {}).get("reached"), out)
        self.assertEqual(len(asked), 1, "a host the user allowed in this chat must not ask again")

    def batch_flow(self, tab: int):
        """One browser_batch fills a two-field form, picks an option and presses Enter: one call,
        one approval for the submit, one page read."""
        self.tool("browser_navigate", None, tab_id=tab, url=FORM + "/two")
        snap = self.tool("browser_snapshot", tab_id=tab, interactive_only=True)["snapshot"]
        first, last = self.ref(snap, 'textbox "First name"'), self.ref(snap, 'textbox "Last name"')
        typed = self.tool("browser_type", None, tab_id=tab, ref=first, text="Zed")
        self.assertEqual(typed["target"], {"role": "textbox", "name": "First name"})
        steps = [{"action": "type", "ref": first, "text": "Ada"},
                 {"action": "type", "ref": last, "text": "Lovelace"},
                 {"action": "select", "name": "Color", "value": "Green"},
                 {"action": "press", "key": "Enter", "ref": last},
                 {"action": "wait_for", "text": "saved:"}]
        out = self.tool("browser_batch", "browser:submit:127.0.0.1", tab_id=tab, steps=steps, snapshot="text")
        self.assertTrue(out["ok"], out)
        self.assertEqual(out["completed"], 5)
        self.assertEqual(len(out["steps"]), 5)
        self.assertIn("saved: Ada Lovelace g", out["page"]["text"])
        self.assertNotIn("Ada", " ".join(out["steps"]), "typed text is not repeated in the step lines")
        det = out["details"]
        self.assertEqual([d["state"] for d in det], ["done"] * 5)
        self.assertEqual(det[0]["target"], {"role": "textbox", "name": "First name"})
        self.assertEqual(det[2]["target"]["name"], "Color")
        self.assertNotIn("Ada", json.dumps(det), "typed text is not in the step details")
        # Without the approval the extension still refuses the submit.
        self.tool("browser_navigate", None, tab_id=tab, url=FORM + "/two")
        snap = self.tool("browser_snapshot", tab_id=tab, interactive_only=True)["snapshot"]
        steps = [{"action": "type", "ref": self.ref(snap, 'textbox "First name"'), "text": "Bob"},
                 {"action": "press", "key": "Enter"}]
        failed = json.loads(self.registry.dispatch("browser_batch", {"tab_id": tab, "steps": steps}, task_id="t",
                                                   session_id="e2e"))
        self.assertFalse(failed["ok"])
        self.assertEqual(failed["failed"]["step"], 2)

    def listed(self) -> dict[int, dict]:
        return {t["tab_id"]: t for t in self.tool("browser_tabs", action="list")["tabs"]}

    def tab_cleanup(self):
        """docs/browser.md section 3.4 in a real Firefox: tabs opened in a turn close after the grace
        that follows the turn, a kept tab stays until released, and reuse does not open a tab."""
        self.cfg.update(tab_grace_seconds=1, tab_idle_minutes=30, tab_keep_hours=24)
        before = set(self.listed())
        browser.on_turn_start(session_id="e2e", turn_id="e2e-turn")
        first = self.tool("browser_navigate", "", url=FORM + "/")["tab_id"]
        again = self.tool("browser_navigate", "", url=FORM + "/login")
        self.assertEqual(again["tab_id"], first, "navigate without tab_id reuses the chat's idle tab")
        self.assertTrue(again["reused_tab"])
        other = self.tool("browser_navigate", "", url=PAGES + "/frames", new_tab=True)["tab_id"]
        kept = self.tool("browser_navigate", "", url=FORM + "/", new_tab=True, keep=True)["tab_id"]
        self.assertEqual(len({first, other, kept}), 3)
        tabs = self.listed()
        self.assertEqual({first, other, kept} - set(tabs), set())
        self.assertTrue(tabs[kept]["keep"])
        self.assertTrue(tabs[first]["mine"])
        self.assertEqual(browser.sweep_tabs(browser.ledger()), 0, "nothing closes while the turn runs")
        threading.Event().wait(1.5)
        self.assertEqual(browser.sweep_tabs(browser.ledger()), 0, "nothing closes while the turn runs")
        browser.on_turn_end(session_id="e2e")
        self.assertEqual(browser.sweep_tabs(browser.ledger()), 0, "the grace starts at the turn end")
        threading.Event().wait(1.5)
        self.assertEqual(browser.sweep_tabs(browser.ledger()), 2)
        left = self.listed()
        print(f"tabs before {sorted(before)}, opened {[first, other, kept]}, after the sweep {sorted(left)}")
        self.assertNotIn(first, left)
        self.assertNotIn(other, left)
        self.assertIn(kept, left)
        self.assertTrue(before <= set(left), "tabs that were there before are untouched")
        self.tool("browser_tabs", action="release", tab_id=kept)
        threading.Event().wait(1.5)
        self.assertEqual(browser.sweep_tabs(browser.ledger()), 1)
        self.assertNotIn(kept, self.listed())

    def frames_and_scripts(self, tab: int):
        """Frames, keys, scrolling and scripts through the tools, with the approval rules for
        scripts: a read asks browser:script, a write asks browser:script-write, and a write the
        hook did not approve is refused by the extension."""
        self.tool("browser_navigate", None, tab_id=tab, url=PAGES + "/frames")
        snap = self.tool("browser_snapshot", tab_id=tab, full_text=True, wait_for="inner 127.0.0.2")
        self.assertTrue(snap["waited"]["found"])
        self.assertIn('- iframe "cross" [frame=f', snap["snapshot"])
        self.assertIn("inner 127.0.0.2", snap["text"])
        inner = [ln.rsplit("[ref=", 1)[1].rstrip("]") for ln in snap["snapshot"].splitlines() if '"Inner button"' in ln]
        self.assertTrue(inner[0].startswith("f"), inner)
        self.tool("browser_click", None, tab_id=tab, ref=inner[0])
        keys = self.ref(snap["snapshot"], 'textbox "keys"')
        out = self.tool("browser_press", None, tab_id=tab, key="y", ref=keys)
        self.assertEqual(out["default_action"], "typed")
        self.assertFalse(self.tool("browser_scroll", tab_id=tab, direction="down")["at_top"])
        self.assertTrue(self.tool("browser_scroll", tab_id=tab, to_text="Frames")["found"])

        read = self.tool("browser_eval", "browser:script:127.0.0.1", tab_id=tab,
                         script='const r = await fetch("/api/data"); return (await r.json()).value;')
        self.assertEqual(read["result"], 42)
        self.assertIn("untrusted", read["note"])
        write = 'const r = await fetch("/api/data", {method: "PUT", body: JSON.stringify({from: "plugin"})}); return r.status;'
        unapproved = json.loads(self.registry.dispatch("browser_eval", {"tab_id": tab, "script": write, "allow_writes": True},
                                                       task_id="t", session_id="e2e"))
        self.assertIn(unapproved["code"], ("approval", "refused"), "a write the user did not approve must be refused")
        out = self.tool("browser_eval", "browser:script-write:127.0.0.1", tab_id=tab, script=write, allow_writes=True)
        self.assertEqual(out["result"], 200)
        refused = self.tool("browser_click", None, tab_id=tab, ref=inner[0])
        self.assertIn("ran a script", refused["error"])
        with mock.patch.object(browser, "no_user", lambda: True), mock.patch.object(browser, "approved", lambda k: False):
            blocked = browser.pre_tool_call(tool_name="browser_eval", args={"tab_id": tab, "script": "return 1"},
                                            session_id="e2e")
        self.assertEqual(blocked["action"], "block")
        self.assertIn("no user is present", blocked["message"])


if __name__ == "__main__":
    unittest.main()
