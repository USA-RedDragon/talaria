// Package extension builds both browser packages from the same sources.
package extension

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
)

//go:embed core/manifest.json core/update.js core/loginguard.js core/psl_rules.js core/psl.js core/background.js core/pagechat.html core/pagechat.js core/pagechat.css core/passkey.html core/passkey.css core/passkey/lib.js core/passkey/authn.js core/passkey/sync.js core/passkey/bg.js core/passkey/shim.js core/passkey/relay.js core/passkey/ui.js core/passkey/popup.js core/icons platform/*/*.js
var sources embed.FS

type target string

// Files is the default Firefox package.
const Files target = "firefox"
const chromium target = "chromium"
const manifestName = "manifest.json"

func (t target) ReadFile(name string) ([]byte, error) {
	if name == "worker.js" || name == "requests.js" {
		return sources.ReadFile("platform/" + string(t) + "/" + name)
	}
	data, err := sources.ReadFile("core/" + name)
	if err != nil || t != chromium || name != manifestName {
		return data, err
	}
	return diagnosticManifest(data)
}

// walk visits the same output paths for writing and hashing. Never package
// tests, or the other target's adapter and browser UI.
func (t target) walk(visit func(string, []byte) error) error {
	for _, root := range []string{"core", "platform/" + string(t)} {
		err := fs.WalkDir(sources, root, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			name := strings.TrimPrefix(path, root+"/")
			if t == chromium && strings.HasPrefix(name, "pagechat.") {
				return nil
			}
			data, err := t.ReadFile(name)
			if err != nil {
				return err
			}
			return visit(name, data)
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// ReleasesURL is where each release publishes the signed extension.
const ReleasesURL = "https://github.com/USA-RedDragon/talaria/releases"

// UpdateURL is the extension's update_url: the update manifest of the latest
// release.
const UpdateURL = ReleasesURL + "/latest/download/updates.json"

var (
	versionRE      = regexp.MustCompile(`^(0|[1-9][0-9]{0,8})(\.(0|[1-9][0-9]{0,8})){0,3}$`)
	versionFieldRE = regexp.MustCompile(`(?m)^(\s*"version":\s*)"[^"]*"`)
)

// BuildFile is the file Write adds with the extension's Build.
const BuildFile = "build.txt"

// Build is a digest of the extension's files with the manifest's version
// left out. Two builds with the same Build run the same code, whatever their
// version: a release that carries an earlier signed extension has the same
// Build as the daemon that ships it.
func Build() string { return build() }

// ChromiumBuild identifies the unpacked diagnostic, independent of Firefox.
func ChromiumBuild() string { return chromium.digest() }

var build = sync.OnceValue(Files.digest) //nolint:gochecknoglobals // computed once from the embedded files

func (t target) digest() string {
	h := sha256.New()
	err := t.walk(func(p string, data []byte) error {
		if p == manifestName {
			data = versionFieldRE.ReplaceAll(data, []byte(`${1}""`))
		}
		_, _ = fmt.Fprintf(h, "%s\x00%d\x00", p, len(data))
		_, _ = h.Write(data)
		return nil
	})
	if err != nil {
		return ""
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// Write writes the extension's files to dir, with the manifest version set
// to version when that is not empty, and BuildFile.
func Write(dir, version string) error {
	return Files.write(dir, version, Build())
}

// WriteChromium writes a fixture-only unpacked extension, not a signed CRX.
func WriteChromium(dir, version string) error {
	return chromium.write(dir, version, ChromiumBuild())
}

func (t target) write(dir, version, build string) error {
	manifest, err := t.manifest(version)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, BuildFile), []byte(build+"\n"), 0o600); err != nil {
		return err
	}
	return t.walk(func(p string, data []byte) error {
		if p == manifestName {
			data = manifest
		}
		dst := filepath.Join(dir, p)
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		return os.WriteFile(dst, data, 0o600)
	})
}

// ErrVersion is returned for a version Firefox and addons.mozilla.org do not
// accept.
var ErrVersion = errors.New("an extension version is one to four dot-separated numbers of up to nine digits without leading zeros")

// ValidVersion reports whether v is a version that addons.mozilla.org signs.
func ValidVersion(v string) bool {
	return versionRE.MatchString(v)
}

// Manifest returns manifest.json with its version set to version, or
// unchanged when version is empty. Only the version line changes.
func Manifest(version string) ([]byte, error) {
	return Files.manifest(version)
}

func (t target) manifest(version string) ([]byte, error) {
	data, err := t.ReadFile(manifestName)
	if err != nil || version == "" {
		return data, err
	}
	if !ValidVersion(version) {
		return nil, fmt.Errorf("%w: %q", ErrVersion, version)
	}
	loc := versionFieldRE.FindSubmatchIndex(data)
	if loc == nil {
		return nil, errors.New("manifest.json has no version line")
	}
	out := make([]byte, 0, len(data)+len(version))
	out = append(out, data[:loc[3]]...)
	out = append(out, '"')
	out = append(out, version...)
	out = append(out, '"')
	out = append(out, data[loc[1]:]...)
	var m struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal(out, &m); err != nil {
		return nil, fmt.Errorf("manifest.json after setting the version: %w", err)
	}
	if m.Version != version {
		return nil, fmt.Errorf("manifest.json has version %q after setting it to %q", m.Version, version)
	}
	return out, nil
}
