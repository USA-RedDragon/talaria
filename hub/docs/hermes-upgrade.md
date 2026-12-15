# Upgrade Hermes (for maintainers)

The Talaria hub and the talaria device plugin depend on Hermes internals: gateway protocol lines, client method names and the Python functions the plugin wraps. A Hermes release can break them. This page tells how to know before the upgrade, and in which order to roll it out.

The hub and the plugin live in the talaria repository; the agent image (`talaria-hermes`) is built from [talaria-agent](https://github.com/USA-RedDragon/talaria-agent), which carries the Talaria changes on top of upstream Hermes. A new agent tag (`v<upstream release>-t<n>`) is checked against the hub and the plugin here.

## How the check works

1. The agent release sends its image pin to `deploy-bump.yaml`, which updates `deploy/charts/talaria/values.yaml` on `main`. `scripts/hermes-image.sh` reads that pin for both compatibility checks and the device late-trace test. Run `deploy/hack/check-sync.sh` to compare the install kits.
2. Changes to the chart run both compatibility workflows on pull requests and pushes to `main`:
   - "Hub Hermes compatibility" checks out the matching talaria-agent tag and runs `TestContractAgainstSource`, `TestListLookupAgainstSource` and `TestClientMethodsAgainstSource` with the exact source directory and version.
   - "Hermes compatibility" runs `scripts/test-plugin.sh` (including contract tests) in the pinned image by digest.
3. Check these results before rolling out the corresponding agent in home-cluster-flux. The chart may already name a newer release than the cluster.

To check a candidate, run either compatibility workflow with the `version` input. To reproduce the default checks from the repository root:

```sh
image=$(bash scripts/hermes-image.sh)
version=${image##*/talaria-hermes:}
version=${version%%@*}
git clone --depth 1 --branch "$version" https://github.com/USA-RedDragon/talaria-agent ./agent-src
HERMES_AGENT_SRC="$PWD/agent-src" HERMES_AGENT_VERSION="$version" go -C hub test -count=1 -v -run 'AgainstSource$' ./internal/gateway/ ./internal/device/
docker run --rm --entrypoint /bin/sh -v "$PWD:/src:ro" -e HERMES_AGENT_SRC=/opt/hermes "$image" /src/scripts/test-plugin.sh
```

## Before you merge the Flux PR

1. Both compatibility checks are green. A red check names the source lines or client methods that changed. Do not merge.
2. Read the Hermes release notes for changes to the gateway WebSocket protocol, the Webapp login, ACP, plugins and the file tools. The tests cover only the lines they pin.
3. If a check is red, fix the hub or the plugin first: update the pinned lines and the code that depends on them, set `HermesVersion` in `hub/internal/gateway/protocol.go` and the Hermes version notes for the plugin to the new release, and release them. Re-run both checks against the proposed release.

## Rollout order

1. If the hub or the plugin changed, release them and roll them out first: the hub (tag `hub/vX.Y.Z`, image `ghcr.io/usa-reddragon/talaria-hub`) in `apps/talaria-hub`, and the talaria image (`ghcr.io/usa-reddragon/talaria`; `hermes-device` up to v0.25.4) used by the `device-plugin` init container and the sandboxes. A version that still works with the old Hermes can go out ahead of it. A version that needs the new Hermes goes in the same Flux commit as the Hermes upgrade.
2. Merge the Hermes PR in home-cluster-flux. Watch both Hermes pods restart and become ready, and check that the hub can still open a chat in each.
3. Update Hermes on each computer that runs `talaria chat`. It refuses a local Hermes that differs from the server's unless given `--allow-version-mismatch`.
