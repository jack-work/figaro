#!/usr/bin/env bash
#
# release.sh: cut a figaro release: version, tag, release branch, push. It does NOT touch this machine's installed figaro.
#
#   scripts/release.sh              # cut whatever flake.nix declares, if untagged
#   scripts/release.sh minor        # bump flake.nix, then cut that
#   scripts/release.sh patch --dry-run
#   scripts/release.sh major -m "the great renaming" --notes-file NOTES.md
#   scripts/release.sh patch --tag-message .git/RELEASE_EDITMSG   # resume
#
# THE SINGLE LIVE VERSION is the `version` line in flake.nix. It is what a
# built binary reports (-X ...boot.semver), and the tag is minted to match it
#: never the other way round. The bump argument is therefore optional: with
# one, flake.nix moves and the tag follows; without one, whatever flake.nix
# already declares gets cut. The two can never disagree at the end of a run.
#
# What it does, in order:
#
#   1. Preflight: right branch, clean tree, not behind the remote, tools present.
#   2. Resolve the version: flake.nix as-is, or bumped from it. Refuse if that
#      version is already tagged, or if it would move backwards.
#   3. Write an annotated tag whose message IS the release notes: subject
#      "vX.Y.Z: title", body prose (optional, a patch may be one line).
#      Opens $EDITOR unless -m/--notes-file/--tag-message. Your message is
#      never thrown away: on any abort it is saved to .git/RELEASE_EDITMSG.
#   4. Move the `release` branch to the tag: that is what a `nix profile`
#      entry tracking ?ref=release will pick up.
#   5. Push branch + release + tag, then wait until GitHub carries the tag.
#      scripts/publish-release.sh then builds the archives on this machine and
#      makes the GitHub release, title and notes read back out of the tag.
#
# What it deliberately does NOT do: install, upgrade, or restart anything
# here. Follow it yourself, from a terminal, with:
#
#   figaro stop -k && nix profile upgrade --all
#
# (The upgrade swaps the binary under the running angelus, so it must not
# happen inside an aria that the angelus is hosting.)

set -euo pipefail

BUMP=""
DRY=0
WAIT=1
SUBJECT=""
NOTES_FILE=""
TAG_MESSAGE_FILE=""
REMOTE="keel"
# How long to wait for a mirroring remote to carry the tag to GitHub, and the
# command that forces the mirror by hand if it does not. Both are environment
# knobs because they describe YOUR remote, not figaro: the script derives what
# it can (the GitHub slug, from the remotes) and refuses to guess the rest.
#
#   FIGARO_MIRROR_TIMEOUT=120
#   FIGARO_MIRROR_SYNC="ssh githost 'sync-the-mirror repo'"
MIRROR_TIMEOUT="${FIGARO_MIRROR_TIMEOUT:-120}"
BRANCH="main"
RELEASE_BRANCH="release"

die() { printf 'release: %s\n' "$*" >&2; exit 1; }
say() { printf '\033[1m==>\033[0m %s\n' "$*" >&2; }
run() {
	if [ "$DRY" = 1 ]; then
		printf '   \033[2m[dry-run]\033[0m %s\n' "$*" >&2
	else
		printf '   \033[2m$\033[0m %s\n' "$*" >&2
		"$@"
	fi
}

# github_slug prints owner/name for whichever remote points at GitHub, so the
# wait can ask GitHub about the tag no matter which remote we pushed to.
#
# Both urls, fetch and push: a mirror we deliberately cannot write to still
# names the repository. Reading only the push url made a remote with a
# disabled push url invisible and the wait was skipped.
github_slug() {
	local r url
	for r in $(git remote); do
		for url in $(git remote get-url --all "$r" 2>/dev/null) \
		           $(git remote get-url --push --all "$r" 2>/dev/null); do
			case "$url" in
				*github.com[:/]*)
					printf '%s\n' "$url" |
						sed -E 's#^.*github\.com[:/]+##; s#\.git$##'
					return 0
					;;
			esac
		done
	done
	return 1
}

