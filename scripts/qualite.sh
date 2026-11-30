#!/bin/sh
# Quality checks beyond the linter, in report mode.
#
# Every check prints its findings and never fails the run because of them. The
# script exits non-zero only when a tool is missing or crashes (an exit status
# that is not one of its documented "findings" statuses), so a broken setup is
# not mistaken for a clean tree.
#
# Usage: scripts/qualite.sh [OUTPUT_DIR]
#   BASE=origin/main       base for the diff coverage
#   SKIP_COVERAGE=1        skip the test run behind the diff coverage
set -u

root=$(git rev-parse --show-toplevel)
cd "$root" || exit 2
out=${1:-$(mktemp -d)}
mkdir -p "$out"
out=$(cd "$out" && pwd)
base=${BASE:-origin/main}
crashed=0

section() { printf '\n== %s ==\n' "$1"; }

# need TOOL: records a crash when the tool is not installed.
need() {
	command -v "$1" >/dev/null 2>&1 && return 0
	echo "TOOL MISSING: $1"
	crashed=1
	return 1
}

# ran NAME RC OKSTATUS...: a status outside the listed ones is a crash.
ran() {
	name=$1
	rc=$2
	shift 2
	for ok in "$@"; do
		[ "$rc" = "$ok" ] && return 0
	done
	echo "TOOL CRASHED: $name exited with status $rc"
	crashed=1
}

section "gitleaks (working tree)"
if need gitleaks; then
	gitleaks dir --no-banner --redact --exit-code 0 \
		-r "$out/gitleaks.json" --report-format json . >"$out/gitleaks.log" 2>&1
	ran gitleaks "$?" 0
	tail -n 2 "$out/gitleaks.log"
fi

section "actionlint"
if need actionlint; then
	actionlint >"$out/actionlint.txt" 2>&1
	ran actionlint "$?" 0 1
	echo "findings: $(grep -cE '^\.github/' "$out/actionlint.txt")"
fi

section "zizmor"
if need zizmor; then
	zizmor --no-progress --no-exit-codes .github/workflows >"$out/zizmor.txt" 2>&1
	ran zizmor "$?" 0
	tail -n 1 "$out/zizmor.txt"
fi

section "osv-scanner (both go.mod files)"
if need osv-scanner; then
	osv-scanner scan source -L go.mod -L pkg/emit/go.mod >"$out/osv.txt" 2>&1
	ran osv-scanner "$?" 0 1
	grep -E '^Total|No issues found|GHSA|CVE' "$out/osv.txt"
fi

section "go-licenses (both modules)"
if need go-licenses; then
	sh scripts/licenses.sh "$out" || {
		echo "TOOL CRASHED: go-licenses produced no output"
		crashed=1
	}
fi

section "open-core boundary (depguard)"
if need golangci-lint; then
	golangci-lint run -c .golangci-boundary.yml ./... >"$out/boundary.txt" 2>&1
	ran boundary-root "$?" 0 1
	(cd pkg/emit && golangci-lint run -c ../../.golangci-boundary.yml ./... >>"$out/boundary.txt" 2>&1)
	ran boundary-emit "$?" 0 1
	grep -E '\(depguard\)|issues\.' "$out/boundary.txt" || true
fi

section "semgrep (house rules, no upload)"
if need semgrep; then
	semgrep scan --metrics=off --disable-version-check --quiet \
		--config .semgrep --json -o "$out/semgrep.json" . >/dev/null 2>"$out/semgrep.err"
	ran semgrep "$?" 0
	python3 - "$out/semgrep.json" <<'PY'
import collections, json, sys
data = json.load(open(sys.argv[1]))
count = collections.Counter(r["check_id"].split(".")[-1] for r in data["results"])
print("findings: %d" % len(data["results"]))
for rule, n in sorted(count.items()):
    print("  %s: %d" % (rule, n))
for r in data["results"]:
    print("  %s:%d  %s" % (r["path"], r["start"]["line"], r["check_id"].split(".")[-1]))
PY
fi

section "routes without an access test (heuristic)"
sh scripts/route-access-report.sh >"$out/routes.txt" 2>&1
ran route-access-report "$?" 0
cat "$out/routes.txt"

section "diff coverage against $base"
if [ "${SKIP_COVERAGE:-}" = 1 ]; then
	echo "skipped (SKIP_COVERAGE=1)"
elif ! git rev-parse --verify --quiet "$base" >/dev/null; then
	echo "base $base not found, skipped"
else
	go test -covermode=atomic -coverprofile="$out/cover-root.out" ./... >"$out/test-root.txt" 2>&1
	ran "go test (root)" "$?" 0 1
	(cd pkg/emit && go test -covermode=atomic -coverprofile="$out/cover-emit.out" ./... >"$out/test-emit.txt" 2>&1)
	ran "go test (pkg/emit)" "$?" 0 1
	if [ -s "$out/cover-root.out" ] && [ -s "$out/cover-emit.out" ]; then
		sh scripts/diff-coverage.sh -b "$base" "$out/cover-root.out" "$out/cover-emit.out" 2>"$out/uncovered.txt"
		echo "uncovered changed lines: $(wc -l <"$out/uncovered.txt" | tr -d ' ') (see $out/uncovered.txt)"
	else
		echo "no coverage profile produced, see $out/test-root.txt"
	fi
fi

printf '\nReports kept in %s\n' "$out"
if [ "$crashed" != 0 ]; then
	echo "RESULT: a tool is missing or crashed, the run is not trustworthy"
	exit 1
fi
echo "RESULT: complete (findings are reported, none is blocking)"
