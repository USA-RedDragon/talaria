#!/usr/bin/env bash
# Use the same agent as the install kit. Manual compatibility runs can name
# a candidate tag instead; never interpret workflow input as a repository.
set -euo pipefail
repo=ghcr.io/usa-reddragon/talaria-hermes
release='v[0-9]+\.[0-9]+\.[0-9]+-t[0-9]+'
if [[ -n ${1:-} ]]; then
  [[ $1 =~ ^${release}$ ]] || { echo 'bad agent tag' >&2; exit 1; }
  echo "$repo:$1"
else
  chart=$(dirname "$0")/../deploy/charts/talaria/values.yaml
  image=$(yq -er '.images.hermes' "$chart")
  [[ $image =~ ^"$repo":${release}@sha256:[a-f0-9]{64}$ ]] || { echo 'bad agent image pin' >&2; exit 1; }
  echo "$image"
fi