wait_for_mirror() {
	local tag=$1 slug want refs got waited=0

	# Pushing straight at GitHub: nothing to wait for.
	git remote get-url --push "$REMOTE" 2>/dev/null | grep -q 'github\.com' && return 0

	slug=$(github_slug) || {
		say "no GitHub remote found; not waiting for a mirror"
		return 0
	}
	want=$(git rev-parse "$tag^{}")

	say "waiting for the mirror to carry $tag to $slug"
	while [ "$waited" -lt "$MIRROR_TIMEOUT" ]; do
		refs=$(git ls-remote "https://github.com/$slug" \
			"refs/tags/$tag" "refs/tags/$tag^{}" 2>/dev/null || true)
		got=$(printf '%s\n' "$refs" | awk -v r="refs/tags/$tag^{}" '$2 == r { print $1 }')
		if [ "$got" = "$want" ]; then
			say "mirror carried $tag after ${waited}s"
			return 0
		fi
		sleep 2
		waited=$((waited + 2))
	done

	cat >&2 <<EOF

release: $TAG is on $REMOTE but has not reached $slug after ${MIRROR_TIMEOUT}s.

NOTHING IS LOST. The tag, the branch and $RELEASE_BRANCH are all on $REMOTE,
which is the source of truth; only the copy is late. Make the mirror run,
then resume this release:
EOF
	if [ -n "${FIGARO_MIRROR_SYNC:-}" ]; then
		printf '    %s\n' "$FIGARO_MIRROR_SYNC" >&2
	else
		printf '    (whatever makes %s push to %s; set FIGARO_MIRROR_SYNC to name it here)\n' \
			"$REMOTE" "$slug" >&2
	fi
	printf '    %s --tag-message %s\n\n' "$0" "$SAVED" >&2
	return 1
}

usage() {
	cat >&2 <<'EOF'
usage: scripts/release.sh [major|minor|patch] [options]

The version lives in flake.nix and nowhere else; the tag is minted to match.
With a bump argument flake.nix moves first. Without one, whatever flake.nix
already declares is what gets cut.

Versioning: a minor only for a break of wire, store, config or CLI;
everything else is a patch. The release commit records the wire golden
(api/rpc/testdata/wire_shape/release.json) and the store golden
(internal/store/testdata/store_shape/release.json). A patch over a
ProtocolVersion bump is refused, and so is any cut whose wire lost or
changed a field of the last release without one. A patch over a store
generation or channel schema change is refused; a new one-shot repair alone
is a patch. Each golden must be the one the last release's tag shipped; an
edited, missing or untagged golden is refused.

  -m, --message <subject>  Tag subject text (the part after "vX.Y.Z: ").
                           Skips the editor when --notes-file is also given.
      --notes-file <path>  File holding the release-notes body (prose).
                           "-" reads stdin.
      --tag-message <path> File holding the WHOLE tag message, subject line
                           included. Verbatim, no editor. This is what an
                           aborted run tells you to resume with.
  -n, --dry-run            Print every mutation without performing it.
      --no-wait            Push, but do not wait for GitHub to carry the tag.
      --remote <name>      Git remote (default: keel).
      --branch <name>      Branch being released (default: main).
EOF
	exit 2
}

while [ $# -gt 0 ]; do
	case "$1" in
		major|minor|patch) BUMP="$1" ;;
		-m|--message)      SUBJECT="${2:-}"; shift ;;
		--notes-file)      NOTES_FILE="${2:-}"; shift ;;
		--tag-message)     TAG_MESSAGE_FILE="${2:-}"; shift ;;
		-n|--dry-run)      DRY=1 ;;
		--no-wait)         WAIT=0 ;;
		--remote)          REMOTE="${2:-}"; shift ;;
		--branch)          BRANCH="${2:-}"; shift ;;
		-h|--help)         usage ;;
		*)                 die "unknown argument: $1 (try --help)" ;;
	esac
	shift
