#!/bin/sh
# race-lock.sh <command...>
# Runs a command (a -race test suite) under the machine-wide lock, so that
# only one -race suite runs at a time on the whole machine, across
# repositories and sessions. Reference implementation of the platform's
# race-lock convention; copy it unchanged into scripts/race-lock.sh.
#
#   lock path               $SENHUB_RACE_LOCK, else `git config hooks.raceLock`
#                           (set per clone or user, never versioned), else
#                           ${TMPDIR:-/tmp}/race.lock.<uid>
#   mkdir "$LOCK"           take the lock (atomic)
#   $LOCK/pid, $LOCK/repo   the holder's pid and repository, written at once
#   a live holder           is never taken over, however long it runs
#   a dead holder           (pid not running) is cleared, then retried
#   no pid after 5 minutes  (killed between mkdir and the pid write) cleared
#   EXIT INT TERM HUP       stop the suite, then release a lock this run holds

set -u
LOCK="${SENHUB_RACE_LOCK:-}"
[ -n "$LOCK" ] || LOCK="$(git config --get hooks.raceLock 2>/dev/null || true)"
[ -n "$LOCK" ] || LOCK="${TMPDIR:-/tmp}/race.lock.$(id -u)"
mkdir -p "$(dirname "$LOCK")"
child=""
held=0

# shellcheck disable=SC2329 # called by the EXIT trap
release() {
	holder=$(cat "$LOCK/pid" 2>/dev/null || true)
	# held with no pid yet: a signal came between mkdir and the pid write.
	if [ "$holder" = "$$" ] || { [ "$held" = 1 ] && [ -z "$holder" ]; }; then
		rm -f "$LOCK/pid" "$LOCK/repo"
		rmdir "$LOCK" 2>/dev/null
	fi
}

# stop <exit code> <signal>: the suite must not outlive the lock, so it is
# stopped and waited for before the EXIT trap releases.
# kill_tree <pid> <signal>: the process and all its descendants, deepest
# first. Process groups would need job control, which a shell without a
# terminal does not give.
# shellcheck disable=SC2329 # called by stop
kill_tree() {
	for c in $(ps -A -o pid= -o ppid= | awk -v p="$1" '$2 == p { print $1 }'); do
		kill_tree "$c" "$2"
	done
	kill "-$2" "$1" 2>/dev/null
}

# shellcheck disable=SC2329 # called by the signal traps
stop() {
	if [ -n "$child" ]; then
		# The suite's test binaries go too.
		kill_tree "$child" "$2"
		wait "$child" 2>/dev/null
	fi
	exit "$1"
}
trap release EXIT
trap 'stop 130 INT' INT
trap 'stop 143 TERM' TERM
trap 'stop 129 HUP' HUP

# clear_stale <pid seen>: moves the lock aside atomically before removing
# it, so two waiters that saw the same dead holder cannot remove the lock
# one of them has just taken.
clear_stale() {
	aside="$LOCK.stale.$$"
	mv "$LOCK" "$aside" 2>/dev/null || return 0
	if [ "$(cat "$aside/pid" 2>/dev/null)" != "$1" ]; then
		# Not the lock we judged: a waiter took it meanwhile. Put it back.
		if [ -e "$LOCK" ] || ! mv "$aside" "$LOCK" 2>/dev/null; then
			echo "race-lock: could not restore $aside; its holder keeps running unlocked" >&2
		fi
		return 0
	fi
	echo "race-lock: cleared the lock of dead pid ${1:-none}" >&2
	rm -f "$aside/pid" "$aside/repo"
	rmdir "$aside" 2>/dev/null
}

# A pid reused by an unrelated live process keeps a dead holder's lock
# held; the waiter says who it waits for, so a person can clear it.
waited=0
until mkdir "$LOCK" 2>/dev/null && held=1; do
	pid=$(cat "$LOCK/pid" 2>/dev/null || true)
	if [ -n "$pid" ]; then
		if ! kill -0 "$pid" 2>/dev/null; then
			clear_stale "$pid"
			continue
		fi
	elif [ -n "$(find "$LOCK" -maxdepth 0 -mmin +5 2>/dev/null)" ]; then
		clear_stale ""
		continue
	fi
	if [ $((waited % 60)) -eq 0 ]; then
		echo "race-lock: waiting for pid ${pid:-?} ($(cat "$LOCK/repo" 2>/dev/null || echo unknown))" >&2
	fi
	sleep 5
	waited=$((waited + 5))
done
echo "$$" > "$LOCK/pid"
pwd > "$LOCK/repo"
# In the background so a signal reaches the trap at once; stdin is kept.
"$@" <&0 &
child=$!
wait "$child"
rc=$?
child=""
exit "$rc"
