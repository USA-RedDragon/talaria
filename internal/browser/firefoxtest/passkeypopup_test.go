//go:build unix

package firefoxtest_test

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/internal/browser/bidi"
)

const (
	popupPage = "pagechat.html"
	popupBox  = `document.getElementById("pk")`
)

// popupText waits for the toolbar popup's Passkeys view to show want and
// returns its text.
func popupText(ctx context.Context, t *testing.T, bc *bidi.Client, want string) string {
	t.Helper()
	deadline := time.Now().Add(45 * time.Second)
	var text string
	for time.Now().Before(deadline) {
		text = evalValue(ctx, bc, popupPage, `(`+popupBox+`.hidden ? "" : `+popupBox+`.innerText)`)
		if strings.Contains(text, want) {
			return text
		}
		time.Sleep(250 * time.Millisecond)
	}
	t.Fatalf("the Passkeys view never showed %q; it showed %q", want, text)
	return ""
}

// popupClick clicks the view's button with that label.
func popupClick(ctx context.Context, t *testing.T, bc *bidi.Client, label string) {
	t.Helper()
	js, err := json.Marshal(label)
	if err != nil {
		t.Fatal(err)
	}
	out := evalValue(ctx, bc, popupPage, `(() => { const b = [...`+popupBox+`.querySelectorAll("button")].find((x) => x.textContent === `+string(js)+`);
if (!b) return "no button"; b.click(); return "clicked"; })()`)
	if out != "clicked" {
		t.Fatalf("click %q: %s", label, out)
	}
}

// openPasskeysView opens the popup page in a tab and takes the step the hub's
// Passkeys button takes in the framed page chat: the message over the port.
func openPasskeysView(ctx context.Context, t *testing.T, bc *bidi.Client) {
	t.Helper()
	openContext(ctx, t, bc, "moz-extension://"+extUUID+"/"+popupPage, true)
	if out := evalValue(ctx, bc, popupPage, `onPort({ type: "passkeys", on: true, top: 48 }), "sent"`); out != "sent" {
		t.Fatalf("open the Passkeys view: %s", out)
	}
}

