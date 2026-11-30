#!/bin/sh
# Runs the race-detector test suite of both modules while holding a
# machine-wide lock, so only one -race suite runs at a time on a shared
# machine. The lock is a directory created with mkdir (atomic) and removed
# on exit; nothing else is written in it, so any tool following the same
# mkdir/rmdir convention shares it. The script waits for its turn and never
# skips the step, and never removes a lock it does not hold: a lock left by a
# killed process is removed by hand (the waiting line prints the command).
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
		rmdir "$lock" 2>/dev/null
		held=0
	fi
}
trap release EXIT
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM

waited=0
until mkdir "$lock" 2>/dev/null; do
	echo "race-lock: another race suite is running (lock $lock), waiting (${waited}s); if no suite is running, remove the stale lock with: rmdir \"$lock\""
	sleep 5
	waited=$((waited + 5))
done
held=1

status=0
GOMAXPROCS=4 go test -race -p 2 ./... || status=$?
if [ "$status" -eq 0 ]; then
	(cd pkg/emit && GOMAXPROCS=4 go test -race -p 2 ./...) || status=$?
fi
exit "$status"
