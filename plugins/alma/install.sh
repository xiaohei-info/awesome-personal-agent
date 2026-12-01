#!/bin/sh
# Link the APA Alma plugin from <dir> (default: the directory of this script) into Alma's plugin directory and
# alma-headless-run into the bin directory, printing each link it sets on stdout.
# Usage: install.sh [--if-linked] [<dir>]
#   --if-linked  only re-point the links this host already has; with none, do nothing. deploy/launchd/update.sh
#                uses this, so a host without the Alma plugin is left untouched.
# Alma only loads real directories under its plugin directory (a top-level symlink is skipped), so apa-alma is
# a real directory whose entries are links; an older top-level apa-alma link is replaced by one.
# Alma loads plugins at startup: restart Alma after the links change.
set -eu

if_linked=
if [ "${1:-}" = --if-linked ]; then
	if_linked=1
	shift
fi
src=$(cd "${1:-$(dirname "$0")}" && pwd -P)
plugin=${ALMA_CONFIG_DIR:-$HOME/.config/alma}/plugins/apa-alma
bin=${APA_ALMA_BIN_DIR:-$HOME/.local/bin}/alma-headless-run
names="manifest.json main.mjs lib headless"

relink=
if [ -L "$plugin" ]; then
	rm "$plugin"
	relink=1
elif [ -z "$if_linked" ]; then
	relink=1
else
	for name in $names; do
		[ ! -L "$plugin/$name" ] || relink=1
	done
fi
changed=
if [ -n "$relink" ]; then
	mkdir -p "$plugin"
	for name in $names; do
		ln -sfn "$src/$name" "$plugin/$name"
		echo "$plugin/$name"
	done
	changed=1
fi
if [ -z "$if_linked" ] || [ -L "$bin" ]; then
	mkdir -p "$(dirname "$bin")"
	ln -sfn "$src/headless/alma-headless-run" "$bin"
	echo "$bin"
	changed=1
fi
if [ -n "$changed" ]; then
	echo "Alma plugin now points to $src: restart Alma for it to take effect" >&2
fi
