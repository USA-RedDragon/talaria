//go:build unix

// The passkey e2e: a real registration and sign-in against a local relying
// party, no virtual authenticator, two throwaway Firefox profiles sharing
// one fake hub, and the vault carrying the credential from one profile to
// the other. It runs only with HERMES_BROWSER_E2E=1.
package firefoxtest_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/internal/browser/bidi"
	"github.com/USA-RedDragon/talaria/internal/browser/broker"
	"github.com/USA-RedDragon/talaria/internal/browser/grants"
	"github.com/USA-RedDragon/talaria/internal/hubapi"
	"github.com/USA-RedDragon/talaria/passkeygrant"
)

// pkHub is the fake hub: its signing key and the vault with real
// compare-and-swap semantics, shared by both profiles' daemons.
type pkHub struct {
	mu      sync.Mutex
	version int64
	vault   string
	keys    []ed25519.PublicKey
	key     ed25519.PrivateKey
	// synced is the computers that pulled or pushed the vault, by device
	// id: what the hub's device registry and vault endpoint keep.
	synced map[string]pkComputer
}

// pkComputer is one computer's name and last vault sync.
type pkComputer struct {
	name string
	at   time.Time
}

func newPkHub(t *testing.T) *pkHub {
	t.Helper()
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return &pkHub{keys: []ed25519.PublicKey{pub}, key: key}
}

// vaultProxy is the vault API as seen by the computer id, named name: like
// the real hub it notes the computer's sync on a push, and on a pull of a
// vault that exists, and answers with every computer that has the vault.
func (h *pkHub) vaultProxy(id, name string) func(context.Context, string, int64, string) (hubapi.VaultReply, error) {
	return func(_ context.Context, action string, version int64, vault string) (hubapi.VaultReply, error) {
		h.mu.Lock()
		defer h.mu.Unlock()
		note := func() {
			if h.synced == nil {
				h.synced = map[string]pkComputer{}
			}
			h.synced[id] = pkComputer{name: name, at: time.Now()}
		}
		list := func() []hubapi.VaultComputer {
			out := make([]hubapi.VaultComputer, 0, len(h.synced))
			for cid, c := range h.synced {
				out = append(out, hubapi.VaultComputer{ID: cid, Name: c.name, SyncedAt: c.at.Unix(), This: cid == id})
			}
			return out
		}
		switch action {
		case "get":
			if h.version > 0 {
				note()
			}
			return hubapi.VaultReply{Version: h.version, Vault: h.vault, Computers: list()}, nil
		case "put":
			if version != h.version {
				return hubapi.VaultReply{}, grants.ErrVaultConflict
			}
			h.version++
			h.vault = vault
			note()
			return hubapi.VaultReply{Version: h.version, Computers: list()}, nil
		}
		return hubapi.VaultReply{}, errors.New("bad action")
	}
}

// pkRP is a relying party with real WebAuthn checks on 127.0.0.1: fmt none
// registration and ES256 assertions, signCount 0 accepted, replay refused by
// the challenge.
type pkRP struct {
	mu        sync.Mutex
	challenge []byte
	uv        bool
	creds     map[string][]byte // credential id -> COSE EC2 public key
	used      map[string]bool
	addr      string
	// accepted counts the ceremonies the RP verified.
	accepted int
}

func newPkRP(t *testing.T) *pkRP {
	t.Helper()
	ln, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	rp := &pkRP{creds: map[string][]byte{}, used: map[string]bool{}, addr: ln.Addr().String()}
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(pkPage))
	})
	mux.HandleFunc("/reg/options", rp.options)
	mux.HandleFunc("/auth/options", rp.options)
	mux.HandleFunc("/reg/verify", rp.verify)
	mux.HandleFunc("/auth/verify", rp.verify)
	srv := &http.Server{Handler: mux} //nolint:gosec // a test server on loopback
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	return rp
}

func (rp *pkRP) url() string  { return "http://" + rp.addr + "/" }
func (rp *pkRP) rpID() string { return "127.0.0.1" }

