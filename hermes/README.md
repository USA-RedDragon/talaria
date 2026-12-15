# Talaria Hermes (moved)

The agent no longer lives in this repository. Talaria's Hermes Agent is now **[talaria-agent](https://github.com/USA-RedDragon/talaria-agent)**: upstream Hermes Agent by Nous Research (MIT) with the Talaria changes as ordinary commits on top, rebased onto each upstream release. Not affiliated with or endorsed by Nous Research.

The patch series that used to be here (`hermes/patches`, `hermes/upstream`, the Dockerfile and the scripts) was retired when the production instances moved to talaria-agent `v0.23.5-t5`. It stays in this repository's git history; the last commit that has it is the parent of the commit that added this page.

## Image and tags

- Image: `ghcr.io/usa-reddragon/talaria-hermes` (the name did not change).
- Tags: `v<upstream release>-t<n>`, such as `v0.23.5-t5`, then `v0.23.6-t1` after the base moves. The old `v<release>-p<n>` tags are no longer published.
- The git tag and GitHub release of each image are the same name in talaria-agent, for example <https://github.com/USA-RedDragon/talaria-agent/releases/tag/v0.23.5-t5>.
- The install kit pins in `deploy/` and the Flux apps pin one tag with its digest, as before.

## Build it

From a talaria-agent checkout, see its `README.md` and `Dockerfile`:

```sh
git clone https://github.com/USA-RedDragon/talaria-agent
cd talaria-agent
git checkout v0.23.5-t5
docker build -t talaria-hermes:local .
```

Every push to talaria-agent `main` whose checks pass is released as the next `-t<n>`.

## Where changes go

A change to the agent (what used to be a patch here) is a commit in talaria-agent, with its tests; `FORK.md` there describes the commit format, the test list (`.github/talaria-tests.txt`) and how a new upstream release is synced. Open the pull request there, not here.

## What stays in this repository

The hub's contract tests (`TestContractAgainstSource`, `TestListLookupAgainstSource`, `TestClientMethodsAgainstSource`) and the device plugin's tests check the agent's source. Their workflows (`hub-hermes-compat.yaml`, `hermes-compat.yaml`) check out or run talaria-agent at the version shipped in `deploy/charts/talaria/values.yaml`, read by `scripts/hermes-image.sh`. See [Upgrade Hermes](../hub/docs/hermes-upgrade.md).
