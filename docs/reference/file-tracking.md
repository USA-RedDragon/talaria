# File tracking settings

File tracking is optional; [Files agents create, and file tracking](../guides/file-tracking.md) explains it. This page lists its settings, commands and files.

## Settings

The `fstrack` settings are part of the talaria config ([Computer settings](configuration.md)). `enabled` and `socket` are read by `talaria run`; `mode` and `ring-size-mib` by the service, which `talaria fstrack install` starts with the values of the config of the user who installs it.

| Setting | Env | Default | Meaning |
|---|---|---|---|
| `fstrack.enabled` | `TALARIA_FSTRACK_ENABLED` | `true` | Ask the service which files each command created, when it is installed. `false` turns tracing off for this daemon. |
| `fstrack.socket` | `TALARIA_FSTRACK_SOCKET` | <!-- docgen:const pkg=internal/fstrack name=DefaultSocket -->`/run/talaria-fstrack/fstrack.sock`<!-- /docgen:const --> | The service's socket. |
| `fstrack.mode` | `TALARIA_FSTRACK_MODE` | `auto` | How the service hooks the kernel: `auto` (BPF LSM when the kernel runs it, else fentry), `lsm` or `fentry`. |
| `fstrack.ring-size-mib` | `TALARIA_FSTRACK_RING_SIZE_MIB` | `64` | The kernel buffer for events not read yet, in MiB, a power of two from 1 to 1024. |

## Commands

<!-- docgen:output exec="scripts/cli-usage.sh fstrack" -->
```text
Optional file tracking: exactly which files agent commands create (docs/guides/file-tracking.md)

Usage:
  talaria fstrack [command]

Available Commands:
  install     Install the file tracking service (runs as root; asks first, and asks sudo for your password)
  status      Say whether file tracking is on, and how
  uninstall   Stop and remove the file tracking service

Flags:
  -h, --help[=true|false]   help for fstrack
```
<!-- /docgen:output -->

<!-- docgen:output exec="scripts/cli-usage.sh fstrack install" -->
```text
Install the file tracking service (runs as root; asks first, and asks sudo for your password)

Usage:
  talaria fstrack install [flags]

Flags:
  -h, --help[=true|false]   help for install
  -y, --yes[=true|false]    Do not ask; for scripts
```
<!-- /docgen:output -->

## Files

| Path | What |
|---|---|
| <!-- docgen:const pkg=internal/fstrack name=BinaryPath code=false -->/usr/local/libexec/talaria-fstrack<!-- /docgen:const --> | The root-owned copy of talaria that the service runs |
| <!-- docgen:const pkg=internal/fstrack name=UnitPath code=false -->/etc/systemd/system/talaria-fstrack.service<!-- /docgen:const --> | Its systemd unit |
| <!-- docgen:const pkg=internal/fstrack name=DefaultSocket code=false -->/run/talaria-fstrack/fstrack.sock<!-- /docgen:const --> | Its socket; any user may connect, and the service checks each caller's user |

The unit that `talaria fstrack install` writes:

<!-- docgen:code file=internal/fstrack/install.go symbol=Installer.Unit -->
```go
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
```
<!-- /docgen:code -->

## Limits

- One user may hold at most 1024 watches (running commands) at a time.
- A command's report holds at most <!-- docgen:const pkg=protocol name=MaxTracedPaths code=false -->500<!-- /docgen:const --> created paths, those in your home folder, `~/.cache`, `~/Projects` and the command's folder first; the rest are counted.
- A watch whose daemon went away is dropped after 6 hours, or 10 minutes after its command's scope is gone.
