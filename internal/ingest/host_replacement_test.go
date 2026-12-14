package ingest

import (
	"log/slog"
	"testing"
	"time"

	"go.opentelemetry.io/collector/pdata/pcommon"
)

// claimsServer is a receiver whose host claim detectors read a clock the test
// moves, so an identity can go silent without the test waiting.
func claimsServer(clock *time.Time) (*logsServer, *Metrics) {
	now := func() time.Time { return *clock }
	det := func(w time.Duration) map[string]*conflictDetector {
		d := newConflictDetectorWindow(w)
		d.now = now
		return map[string]*conflictDetector{claimsTenant: d}
	}
	m := NewMetrics()
	m.ensure(claimsTenant)
	return &logsServer{
		metrics:     m,
		logger:      slog.New(slog.DiscardHandler),
		conflicts:   det(conflictWindow),
		hostClaims:  det(conflictWindow),
		nameClaims:  det(conflictWindow),
		nameHistory: det(replacementWindow),
	}, m
}

func observeHost(s *logsServer, producer, hostID, name string) {
	attrs := pcommon.NewMap()
	attrs.PutStr(resAttrHostName, name)
	s.conflictsFor(claimsTenant).observe(producer, hostID)
	s.observeHostClaims(claimsTenant, producer, hostID, attrs)
}

// Hardware replaced: the name comes back under a new host.id once the old one
// is silent. Nothing is live twice, so only the remembered identity tells.
func TestReplacedHostIsFlagged(t *testing.T) {
	clock := t0
	s, m := claimsServer(&clock)

	observeHost(s, "agent-a", "0b6f2f8e-0000-4000-8000-0000000000a1", "mail01")
	clock = clock.Add(2 * time.Hour)
	observeHost(s, "agent-a", "0b6f2f8e-0000-4000-8000-0000000000a2", "MAIL01.example.net")

	if got := identityConflicts(t, m, conflictReasonReplacedHostID); got < 1 {
		t.Fatalf("replaced_host_id after a new host.id under a silent name = %v, want >= 1", got)
	}
	if got := identityConflicts(t, m, conflictReasonSharedHostName); got != 0 {
		t.Fatalf("shared_host_name when the old identity is silent = %v, want 0", got)
	}
	counts := s.identityConflictCounts()[claimsTenant]
	if counts[conflictReasonReplacedHostID] != 1 || counts[conflictReasonSharedHostName] != 0 {
		t.Fatalf("gauge counts = %v, want one replaced name and no shared one", counts)
	}
	claims := HostClaims{byID: s.hostClaims[claimsTenant], byName: s.nameClaims[claimsTenant], history: s.nameHistory[claimsTenant]}
	if got := claims.FormerHostIDsOf("mail01", "0b6f2f8e-0000-4000-8000-0000000000a2"); len(got) != 1 || got[0] != "0b6f2f8e-0000-4000-8000-0000000000a1" {
		t.Fatalf("FormerHostIDsOf(new) = %v, want the old host.id", got)
	}
	if got := claims.FormerHostIDsOf("mail01", "0b6f2f8e-0000-4000-8000-0000000000a1"); got != nil {
		t.Fatalf("FormerHostIDsOf(old) = %v, want nil: the old host replaced nothing", got)
	}

	clock = clock.Add(replacementWindow)
	observeHost(s, "agent-a", "0b6f2f8e-0000-4000-8000-0000000000a2", "mail01")
	if got := s.identityConflictCounts()[claimsTenant][conflictReasonReplacedHostID]; got != 0 {
		t.Fatalf("replaced names once the old identity is past the window = %v, want 0", got)
	}
}

