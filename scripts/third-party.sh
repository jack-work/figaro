#!/bin/sh
set -eu
cd "$(dirname "$0")/.."
mkdir -p third_party
for name in glamour lipgloss x-ansi; do
	url=$(jq -r ".nodes[\"$name-src\"].locked.url" flake.lock)
	rev=$(jq -r ".nodes[\"$name-src\"].locked.rev" flake.lock)
	dir=third_party/$name
	if [ ! -d "$dir/.git" ]; then
		git clone -q "${url#git+}" "$dir"
	fi
	git -C "$dir" fetch -q origin "$rev" 2>/dev/null || git -C "$dir" fetch -q origin
	git -C "$dir" checkout -q --detach "$rev"
done
