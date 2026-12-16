package device

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/USA-RedDragon/talaria/hub/internal/hub"
	"github.com/USA-RedDragon/talaria/hub/internal/store"
)

// keyVersion is the JSON key the vault API names the vault's version under.
const keyVersion = "version"

// codeVaultConflict is the error code of a stale-version vault write.
const codeVaultConflict = "version_conflict"

// keyError is the JSON key an API error's code travels under.
const keyError = "error"

// passkeyVaultStore is the part of the store the vault endpoints need. The
// hub keeps only the end-to-end-encrypted blob.
type passkeyVaultStore interface {
	PasskeyVault(ctx context.Context, user string) (int64, string, error)
	PutPasskeyVault(ctx context.Context, user string, ifVersion int64, vault string) error
}

// vaultOf returns the store's passkey vault, or nil when it keeps none.
func vaultOf(s hub.DeviceStore) passkeyVaultStore {
	if v, ok := s.(passkeyVaultStore); ok {
		return v
	}
	return nil
}

// handlePasskeyVaultGet answers with the device's user's end-to-end-encrypted
// passkey vault and its version. The hub stores the vault as an opaque blob;
// only the user's extensions can decrypt it.
func (s *Server) handlePasskeyVaultGet(w http.ResponseWriter, r *http.Request) {
	if s.vault == nil {
		apiError(w, http.StatusNotImplemented, "unsupported", "this hub does not keep passkey vaults")
		return
	}
	d := deviceFrom(r)
	version, vault, err := s.vault.PasskeyVault(r.Context(), d.User)
	if err != nil {
		s.log.Error("read the passkey vault", "user", d.User, "error", err.Error())
		apiError(w, http.StatusServiceUnavailable, codeInternal, "the hub could not read the passkey vault")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{keyVersion: version, "vault": vault})
}

// handlePasskeyVaultPut stores the device's user's vault when If-Match still
// names the hub's version, so two devices can never overwrite each other: a
// stale version is a 409 with the current one, and the caller pulls, merges
// and retries.
func (s *Server) handlePasskeyVaultPut(w http.ResponseWriter, r *http.Request) {
	if s.vault == nil {
		apiError(w, http.StatusNotImplemented, "unsupported", "this hub does not keep passkey vaults")
		return
	}
	d := deviceFrom(r)
	ifMatch := strings.Trim(r.Header.Get("If-Match"), `"`)
	version, err := strconv.ParseInt(ifMatch, 10, 64)
	if err != nil || version < 0 {
		apiError(w, http.StatusBadRequest, codeBadRequest, "If-Match must name the vault version")
		return
	}
	var body struct {
		Vault string `json:"vault"`
	}
	if !decodeBody(r, &body) {
		apiError(w, http.StatusBadRequest, codeBadRequest, "the body must be {\"vault\": <string>}")
		return
	}
	if !store.ValidPasskeyVault(body.Vault) {
		apiError(w, http.StatusRequestEntityTooLarge, codeBadRequest, "the passkey vault is too large")
		return
	}
	if err := s.vault.PutPasskeyVault(r.Context(), d.User, version, body.Vault); err != nil {
		if errors.Is(err, store.ErrVaultConflict) {
			cur, _, _ := s.vault.PasskeyVault(r.Context(), d.User)
			writeJSON(w, http.StatusConflict, map[string]any{keyError: codeVaultConflict, keyVersion: cur})
			return
		}
		s.log.Error("write the passkey vault", "user", d.User, "error", err.Error())
		apiError(w, http.StatusServiceUnavailable, codeInternal, "the hub could not write the passkey vault")
		return
	}
	cur, _, err := s.vault.PasskeyVault(r.Context(), d.User)
	if err != nil {
		apiError(w, http.StatusServiceUnavailable, codeInternal, "the hub could not read the passkey vault")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{keyVersion: cur})
}
