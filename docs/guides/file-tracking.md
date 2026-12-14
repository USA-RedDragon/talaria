# Files agents create, and file tracking

Agents make files: build output, clones, scratch folders, downloads. Talaria keeps a list of what each chat's agents made, so that the agent can clean up after itself and you can see what is left. This page explains what is on that list, how Talaria knows, and how to turn on the optional file tracking service that makes the list exact.

## What Talaria keeps track of, and why

For each chat, Talaria keeps a list of the files and folders that chat's agents (the chat and its subagents) created on your computers. The list is used for three things.

- **Cleaning up without approval cards.** An agent may delete something on its own chat's list without asking you. Anything else it wants to delete still needs your approval.
- **Finishing cleanly.** Before an agent says it is done, it decides about every item on its list that still exists: it deletes it, or keeps it and says why. It cannot finish until each one has a decision. Nothing is ever deleted for it automatically.
- **The Leftovers page.** In the hub, the Leftovers page lists what agents kept, grouped by chat, biggest first. You can delete or keep each item there, or press **Tidy up** to have that chat review its files again.

Only things a chat's own agents made are on its list. Something you, another chat, a build or another program made is never on it, so an agent never deletes it without asking.

## How Talaria knows who made a file

Talaria has three ways to learn that an agent made something. Each is evidence; anything without evidence is not on the list.

| Source | What it sees | What it cannot see |
|---|---|---|
| The agent's file tools (write, patch) | Every file they write | Nothing a command makes |
| The command's own words (the fallback) | The paths a command names in a known pattern: `mkdir`, `git clone` and `git worktree add`, `-o` and `--output`, `>` redirects, `mktemp`, `docker volume create` | A file made by a script, a build, an installer, or any program that picks its own path |
| The file tracking service (optional) | Every file and folder the command's own processes create, including its children, background jobs and `sudo` children | Files made outside agent commands; computers without the service |

The file tools are always on. Without the file tracking service, commands are counted by their words only: that is safe (nothing anyone else made is ever counted) but it misses what a script or build creates.

With the service, Talaria asks the kernel instead. Each agent command runs in a systemd scope of its own, and the service records which paths the processes in that scope create, as they create them. Talaria keeps the top of each new tree: a new folder stands for everything inside it. A file a command only changes (a file that existed before, rewritten or replaced) is not counted as created. A file that was created and then removed again by the same command is not counted either.

### Work a command hands to systemd

`systemd-run --user` asks your user manager to start the work as a unit of its own, in a cgroup outside the command's scope, and then returns. The kernel tells the service about every cgroup made while a command is watched. The service keeps a new unit only when a watched `systemd-run` proves it started it: the `--unit` name it was run with, a pipe or terminal it shares with the unit's process (`--pipe`, `--pty`), or, for `systemd-run --scope`, the `systemd-run` process itself moving into the new scope. Then:

- the files the unit's processes create count as the command's, also after `systemd-run` has returned, until the unit ends (at most 24 hours);
- the daemon records the unit as started by the chat that ran the command, in `owners/units/` of its state folder, with the id of the unit's cgroup. A unit of the same name started again later has another cgroup and is not covered. The record goes when the unit is gone.

So an agent can stop a unit it started and delete what the unit wrote without asking, and a unit you or another chat started stays someone else's.

Docker: a container started with `docker run` counts when the command named it (`--name`) or bind-mounts a folder it names. Work the docker daemon or a buildx builder does in its own long-running cgroup is not counted. A `docker buildx build -o type=local,dest=...` export is written by the `docker` client, so it counts when the client runs in the command or in a unit the command started.

So that tool caches do not fill the list, a traced path is kept when it is directly in your home folder, `~/.cache`, `~/Projects` or the chat's folder, or when the command names it. A new folder deep inside, say, `~/.cache/go-build` is left out.

## What is never tracked or attributed

- Files that you, your editor, other programs or other chats create, even in the same folder at the same moment. Each command has its own scope, and the service watches only that scope.
- Another chat's files. Each chat has its own list, and an agent may delete without asking only from its own chat's list.
- File contents. Talaria records paths, sizes and who created them, never what is in a file.
- Anything on a computer you have not paired.
- Files made by the Talaria daemon itself.

## Turn on file tracking

File tracking is optional and off until you install it on a computer. Nothing installs it for you: not setup, not pairing and not updates.

```sh
talaria fstrack install
```

It explains what it will do and asks before it does anything. Then it asks `sudo` for your password, because the service runs as root. For scripts, `talaria fstrack install --yes` skips the question.

It does three things, and changes nothing else:

