#!/bin/sh
# Runs the race-detector test suite of both modules while holding a
# machine-wide lock, so only one -race suite runs at a time on a shared
# machine. The lock is a directory created with mkdir (atomic); the script
# waits for its turn and never skips the step.
#
# Lock path, first match wins:
#   1. $TOISE_RACE_LOCK, if set and non-empty
#   2. the local git option hooks.raceLock (git config --get hooks.raceLock)
#   3. ${TMPDIR:-/tmp}/toise-race.lock

set -u

root=$(cd "$(dirname "$0")/.." && pwd) || exit 1
cd "$root" || exit 1

lock=${TOISE_RACE_LOCK:-}
if [ -z "$lock" ]; then
	lock=$(git config --get hooks.raceLock 2>/dev/null || true)
fi
if [ -z "$lock" ]; then
	lock=${TMPDIR:-/tmp}/toise-race.lock
fi

held=0
release() {
	if [ "$held" -eq 1 ]; then
		rm -f "$lock/pid"
		rmdir "$lock" 2>/dev/null
		held=0
	fi
}
trap release EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

waited=0
until mkdir "$lock" 2>/dev/null; do
	owner=$(cat "$lock/pid" 2>/dev/null || true)
	if { [ -n "$owner" ] && ! kill -0 "$owner" 2>/dev/null; } ||
		{ [ -z "$owner" ] && [ -n "$(find "$lock" -maxdepth 0 -mmin +1 2>/dev/null)" ]; }; then
		echo "race-lock: removing stale lock (owner ${owner:-unknown})"
		rm -f "$lock/pid"
		rmdir "$lock" 2>/dev/null
		continue
	fi
	echo "race-lock: another race suite is running (lock $lock), waiting (${waited}s)"
	sleep 5
	waited=$((waited + 5))
done
held=1
echo "$$" >"$lock/pid"

status=0
GOMAXPROCS=4 go test -race -p 2 ./... || status=$?
if [ "$status" -eq 0 ]; then
	(cd pkg/emit && GOMAXPROCS=4 go test -race -p 2 ./...) || status=$?
fi
exit "$status"
