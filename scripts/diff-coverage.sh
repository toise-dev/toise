#!/bin/sh
# Percentage of new or modified Go lines covered by tests.
#
# Usage: scripts/diff-coverage.sh [-b BASE] [-t THRESHOLD] PROFILE [PROFILE...]
#
# PROFILE is a Go coverprofile (go test -coverprofile). Several may be given,
# for example one per module. BASE defaults to origin/main. The result is a
# report: the exit status is 0 whatever the percentage, so it can be read
# without blocking anything. Only lines that belong to an instrumented
# statement count; comments, declarations and blank lines are ignored.
set -eu

base=origin/main
threshold=70
while getopts b:t: opt; do
	case $opt in
	b) base=$OPTARG ;;
	t) threshold=$OPTARG ;;
	*) exit 2 ;;
	esac
done
shift $((OPTIND - 1))
if [ $# -lt 1 ]; then
	echo "usage: $0 [-b BASE] [-t THRESHOLD] PROFILE [PROFILE...]" >&2
	exit 2
fi

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

# Changed lines on the new side of the diff, as "path line" pairs.
git diff -U0 --no-color --merge-base "$base" -- '*.go' ':!*_test.go' ':!*.pb.go' ':!*generated*' |
	awk '
	/^\+\+\+ b\// { file = substr($0, 7); next }
	/^@@/ {
		split($3, r, ",")
		start = substr(r[1], 2) + 0
		n = (r[2] == "") ? 1 : r[2] + 0
		for (i = 0; i < n; i++) print file, start + i
	}' >"$tmp/changed"

# Coverprofile blocks, with the module prefix stripped. pkg/emit is a nested
# module and must be stripped first.
for p in "$@"; do
	grep -v '^mode:' "$p"
done |
	sed -e 's|^github.com/toise-dev/toise/pkg/emit/|pkg/emit/|' \
		-e 's|^github.com/toise-dev/toise/||' >"$tmp/blocks"

awk '
	FNR == NR {
		changed[++n] = $0
		split($0, a, " ")
		cf[n] = a[1]; cl[n] = a[2] + 0
		next
	}
	{
		split($0, a, ":")
		file = a[1]
		split(a[2], b, " ")
		split(b[1], rng, ",")
		split(rng[1], s, "."); split(rng[2], e, ".")
		cnt = b[3] + 0
		k = ++m
		bf[k] = file; bs[k] = s[1] + 0; be[k] = e[1] + 0; bc[k] = cnt
	}
	END {
		total = 0; covered = 0
		for (i = 1; i <= n; i++) {
			inblock = 0; hit = 0
			for (j = 1; j <= m; j++) {
				if (bf[j] == cf[i] && bs[j] <= cl[i] && cl[i] <= be[j]) {
					inblock = 1
					if (bc[j] > 0) { hit = 1; break }
				}
			}
			if (inblock) {
				total++
				if (hit) covered++
				else print "uncovered: " cf[i] ":" cl[i] > "/dev/stderr"
			}
		}
		if (total == 0) {
			print "diff coverage: no instrumented changed lines"
			exit 0
		}
		pct = 100.0 * covered / total
		verdict = (pct >= thr) ? "at or above" : "below"
		printf "diff coverage: %.1f%% (%d of %d changed statement lines covered), %s the %d%% threshold (report only)\n", pct, covered, total, verdict, thr
	}' thr="$threshold" "$tmp/changed" "$tmp/blocks"