// options answers both ceremonies' options; ?uv=1 makes user verification
// required, and the RP then refuses an answer without the UV flag.
func (rp *pkRP) options(w http.ResponseWriter, r *http.Request) {
	rp.mu.Lock()
	defer rp.mu.Unlock()
	uv := r.URL.Query().Get("uv") == "1"
	rp.uv = uv
	out := map[string]any{"challenge": b64(rp.challenge),
		"userVerification": map[bool]string{true: "required", false: "discouraged"}[uv],
		"pubKeyCredParams": []map[string]any{{hostType: "public-key", "alg": -7}},
		"rp":               map[string]string{"id": rp.rpID(), rpName: "e2e RP"},
		"user":             map[string]string{"id": b64([]byte("user-1")), "name": "jacob", "displayName": "Jacob"},
		"authenticatorSelection": map[string]any{
			"userVerification": map[bool]string{true: "required", false: "discouraged"}[uv]}}
	w.Header().Set("Content-Type", "application/json")
	writeJSONTest(w, out)
}

func (rp *pkRP) verify(w http.ResponseWriter, r *http.Request) {
	var body map[string]any
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	cred, _ := body["credential"].(map[string]any)
	ok, why := rp.check(cred)
	w.Header().Set("Content-Type", "application/json")
	if !ok {
		w.WriteHeader(http.StatusBadRequest)
		writeJSONTest(w, map[string]any{"ok": false, "error": why})
		return
	}
	writeJSONTest(w, map[string]any{"ok": true})
}

// check is the relying party's own verdict on one ceremony.
func (rp *pkRP) check(cred map[string]any) (bool, string) {
	rp.mu.Lock()
	defer rp.mu.Unlock()
	if rp.used[string(rp.challenge)] {
		return false, "the challenge was used"
	}
	rp.used[string(rp.challenge)] = true
	id, _ := cred["id"].(string)
	resp, _ := cred["response"].(map[string]any)
	if id == "" || resp == nil {
		return false, "no credential"
	}
	clientData := unb64(str(resp["clientDataJSON"]))
	var cd struct {
		Type      string `json:"type"`
		Challenge string `json:"challenge"`
		Origin    string `json:"origin"`
	}
	if err := json.Unmarshal(clientData, &cd); err != nil {
		return false, "bad client data"
	}
	if cd.Challenge != b64(rp.challenge) {
		return false, "unexpected challenge"
	}
	if cd.Origin != rp.urlOrigin() {
		return false, "unexpected origin " + cd.Origin
	}
	flags, err := rp.take(id, resp, cd.Type == "webauthn.create")
	if err != nil {
		return false, err.Error()
	}
	if rp.uv && flags&0x04 == 0 {
		return false, "user verification required"
	}
	rp.accepted++
	return true, ""
}

func (rp *pkRP) urlOrigin() string { return "http://" + rp.addr }

// take parses the answer's authenticator data and key material, saving a
// registration's key and checking an assertion's signature. signCount is 0
// always, so the challenge is the replay protection.
func (rp *pkRP) take(id string, resp map[string]any, create bool) (byte, error) {
	if create {
		att, err := parseAttestation(unb64(str(resp["attestationObject"])))
		if err != nil {
			return 0, err
		}
		if !att.fmtNone {
			return 0, errors.New("only fmt none is accepted")
		}
		rp.creds[id] = att.cose
		return att.flags, nil
	}
	authData := unb64(str(resp["authenticatorData"]))
	if len(authData) < 37 {
		return 0, errors.New("short authenticator data")
	}
	flags := authData[32]
	count := uint32(authData[33])<<24 | uint32(authData[34])<<16 | uint32(authData[35])<<8 | uint32(authData[36])
	if count != 0 {
		return 0, errors.New("the signCount must stay 0")
	}
	cose, ok := rp.creds[id]
	if !ok {
		return 0, errors.New("unknown credential")
	}
	pub, err := ecdsaPub(cose)
	if err != nil {
		return 0, err
	}
	sig := unb64(str(resp["signature"]))
	if len(sig) < 8 {
		return 0, errors.New("short signature")
	}
	clientData := unb64(str(resp["clientDataJSON"]))
	sum := sha256.Sum256(clientData)
	message := append(append([]byte{}, authData...), sum[:]...)
	// 0x30 len 0x02 rLen r 0x02 sLen s
	rLen := int(sig[3])
	if len(sig) < 6 || 5+rLen >= len(sig) {
		return 0, errors.New("bad DER signature")
	}
	sLen := int(sig[5+rLen])
	if rLen < 1 || sLen < 1 || 6+rLen+sLen > len(sig) {
		return 0, errors.New("bad DER signature")
	}
	r := new(big.Int).SetBytes(sig[4 : 4+rLen])
	s := new(big.Int).SetBytes(sig[6+rLen : 6+rLen+sLen])
	// WebAuthn signs SHA-256(authData || SHA-256(clientDataJSON)); Go's
	// ecdsa.Verify takes the digest, not the message.
	digest := sha256.Sum256(message)
	if !ecdsa.Verify(pub, digest[:], r, s) {
		return 0, errors.New("the signature does not verify")
	}
	return flags, nil
}

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

