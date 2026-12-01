#!/bin/sh
# Link the seven APA Hermes plugins from <dir> (default: the directory of this script) into Hermes' plugin
# directory, printing each link it sets on stdout.
# Usage: install.sh [--if-linked] [<dir>]
#   --if-linked  only re-point the apa-* links Hermes already has; with none, do nothing. deploy/launchd/update.sh
#                uses this, so a host without the Hermes plugins is left untouched.
# Hermes loads plugins when the gateway and Dashboard start: restart both after the links change.
set -eu

if_linked=
if [ "${1:-}" = --if-linked ]; then
	if_linked=1
	shift
fi
src=$(cd "${1:-$(dirname "$0")}" && pwd -P)
dst=${HERMES_HOME:-$HOME/.hermes}/plugins
[ -n "$if_linked" ] || mkdir -p "$dst"
changed=
for name in core inject capture receipt tools headless wake; do
	link=$dst/apa-$name
	if [ -n "$if_linked" ] && [ ! -L "$link" ]; then
		continue
	fi
	ln -sfn "$src/$name" "$link"
	echo "$link"
	changed=1
done
if [ -n "$changed" ]; then
	echo "Hermes plugins now point to $src: restart the Hermes gateway and Dashboard for them to take effect" >&2
fi
