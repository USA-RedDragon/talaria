# syntax=docker/dockerfile:1@sha256:572cebbc2b15e6f84c077742952674889cb63cd5e9b80abdffcbe587b6f19183
# Talaria all-in-one: the hub, Hermes and the sandbox in one container, for Unraid, TrueNAS and
# anyone who wants a single container. Build from the repository root:
#   docker build -f deploy/aio/Dockerfile -t talaria-aio deploy
# Design and trade-offs: https://usa-reddragon.github.io/talaria/deploy/all-in-one.html
# Built on Hermes Agent by Nous Research (MIT). Not affiliated with or endorsed by Nous Research.

ARG HERMES_IMAGE=ghcr.io/usa-reddragon/talaria-hermes:v0.23.5-t45@sha256:d292b3738d6e499431423ca9a61912543066e6b411a2b71842ddeaa49cff408b
ARG HUB_IMAGE=ghcr.io/usa-reddragon/talaria-hub:v0.26.175@sha256:8de1721fb81a779a58c4203e80ba6e8ed6fdaf0ce1f3221fafa238d05a146e46
ARG DEVICE_IMAGE=ghcr.io/usa-reddragon/talaria:v0.32.34@sha256:02a98a2202f4b51826f1855cef096782d7ce352a7994c07ed772f1fa37263163
# SearXNG, the agent's web search: its code and package versions come from this image
ARG SEARXNG_IMAGE=docker.io/searxng/searxng:2026.11.13-8a53a6aa5@sha256:82b222dd1854c43241874874fbc985006556230804dc819ef2a639eeb574d0e2
ARG CADDY_IMAGE=docker.io/library/caddy:2.11-alpine@sha256:003a97808e781aa9f7e75cc2f43d34d461099031faf5e20faefb9f61126836f0

FROM ${HUB_IMAGE} AS hub
FROM ${DEVICE_IMAGE} AS device
FROM ${CADDY_IMAGE} AS caddy
FROM ${SEARXNG_IMAGE} AS searxng-upstream

# SearXNG's Python packages, the exact set and versions of the upstream image (which is built on musl), installed
# for this image's Python into a venv of their own
FROM ${HERMES_IMAGE} AS searxng
USER root
COPY --from=searxng-upstream /usr/local/searxng/.venv/lib/ /tmp/upstream-lib/
RUN set -eu; \
    find /tmp/upstream-lib -maxdepth 3 -name '*.dist-info' -printf '%f\n' \
      | sed -E 's/\.dist-info$//; s/-([^-]+)$/==\1/' | sort > /tmp/requirements.txt; \
    python3 -m venv /opt/searxng/.venv; \
    /opt/searxng/.venv/bin/pip install --no-cache-dir --disable-pip-version-check --no-deps --only-binary=:all: \
      -r /tmp/requirements.txt; \
    /opt/searxng/.venv/bin/pip uninstall -y -q pip; \
    find /opt/searxng/.venv/lib -type f -name '*.so*' -exec strip --strip-unneeded {} +; \
    find /opt/searxng/.venv -type d -name __pycache__ -prune -exec rm -rf {} +; \
    python3 -m compileall -q -j 0 --invalidation-mode=unchecked-hash /opt/searxng/.venv/lib

FROM ${HERMES_IMAGE}
# poppler-utils reads attached PDFs for the hub; agent is the sandbox's user
RUN apt-get update && apt-get install -y --no-install-recommends poppler-utils \
 && rm -rf /var/lib/apt/lists/* \
 && groupadd -g 2568 agent && useradd -u 2568 -g 2568 -d /talaria/work -s /bin/bash -M agent \
 && groupadd -g 977 searxng && useradd -u 977 -g 977 -d /opt/searxng -s /usr/sbin/nologin -M searxng
# The three binaries are static
COPY --from=hub /talaria-hub /usr/local/bin/talaria-hub
COPY --from=device /talaria /usr/local/bin/talaria
COPY --from=caddy /usr/bin/caddy /usr/local/bin/caddy
# SearXNG: its venv and code, and Talaria's settings for it (deploy/searxng)
COPY --from=searxng /opt/searxng/.venv /opt/searxng/.venv
COPY --from=searxng-upstream /usr/local/searxng/searx /opt/searxng/searx
COPY searxng/settings.yml /etc/searxng/settings.yml
COPY compose/files/init.sh compose/files/hermes-init.py compose/files/demo-llm.py /usr/share/talaria/
COPY aio/rootfs/ /
# Licenses and the "built on Hermes Agent" notice
COPY aio/licenses/ /usr/share/doc/talaria-aio/
# HERMES_WRITE_SAFE_ROOT is the folders Hermes lets file tools write in. The base image sets /opt/data only, so
# without /talaria/work the sandbox's files (and the attachments of every chat) were refused.
ENV TALARIA_PORT=8080 \
    TALARIA_PLUGIN_SRC=/run/talaria/plugin-src \
    HERMES_WRITE_SAFE_ROOT=/opt/data:/talaria/work
VOLUME ["/opt/data", "/talaria"]
EXPOSE 8080
HEALTHCHECK --interval=30s --timeout=10s --start-period=3m \
  CMD curl -fsS -o /dev/null http://127.0.0.1:9120/api/health && curl -fsS -o /dev/null http://127.0.0.1:8081/healthz || exit 1
# The gateway is the container's main program; the Talaria services run under s6 next to it
CMD ["gateway", "run"]
