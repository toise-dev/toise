package ingest

import (
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
)

const (
	// refusalLogPeriod is the minimum interval between two log lines for the
	// same refused tenant name and reason.
	refusalLogPeriod = 10 * time.Minute
	// refusalLogMaxEntries bounds the memory used to track refused tenants.
	refusalLogMaxEntries = 64
	// otherTenantsName gathers refusals of names that no longer fit in the
	// table.
	otherTenantsName  = "(other tenants)"
	invalidHeaderName = "(invalid header)"

	reasonInvalidTenant     = "invalid tenant id"
	reasonTokenUnauthorized = "token not authorized for this tenant"
	reasonTenantNotAllowed  = "tenant not allowed"
	maxPrintableTenantRunes = 64
)

// printableTenant makes a received tenant name safe as a map key and in a log
// line: only letters, digits and ". _ - / space" survive, anything else
// (including invalid UTF-8, control and bidi characters) becomes '?', and the
// result is bounded to 64 runes.
func printableTenant(raw string) string {
	var b strings.Builder
	truncated := false
	n := 0
	for _, r := range raw {
		if n == maxPrintableTenantRunes {
			truncated = true
			break
		}
		switch {
		case unicode.IsLetter(r) || unicode.IsDigit(r),
			r == '.', r == '_', r == '-', r == '/', r == ' ':
			b.WriteRune(r)
		default:
			b.WriteByte('?')
		}
		n++
	}
	if truncated {
		b.WriteString("...")
	}
	if b.Len() == 0 {
		return "(empty)"
	}
	return b.String()
}

type refusedTenant struct {
	unreported int
	lastLine   time.Time
	lastSeen   time.Time
	reported   bool
}

// refusalKey identifies one refused tenant under one refusal reason.
type refusalKey struct {
	tenant string
	reason string
}

// refusalTally holds the refused records of one export, grouped by tenant and
// reason.
type refusalTally map[refusalKey]int

// add accounts for records refused under tenant and reason.
func (t refusalTally) add(tenant, reason string, records int) {
	t[refusalKey{tenant: tenant, reason: reason}] += records
}

// refusalLog rate-limits the warning lines written when entity records are
// refused and lost because their tenant is not accepted: one line at the
// first refusal of a tenant and reason, then at most one per period,
// carrying the count refused since the previous line.
//
// Refused records that arrive less than one period after a line, with
// nothing following them, stay unreported in the log; the
// toise_ingest_tenant_rejections_total metric counts refused producers, not
// records.
type refusalLog struct {
	mu      sync.Mutex
	now     func() time.Time
	logger  *slog.Logger
	period  time.Duration
	entries map[refusalKey]*refusedTenant
}

func newRefusalLog(logger *slog.Logger) *refusalLog {
	return &refusalLog{
		now:     time.Now,
		logger:  logger,
		period:  refusalLogPeriod,
		entries: map[refusalKey]*refusedTenant{},
	}
}

// evictLocked drops one entry not refused for a period, moving what it had
// not reported to the otherTenantsName entry of the same reason, and says
// whether it made room. An otherTenantsName entry is never evicted.
func (r *refusalLog) evictLocked(now time.Time) bool {
	for k, e := range r.entries {
		if k.tenant == otherTenantsName || now.Sub(e.lastSeen) < r.period {
			continue
		}
		delete(r.entries, k)
		if e.unreported > 0 {
			other := refusalKey{tenant: otherTenantsName, reason: k.reason}
			r.entryLocked(other).unreported += e.unreported
		}
		return true
	}
	return false
}

func (r *refusalLog) entryLocked(key refusalKey) *refusedTenant {
	e := r.entries[key]
	if e == nil {
		e = &refusedTenant{}
		r.entries[key] = e
	}
	return e
}

// observe accounts for the records of one refused export, grouped by tenant
// and reason in tally: tenant names must come from printableTenant or be a
// fixed name in parentheses, so a received name cannot pass for a fixed one.
// A nil receiver or an empty tally does nothing: servers built without the
// constructor have no log.
func (r *refusalLog) observe(tally refusalTally) {
	if r == nil || len(tally) == 0 {
		return
	}
	now := r.now()
	keys := make([]refusalKey, 0, len(tally))
	for k := range tally {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].tenant != keys[j].tenant {
			return keys[i].tenant < keys[j].tenant
		}
		return keys[i].reason < keys[j].reason
	})
	type dueLine struct {
		key   refusalKey
		count int
		first bool
		since time.Duration
	}
	var lines []dueLine
	var touched []refusalKey
	seen := map[refusalKey]bool{}
	r.mu.Lock()
	for _, k := range keys {
		key := k
		if r.entries[key] == nil &&
			len(r.entries) >= refusalLogMaxEntries && !r.evictLocked(now) {
			key = refusalKey{tenant: otherTenantsName, reason: k.reason}
		}
		e := r.entryLocked(key)
		e.lastSeen = now
		e.unreported += tally[k]
		if !seen[key] {
			seen[key] = true
			touched = append(touched, key)
		}
	}
	// Decided once every count is in: several names can share one entry.
	for _, key := range touched {
		e := r.entries[key]
		if e.reported && now.Sub(e.lastLine) < r.period {
			continue
		}
		n := e.unreported
		first := !e.reported
		var since time.Duration
		if !first {
			since = now.Sub(e.lastLine).Round(time.Second)
		}
		e.unreported = 0
		e.lastLine = now
		e.reported = true
		lines = append(lines, dueLine{key: key, count: n, first: first, since: since})
	}
	// The lines are written outside the mutex: a slow handler must not hold
	// up ingestion.
	r.mu.Unlock()
	for _, l := range lines {
		args := []any{
			"tenant", l.key.tenant, "reason", l.key.reason, "records", l.count,
		}
		if !l.first {
			args = append(args, "since_last_line", l.since)
		}
		r.logger.Warn(
			"entity records refused and lost: the tenant they name is not accepted",
			args...,
		)
	}
}
