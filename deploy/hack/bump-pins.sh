#!/bin/bash
# bump-pins.sh: the pin step of .github/workflows/deploy-bump.yaml (deploy/hack/resolve-pins.sh prints the lines
# for the newest published releases). PINS holds one release per line:
#   hub=v0.26.165@sha256:f817...
#   hermes=v0.23.5-t11@sha256:0c79...
# (component hub, hermes, device or sandbox; the tag is vX.Y.Z or vX.Y.Z-tN). Each line goes through hack/pin.sh,
# which checks the digest against the registry, changes every kit and the chart's appVersion, and refuses to
# move an image to a lower version. A lower version, and a tag that is not a final release (v1.2.3-rc1), are
# skipped with a notice; anything else wrong fails. Run it by hand to check a line:
#   PINS='hub=v0.26.165@sha256:...' deploy/hack/bump-pins.sh
set -euo pipefail
cd "$(dirname "$0")"
: "${PINS:?PINS is empty}"
seen=" "
n=0
while IFS= read -r line || [ -n "$line" ]; do
  line=${line%$'\r'}
  [ -n "${line// /}" ] || continue
  if ! [[ $line =~ ^(hub|hermes|device|sandbox)=([A-Za-z0-9._-]+)@(sha256:[0-9a-f]{64})$ ]]; then
    echo "::error::not component=tag@sha256:digest: $line"
    exit 1
  fi
  component=${BASH_REMATCH[1]}
  tag=${BASH_REMATCH[2]}
  digest=${BASH_REMATCH[3]}
  case $seen in *" $component "*) echo "::error::$component is pinned twice"; exit 1 ;; esac
  seen="$seen$component "
  if ! [[ $tag =~ ^v[0-9]+\.[0-9]+\.[0-9]+(-t[0-9]+)?$ ]]; then
    echo "::notice::$component $tag is not a final release; not pinned"
    continue
  fi
  rc=0
  ./pin.sh "$component" "$tag" "$digest" || rc=$?
  case $rc in
    0) n=$((n + 1)); echo "pinned $component $tag" ;;
    3) echo "::notice::$component $tag is lower than the pin; not pinned" ;;
    *) exit "$rc" ;;
  esac
done <<< "$PINS"
echo "pinned $n of the releases"
