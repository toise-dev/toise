package ingest

import (
	"log/slog"
	"strings"
	"sync"
	"time"
	"unicode"
)

const (
	// refusalLogPeriod is the minimum interval between two log lines for the
	// same refused tenant name.
	refusalLogPeriod = 10 * time.Minute
	// refusalLogMaxNames bounds the memory used to track refused names.
	refusalLogMaxNames = 64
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

// refusalLog rate-limits the warning lines written when entity records are
// refused and lost because their tenant is not accepted: one line at the
// first refusal of a name, then at most one per period, carrying the count
// refused since the previous line.
//
// Refused records that arrive less than one period after a line, with nothing
// following them, stay unreported in the log; the
// toise_ingest_tenant_rejections_total metric counts every refusal.
type refusalLog struct {
	mu     sync.Mutex
	now    func() time.Time
	logger *slog.Logger
	period time.Duration
	names  map[string]*refusedTenant
}

func newRefusalLog(logger *slog.Logger) *refusalLog {
	return &refusalLog{
		now:    time.Now,
		logger: logger,
		period: refusalLogPeriod,
		names:  map[string]*refusedTenant{},
	}
}

// evictLocked drops one name not refused for a period, moving what it had not
// reported to otherTenantsName, and says whether it made room.
func (r *refusalLog) evictLocked(now time.Time) bool {
	for name, e := range r.names {
		if name == otherTenantsName || now.Sub(e.lastSeen) < r.period {
			continue
		}
		delete(r.names, name)
		if e.unreported > 0 {
			r.entryLocked(otherTenantsName).unreported += e.unreported
		}
		return true
	}
	return false
}

func (r *refusalLog) entryLocked(name string) *refusedTenant {
	e := r.names[name]
	if e == nil {
		e = &refusedTenant{}
		r.names[name] = e
	}
	return e
}

// observe accounts for records refused under name, which must come from
// printableTenant or be a fixed name in parentheses: a received name never
// holds a parenthesis, so it cannot pass for a fixed one. A nil receiver does nothing: servers built without the constructor have no log.
func (r *refusalLog) observe(name, reason string, records int) {
	if r == nil {
		return
	}
	now := r.now()
	r.mu.Lock()
	if r.names[name] == nil && len(r.names) >= refusalLogMaxNames && !r.evictLocked(now) {
		name = otherTenantsName
	}
	e := r.entryLocked(name)
	e.lastSeen = now
	e.unreported += records
	if e.reported && now.Sub(e.lastLine) < r.period {
		r.mu.Unlock()
		return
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
	// The line is written outside the mutex: a slow handler must not hold up
	// ingestion.
	r.mu.Unlock()
	args := []any{"tenant", name, "reason", reason, "records", n}
	if !first {
		args = append(args, "since_last_line", since)
	}
	r.logger.Warn("entity records refused and lost: the tenant they name is not accepted", args...)
}
