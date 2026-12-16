package extension_test

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/USA-RedDragon/talaria/extension"
)

func TestDiagnosticPackage(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"1.2.3", "1.2.4"} {
		dir := t.TempDir()
		if err := extension.WriteChromium(dir, version); err != nil {
			t.Fatal(err)
		}
		read := func(name string) string {
			t.Helper()
			data, err := os.ReadFile(filepath.Join(dir, name))
			if err != nil {
				t.Fatal(err)
			}
			return string(data)
		}
		var m struct {
			MV           int `json:"manifest_version"`
			Key, Version string
			Background   struct {
				Worker string `json:"service_worker"`
			}
			Permissions []string
			Hosts       []string `json:"host_permissions"`
		}
		if err := json.Unmarshal([]byte(read("manifest.json")), &m); err != nil {
			t.Fatal(err)
		}
		if m.MV != 3 || m.Version != version || m.Background.Worker == "" || !slices.Equal(m.Hosts, []string{"http://127.0.0.1/*"}) || slices.Contains(m.Permissions, "webRequestBlocking") {
			t.Fatalf("unexpected manifest: %+v", m)
		}
		key, err := base64.StdEncoding.DecodeString(m.Key)
		if err != nil {
			t.Fatal(err)
		}
		digest := sha256.Sum256(key)
		var id string
		for _, b := range digest[:16] {
			id += string([]byte{'a' + b>>4, 'a' + b&15})
		}
		if id != "ehdkilnabplbcibeojaohdgaohanpgdf" {
			t.Fatal(id)
		}
		if !strings.Contains(read(m.Background.Worker), "background.js") {
			t.Fatal("missing shared entry point")
		}
		if b := strings.TrimSpace(read("build.txt")); len(b) != 16 || b != extension.ChromiumBuild() || b == extension.Build() {
			t.Fatalf("unexpected build %s", b)
		}
	}
}