done

# ---------------------------------------------------------------- preflight

command -v git >/dev/null || die "git not found"
root=$(git rev-parse --show-toplevel 2>/dev/null) || die "not a git repository"
cd "$root"

cur_branch=$(git rev-parse --abbrev-ref HEAD)
[ "$cur_branch" = "$BRANCH" ] || die "on branch '$cur_branch', expected '$BRANCH' (use --branch)"

git diff --quiet && git diff --cached --quiet \
	|| die "working tree is dirty: commit or stash first"

# Untracked files are not fatal (result/, scratch output), but they will NOT
# be in the tag, and forgetting to `git add` is exactly how a release ships
# without the thing it was cut for.
untracked=$(git ls-files --others --exclude-standard)
if [ -n "$untracked" ]; then
	printf 'release: warning: untracked files will not be in %s:\n' "$BUMP release" >&2
	printf '%s\n' "$untracked" | sed 's/^/    /' >&2
fi

say "fetching $REMOTE"
git fetch --tags --quiet "$REMOTE" || die "git fetch failed"

if git rev-parse --verify --quiet "$REMOTE/$BRANCH" >/dev/null; then
	behind=$(git rev-list --count "$BRANCH..$REMOTE/$BRANCH")
	[ "$behind" = 0 ] || die "$BRANCH is $behind commit(s) behind $REMOTE/$BRANCH: pull first"
fi

# ------------------------------------------------------------------ version
#
# flake.nix is the source of truth. A bump argument moves it; no argument
# cuts it as it stands. Either way the tag is minted from it, so the two
# agree by construction rather than by discipline.

hits=$(grep -c '^ *version = "[0-9]\+\.[0-9]\+\.[0-9]\+";' flake.nix || true)
[ "$hits" = 1 ] || die "expected exactly one version line in flake.nix, found $hits"
flake_version=$(sed -n 's/^ *version = "\([0-9.]*\)";.*/\1/p' flake.nix)

last_tag=$(git tag --list 'v[0-9]*.[0-9]*.[0-9]*' --sort=-v:refname | head -1)
[ -n "$last_tag" ] || last_tag="v0.0.0"
case "$last_tag" in v*.*.*) ;; *) die "latest tag '$last_tag' is not vX.Y.Z" ;; esac

IFS=. read -r MAJ MIN PAT <<<"$flake_version"
case "$MAJ$MIN$PAT" in
	*[!0-9]*) die "cannot parse version '$flake_version' from flake.nix" ;;
esac

case "$BUMP" in
	major) MAJ=$((MAJ + 1)); MIN=0; PAT=0 ;;
	minor) MIN=$((MIN + 1)); PAT=0 ;;
	patch) PAT=$((PAT + 1)) ;;
	"")    ;;   # cut what flake.nix already declares
esac
VERSION="$MAJ.$MIN.$PAT"
TAG="v$VERSION"

git rev-parse --verify --quiet "refs/tags/$TAG" >/dev/null \
	&& die "$TAG already exists. flake.nix declares $flake_version, which is
    already released: pass a bump (patch/minor/major) to move past it."

