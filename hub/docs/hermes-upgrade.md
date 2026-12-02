# Upgrade Hermes (for maintainers)

The Talaria hub and the talaria device plugin depend on Hermes internals: gateway protocol lines, client method names and the Python functions the plugin wraps. A Hermes release can break them. This page tells how to know before the upgrade, and in which order to roll it out.

The hub and the plugin live in the talaria repository; the agent image (`talaria-hermes`) is built from [talaria-agent](https://github.com/USA-RedDragon/talaria-agent), which carries the Talaria changes on top of upstream Hermes. A new agent tag (`v<upstream release>-t<n>`) is checked against the hub and the plugin here.

## How the check works

1. Renovate opens a PR in the talaria repository for each new talaria-agent tag, as soon as it is out. The PRs never merge on their own:
   - It changes `HERMES_VERSION` in `.github/workflows/hub-hermes-compat.yaml` and in `.github/workflows/hermes-compat.yaml`.
2. The workflows run on that PR:
   - "Hub Hermes compatibility", check "Hermes contract": clones talaria-agent at that tag and runs `TestContractAgainstSource` and `TestClientMethodsAgainstSource` with `HERMES_AGENT_SRC` and `HERMES_AGENT_VERSION` set.
   - "Hermes compatibility", check "Hermes plugin": runs `scripts/test-plugin.sh` (all plugin tests, contract tests included) inside `ghcr.io/usa-reddragon/talaria-hermes` at that tag.
3. The install kit in `deploy/` is not Renovate's: talaria-agent's release sends the new tag to this repository, and `deploy-bump.yaml` pins it on `main` and tags the next all-in-one image at once, before the compatibility PR above is merged. Check the pins with `deploy/hack/check-sync.sh`; `deploy/hack/pin.sh hermes <tag>` moves one by hand and refuses a lower tag.
4. Renovate then opens the upgrade PR in home-cluster-flux. It changes every Hermes image in `apps/hermes` and `apps/hermes-kittykat`. It never merges on its own.

To check any release by hand, run the workflow from the Actions tab with the `version` input, or run the tests locally from the repository root:

```sh
git clone --depth 1 --branch v0.23.5-t5 https://github.com/USA-RedDragon/talaria-agent <dir>
cd hub
HERMES_AGENT_SRC=<dir> HERMES_AGENT_VERSION=v0.23.5-t5 go test -count=1 -v -run 'AgainstSource$' ./internal/gateway/ ./internal/device/
```

## Before you merge the Flux PR

1. Both compatibility checks are green. A red check names the source lines or client methods that changed. Do not merge.
2. Read the Hermes release notes for changes to the gateway WebSocket protocol, the Webapp login, ACP, plugins and the file tools. The tests cover only the lines they pin.
3. If a check is red, fix the hub or the plugin first: update the pinned lines and the code that depends on them, set `HermesVersion` in `hub/internal/gateway/protocol.go` and the Hermes version notes for the plugin to the new release, and release them. Then rebase the Renovate PRs so the checks run again.

## Rollout order

1. If the hub or the plugin changed, release them and roll them out first: the hub (tag `hub/vX.Y.Z`, image `ghcr.io/usa-reddragon/talaria-hub`) in `apps/talaria-hub`, and the talaria image (`ghcr.io/usa-reddragon/talaria`; `hermes-device` up to v0.25.4) used by the `device-plugin` init container and the sandboxes. A version that still works with the old Hermes can go out ahead of it. A version that needs the new Hermes goes in the same Flux commit as the Hermes upgrade.
2. Merge the Hermes PR in home-cluster-flux. Watch both Hermes pods restart and become ready, and check that the hub can still open a chat in each.
3. Update Hermes on each computer that runs `talaria chat`. It refuses a local Hermes that differs from the server's unless given `--allow-version-mismatch`.
4. Merge the compatibility PRs, so `HERMES_VERSION` records the release now in use.
