package device_test

import (
	"testing"

	"github.com/USA-RedDragon/talaria/hub/internal/store"
)

func TestPasskeyBindingsOnlyOwnersComputer(t *testing.T) {
	t.Parallel()
	stores(t, func(t *testing.T, st *store.Store) {
		e := setup(t, st)
		id := e.computer(deviceName)
		e.plugin.SetBinding("here", id, "/work")
		e.plugin.SetBinding("other", sandboxID, "/work")
		b, sessions, err := e.a.dev.PasskeyBindings(t.Context(), userAlice, id)
		if err != nil || b != backendID || len(sessions) != 1 || sessions[0] != "here" {
			t.Fatal("wrong bindings", err)
		}
		if _, _, err = e.a.dev.PasskeyBindings(t.Context(), userBob, id); err == nil {
			t.Fatal("wrong owner accepted")
		}
	})
}
