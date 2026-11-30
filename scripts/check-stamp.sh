#!/bin/sh
# Remembers, per tree, that `make check` passed, so the pre-push hook can
# skip a redundant re-run. The stamp is keyed by the tree id plus the
# versions of the tools the checks run, so a tool upgrade invalidates it.
set -u

stamp_dir="${QK_STAMP_DIR:-${XDG_CACHE_HOME:-$HOME/.cache}/quality-kit/checks}"
# govulncheck's database moves without a version change: a stamp older than
# this many minutes no longer spares the checks.
max_age="${QK_STAMP_MAX_AGE:-720}"

digest() {
	if command -v shasum >/dev/null 2>&1; then
		shasum -a 256
	else
		sha256sum
	fi
}

# First line of a tool's version output, stderr merged (some tools print
# the version there); "absent" when the tool is missing or fails.
tool_line() {
	if command -v "$1" >/dev/null 2>&1; then
		if out="$("$@" 2>&1)"; then
			printf '%s\n' "$out" | sed -n 1p
		else
			echo absent
		fi
	else
		echo absent
	fi
}

key() {
	{
		printf '%s\n' "$1"
		printf '%s\n' "$(tool_line "${GO:-go}" version)"
		printf '%s\n' "$(tool_line golangci-lint --version)"
		printf '%s\n' "$(tool_line govulncheck -version)"
		printf '%s\n' "$(tool_line gosec -version)"
	} | digest | cut -d' ' -f1
}

warn() { echo "check-stamp: $1" >&2; }

# Stamping must never fail `make check`.
record() {
	if [ -n "$(git status --porcelain --untracked-files=normal)" ]; then
		warn "working tree not clean, not recorded"
		exit 0
	fi
	tree=$(git rev-parse 'HEAD^{tree}') || { warn "cannot resolve HEAD"; exit 0; }
	(umask 077 && mkdir -p "$stamp_dir") 2>/dev/null || { warn "cannot create $stamp_dir"; exit 0; }
	k=$(key "$tree")
	tmp="$stamp_dir/.tmp.$$"
	if printf '%s\n' "$k" > "$tmp" 2>/dev/null && mv "$tmp" "$stamp_dir/$k"; then
		exit 0
	fi
	rm -f "$tmp"
	warn "cannot write stamp"
	exit 0
}

fresh() {
	if [ "$#" -lt 1 ]; then
		exit 1
	fi
	for commit in "$@"; do
		tree=$(git rev-parse "$commit^{tree}") || exit 1
		k=$(key "$tree")
		f="$stamp_dir/$k"
		if [ ! -f "$f" ]; then
			exit 1
		fi
		if [ "$(cat "$f")" != "$k" ] || [ -z "$(find "$f" -mmin -"$max_age" 2>/dev/null)" ]; then
			exit 1
		fi
	done
	exit 0
}

case "${1:-}" in
	record) record ;;
	fresh) shift; fresh "$@" ;;
	*) echo "usage: check-stamp.sh record | fresh <commit>..." >&2; exit 1 ;;
esac