// writeJSONTest writes a test server's JSON answer.
func writeJSONTest(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(v); err != nil {
		w.WriteHeader(http.StatusInternalServerError)
	}
}

func unb64(s string) []byte {
	b, _ := base64.RawURLEncoding.DecodeString(s)
	return b
}

func str(v any) string {
	s, _ := v.(string)
	return s
}

// ecdsaPub reads the COSE EC2 public key of a credential, as the
// uncompressed SEC 1 point the parser takes.
func ecdsaPub(cose []byte) (*ecdsa.PublicKey, error) {
	m, _, err := cborMap(cose)
	if err != nil {
		return nil, err
	}
	x, ok := m.ints[-2].([]byte)
	y, ok2 := m.ints[-3].([]byte)
	if !ok || !ok2 || len(x) != 32 || len(y) != 32 {
		return nil, errors.New("bad COSE key")
	}
	return ecdsa.ParseUncompressedPublicKey(elliptic.P256(), append(append([]byte{0x04}, x...), y...))
}

type attResult struct {
	fmtNone bool
	flags   byte
	cose    []byte
}

func parseAttestation(att []byte) (attResult, error) {
	top, _, err := cborMap(att)
	if err != nil {
		return attResult{}, err
	}
	if f, _ := top.strs["fmt"].(string); f != "none" {
		return attResult{}, nil
	}
	authData, _ := top.strs["authData"].([]byte)
	if len(authData) < 57 {
		return attResult{}, errors.New("short authData")
	}
	flags := authData[32]
	off := 37 + 16 // rp hash + flags + count + aaguid
	credLen := int(authData[off])<<8 | int(authData[off+1])
	// After the credential id comes the COSE EC2 public key, which ends the
	// attested credential data.
	cose := authData[off+2+credLen:]
	return attResult{fmtNone: true, flags: flags, cose: cose}, nil
}

// cborDoc is one read CBOR map: integer keys (a COSE key) and string keys
// (an attestation object) apart, so "fmt" is never confused with key 1.
type cborDoc struct {
	ints map[int]any
	strs map[string]any
}

// cborMap is a minimal CBOR reader for the fixed shapes a fmt-none
// attestation and a COSE EC2 key use.
func cborMap(b []byte) (cborDoc, []byte, error) {
	if len(b) == 0 {
		return cborDoc{}, nil, errors.New("empty cbor")
	}
	if b[0]>>5 != 5 {
		return cborDoc{}, nil, errors.New("cbor: not a map")
	}
	count, n, err := cborHead(b)
	if err != nil {
		return cborDoc{}, nil, err
	}
	doc := cborDoc{ints: map[int]any{}, strs: map[string]any{}}
	b = b[n:]
	for i := 0; i < count; i++ {
		var key any
		b, key, err = cborValue(b)
		if err != nil {
			return cborDoc{}, nil, err
		}
		var val any
		b, val, err = cborValue(b)
		if err != nil {
			return cborDoc{}, nil, err
		}
		switch k := key.(type) {
		case int:
			doc.ints[k] = val
		case string:
			doc.strs[k] = val
		default:
			return cborDoc{}, nil, errors.New("cbor: bad key")
		}
	}
	return doc, b, nil
}

func cborHead(b []byte) (int, int, error) {
	switch {
	case b[0]&0x1f < 24:
		return int(b[0] & 0x1f), 1, nil
	case b[0]&0x1f == 24:
		return int(b[1]), 2, nil
	case b[0]&0x1f == 25:
		return int(b[1])<<8 | int(b[2]), 3, nil
	}
	return 0, 0, errors.New("long cbor")
}

func cborInt(b []byte) ([]byte, int, error) {
	if len(b) == 0 {
		return nil, 0, errors.New("empty int")
	}
	switch {
	case b[0] < 24:
		return b[1:], int(b[0]), nil
	case b[0] == 24:
		return b[2:], int(b[1]), nil
	case b[0] >= 32 && b[0] < 56:
		return b[1:], -(int(b[0]) - 31), nil
	}
	return nil, 0, errors.New("big int")
}

