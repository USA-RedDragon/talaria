package devicetest

import (
	"crypto/ed25519"
	"encoding/json"
	"net/http"
	"slices"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/hub"
	"github.com/USA-RedDragon/talaria/passkeygrant"
)

const keyRevoked = "revoked"

// passkeyGrants is the fake plugin's passkey grant state.
type passkeyGrants struct {
	// tokens are the grants the POST route took, by device id.
	tokens map[string][]string
	// lists are the answers of the GET route, by device id.
	lists map[string]map[string]any
	// refuse is the code and status the POST route answers with.
	refuseCode   string
	refuseStatus int
	// unsupported makes every route answer 501.
	unsupported bool
	// revoked are the sites the DELETE route took, by device id, as
	// "rp_id origin" pairs.
	revoked map[string][]string
	// opened are the windows the open route took, by device id, as
	// "rp_id window" pairs.
	opened        map[string][]string
	key           ed25519.PublicKey
	persist       bool
	pretendRevoke bool
	selected      map[string][]hub.PasskeyGrant
	activity      map[string][]hub.PasskeyAudit
}

func (p *Plugin) mountPasskeyGrants(base string, key ed25519.PublicKey) {
	p.pk = passkeyGrants{tokens: map[string][]string{}, lists: map[string]map[string]any{}, revoked: map[string][]string{}, opened: map[string][]string{},
		key: key, selected: map[string][]hub.PasskeyGrant{}, activity: map[string][]hub.PasskeyAudit{}}
	p.gw.Handle("POST "+base+"/devices/{device}/passkey-grants/{rp}/open", http.HandlerFunc(p.openPasskeyWindow), true)
	p.gw.Handle("GET "+base+"/devices/{device}/passkey-grants", http.HandlerFunc(p.listPasskeyGrants), true)
	p.gw.Handle("POST "+base+"/devices/{device}/passkey-grants", http.HandlerFunc(p.addPasskeyGrant), true)
	p.gw.Handle("DELETE "+base+"/devices/{device}/passkey-grants/{rp}", http.HandlerFunc(p.revokePasskeyGrant), true)
	p.gw.Handle("DELETE "+base+"/devices/{device}/passkey-grants/{rp}/selected", http.HandlerFunc(p.revokeSelectedPasskeyGrant), true)
}

func (p *Plugin) PersistSelectedPasskeyGrants() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.pk.persist = true
}

func (p *Plugin) PretendSelectedPasskeyRevoke(pretend bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.pk.pretendRevoke = pretend
}

// PasskeyGrantTokens returns the passkey grants the plugin took for a device,
// in order.
func (p *Plugin) PasskeyGrantTokens(deviceID string) []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.pk.tokens[deviceID])
}

// SetPasskeyGrants sets the passkey grants and activity the plugin answers
// for a device.
func (p *Plugin) SetPasskeyGrants(deviceID string, list map[string]any) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.pk.lists[deviceID] = list
}

// RefusePasskeyGrants makes the plugin refuse passkey grants with status and
// code.
func (p *Plugin) RefusePasskeyGrants(status int, code string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.pk.refuseStatus, p.pk.refuseCode = status, code
}

// UnsupportedPasskeyGrants makes the passkey grant routes answer 501, as a
// plugin whose device is too old does.
func (p *Plugin) UnsupportedPasskeyGrants() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.pk.unsupported = true
}

// RevokedPasskeyGrants returns the relying party ids revoked on a device.
func (p *Plugin) RevokedPasskeyGrants(deviceID string) []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]string, 0, len(p.pk.revoked[deviceID]))
	for _, pair := range p.pk.revoked[deviceID] {
		rp, _, _ := stringsCut(pair)
		out = append(out, rp)
	}
	return out
}

func stringsCut(s string) (string, string, bool) {
	for i := 0; i < len(s); i++ {
		if s[i] == ' ' {
			return s[:i], s[i+1:], true
		}
	}
	return s, "", false
}

func (p *Plugin) passkeyGrantGate(w http.ResponseWriter, deviceID string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	switch {
	case p.pk.unsupported:
		pluginError(w, http.StatusNotImplemented, "unsupported")
	case p.conns[deviceID] == nil:
		pluginError(w, http.StatusConflict, "not_connected")
	default:
		return false
	}
	return true
}

func (p *Plugin) listPasskeyGrants(w http.ResponseWriter, r *http.Request) {
	p.record(r, nil)
	id := r.PathValue("device")
	if p.passkeyGrantGate(w, id) {
		return
	}
	p.mu.Lock()
	out := map[string]any{"device_id": id, "grants": []any{}, "audit": []any{}}
	for k, v := range p.pk.lists[id] {
		out[k] = v
	}
	if p.pk.persist {
		grants, _ := out["grants"].([]any)
		grants = slices.Clone(grants)
		for _, g := range p.pk.selected[id] {
			grants = append(grants, g)
		}
		audit, _ := out["audit"].([]any)
		audit = slices.Clone(audit)
		for _, a := range p.pk.activity[id] {
			audit = append(audit, a)
		}
		out["grants"], out["audit"] = grants, audit
	}
	p.mu.Unlock()
	answer(w, out)
}

