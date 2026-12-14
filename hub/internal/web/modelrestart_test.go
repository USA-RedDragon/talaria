package web_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway"
)

// A model pick that Hermes refuses as replaced by a newer one is a 409 the
// page can show, never a 502 from the hub.
func TestSetModelSupersededIsAConflictNotA502(t *testing.T) {
	t.Parallel()
	e := setup(t)
	c := client(t)
	m := login(t, e, c)
	e.gw.RefuseCalls(gateway.MethodMutate, gateway.ReasonPickSuperseded)
	var out map[string]any
	s := apiJSON(t, c, http.MethodPost, e.url+pathS1+"/model", m.CSRF,
		map[string]any{fieldProv: provLocal, keyModel: modelBig, fieldConfirm: "tok-big", "request_id": "act-1"}, &out)
	if s != http.StatusConflict || !strings.Contains(errText(out), "Pick the model again") {
		t.Fatalf("superseded pick = %d %v, want 409", s, out)
	}
}
