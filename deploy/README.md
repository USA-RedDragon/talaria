# Talaria install kit

Install Talaria on your own server: the hub (web app and Telegram bot, with its own accounts), the agent (Hermes Agent with
the Talaria patches), and a sandbox for the agent's commands. Every secret and key is made for you on the first
start; the first person who opens Talaria makes the admin account.

Talaria is built on Hermes Agent by Nous Research (MIT). Not affiliated with or endorsed by Nous Research.

| You have | Use | Guide |
| -------- | --- | ----- |
| A Linux host with Docker | Docker Compose, [`compose/`](compose) | [Docker Compose](../docs/deploy/compose.md) |
| A Kubernetes cluster | Helm chart [`charts/talaria`](charts/talaria) | [Kubernetes](../docs/deploy/helm.md) |
| Any Docker host, to look around | All-in-one container, [`aio/`](aio) | [All-in-one image](../docs/deploy/all-in-one.md) |
| Unraid | All-in-one container, [`aio/unraid`](aio/unraid) | [Unraid](../docs/deploy/unraid.md) |
| TrueNAS SCALE 24.10 or later | All-in-one container, [`aio/truenas`](aio/truenas) | [TrueNAS](../docs/deploy/truenas.md) |

## Quick start (Docker Compose)

```bash
mkdir talaria && cd talaria
curl -fsSL https://github.com/USA-RedDragon/talaria/archive/refs/heads/main.tar.gz \
  | tar -xz --strip-components=3 talaria-main/deploy/compose
cp .env.example .env
docker compose up -d --wait
docker compose logs init
```

Open the address it prints right away and make your account on the setup page (the first visitor becomes the
admin). Then click **Connect a model** in the chat area, or pick a model and provider with the agent's own setup
command:

```bash
docker compose exec -u hermes hermes hermes model
```

To look around without a provider, set `COMPOSE_PROFILES=demo` in `.env`, run `docker compose up -d --wait` and
pick `talaria-demo` there ([Step 4](../docs/deploy/compose.md#step-4-connect-a-model)).

All guides: https://usa-reddragon.github.io/talaria/

## What is here

- `compose/`: the Docker Compose install and its setup scripts (`compose/files`).
- `charts/talaria/`: the Helm chart, built on the bjw-s common library (packaged in `charts/talaria/charts/`).
  It carries copies of `compose/files/hermes-init.py`, `demo-llm.py` and `searxng/settings.yml`;
  `hack/check-sync.sh` checks that they match, that every kit pins the same images, and that the chart's
  `appVersion` is the hub release it pins.
- `hack/pin.sh`: pins an image release in every kit at once, such as `hack/pin.sh hub v0.26.71` (the hub also
  moves the chart's `appVersion`), and never to a lower version. `.github/workflows/deploy-bump.yaml` runs it after
  every release of the hub, talaria, the sandbox and talaria-agent, commits the result to `main` and tags the next
  all-in-one image (see [All-in-one image](../docs/deploy/all-in-one.md)); Renovate keeps only third-party images.
- `hack/bump-pins.sh`: the pin step of that workflow, for lines `component=tag@digest`; `hack/resolve-pins.sh` prints the lines for the newest published release of each image.
- `aio/`: the all-in-one image (`aio/Dockerfile`, build context `deploy/`), with the Unraid template and the
  TrueNAS app file. A tag `aio/vX.Y.Z` publishes `ghcr.io/usa-reddragon/talaria-aio:vX.Y.Z`.
- `searxng/`: the SearXNG settings for the agent's web search (the source of the copies in `compose/files` and the chart).
- `hack/smoke.py`: logs in, chats and runs a command in the sandbox against a running install with the demo
  model.

The settings reference in [docs/deploy/reference.md](../docs/deploy/reference.md) is generated from these files
by docgen; run `go run github.com/USA-RedDragon/docgen@<version in .github/workflows/docs.yaml> update` at the
repository root after you change them.