// Both identities live is a shared name, not a replacement: one machine is
// not counted twice.
func TestSharedNameIsNotAReplacement(t *testing.T) {
	clock := t0
	s, m := claimsServer(&clock)

	observeHost(s, "agent-a", "0b6f2f8e-0000-4000-8000-0000000000b1", "web01")
	observeHost(s, "agent-b", "0b6f2f8e-0000-4000-8000-0000000000b2", "web01")
	if got := identityConflicts(t, m, conflictReasonReplacedHostID); got != 0 {
		t.Fatalf("replaced_host_id for two live identities = %v, want 0", got)
	}
	counts := s.identityConflictCounts()[claimsTenant]
	if counts[conflictReasonSharedHostName] != 1 || counts[conflictReasonReplacedHostID] != 0 {
		t.Fatalf("gauge counts = %v, want one shared name and no replacement", counts)
	}
}

func TestClonedHostIsCountedOnce(t *testing.T) {
	clock := t0
	s, _ := claimsServer(&clock)

	observeHost(s, "agent-a", "0b6f2f8e-0000-4000-8000-0000000000c1", "web01")
	observeHost(s, "agent-b", "0b6f2f8e-0000-4000-8000-0000000000c1", "web01")
	observeHost(s, "agent-a", "0b6f2f8e-0000-4000-8000-0000000000c1", "web01")
	counts := s.identityConflictCounts()[claimsTenant]
	if counts[conflictReasonSharedHostID] != 1 || counts[conflictReasonSharedInstanceID] != 0 {
		t.Fatalf("gauge counts = %v, want one shared host.id and no shared agent key", counts)
	}
}

// The receiver's own name memory must span the replacement window, or a
// replacement noticed hours later is never seen.
func TestNameHistorySpansReplacementWindow(t *testing.T) {
	s := &logsServer{nameHistory: map[string]*conflictDetector{}}
	if got := s.historyFor(claimsTenant).window; got != replacementWindow {
		t.Fatalf("name history window = %v, want %v", got, replacementWindow)
	}
}

// A rename keeps the host.id: from a short name to a full one, or to another
// name altogether, it is one machine and no claim of any kind.
func TestRenamedHostIsNotAConflict(t *testing.T) {
	clock := t0
	s, m := claimsServer(&clock)

	observeHost(s, "agent-a", "0b6f2f8e-0000-4000-8000-0000000000e1", "DASH01")
	clock = clock.Add(10 * time.Minute)
	observeHost(s, "agent-a", "0b6f2f8e-0000-4000-8000-0000000000e1", "dash01.example.net")
	clock = clock.Add(2 * time.Hour)
	observeHost(s, "agent-a", "0b6f2f8e-0000-4000-8000-0000000000e1", "report01.example.net")

	for _, reason := range []string{conflictReasonSharedHostID, conflictReasonSharedHostName, conflictReasonReplacedHostID} {
		if got := identityConflicts(t, m, reason); got != 0 {
			t.Fatalf("%s after a rename = %v, want 0", reason, got)
		}
	}
	for reason, n := range s.identityConflictCounts()[claimsTenant] {
		if n != 0 {
			t.Fatalf("gauge %s after a rename = %d, want 0", reason, n)
		}
	}
}

// A second identity that came and went while the original carried on is a
// past shared name, not a replacement: the host reporting now is the oldest.
func TestTransientSecondIdentityIsNotAReplacement(t *testing.T) {
	clock := t0
	s, m := claimsServer(&clock)

	observeHost(s, "agent-a", "0b6f2f8e-0000-4000-8000-0000000000f1", "web01")
	clock = clock.Add(time.Minute)
	observeHost(s, "agent-b", "0b6f2f8e-0000-4000-8000-0000000000f2", "web01")
	clock = clock.Add(2 * time.Hour)
	observeHost(s, "agent-a", "0b6f2f8e-0000-4000-8000-0000000000f1", "web01")

	if got := identityConflicts(t, m, conflictReasonReplacedHostID); got != 0 {
		t.Fatalf("replaced_host_id while the original carries on = %v, want 0", got)
	}
	if got := s.identityConflictCounts()[claimsTenant][conflictReasonReplacedHostID]; got != 0 {
		t.Fatalf("gauge replaced names while the original carries on = %d, want 0", got)
	}
}
