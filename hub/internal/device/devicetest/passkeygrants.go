package devicetest

import (
	"encoding/json"
	"net/http"
	"slices"
)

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
	opened map[string][]string
}

func (p *Plugin) mountPasskeyGrants(base string) {
	p.pk = passkeyGrants{tokens: map[string][]string{}, lists: map[string]map[string]any{}, revoked: map[string][]string{}, opened: map[string][]string{}}
	p.gw.Handle("POST "+base+"/devices/{device}/passkey-grants/{rp}/open", http.HandlerFunc(p.openPasskeyWindow), true)
	p.gw.Handle("GET "+base+"/devices/{device}/passkey-grants", http.HandlerFunc(p.listPasskeyGrants), true)
	p.gw.Handle("POST "+base+"/devices/{device}/passkey-grants", http.HandlerFunc(p.addPasskeyGrant), true)
	p.gw.Handle("DELETE "+base+"/devices/{device}/passkey-grants/{rp}", http.HandlerFunc(p.revokePasskeyGrant), true)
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
	list, ok := p.pk.lists[id]
	p.mu.Unlock()
	if !ok {
		list = map[string]any{"grants": []any{}, "audit": []any{}}
	}
	out := map[string]any{"device_id": id}
	for k, v := range list {
		out[k] = v
	}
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
	answer(w, map[string]any{"revoked": true})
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
