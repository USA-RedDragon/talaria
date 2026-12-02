#!/bin/sh
# pin.sh IMAGE TAG [DIGEST]: pins one image at TAG and its digest in every kit (compose, the chart, the all-in-one
# image). IMAGE is hub, hermes, device, sandbox or searxng. Pinning the hub also sets the chart's appVersion.
#   hack/pin.sh hub v0.26.71
#   hack/pin.sh hermes v0.23.5-t11 sha256:0c79...   (the digest must be the registry's, or nothing changes)
# Needs crane or docker buildx to read the digest. hack/check-sync.sh checks the result.
# Never moves an image of ours to a lower version (v0.26.165 over v0.26.163, -t11 over -t7; tags are vX.Y.Z or
# vX.Y.Z-tN): it prints "lower" and exits 3, and changes nothing. PIN_ALLOW_LOWER=1 allows a rollback by hand.
set -eu
[ $# -eq 2 ] || [ $# -eq 3 ] || { echo "usage: $0 hub|hermes|device|sandbox|searxng TAG [DIGEST]" >&2; exit 2; }
cd "$(dirname "$0")/.."
case $1 in
  hub) repo=ghcr.io/usa-reddragon/talaria-hub ;;
  hermes) repo=ghcr.io/usa-reddragon/talaria-hermes ;;
  device) repo=ghcr.io/usa-reddragon/talaria ;;
  sandbox) repo=ghcr.io/usa-reddragon/talaria-sandbox ;;
  searxng) repo=docker.io/searxng/searxng ;;
  *) echo "unknown image $1" >&2; exit 2 ;;
esac
tag=$2
want=${3:-}
if command -v crane > /dev/null; then
  digest=$(crane digest "$repo:$tag")
else
  digest=$(docker buildx imagetools inspect --format '{{json .Manifest.Digest}}' "$repo:$tag" | tr -d '"')
fi
case $digest in sha256:*) ;; *) echo "no digest for $repo:$tag" >&2; exit 1 ;; esac
if [ -n "$want" ] && [ "$want" != "$digest" ]; then
  echo "$repo:$tag is $digest in the registry, not $want" >&2
  exit 1
fi
ref="$repo:$tag@$digest"
# The old pin: repository, then a tag and digest up to a quote, brace or space
old="$repo:[^\"}[:space:]@]+@sha256:[0-9a-f]+"
# version TAG: "major minor patch build" of vX.Y.Z or vX.Y.Z-tN (build 0 without -tN); empty for any other tag
version() {
  echo "$1" | sed -nE 's/^v([0-9]+)\.([0-9]+)\.([0-9]+)(-t([0-9]+))?$/\1 \2 \3 \5/p' | awk '{ print $1, $2, $3, $4 + 0 }'
}
case $1 in
  searxng) ;;
  *)
    current=$(grep -oE "$repo:[^\"}[:space:]@]+@sha256" charts/talaria/values.yaml | head -n 1 | sed -E "s#^$repo:##; s#@sha256\$##")
    new=$(version "$tag")
    [ -n "$new" ] || { echo "$tag is not vX.Y.Z or vX.Y.Z-tN" >&2; exit 2; }
    cur=$(version "$current")
    if [ -n "$cur" ] && [ -z "${PIN_ALLOW_LOWER:-}" ]; then
      lower=$(echo "$new $cur" | awk '{ for (i = 1; i <= 4; i++) { if ($i < $(i + 4)) { print 1; exit } if ($i > $(i + 4)) { print 0; exit } } print 0 }')
      if [ "$lower" = 1 ]; then
        echo "lower: $repo is at $current already, not moving it to $tag" >&2
        exit 3
      fi
    fi
    ;;
esac
for f in compose/compose.yaml charts/talaria/values.yaml aio/Dockerfile; do
  sed -i -E "s#$old#$ref#g" "$f"
done
if [ "$1" = hermes ]; then
  sed -i -E "s#^(\# TALARIA_HERMES_IMAGE=)$repo:.*#\1$repo:$tag#" compose/.env.example
fi
if [ "$1" = hub ]; then
  sed -i -E "s#^appVersion: .*#appVersion: \"${tag#v}\"#" charts/talaria/Chart.yaml
fi
echo "$ref"
hack/check-sync.sh
