#!/bin/bash
# resolve-pins.sh: prints the newest published final release of every image of ours as component=tag@digest
# lines (hub, hermes, device, sandbox), for bump-pins.sh. It reads the tags of each image from ghcr.io (public,
# anonymous), keeps vX.Y.Z and vX.Y.Z-tN (no pre-releases, no floating vX, vX.Y or latest tags), takes the
# highest, and reads its digest. A newest tag whose digest cannot be read (still being published) is passed over
# for the next one, at most three deep. deploy-bump.yaml pins all four on every run, so a run that was cancelled
# while waiting is covered by the next one.
set -euo pipefail

for pair in hub=talaria-hub hermes=talaria-hermes device=talaria sandbox=talaria-sandbox; do
  component=${pair%%=*}
  name=usa-reddragon/${pair#*=}
  token=$(curl -fsS "https://ghcr.io/token?service=ghcr.io&scope=repository:$name:pull" | jq -r .token)
  tags=
  url="https://ghcr.io/v2/$name/tags/list?n=1000"
  while [ -n "$url" ]; do
    out=$(curl -fsSi -H "Authorization: Bearer $token" "$url" | tr -d '\r')
    body=$(printf '%s\n' "$out" | awk 'f { print } /^$/ { f = 1 }')
    tags+=$(printf '%s' "$body" | jq -r '.tags[]?')$'\n'
    next=$(printf '%s\n' "$out" | sed -n '1,/^$/{ s/^[Ll]ink: <\([^>]*\)>; rel="next".*/\1/p }')
    url=${next:+https://ghcr.io$next}
  done
  found=
  for tag in $(printf '%s' "$tags" | grep -E '^v[0-9]+\.[0-9]+\.[0-9]+(-t[0-9]+)?$' | sort -V | tail -n 3 | sort -rV); do
    digest=$(docker buildx imagetools inspect --format '{{json .Manifest.Digest}}' "ghcr.io/$name:$tag" 2> /dev/null | tr -d '"') || digest=
    case $digest in
      sha256:*)
        echo "$component=$tag@$digest"
        found=1
        break
        ;;
    esac
    echo "::warning::ghcr.io/$name:$tag has no readable digest yet; trying the one before" >&2
  done
  [ -n "$found" ] || { echo "::error::no published release of ghcr.io/$name" >&2; exit 1; }
done
