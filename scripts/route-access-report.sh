#!/bin/sh
# Lists the HTTP routes registered on a ServeMux and says whether any test
# file mentions the route together with 403 expectation (no rights) and
# with a tenant-scoped 404 expectation (other tenant). It is a text heuristic:
# it reads the source, it does not run anything, and it never fails the build.
# A "no" deserves a human look; a "yes" only says that some test file naming the
# route also contains the status code, not that the case is truly exercised.
# Public operational routes legitimately have no 403.
set -eu

routes=$(grep -rhoE --include='*.go' --exclude='*_test.go' \
	'\.(Handle|HandleFunc)\("[^"]+"' cmd internal pkg 2>/dev/null |
	sed -E 's/.*\("([^"]+)"/\1/' | sort -u)

noforbid=0
notenant=0
total=0
for r in $routes; do
	total=$((total + 1))
	files=$(grep -rlE --include='*_test.go' "\"$r([\"/?])" cmd internal pkg 2>/dev/null || true)
	forbid=no
	tenant=no
	for f in $files; do
		if grep -qE 'StatusForbidden|\b403\b' "$f"; then forbid=yes; fi
		if grep -qi 'tenant' "$f" && grep -qE 'StatusNotFound|\b404\b' "$f"; then tenant=yes; fi
	done
	[ "$forbid" = no ] && noforbid=$((noforbid + 1))
	[ "$tenant" = no ] && notenant=$((notenant + 1))
	printf '%-14s 403-test:%-3s other-tenant-404-test:%s\n' "$r" "$forbid" "$tenant"
done
echo "routes: $total; without a 403 test: $noforbid; without an other-tenant 404 test: $notenant"