func cborValue(b []byte) ([]byte, any, error) {
	if len(b) == 0 {
		return nil, nil, errors.New("empty value")
	}
	major := b[0] >> 5
	switch major {
	case 0, 1:
		return cborInt(b)
	case 2, 3:
		count, n, err := cborHead(b)
		if err != nil || len(b) < n+count {
			return nil, nil, errors.New("cbor: short bytes")
		}
		if major == 2 {
			return b[n+count:], b[n : n+count], nil
		}
		return b[n+count:], string(b[n : n+count]), nil
	case 5:
		doc, rest, err := cborMap(b)
		if err != nil {
			return nil, nil, err
		}
		return rest, doc, nil
	case 7:
		if b[0] == 0xf6 {
			return b[1:], nil, nil
		}
	}
	return nil, nil, errors.New("cbor: unsupported value")
}

const (
	rpName   = "name"
	actCreds = "creds"
)

var pkPage = //nolint:gochecknoglobals // the RP fixture page, fixed
`<!doctype html><meta charset="utf-8"><title>passkey e2e RP</title>
<p>e2e relying party</p><script>
async function post(path, body) {
  const r = await fetch(path, { method: "POST", headers: { "content-type": "application/json" }, body: JSON.stringify(body || {}) });
  return r.json();
}
window.ceremony = async (kind, uv) => {
  window.__lastCeremony = null;
  try {
    if (kind === "reg") {
      const o = await post("/reg/options" + (uv ? "?uv=1" : ""));
      const c = await navigator.credentials.create({ publicKey: PublicKeyCredential.parseCreationOptionsFromJSON(o) });
      window.__lastCeremony = { paths: window.__talariaPaths, verify: await post("/reg/verify", { credential: c.toJSON() }) };
      return;
    }
    const o = await post("/auth/options" + (uv ? "?uv=1" : ""));
    const c = await navigator.credentials.get({ publicKey: PublicKeyCredential.parseRequestOptionsFromJSON(o) });
    window.__lastCeremony = { paths: window.__talariaPaths, verify: await post("/auth/verify", { credential: c.toJSON() }) };
  } catch (e) {
    window.__lastCeremony = { paths: window.__talariaPaths, error: e.name + ": " + e.message };
  }
};
</script>`

