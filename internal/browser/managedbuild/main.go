// Command managedbuild assembles the CI fixture only. The released CLI
// deliberately cannot emit this variant or the broker's test driver.
package main

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io/fs"
	"log"
	"net/url"
	"os"
	"path/filepath"

	"github.com/USA-RedDragon/talaria/extension"
)

func main() {
	if len(os.Args) != 4 {
		log.Fatal("usage: managedbuild OUTDIR VERSION UPDATE_URL")
	}
	if err := build(os.Args[1], os.Args[2], os.Args[3]); err != nil {
		log.Fatal(err)
	}
}

func build(dir, version, update string) error {
	u, err := url.Parse(update)
	if err != nil || u.Scheme != "https" || (u.Hostname() != "localhost" && u.Hostname() != "127.0.0.1") || u.User != nil {
		return fmt.Errorf("need a loopback HTTPS update fixture")
	}
	if err := extension.WriteChromium(dir, version); err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	for name, src := range map[string]string{"requests.js": "extension/platform/firefox/requests.js", "worker.js": "extension/platform/managed/worker.js", "blocker.js": "internal/browser/firefoxtest/testdata/blocker.js"} {
		data, err := os.ReadFile(src)
		if err != nil {
			return err
		}
		if err := root.WriteFile(name, data, 0600); err != nil {
			return err
		}
	}
	const manifest = "manifest.json"
	data, err := root.ReadFile(manifest)
	if err != nil {
		return err
	}
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		return err
	}
	delete(m, "key") // The ephemeral CRX signing key determines the ID.
	m["description"] = "Talaria managed CI fixture"
	m["update_url"] = update
	m["minimum_chrome_version"] = "159"
	m["permissions"] = []string{"nativeMessaging", "tabs", "tabGroups", "scripting", "storage", "alarms", "webNavigation", "webRequest", "webRequestBlocking"}
	m["host_permissions"] = []string{"<all_urls>"}
	data, err = json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	if err := root.WriteFile(manifest, data, 0600); err != nil {
		return err
	}
	// Hash the files actually sent to the packer, including the test driver
	// and update origin, independent of the package's numeric version.
	digest := sha256.New()
	err = fs.WalkDir(root.FS(), ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || name == extension.BuildFile {
			return err
		}
		b, err := root.ReadFile(filepath.FromSlash(name))
		if err != nil {
			return err
		}
		if name == manifest {
			m["version"] = ""
			b, err = json.MarshalIndent(m, "", "  ")
			if err != nil {
				return err
			}
		}
		_, _ = fmt.Fprintf(digest, "%s\x00%d\x00", name, len(b))
		_, _ = digest.Write(b)
		return nil
	})
	if err != nil {
		return err
	}
	return root.WriteFile(extension.BuildFile, fmt.Appendf(nil, "%x\n", digest.Sum(nil)[:8]), 0600)
}