// TestFirefoxPasskeyPopup drives the Passkeys view of the toolbar popup:
// the list of a registered passkey, its Backups window, Lock now and the
// unlock window; then, in a fresh profile, the empty state's Restore from
// file.
func TestFirefoxPasskeyPopup(t *testing.T) { //nolint:paralleltest // one Firefox at a time
	if os.Getenv("HERMES_BROWSER_E2E") != "1" {
		t.Skip("set HERMES_BROWSER_E2E=1 to drive a throwaway headless Firefox")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Minute)
	defer cancel()

	hub := newPkHub(t)
	rp := newPkRP(t)
	bA, bcA, rigA := startFirefoxGrants(ctx, t)
	gateA := newPasskeyGate(t, hub, bA, rigA, t.TempDir(), "Framework laptop")
	openRP(ctx, t, bA, rp)
	evalInTab(ctx, bcA, rp.addr, `window.ceremony("reg", false); "started"`)
	driveWindow(ctx, t, bcA, "unlock", `const v=i=>{const e=document.getElementById(i);if(e)e.value="correct horse";};v("pw");v("pw2");document.querySelector('[data-act=unlock]').click();return "unlock-clicked";`)
	driveWindow(ctx, t, bcA, "enroll", `document.querySelector('[data-act=save]').click();return "save-clicked";`)
	driveWindow(ctx, t, bcA, "confirm", `document.querySelector('[data-act=listed]').click();return "listed-clicked";`)
	if reg := waitCeremony(ctx, t, bcA, rp.addr); reg.Error != "" || !reg.Verify.OK {
		t.Fatalf("registration failed: %+v %s", reg.Verify, reg.Error)
	}
	blob := exportBackup(ctx, t, gateA, bcA, rp)

	// The list: the site's name marked as the site's own, the account marked
	// unverified, the backup just made, and no key material.
	openPasskeysView(ctx, t, bcA)
	list := popupText(ctx, t, bcA, "name supplied by the site")
	for _, want := range []string{"e2e RP", rp.rpID(), "jacob", "Unverified · supplied by the site", "Last backed up: ",
		"Backups", "Sync", "Delete passkey", "Restore from file", "Lock now"} {
		if !strings.Contains(list, want) {
			t.Errorf("the list lacks %q: %q", want, list)
		}
	}
	if raw := evalValue(ctx, bcA, popupPage, popupBox+`.innerHTML`); strings.Contains(raw, "pkcs8") || strings.Contains(raw, "<img") {
		t.Errorf("the view's markup carries key material or site markup: %s", raw)
	}

	// Backups opens the extension's own window for this passkey.
	popupClick(ctx, t, bcA, "Backups")
	if text := waitText(ctx, t, bcA, "Export to file"); !strings.Contains(text, "e2e RP") || !strings.Contains(text, "jacob") {
		t.Fatalf("the Backups window = %q", text)
	}
	evalInTab(ctx, bcA, "passkey.html", `window.close(); "closed"`)

	// Lock now shows the locked view with only Unlock, and Unlock opens the
	// extension's unlock window, never a field in the popup.
	popupClick(ctx, t, bcA, "Lock now")
	locked := popupText(ctx, t, bcA, "Passkeys locked")
	if strings.Contains(locked, "Restore from file") || strings.Contains(locked, "e2e RP") {
		t.Fatalf("the locked view shows more than Unlock: %q", locked)
	}
	if n := evalValue(ctx, bcA, popupPage, `String(`+popupBox+`.querySelectorAll("input").length)`); n != "0" {
		t.Fatalf("the popup has %s input fields", n)
	}
	popupClick(ctx, t, bcA, "Unlock passkeys")
	driveWindow(ctx, t, bcA, "unlock", `const e=document.getElementById("pw");if(e)e.value="correct horse";document.querySelector('[data-act=unlock]').click();return "unlock-clicked";`)
	popupText(ctx, t, bcA, "name supplied by the site")

	// A fresh profile: nothing stored yet, so Unlock first, then the empty
	// state, whose Restore from file brings the backup in.
	lone := newPkHub(t)
	lone.keys, lone.key = hub.keys, hub.key
	bC, bcC, rigC := startFirefoxGrants(ctx, t)
	gateC := newPasskeyGate(t, lone, bC, rigC, t.TempDir(), "Restored computer")
	openPasskeysView(ctx, t, bcC)
	popupText(ctx, t, bcC, "Passkeys locked")
	popupClick(ctx, t, bcC, "Unlock passkeys")
	driveWindow(ctx, t, bcC, "unlock", `const v=i=>{const e=document.getElementById(i);if(e)e.value="fresh profile";};v("pw");v("pw2");document.querySelector('[data-act=unlock]').click();return "unlock-clicked";`)
	empty := popupText(ctx, t, bcC, "No passkeys on this computer")
	if strings.Contains(empty, "Lock now") {
		t.Fatalf("the empty view = %q", empty)
	}
	popupClick(ctx, t, bcC, "Restore from file")
	js, err := json.Marshal(blob)
	if err != nil {
		t.Fatal(err)
	}
	driveWindow(ctx, t, bcC, "import", `const r=document.querySelector('[data-act=restore]');const p=document.getElementById("pw");if(!r||!p)return "no";window.__passkeyBlob=`+string(js)+`;p.value="backup words";r.click();return "restore-clicked";`)
	popupText(ctx, t, bcC, "name supplied by the site")
	if !strings.Contains(gateOp(ctx, t, gateC, map[string]any{grantAction: actCreds}), `"account":"jacob"`) {
		t.Fatal("the restore never brought the passkey into the fresh profile")
	}
	addPasskeyGrant(ctx, t, gateC, lone, rp, 0)
	openRP(ctx, t, bC, rp)
	if res := runCeremony(ctx, t, bcC, bC, rp, "auth"); res.Error != "" || !res.Verify.OK {
		t.Fatalf("the restored passkey did not sign in: %+v %s", res.Verify, res.Error)
	}
}
