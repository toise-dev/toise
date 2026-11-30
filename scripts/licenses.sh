#!/bin/sh
# License inventory of the dependencies linked into both Go modules, as CSV
# (package, license URL, license type), with a summary and a flag on GPL, AGPL
# and unknown licenses. Report only: the exit status is 0 unless go-licenses
# itself cannot run.
#
# Usage: scripts/licenses.sh [OUTPUT_DIR]
set -eu

out=${1:-}
root=$(git rev-parse --show-toplevel)
cd "$root"

# The standard library has no module information and makes go-licenses stop.
ignore=$(go list std | cut -d/ -f1 | sort -u | sed 's/^/--ignore /' | tr '\n' ' ')

status=0
for mod in . pkg/emit; do
	csv=$(mktemp)
	# shellcheck disable=SC2086
	if ! (cd "$mod" && go-licenses report $ignore ./... >"$csv" 2>/dev/null); then
		# go-licenses prints what it could resolve, then exits non-zero on
		# packages it cannot classify; the rows are still usable.
		:
	fi
	[ -s "$csv" ] || status=1
	[ -n "$out" ] && cp "$csv" "$out/licenses-$(echo "$mod" | tr '/.' '__').csv"
	echo "module $mod: $(wc -l <"$csv" | tr -d ' ') packages"
	cut -d, -f3 "$csv" | sort | uniq -c | sed 's/^/  /'
	flagged=$(awk -F, '$3 ~ /(^|[^A-Za-z])(A|L)?GPL|^Unknown$/' "$csv" || true)
	if [ -n "$flagged" ]; then
		echo "  flagged (GPL, AGPL, LGPL or unknown):"
		echo "$flagged" | sed 's/^/    /'
	fi
	rm -f "$csv"
done
exit $status