// TestFirefoxPasskey registers a passkey against the local RP in one throwaway
// profile, signs in with a hub-signed grant, and signs in from a second
// profile after it unlocks with the same passphrase and pulls the vault from
// the same hub.
func TestFirefoxPasskey(t *testing.T) { //nolint:paralleltest // one Firefox at a time
	if os.Getenv("HERMES_BROWSER_E2E") != "1" {
		t.Skip("set HERMES_BROWSER_E2E=1 to drive a throwaway headless Firefox")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Minute)
	defer cancel()

	hub := newPkHub(t)
	rp := newPkRP(t)
	// Profile A: one daemon, one Firefox.
	bA, bcA, rigA := startFirefoxGrants(ctx, t)
	gateA := newPasskeyGate(t, hub, bA, rigA, t.TempDir(), "Framework laptop")
	openRP(ctx, t, bA, rp)
	// Registration: the extension's windows take the passphrase, the save
	// and the check-listed answer.
	evalInTab(ctx, bcA, rp.addr, `window.ceremony("reg", false); "started"`)
	driveWindow(ctx, t, bcA, "unlock", `const v=i=>{const e=document.getElementById(i);if(e)e.value="correct horse";};v("pw");v("pw2");document.querySelector('[data-act=unlock]').click();return "unlock-clicked";`)
	driveWindow(ctx, t, bcA, "enroll", `document.querySelector('[data-act=save]').click();return "save-clicked";`)
	driveWindow(ctx, t, bcA, "confirm", `document.querySelector('[data-act=listed]').click();return "listed-clicked";`)
	reg := waitCeremony(ctx, t, bcA, rp.addr)
	if reg.Error != "" || !reg.Verify.OK {
		t.Fatalf("registration failed: %+v %s", reg.Verify, reg.Error)
	}
	t.Log("registered the passkey against the RP")

	// A grant the fake hub signed lets the sign-in run unattended.
	addPasskeyGrant(ctx, t, gateA, hub, rp, passkeygrant.ScopeDevice, time.Now().Add(-time.Minute).Unix())
	rp.nextChallenge()
	auth := runCeremony(ctx, t, bcA, bA, rp, "auth")
	if auth.Error != "" || !auth.Verify.OK {
		t.Fatalf("sign-in failed: %+v %s", auth.Verify, auth.Error)
	}
	t.Log("signed in with the device grant")

	// The grant's approval was verified with a fresh sign-in (auth_time a
	// minute before it was made), so a site that requires user
	// verification gets the UV flag.
	if uvAuth := runCeremonyUV(ctx, t, bcA, rp, "auth", true); uvAuth.Error != "" || !uvAuth.Verify.OK {
		t.Fatalf("required-UV sign-in on a fresh grant failed: %+v %s", uvAuth.Verify, uvAuth.Error)
	}
	t.Log("signed in with user verification required, under a fresh grant")

	// The hub's Settings read the credential's metadata through the gate:
	// the account the site sent, no keys.
	creds := gateOp(ctx, t, gateA, map[string]any{grantAction: actCreds})
	if !strings.Contains(creds, `"account":"jacob"`) || strings.Contains(creds, "pkcs8") {
		t.Fatalf("creds = %s", creds)
	}

	// A backup made in profile A's Backups window, which the hub opened.
	blob := exportBackup(ctx, t, gateA, bcA, rp)

	// Without a grant the extension signs nothing: it declines and the
	// page's call goes to Firefox's own WebAuthn.
	gateOp(ctx, t, gateA, map[string]any{grantAction: "revoke", "rp_id": rp.rpID(), "origin": rp.urlOrigin()})
	before := rp.acceptedCount()
	rp.nextChallenge()
	evalInTab(ctx, bcA, rp.addr, `window.__talariaPaths = []; window.ceremony("auth", false); "started"`)
	waitPath(ctx, t, bcA, rp.addr, "native-get")
	if paths := evalValue(ctx, bcA, rp.addr, `JSON.stringify(window.__talariaPaths)`); strings.Contains(paths, "talaria-get") {
		t.Fatalf("the extension answered without a grant: %s", paths)
	}
	if rp.acceptedCount() != before {
		t.Fatal("the RP accepted a sign-in without a grant")
	}
	t.Log("no grant: the extension declined and native WebAuthn took over")

	// The vault reached the hub, so a second profile signs in with the same
	// credential after unlocking with the same passphrase.
	hub.mu.Lock()
	vaultLen := len(hub.vault)
	hub.mu.Unlock()
	if vaultLen == 0 {
		t.Fatal("the vault never reached the hub")
	}
	bB, bcB, rigB := startFirefoxGrants(ctx, t)
	gateB := newPasskeyGate(t, hub, bB, rigB, t.TempDir(), "Living room desktop")
	addPasskeyGrant(ctx, t, gateB, hub, rp, passkeygrant.ScopeDevice, 0)
	openRP(ctx, t, bB, rp)
	rp.nextChallenge()
	evalInTab(ctx, bcB, rp.addr, `window.ceremony("auth", false); "started"`)
	driveWindow(ctx, t, bcB, "unlock", `const e=document.getElementById("pw");if(e)e.value="correct horse";document.querySelector('[data-act=unlock]').click();return "unlock-clicked";`)
	again := waitCeremony(ctx, t, bcB, rp.addr)
	if again.Error != "" || !again.Verify.OK {
		t.Fatalf("the second profile could not sign in with the synced passkey: %+v %s", again.Verify, again.Error)
	}
	t.Log("profile B signed in with the credential profile A registered")

	// B's Sync tab lists both computers: this one first, then A's, each
	// with its last sync, worded as the approved mockup words them.
	// The hub opens only Backups and Delete, so reach the extension's own
	// Sync view from the Backups window.
	openWindow(ctx, t, gateB, rp, "backups")
	waitText(ctx, t, bcB, "Export to file")
	evalInTab(ctx, bcB, "passkey.html", `location.hash = "#sync"; location.reload(); "reloaded"`)
	syncText := waitText(ctx, t, bcB, "Framework laptop")
	thisAt, otherAt := strings.Index(syncText, "This computer"), strings.Index(syncText, "Framework laptop")
	if thisAt < 0 || thisAt > otherAt || !strings.Contains(syncText, "Which computers have it:") ||
		!strings.Contains(syncText, "Synced just now") && !strings.Contains(syncText, "Synced 1 minute ago") {
		t.Fatalf("profile B's Sync tab = %q", syncText)
	}
	if strings.Count(syncText, "Framework laptop") != 1 || strings.Contains(syncText, "Living room desktop") {
		t.Fatalf("profile B's Sync tab names a computer wrongly: %q", syncText)
	}
	evalInTab(ctx, bcB, "passkey.html", `window.close(); "closed"`)
	t.Log("profile B's Sync tab lists both computers")

	// B's grant was approved without a fresh sign-in, so a site that
	// requires user verification is refused, never signed for.
	before = rp.acceptedCount()
	if noUV := runCeremonyUV(ctx, t, bcB, rp, "auth", true); !strings.Contains(noUV.Error, "verification required") {
		t.Fatalf("required UV under an unverified grant = %+v", noUV)
	}
	if rp.acceptedCount() != before {
		t.Fatal("the RP accepted a required-UV sign-in under an unverified grant")
	}
	t.Log("required UV refused under an unverified grant")

	// A fresh profile on a hub with no vault gets the passkey only from the
	// backup file: first-run passphrase, Restore in the Backups window, then
	// a sign-in under its own grant.
	lone := newPkHub(t)
	lone.keys, lone.key = hub.keys, hub.key
	bC, bcC, rigC := startFirefoxGrants(ctx, t)
	gateC := newPasskeyGate(t, lone, bC, rigC, t.TempDir(), "Restored computer")
	openRP(ctx, t, bC, rp)
	restoreBackup(ctx, t, gateC, bcC, rp, blob)
	addPasskeyGrant(ctx, t, gateC, lone, rp, passkeygrant.ScopeDevice, 0)
	if res := runCeremony(ctx, t, bcC, bC, rp, "auth"); res.Error != "" || !res.Verify.OK {
		t.Fatalf("the restored passkey did not sign in: %+v %s", res.Verify, res.Error)
	}
	t.Log("backup restored into a fresh profile and signed in")
}