func (p *Plugin) addPasskeyGrant(w http.ResponseWriter, r *http.Request) {
	var body map[string]any
	if json.NewDecoder(r.Body).Decode(&body) != nil {
		pluginError(w, http.StatusBadRequest, "bad_request")
		return
	}
	p.record(r, body)
	id := r.PathValue("device")
	if p.passkeyGrantGate(w, id) {
		return
	}
	p.mu.Lock()
	if p.pk.refuseStatus != 0 {
		status, code := p.pk.refuseStatus, p.pk.refuseCode
		p.mu.Unlock()
		pluginError(w, status, code)
		return
	}
	tok, _ := body["token"].(string)
	if p.pk.persist {
		c, err := passkeygrant.Verify([]ed25519.PublicKey{p.pk.key}, tok, time.Now())
		if err != nil || c.DeviceID != id {
			p.mu.Unlock()
			pluginError(w, http.StatusBadRequest, "refused")
			return
		}
		if c.Scope == passkeygrant.ScopeSelected {
			g := hub.PasskeyGrant{RpID: c.RpID, Origin: c.Origin, Scope: c.Scope, GrantedAt: time.Now().Unix(), Via: c.Via,
				User: c.Sub, Selection: c.Selection, GrantID: c.Nonce, Account: c.Account, Targets: c.Targets,
				AuthTime: c.AuthTime, Verified: passkeygrant.Verified(c)}
			p.pk.selected[id] = append(p.pk.selected[id], g)
			p.recordSelectedPasskeyActivity(id, g, "Permission granted")
		}
	}
	p.pk.tokens[id] = append(p.pk.tokens[id], tok)
	p.mu.Unlock()
	answer(w, map[string]any{"grant": map[string]any{}})
}

func (p *Plugin) revokePasskeyGrant(w http.ResponseWriter, r *http.Request) {
	p.record(r, nil)
	id := r.PathValue("device")
	if p.passkeyGrantGate(w, id) {
		return
	}
	p.mu.Lock()
	p.pk.revoked[id] = append(p.pk.revoked[id], r.PathValue("rp")+" "+r.URL.Query().Get("origin"))
	p.mu.Unlock()
	answer(w, map[string]any{keyRevoked: true})
}

func (p *Plugin) revokeSelectedPasskeyGrant(w http.ResponseWriter, r *http.Request) {
	p.record(r, nil)
	id := r.PathValue("device")
	if p.passkeyGrantGate(w, id) {
		return
	}
	q := r.URL.Query()
	revoked := false
	p.mu.Lock()
	for i, g := range p.pk.selected[id] {
		if g.GrantID != q.Get("grant_id") || g.Origin != q.Get("origin") || g.RpID != r.PathValue("rp") {
			continue
		}
		if !p.pk.pretendRevoke {
			p.pk.selected[id] = slices.Delete(p.pk.selected[id], i, i+1)
			p.recordSelectedPasskeyActivity(id, g, "Permission revoked")
		}
		revoked = true
		break
	}
	p.mu.Unlock()
	answer(w, map[string]any{keyRevoked: revoked})
}

func (p *Plugin) recordSelectedPasskeyActivity(id string, g hub.PasskeyGrant, result string) {
	a := hub.PasskeyAudit{Time: time.Now().UnixMilli(), Site: g.RpID, Origin: g.Origin, Grant: g.GrantID,
		Scope: g.Scope, Result: result, Action: "Settings", Account: g.Account, Targets: g.Targets, User: g.User}
	p.pk.activity[id] = append([]hub.PasskeyAudit{a}, p.pk.activity[id]...)
}

// OpenedPasskeyWindows returns the windows opened on a device, as "rp_id window".
func (p *Plugin) OpenedPasskeyWindows(deviceID string) []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.pk.opened[deviceID])
}

func (p *Plugin) openPasskeyWindow(w http.ResponseWriter, r *http.Request) {
	var body map[string]any
	if json.NewDecoder(r.Body).Decode(&body) != nil {
		pluginError(w, http.StatusBadRequest, "bad_request")
		return
	}
	p.record(r, body)
	id := r.PathValue("device")
	if p.passkeyGrantGate(w, id) {
		return
	}
	window, _ := body["window"].(string)
	p.mu.Lock()
	p.pk.opened[id] = append(p.pk.opened[id], r.PathValue("rp")+" "+window)
	p.mu.Unlock()
	answer(w, map[string]any{"opened": true})
}