1. It copies the talaria program to <!-- docgen:const pkg=internal/fstrack name=BinaryPath -->`/usr/local/libexec/talaria-fstrack`<!-- /docgen:const -->, owned by root, so the copy in your home folder never runs as root.
2. It writes the systemd unit <!-- docgen:const pkg=internal/fstrack name=UnitPath -->`/etc/systemd/system/talaria-fstrack.service`<!-- /docgen:const -->.
3. It runs `systemctl daemon-reload` and `systemctl enable --now talaria-fstrack.service`.

Running it again changes nothing when everything is current. Once it is installed, `talaria update` also updates the service, with `sudo`; it never installs it on a computer that does not have it.

The service also restarts itself when its binary is replaced (by `talaria update` or `talaria fstrack install`, or by a run that was cut short after copying the file), so a new release takes effect without `systemctl restart` or a reboot. It checks every 10 seconds, waits until no command is being tracked, and gives up waiting after 30 minutes; the restart only drops the file lists of commands still running at that moment, and systemd starts the new binary 5 seconds later. A service installed before this release does not have the check yet: run `sudo systemctl restart talaria-fstrack` once (or `sudo talaria fstrack install --yes`, which restarts it when the binary changed); every update after that is picked up on its own.

To remove it:

```sh
talaria fstrack uninstall
```

That stops the service and removes the program copy and the unit. Talaria then works as before.

### What the service does and does not do

The service loads small eBPF programs into the kernel, once for every user of the computer. They watch only the cgroups (systemd scopes) that a Talaria daemon registers, and only one registration per command.

- A user's daemon may register only scopes under that user's own systemd manager (`user@<uid>.service`). The service checks the caller's user with the kernel (`SO_PEERCRED`), so one user cannot watch another user's processes.
- It reports paths only to the daemon that registered the scope, once the command has ended.
- It never deletes, reads or changes a file, and has no network access.
- It keeps paths in memory only until the command's report is read, and writes no paths to its log.

### Kernel requirements

The service needs Linux with:

- kernel 5.17 or later, with BTF (`/sys/kernel/btf/vmlinux`, from `CONFIG_DEBUG_INFO_BTF`), as all current major distributions ship;
- cgroup v2 and a systemd user manager, so that each command gets a scope of its own (`talaria run` logs "Each command runs in a systemd scope of its own").

It picks how to hook the kernel by itself:

1. **BPF LSM**, when the kernel runs the `bpf` security module (`bpf` is listed in `/sys/kernel/security/lsm`). This is the preferred mode.
2. **fentry** on the same kernel security functions, when it does not. It sees the same operations.
3. **Unavailable**, when neither loads (for example no BTF). The service keeps running and tells each daemon why, and commands are counted by their words as before.

Talaria does not change kernel settings, boot options or modules. Enabling the `bpf` security module is a boot option (`lsm=...,bpf`) you can choose to set; fentry works without it.

## Files owned by root, and sudo

The service also sees what a command's `sudo` children create. Such a file or folder belongs to root, and the agent's own user cannot delete it. The agent's leftovers tool reports it as "root-owned, needs sudo" and never runs `sudo` itself. The agent can delete it with `sudo rm -rf -- <path>`, which needs no approval card because the path is on its chat's list, or keep it with a reason. If `sudo` asks for a password the agent cannot give, it keeps the item and you see it on the Leftovers page.

## Privacy

Talaria records paths, sizes and the user that created each one, never file contents. The list for each chat is kept on your Talaria server, with the chat. The service on your computer holds a command's paths only until it hands them to your daemon.

## Troubleshooting

`talaria status` (or `talaria fstrack status`) prints one line about file tracking:

| Line | Meaning |
|---|---|
| `file tracking: off (opt in with talaria fstrack install)` | The service is not installed. Commands are counted by their words. |
| `file tracking: on (lsm, service v...)` | The service runs and commands are traced. |
| `file tracking: unavailable on this kernel (...)` | The service runs but could not load its programs; the reason says why. |
| `file tracking: installed but not answering (...)` | The unit is there but the service does not answer. |
| `file tracking: the service runs, but fstrack.enabled is false ...` | You turned it off for this daemon in its config. |

The service's log is in the journal:

```sh
journalctl -u talaria-fstrack
```

Your daemon logs "File tracking service connected" with the mode once it reaches the service. A command that could not be traced runs anyway, untraced. When the kernel had to drop events (a very busy command), that command's report is marked incomplete and Talaria also counts the paths its words name.

The settings are in [File tracking settings](../reference/file-tracking.md).
