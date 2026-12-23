# Container images

Every install uses these images, pinned by digest. The compose file, the Helm chart and the all-in-one
Dockerfile pin the same versions (`deploy/hack/check-sync.sh` checks it in CI, and `deploy/hack/pin.sh` moves a
pin in all of them), and the chart's `appVersion` is the hub release it pins. Each release of the hub, talaria, the
sandbox or the agent image moves these pins on `main` by itself and publishes a new all-in-one image
([how](all-in-one.md#releases-update-the-install-kit-and-the-image)).

<!-- docgen:output exec="grep -oE '(ghcr\.io|docker\.io)/[a-z0-9./_-]+:[A-Za-z0-9._-]+' deploy/compose/compose.yaml | sort -u" -->
```text
docker.io/library/caddy:2.10-alpine
docker.io/ollama/ollama:0.40.16
docker.io/searxng/searxng:2026.11.13-8a53a6aa5
ghcr.io/usa-reddragon/talaria-hermes:v0.23.5-t151
ghcr.io/usa-reddragon/talaria-hub:v0.26.221
ghcr.io/usa-reddragon/talaria-sandbox:v0.32.73
ghcr.io/usa-reddragon/talaria:v0.32.73
```
<!-- /docgen:output -->

| Image | What it is | Public |
| ----- | ---------- | ------ |
| `ghcr.io/usa-reddragon/talaria-hub` | The hub | Yes |
| `ghcr.io/usa-reddragon/talaria-hermes` | Talaria Hermes: Hermes Agent as built by [talaria-agent](https://github.com/USA-RedDragon/talaria-agent) | Yes |
| `ghcr.io/usa-reddragon/talaria` | The `talaria` binary; the chart and compose copy the device plugin out of it | Yes |
| `ghcr.io/usa-reddragon/talaria-sandbox` | The sandbox | Yes |
| `docker.io/library/caddy` | The web front of compose (HTTPS, and holding requests while the agent starts); the all-in-one image carries its binary. The Helm chart does not use it | Yes |
| `docker.io/searxng/searxng` | SearXNG, the agent's web search ([Web search](reference.md#web-search)) | Yes |
| `ghcr.io/usa-reddragon/talaria-aio` | The all-in-one image (Unraid, TrueNAS, `docker run`) | Yes |

Optional parts (compose profiles): `docker.io/ollama/ollama`.

Every image is public; no install needs a registry login.

Talaria Hermes and the all-in-one image are built on Hermes Agent by Nous Research (MIT). Not affiliated with or
endorsed by Nous Research. Both carry the licenses and this notice in `/usr/share/doc/talaria-hermes/` (and
`/usr/share/doc/talaria-aio/` in the all-in-one image).

Both are signed keyless with cosign. Verify with:

```bash
cosign verify ghcr.io/usa-reddragon/talaria-hermes:<tag> \
  --certificate-identity-regexp '^https://github.com/USA-RedDragon/' \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
cosign verify ghcr.io/usa-reddragon/talaria-aio:<tag> \
  --certificate-identity-regexp '^https://github.com/USA-RedDragon/' \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
```

The `talaria` and `talaria-sandbox` images are not cosign-signed. They carry a GitHub build attestation, made by
the release workflow and stored next to the image in GHCR. Verify one with:

```bash
gh attestation verify oci://ghcr.io/usa-reddragon/talaria:<tag> --repo USA-RedDragon/talaria
```

([Releases and verification](../releases.md) says what is attested.) The hub image, `talaria-hub`, has neither a
signature nor an attestation, so pin it by digest, as the install files do.

## Another Hermes image

Point `TALARIA_HERMES_IMAGE` (compose) or `images.hermes` (Helm) at another image, such as one you built, a
mirror, or stock Hermes (`docker.io/nousresearch/hermes-agent:v0.23.1`). With stock Hermes, Talaria works with
fewer features: no zero-downtime updates, no per-device session lists, and other fixes are missing. Set
`hermes.rolling.enabled=false` in Helm with stock Hermes. This combination is not tested.
