#!/usr/bin/env bash
set -euo pipefail

usage() {
	cat <<'EOF'
usage: scripts/publish-release.sh vX.Y.Z

Build the archives of a pushed tag on this machine and put them, with the
tag's own text, on its GitHub release. A second run replaces what is there.
Needs nix, and gh signed in with write access to the repository.
EOF
}

case ${1:-} in
v[0-9]*) tag=$1 ;;
-h | --help) usage; exit 0 ;;
*) usage >&2; exit 2 ;;
esac

root=$(cd "$(dirname "$0")/.." && pwd)
work=$(mktemp -d "${TMPDIR:-/var/tmp}/figaro-release.XXXXXX")
trap 'rm -rf "$work"' EXIT

[ "$(git -C "$root" cat-file -t "refs/tags/$tag")" = tag ] || {
	echo "publish-release: $tag is not an annotated tag; scripts/release.sh writes the notes into one" >&2
	exit 1
}
git clone -q --branch "$tag" "$(git -C "$root" rev-parse --path-format=absolute --git-common-dir)" "$work/src" 2>/dev/null
cd "$work/src"

git tag -l --format='%(contents)' "$tag" >"$work/message"
tail -n +2 "$work/message" | sed '/./,$!d' >"$work/notes.md"
if ! grep -q '[^[:space:]]' "$work/notes.md"; then
	prev=$(git describe --tags --abbrev=0 --match 'v[0-9]*' "$tag^" 2>/dev/null || true)
	git log --no-merges --format='- %s' ${prev:+"$prev.."}"$tag" >"$work/notes.md"
fi

skip=()
[ -n "${HOMEBREW_TAP_TOKEN:-}" ] || skip=(--skip=homebrew)
FIGARO_RELEASE_TITLE=$(head -n 1 "$work/message") HOMEBREW_TAP_TOKEN=${HOMEBREW_TAP_TOKEN:-} \
	GITHUB_TOKEN=$(gh auth token) \
	nix shell --inputs-from . nixpkgs#goreleaser nixpkgs#go -c \
	goreleaser release --clean --release-notes "$work/notes.md" "${skip[@]}"
