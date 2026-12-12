package fstrack

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
)

// Where talaria fstrack install puts the service. The binary is a
// root-owned copy of talaria, so that the user's own (writable) copy never
// runs as root.
const (
	BinaryPath = "/usr/local/libexec/talaria-fstrack"
	UnitPath   = "/etc/systemd/system/talaria-fstrack.service"
	UnitName   = "talaria-fstrack.service"
)

// Installer installs and removes the service. Root prefixes every path,
// for tests; "" is the real root.
type Installer struct {
	Root string
	// Exe is the talaria binary to install.
	Exe string
	// Systemctl runs systemctl with args.
	Systemctl func(args ...string) error
	// Mode and RingSizeMiB go on the service's command line.
	Mode        string
	RingSizeMiB uint32
}

func (in *Installer) path(p string) string { return filepath.Join(in.Root, p) }

// Unit is the systemd unit of the service.
func (in *Installer) Unit() string {
	return fmt.Sprintf(`# Written by talaria fstrack install; talaria fstrack uninstall removes it.
[Unit]
Description=Talaria file tracking: which files your agent commands create
Documentation=https://github.com/USA-RedDragon/talaria/blob/main/docs/guides/file-tracking.md

[Service]
Type=simple
ExecStart=%s fstrack serve --fstrack.mode=%s --fstrack.ring-size-mib=%d
Restart=on-failure
RestartSec=5s
RuntimeDirectory=talaria-fstrack
RuntimeDirectoryMode=0755
NoNewPrivileges=yes
ProtectSystem=strict
ProtectHome=yes
PrivateTmp=yes
PrivateNetwork=yes
ProtectKernelModules=yes
ProtectControlGroups=yes
RestrictAddressFamilies=AF_UNIX
CapabilityBoundingSet=CAP_BPF CAP_DAC_READ_SEARCH CAP_PERFMON CAP_SYS_ADMIN CAP_SYS_PTRACE CAP_SYS_RESOURCE
LockPersonality=yes

[Install]
WantedBy=multi-user.target
`, BinaryPath, in.Mode, in.RingSizeMiB)
}

// Explain writes what Install does, before it asks.
func (in *Installer) Explain(w io.Writer) {
	_, _ = fmt.Fprintf(w, `File tracking tells Talaria exactly which files and folders each agent
command creates, so an agent can clean up what it made without an approval
card, and nothing anyone else made is ever counted as the agent's.

It is a small service that runs as root, because only root can load the
kernel (eBPF) programs it uses. It watches only the commands that your own
Talaria daemon registers, and only under your own user's systemd manager.
It records paths, never file contents. It never deletes anything.

This will:
  1. copy %s to %s (owned by root)
  2. write %s
  3. run systemctl daemon-reload and systemctl enable --now %s

talaria fstrack uninstall removes all of it. Without the service, Talaria
works as before, from the file tools and the paths a command names.
`, in.Exe, BinaryPath, UnitPath, UnitName)
}

// Installed reports whether the service's unit is there.
func (in *Installer) Installed() bool {
	_, err := os.Stat(in.path(UnitPath))
	return err == nil
}

// writeIfChanged writes data to path with perm and reports whether it
// changed anything.
func writeIfChanged(path string, data []byte, perm fs.FileMode) (bool, error) {
	if old, err := os.ReadFile(path); err == nil && bytes.Equal(old, data) {
		if fi, err := os.Stat(path); err == nil && fi.Mode().Perm() == perm {
			return false, nil
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return false, err
	}
	tmp := path + ".new"
	if err := os.WriteFile(tmp, data, perm); err != nil { //nolint:gosec // path is one of the fixed paths above
		return false, err
	}
	if err := os.Chmod(tmp, perm); err != nil {
		return false, err
	}
	return true, os.Rename(tmp, path)
}

// Install puts the binary and the unit in place and starts the service,
// restarting it when anything changed. It reports whether anything
// changed. Running it again changes nothing.
func (in *Installer) Install() (bool, error) {
	bin, err := os.ReadFile(in.Exe)
	if err != nil {
		return false, err
	}
	binChanged, err := writeIfChanged(in.path(BinaryPath), bin, 0o755)
	if err != nil {
		return false, err
	}
	unitChanged, err := writeIfChanged(in.path(UnitPath), []byte(in.Unit()), 0o644)
	if err != nil {
		return false, err
	}
	if unitChanged {
		if err := in.Systemctl("daemon-reload"); err != nil {
			return true, err
		}
	}
	if err := in.Systemctl("enable", "--now", UnitName); err != nil {
		return true, err
	}
	if binChanged || unitChanged {
		if err := in.Systemctl("restart", UnitName); err != nil {
			return true, err
		}
	}
	return binChanged || unitChanged, nil
}

// Uninstall stops the service and removes what Install put in place.
func (in *Installer) Uninstall() error {
	if in.Installed() {
		if err := in.Systemctl("disable", "--now", UnitName); err != nil {
			return err
		}
	}
	var errs []error
	removed := false
	for _, p := range []string{UnitPath, BinaryPath} {
		err := os.Remove(in.path(p))
		if err == nil && p == UnitPath {
			removed = true
		}
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	if removed {
		errs = append(errs, in.Systemctl("daemon-reload"))
	}
	return errors.Join(errs...)
}
