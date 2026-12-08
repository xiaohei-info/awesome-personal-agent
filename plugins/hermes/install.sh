#!/bin/sh
# Link the APA Hermes plugin (one plugin, name: apa) from <dir> (default: the directory of this script) into Hermes'
# plugin directory as <plugins>/apa, and the conversation exporter hermes-apa-export into the bin directory
# (${APA_HERMES_BIN_DIR:-$HOME/.local/bin}), printing each link it sets on stdout. The Hermes declaration names the
# exporter by that stable name (conversation_export), so an upgrade does not change the declaration; the bin directory
# must be on the PATH of the APA service.
# Usage: install.sh [--if-linked] [<dir>]
#   --if-linked  only re-point the link Hermes already has; with none, do nothing. deploy/launchd/update.sh uses this,
#                so a host without the Hermes plugin is left untouched; a host with it also gets the exporter link. An older install (seven links apa-core,
#                apa-inject, apa-capture, apa-receipt, apa-tools, apa-headless, apa-wake) counts as linked: its links are
#                removed and replaced by the one apa link.
# Hermes loads plugins when the gateway and Dashboard start: restart both after the link changes.
set -eu

if_linked=
if [ "${1:-}" = --if-linked ]; then
	if_linked=1
	shift
fi
src=$(cd "${1:-$(dirname "$0")}" && pwd -P)
dst=${HERMES_HOME:-$HOME/.hermes}/plugins
legacy=
for name in core inject capture receipt tools headless wake; do
	[ ! -L "$dst/apa-$name" ] || legacy="$legacy $dst/apa-$name"
done
if [ -n "$if_linked" ] && [ ! -L "$dst/apa" ] && [ -z "$legacy" ]; then
	exit 0
fi
mkdir -p "$dst"
for link in $legacy; do
	rm -f "$link"
done
ln -sfn "$src" "$dst/apa"
echo "$dst/apa"
bin=${APA_HERMES_BIN_DIR:-$HOME/.local/bin}
mkdir -p "$bin"
ln -sfn "$src/export/hermes-apa-export" "$bin/hermes-apa-export"
echo "$bin/hermes-apa-export"
echo "Hermes plugin now points to $src: restart the Hermes gateway and Dashboard for it to take effect" >&2
if [ -n "$legacy" ]; then
	echo "Replaced the old apa-* links. Move your settings from plugins.entries.apa-core / apa-wake to plugins.entries.apa in Hermes' config.yaml and run: hermes plugins enable apa" >&2
fi