# Never go backwards: a version already released must stay released.
if [ "$TAG" != "$last_tag" ] \
	&& [ "$(printf '%s\n%s\n' "${TAG#v}" "${last_tag#v}" | sort -V | tail -1)" = "${last_tag#v}" ]; then
	die "$TAG is behind the latest tag $last_tag: refusing to move the version backwards"
fi

WIRE_GOLDEN=api/rpc/testdata/wire_shape/release.json
STORE_GOLDEN=internal/store/testdata/store_shape/release.json
command -v go >/dev/null || die "go not found: the cut records the wire and store goldens"
go run ./scripts/wiregolden -check -version "$VERSION" \
	|| die "the wire refuses $TAG (above); see skills/figaro/reference/compatibility.md"
go run ./scripts/storegolden -check -version "$VERSION" \
	|| die "the store refuses $TAG (above); see skills/figaro/reference/compatibility.md"
if [ -e api/rpc/protocol1.go ]; then
	go test -count=1 -run 'TestProtocol1IsGoneByItsDeadline' ./api/rpc \
		|| die "protocol 1 is past its deadline (above): 0.105.0 deletes api/rpc/protocol1.go and its seams"
fi

if [ -n "$BUMP" ]; then
	say "$flake_version -> $VERSION   ($BUMP; latest tag $last_tag)"
else
	say "cutting $TAG as declared by flake.nix   (latest tag $last_tag)"
fi

unreleased=$(git log --oneline "$last_tag..$BRANCH" 2>/dev/null || true)
[ -n "$unreleased" ] || die "no commits since $last_tag: nothing to release"
printf '%s\n' "$unreleased" | sed 's/^/    /' >&2

# ----------------------------------------------------------------- flake.nix

if [ "$flake_version" = "$VERSION" ]; then
	say "flake.nix already at $VERSION"
else
	say "flake.nix $flake_version -> $VERSION"
fi
say "recording the wire and store goldens at $VERSION"
if [ "$DRY" = 1 ]; then
	printf '   \033[2m[dry-run]\033[0m edit flake.nix, record %s and %s, commit\n' "$WIRE_GOLDEN" "$STORE_GOLDEN" >&2
else
	sed -i "s/^\( *version = \)\"[0-9.]*\";/\1\"$VERSION\";/" flake.nix
	go run ./scripts/wiregolden -version "$VERSION" || die "recording the wire golden failed"
	go run ./scripts/storegolden -version "$VERSION" || die "recording the store golden failed"
	git add flake.nix "$WIRE_GOLDEN" "$STORE_GOLDEN"
	git diff --cached --quiet || git commit -q -m "chore: figaro $VERSION (flake version)"
fi

# ---------------------------------------------------------------------- tag

tmpl=$(mktemp); trap 'rm -f "$tmpl"' EXIT
SAVED="$(git rev-parse --git-dir)/RELEASE_EDITMSG"

if [ -n "$TAG_MESSAGE_FILE" ]; then
	[ -r "$TAG_MESSAGE_FILE" ] || die "cannot read --tag-message file: $TAG_MESSAGE_FILE"
	cat "$TAG_MESSAGE_FILE" >"$tmpl"
	tag_args=(-F "$tmpl")
elif [ -n "$NOTES_FILE" ]; then
	[ -n "$SUBJECT" ] || die "--notes-file requires -m/--message"
	printf '%s: %s\n\n' "$TAG" "$SUBJECT" >"$tmpl"
	if [ "$NOTES_FILE" = "-" ]; then cat >>"$tmpl"; else cat "$NOTES_FILE" >>"$tmpl"; fi
	tag_args=(-F "$tmpl")
else
	# Editor template. Comment lines are stripped by --cleanup=strip.
	{
		printf '%s: %s\n\n' "$TAG" "$SUBJECT"
		printf '# Line 1 is the subject: "%s: <title>". It becomes the\n' "$TAG"
		printf '# GitHub release title, so give it a title.\n#\n'
		printf '# Everything after the blank line is the body: prose, not a\n'
		printf '# changelog list, and becomes the release notes. The body is\n'
		printf '# OPTIONAL: a one-line patch release is perfectly good, and the\n'
		printf '# notes then fall back to the commit list below.\n#\n'
		printf '# Commits since %s:\n' "$last_tag"
		printf '%s\n' "$unreleased" | sed 's/^/#   /'
	} >"$tmpl"
	tag_args=(-e -F "$tmpl")
fi

say "tagging $TAG at $(git rev-parse --short "$BRANCH")"
if [ "$DRY" = 1 ]; then
	printf '   \033[2m[dry-run]\033[0m git tag -a --cleanup=strip %s %s\n' "${tag_args[*]}" "$TAG" >&2
	printf '   \033[2m[dry-run]\033[0m tag message template:\n' >&2
	sed 's/^/       /' "$tmpl" >&2
else
	git tag -a --cleanup=strip "${tag_args[@]}" "$TAG"

	# Line 1 is the subject, the same split publish-release.sh makes. git's own
	# %(contents:subject) means "first PARAGRAPH", which would silently
	# swallow a body written without a blank line after the title.
	msg=$(git for-each-ref "refs/tags/$TAG" --format='%(contents)')
	SUBJECT_OUT=${msg%%$'\n'*}

	# Whatever happens next, the words you wrote are not lost.
	printf '%s\n' "$msg" >"$SAVED"

	case "$SUBJECT_OUT" in
		""|*"- "|*"-")
			git tag -d "$TAG" >/dev/null
			die "tag subject has no title, aborted, tag removed.
    Your message was saved. Resume with:
        $0 $BUMP --tag-message $SAVED" ;;
	esac
fi

# ------------------------------------------------------- release branch + push

# The invariant, asserted before anything leaves this machine: the tag and
# the version a built binary will report are the same string.
if [ "$DRY" != 1 ]; then
	final=$(sed -n 's/^ *version = "\([0-9.]*\)";.*/\1/p' flake.nix)
	[ "v$final" = "$TAG" ] || die "invariant broken: flake.nix says $final, tag is $TAG"
fi

old_release=$(git rev-parse --short "$RELEASE_BRANCH" 2>/dev/null || echo "none")
say "moving $RELEASE_BRANCH ($old_release -> $(git rev-parse --short "$BRANCH"))"
run git branch -f "$RELEASE_BRANCH" "$BRANCH"

# ONE push, carrying all three refs.
#
# It used to be two (branches, then the tag), which is fine against GitHub and
# wrong against a mirroring remote. Such a remote typically forwards from a
# post-receive hook, and typically detaches that forward so it can accept your
# push without waiting on the far side. Two pushes seconds apart therefore race
# two forwards at the same destination: the loser takes a non-fast-forward or a
# lock failure, and being detached, it reports that to a log nobody is reading.
# What you SEE is a half-arrived release - the branch moved, the tag never came,
# or the reverse.
#
# One push is one hook run is one forward, and the wait below then has a single
# well-defined event to wait for. It is also atomic from the mirror's side: it
# carried all three refs or none of them.
say "pushing to $REMOTE"
if ! run git push "$REMOTE" "$BRANCH" "$RELEASE_BRANCH" "$TAG"; then
	cat >&2 <<EOF
release: push failed. Local state is ahead of $REMOTE. To undo:
    git tag -d $TAG
    git branch -f $RELEASE_BRANCH $old_release
EOF
	exit 1
fi

# ----------------------------------------------------------- GitHub release

if [ "$WAIT" = 1 ] && [ "$DRY" != 1 ]; then
	wait_for_mirror "$TAG" || exit 1
elif [ "$WAIT" = 1 ]; then
	printf '   \033[2m[dry-run]\033[0m wait for GitHub to carry %s (git ls-remote)\n' "$TAG" >&2
fi
say "building the archives here and publishing the $TAG release"
if ! run "$(dirname "$0")/publish-release.sh" "$TAG"; then
	printf 'release: %s is pushed, but its GitHub release is not complete. Again: scripts/publish-release.sh %s\n' "$TAG" "$TAG" >&2
fi

# ------------------------------------------------------------------- coda

cat >&2 <<EOF

$TAG is cut and pushed. Nothing on this machine was upgraded.

  consumers pinning immutably:  github:jack-work/figaro/$TAG
  consumers tracking the ref:   ?ref=$RELEASE_BRANCH  (now $TAG)

To move this machine onto it, from a terminal: not from inside an aria:

  figaro stop -k && nix profile upgrade --all
EOF
