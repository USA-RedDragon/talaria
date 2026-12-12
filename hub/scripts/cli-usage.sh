#!/bin/sh
# cli-usage.sh COMMAND... prints the help of `talaria-hub COMMAND...` without
# the settings flags the hub shares with its server, for the generated pages
# in docs/. Run from the hub module's root (docgen does).
set -eu
[ -f main.go ] || { echo "cli-usage.sh: run it in the hub module's root" >&2; exit 1; }
go run . "$@" -h 2>&1 |
	grep -v "^go: downloading " |
	awk '/^Flags:/{f=1; print; next} /^[A-Z][A-Za-z ]*:$/{f=0} f && !/^ +--(password-stdin|unlock-only|list|help)|^ +-h, /{next} {print}' |
	sed -e :a -e '/^\n*$/{$d;N;ba' -e '}'