func (rp *pkRP) acceptedCount() int {
	rp.mu.Lock()
	defer rp.mu.Unlock()
	return rp.accepted
}

// gateOp runs one passkey_grants action and returns its JSON answer.
func gateOp(ctx context.Context, t *testing.T, gate *grants.Gate, args map[string]any) string {
	t.Helper()
	out, err := gate.Call(ctx, grants.PasskeyOpName, args)
	if err != nil {
		t.Fatalf("passkey_grants %v: %v", args["action"], err)
	}
	return string(out)
}

// runCeremonyUV starts one ceremony, with user verification required when
// uv, and waits for its answer.
func runCeremonyUV(ctx context.Context, t *testing.T, bc *bidi.Client, rp *pkRP, kind string, uv bool) ceremonyOut {
	t.Helper()
	rp.nextChallenge()
	flag := "false"
	if uv {
		flag = "true"
	}
	evalInTab(ctx, bc, rp.addr, `window.ceremony("`+kind+`", `+flag+`); "started"`)
	return waitCeremony(ctx, t, bc, rp.addr)
}

// waitPath waits until the page's shim recorded the path.
func waitPath(ctx context.Context, t *testing.T, bc *bidi.Client, addr, path string) {
	t.Helper()
	deadline := time.Now().Add(time.Minute)
	for time.Now().Before(deadline) {
		if strings.Contains(evalValue(ctx, bc, addr, `JSON.stringify(window.__talariaPaths || [])`), path) {
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatalf("the page never took the %s path", path)
}

// openWindow asks the extension, through the gate as the hub does, to open
// its Backups or Delete window for the RP's passkey.
func openWindow(ctx context.Context, t *testing.T, gate *grants.Gate, rp *pkRP, window string) {
	t.Helper()
	out := gateOp(ctx, t, gate, map[string]any{grantAction: "open", "rp_id": rp.rpID(), "origin": rp.urlOrigin(), "window": window})
	if !strings.Contains(out, `"opened":true`) {
		t.Fatalf("open %s = %s", window, out)
	}
}

// exportBackup opens the Backups window and makes an encrypted backup with
// its own passphrase, as the Export button does, returning the file's text.
func exportBackup(ctx context.Context, t *testing.T, gate *grants.Gate, bc *bidi.Client, rp *pkRP) string {
	t.Helper()
	openWindow(ctx, t, gate, rp, "backups")
	driveWindow(ctx, t, bc, "backups", `window.__blob = "";
browser.runtime.sendMessage({type: "passkey_ui", cmd: "export", passphrase: "backup words"})
  .then((o) => { window.__blob = o && o.blob ? JSON.stringify(o.blob) : "error:" + JSON.stringify(o); });
return "export-clicked";`)
	deadline := time.Now().Add(time.Minute)
	for time.Now().Before(deadline) {
		blob := evalValue(ctx, bc, "passkey.html", `window.__blob || ""`)
		if strings.HasPrefix(blob, "{") {
			if strings.Contains(blob, "pkcs8") || !strings.Contains(blob, `"ct"`) {
				t.Fatalf("the backup is not an encrypted envelope: %s", blob)
			}
			evalInTab(ctx, bc, "passkey.html", `window.close(); "closed"`)
			if !strings.Contains(gateOp(ctx, t, gate, map[string]any{grantAction: actCreds}), `"last_backup":0`) {
				return blob
			}
			t.Fatal("the backup did not set the credential's last backup")
		}
		if strings.HasPrefix(blob, "error:") {
			t.Fatalf("export failed: %s", blob)
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatal("the export never answered")
	return ""
}

// restoreBackup drives a fresh profile: the hub opens Backups, the first-run
// window sets the passphrase, and Restore from file takes the backup with
// its own passphrase. The file picker's choice is set on the window.
func restoreBackup(ctx context.Context, t *testing.T, gate *grants.Gate, bc *bidi.Client, rp *pkRP, blob string) {
	t.Helper()
	openWindow(ctx, t, gate, rp, "backups")
	driveWindow(ctx, t, bc, "unlock", `const v=i=>{const e=document.getElementById(i);if(e)e.value="fresh profile";};v("pw");v("pw2");document.querySelector('[data-act=unlock]').click();return "unlock-clicked";`)
	driveWindow(ctx, t, bc, "backups", `const b=document.querySelector('[data-act=import]');if(!b)return "no";b.click();return "import-clicked";`)
	js, err := json.Marshal(blob)
	if err != nil {
		t.Fatal(err)
	}
	driveWindow(ctx, t, bc, "backups", `const r=document.querySelector('[data-act=restore]');const p=document.getElementById("pw");if(!r||!p)return "no";window.__passkeyBlob=`+string(js)+`;p.value="backup words";r.click();return "restore-clicked";`)
	deadline := time.Now().Add(time.Minute)
	for time.Now().Before(deadline) {
		if strings.Contains(gateOp(ctx, t, gate, map[string]any{grantAction: actCreds}), `"account":"jacob"`) {
			return
		}
		time.Sleep(250 * time.Millisecond)
	}
	t.Fatal("the restore never brought the passkey into the fresh profile")
}

type ceremonyOut struct {
	Paths  []string `json:"paths"`
	Verify struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
	} `json:"verify"`
	Error string `json:"error"`
}

// openRP opens the RP's page in an agent tab.
func openRP(ctx context.Context, t *testing.T, b *broker.Broker, rp *pkRP) {
	t.Helper()
	if _, err := b.Call(ctx, "tab_open", map[string]any{keyURL: rp.url(),
		keyGuard: map[string]any{keyVisit: []string{rp.rpID()}}}); err != nil {
		t.Fatal(err)
	}
}

// runCeremony starts one sign-in and waits for its answer.
func runCeremony(ctx context.Context, t *testing.T, bc *bidi.Client, _ *broker.Broker, rp *pkRP, kind string) ceremonyOut {
	t.Helper()
	rp.nextChallenge()
	evalInTab(ctx, bc, rp.addr, `window.ceremony("`+kind+`", false); "started"`)
	return waitCeremony(ctx, t, bc, rp.addr)
}

// evalValue runs expr in the tab whose URL contains urlPart and returns the
// page's string value, not the BiDi envelope.
func evalValue(ctx context.Context, bc *bidi.Client, urlPart, expr string) string {
	raw := evalInTab(ctx, bc, urlPart, expr)
	var env struct {
		Result struct {
			Type  string `json:"type"`
			Value string `json:"value"`
		} `json:"result"`
		ExceptionDetails any `json:"exceptionDetails"`
	}
	if err := json.Unmarshal([]byte(raw), &env); err != nil {
		return "eval error: " + raw
	}
	if env.Result.Type != "string" {
		return "eval did not answer a string: " + raw
	}
	return env.Result.Value
}

// waitCeremony reads the page's stored answer, waiting for the ceremony.
func waitCeremony(ctx context.Context, t *testing.T, bc *bidi.Client, addr string) ceremonyOut {
	t.Helper()
	deadline := time.Now().Add(2 * time.Minute)
	for time.Now().Before(deadline) {
		out := evalValue(ctx, bc, addr, `window.__lastCeremony ? JSON.stringify(window.__lastCeremony) : ""`)
		if out != "" {
			var res ceremonyOut
			if err := json.Unmarshal([]byte(out), &res); err == nil {
				return res
			}
			return ceremonyOut{Error: "the ceremony answer did not parse: " + out}
		}
		time.Sleep(200 * time.Millisecond)
	}
	return ceremonyOut{Error: "the ceremony did not finish in time"}
}

// driveWindow runs js in the extension's passkey window of the given view.
// The window's URL is passkey.html?flow=...#view, so the hash is checked in
// the page, not in the URL match.
// waitText returns the text of the passkey window once it shows want.
func waitText(ctx context.Context, t *testing.T, bc *bidi.Client, want string) string {
	t.Helper()
	deadline := time.Now().Add(45 * time.Second)
	var text string
	for time.Now().Before(deadline) {
		text = evalValue(ctx, bc, "passkey.html", `document.body.innerText`)
		if strings.Contains(text, want) {
			return text
		}
		time.Sleep(250 * time.Millisecond)
	}
	t.Fatalf("the window never showed %q; it showed %q", want, text)
	return ""
}

func driveWindow(ctx context.Context, t *testing.T, bc *bidi.Client, view, js string) {
	t.Helper()
	wrapped := `location.hash === "#` + view + `" ? (() => { ` + js + ` })() : "wrong:" + location.hash`
	deadline := time.Now().Add(45 * time.Second)
	for time.Now().Before(deadline) {
		if out := evalInTab(ctx, bc, "passkey.html", wrapped); strings.Contains(out, "clicked") {
			return
		}
		time.Sleep(250 * time.Millisecond)
	}
	res, _ := bc.Call(ctx, "browsingContext.getTree", map[string]any{})
	t.Fatalf("the %s window never answered; contexts: %s", view, res)
}

func (rp *pkRP) nextChallenge() {
	rp.mu.Lock()
	defer rp.mu.Unlock()
	rp.challenge = make([]byte, 32)
	_, _ = rand.Read(rp.challenge)
}

func newPasskeyGate(t *testing.T, hub *pkHub, b *broker.Broker, rig *grantRig, dir, computer string) *grants.Gate {
	t.Helper()
	store, err := grants.OpenPasskeyStore(filepath.Join(dir, grants.PasskeyFileName), nil)
	if err != nil {
		t.Fatal(err)
	}
	login, err := grants.OpenStore(filepath.Join(dir, grants.FileName), nil)
	if err != nil {
		t.Fatal(err)
	}
	b.SetPasskeyLoopback(true) // the test's RP is a loopback origin
	return grants.NewGate(grants.Options{
		Inner: rig.gate, Store: login, PasskeyStore: store,
		Keys: &grants.KeyCache{Fetch: func(context.Context) ([]ed25519.PublicKey, error) {
			hub.mu.Lock()
			defer hub.mu.Unlock()
			return hub.keys, nil
		}},
		Identity:          func(context.Context) (string, string, error) { return grantUser, grantDevice, nil },
		PasskeyLoopback:   true,
		SetPasskey:        b.SetPasskeyHandler,
		SetVault:          b.SetVaultHandler,
		ApplyPasskeySites: b.SetPasskeySites,
		Vault:             hub.vaultProxy("d_"+computer, computer),
	})
}

func addPasskeyGrant(ctx context.Context, t *testing.T, gate *grants.Gate, hub *pkHub, rp *pkRP, scope string, authTime int64) {
	t.Helper()
	hub.mu.Lock()
	key := hub.key
	hub.mu.Unlock()
	now := time.Now()
	tok, err := passkeygrant.Sign(key, passkeygrant.Claims{Sub: grantUser, DeviceID: grantDevice,
		RpID: rp.rpID(), Origin: rp.urlOrigin(), Scope: scope, Via: "web",
		AuthTime: authTime, IssuedAt: now.Unix(), Expires: now.Add(2 * time.Minute).Unix()},
		passkeygrant.AllowLoopbackOrigin())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := gate.Call(ctx, grants.PasskeyOpName, map[string]any{grantAction: "add", "token": tok}); err != nil {
		t.Fatal(err)
	}
}
