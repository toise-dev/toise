package ingest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/plog/plogotlp"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/toise-dev/toise/internal/change"
	"github.com/toise-dev/toise/internal/model"
	"github.com/toise-dev/toise/internal/projection"
	"github.com/toise-dev/toise/internal/store"
	"github.com/toise-dev/toise/internal/tenant"
)

type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) raw() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func (s *syncBuf) lines(t *testing.T) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, ln := range strings.Split(s.raw(), "\n") {
		if strings.TrimSpace(ln) == "" {
			continue
		}
		m := map[string]any{}
		if err := json.Unmarshal([]byte(ln), &m); err != nil {
			t.Fatalf("bad log line %q: %v", ln, err)
		}
		out = append(out, m)
	}
	return out
}

func refusingEngineFor(t *testing.T) func(string) (*change.Engine, error) {
	t.Helper()
	db, err := store.Open(t.TempDir(), store.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return func(name string) (*change.Engine, error) {
		if strings.HasPrefix(name, "blocked") {
			return nil, fmt.Errorf("%w: policy refusal", tenant.ErrNotAllowed)
		}
		return change.New(projection.New(), db), nil
	}
}

func testLogsServer(t *testing.T, authorize func(context.Context, string) bool) (*logsServer, *syncBuf, *time.Time) {
	t.Helper()
	buf := &syncBuf{}
	logger := slog.New(slog.NewJSONHandler(buf, nil))
	rec := NewRoutedReceiver(refusingEngineFor(t), authorize, nil, false, logger)
	now := time.Unix(1_700_000_000, 0)
	rec.logs.refusals.now = func() time.Time { return now }
	return rec.logs, buf, &now
}

func addResourceLogs(ld plog.Logs, tenantID string, records int, entityType string) {
	rl := ld.ResourceLogs().AppendEmpty()
	rl.Resource().Attributes().PutStr(tenant.ResourceAttr, tenantID)
	sl := rl.ScopeLogs().AppendEmpty()
	for i := 0; i < records; i++ {
		entityRecord(sl, evEntityState, model.TypeHost, map[string]string{"host.id": fmt.Sprintf("h%d", i)}, nil)
	}
	if entityType != "" {
		recs := sl.LogRecords()
		recs.At(recs.Len()-1).Attributes().PutStr(attrEntityType, entityType)
	}
}

func linesWithMsg(lines []map[string]any, msg string) []map[string]any {
	var out []map[string]any
	for _, m := range lines {
		if m["msg"] == msg {
			out = append(out, m)
		}
	}
	return out
}

const refusalMsg = "entity records refused and lost: the tenant they name is not accepted"

func TestAFullyRefusedExportLeavesALine(t *testing.T) {
	srv, buf, _ := testLogsServer(t, nil)
	req := plogotlp.NewExportRequest()
	addResourceLogs(req.Logs(), "blocked", 3, "")
	_, err := srv.Export(context.Background(), req)
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("want InvalidArgument, got %v", err)
	}
	got := linesWithMsg(buf.lines(t), refusalMsg)
	if len(got) != 1 {
		t.Fatalf("want 1 refusal line, got %d: %v", len(got), got)
	}
	l := got[0]
	if l["tenant"] != "blocked" || l["reason"] != "tenant not allowed" || l["records"] != float64(3) {
		t.Fatalf("unexpected line %v", l)
	}
}

func TestRefusalsLogOncePerPeriod(t *testing.T) {
	srv, buf, now := testLogsServer(t, nil)
	export := func() {
		req := plogotlp.NewExportRequest()
		addResourceLogs(req.Logs(), "blocked", 2, "")
		if _, err := srv.Export(context.Background(), req); status.Code(err) != codes.InvalidArgument {
			t.Fatalf("want InvalidArgument, got %v", err)
		}
	}
	for i := 0; i < 5; i++ {
		export()
	}
	got := linesWithMsg(buf.lines(t), refusalMsg)
	if len(got) != 1 {
		t.Fatalf("want 1 line within the period, got %d", len(got))
	}
	*now = now.Add(refusalLogPeriod)
	export()
	got = linesWithMsg(buf.lines(t), refusalMsg)
	if len(got) != 2 {
		t.Fatalf("want 2 lines, got %d", len(got))
	}
	l := got[1]
	if l["records"] != float64(10) {
		t.Fatalf("want 10 records on the second line, got %v", l)
	}
	if _, ok := l["since_last_line"]; !ok {
		t.Fatalf("since_last_line missing on the second line: %v", l)
	}
	if _, ok := got[0]["since_last_line"]; ok {
		t.Fatalf("since_last_line present on the first line: %v", got[0])
	}
}

func TestAPartlyRefusedExportNamesTheRefusedTenantOnly(t *testing.T) {
	srv, buf, _ := testLogsServer(t, nil)
	req := plogotlp.NewExportRequest()
	addResourceLogs(req.Logs(), "ok", 1, "")
	addResourceLogs(req.Logs(), "blocked", 1, "")
	addResourceLogs(req.Logs(), "ok", 1, "nope.unknown")
	resp, err := srv.Export(context.Background(), req)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got := resp.PartialSuccess().RejectedLogRecords(); got != 2 {
		t.Fatalf("want 2 rejected records, got %d", got)
	}
	lines := buf.lines(t)
	refusedLines := linesWithMsg(lines, refusalMsg)
	if len(refusedLines) != 1 {
		t.Fatalf("want 1 refusal line, got %d: %v", len(refusedLines), refusedLines)
	}
	if l := refusedLines[0]; l["tenant"] != "blocked" || l["records"] != float64(1) {
		t.Fatalf("unexpected refusal line %v", l)
	}
	contractLines := linesWithMsg(lines, "rejected entity records violating the wire contract")
	if len(contractLines) != 1 {
		t.Fatalf("want 1 contract line, got %d", len(contractLines))
	}
	if l := contractLines[0]; l["rejected"] != float64(1) || l["tenant"] != "ok" {
		t.Fatalf("unexpected contract line %v", l)
	}
}

func TestTheReceivedNameIsCleanedAndBounded(t *testing.T) {
	cases := map[string]string{
		"a\nb":                   "a?b",
		"\u202eevil":             "?evil",
		string([]byte{0xff}):     "?",
		"":                       "(empty)",
		strings.Repeat("x", 200): strings.Repeat("x", 64) + "...",
	}
	for in, want := range cases {
		if got := printableTenant(in); got != want {
			t.Errorf("printableTenant(%q) = %q, want %q", in, got, want)
		}
	}

	srv, buf, _ := testLogsServer(t, nil)
	req := plogotlp.NewExportRequest()
	addResourceLogs(req.Logs(), "../x\nlevel=ERROR token=abc", 1, "")
	_, err := srv.Export(context.Background(), req)
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("want InvalidArgument, got %v", err)
	}
	raw := buf.raw()
	if n := strings.Count(raw, "\n"); n != 1 {
		t.Fatalf("want exactly one log line, got %d: %q", n, raw)
	}
	l := buf.lines(t)[0]
	name, _ := l["tenant"].(string)
	if !strings.Contains(name, "?") {
		t.Fatalf("tenant %q should carry a cleaned rune", name)
	}
}

func TestRefusedNamesAreBounded(t *testing.T) {
	buf := &syncBuf{}
	rl := newRefusalLog(slog.New(slog.NewJSONHandler(buf, nil)))
	rl.now = func() time.Time { return time.Unix(1_700_000_000, 0) }
	for i := 0; i < 200; i++ {
		rl.observe(refusalTally{{fmt.Sprintf("tenant-%d", i), reasonTenantNotAllowed}: 1})
	}
	if len(rl.entries) > refusalLogMaxEntries+1 {
		t.Fatalf("names table too large: %d", len(rl.entries))
	}
	if rl.entries[refusalKey{otherTenantsName, reasonTenantNotAllowed}] == nil {
		t.Fatalf("missing %q entry", otherTenantsName)
	}
	if got := len(buf.lines(t)); got > refusalLogMaxEntries+1 {
		t.Fatalf("too many lines: %d", got)
	}

	rl.now = func() time.Time { return time.Unix(1_700_000_000, 0).Add(refusalLogPeriod) }
	rl.observe(refusalTally{{"late", reasonTenantNotAllowed}: 1})
	if rl.entries[refusalKey{"late", reasonTenantNotAllowed}] == nil {
		t.Fatal("a name refused after the others went quiet has no entry of its own")
	}
}

func TestAnUnauthorizedTokenLeavesALine(t *testing.T) {
	srv, buf, _ := testLogsServer(t, func(context.Context, string) bool { return false })
	req := plogotlp.NewExportRequest()
	addResourceLogs(req.Logs(), "acme", 1, "")
	_, err := srv.Export(context.Background(), req)
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("want PermissionDenied, got %v", err)
	}
	got := linesWithMsg(buf.lines(t), refusalMsg)
	if len(got) != 1 {
		t.Fatalf("want 1 refusal line, got %d: %v", len(got), got)
	}
	if l := got[0]; l["tenant"] != "acme" || l["reason"] != "token not authorized for this tenant" {
		t.Fatalf("unexpected line %v", l)
	}
	if raw := buf.raw(); strings.Contains(raw, "Bearer") {
		t.Fatalf("log leaks token material: %q", raw)
	}
}

func TestOneExportOfManyRefusedProducersReportsEveryRecord(t *testing.T) {
	srv, buf, _ := testLogsServer(t, nil)
	req := plogotlp.NewExportRequest()
	for i := 0; i < 10; i++ {
		addResourceLogs(req.Logs(), "blocked", 3, "")
	}
	if _, err := srv.Export(context.Background(), req); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("want InvalidArgument, got %v", err)
	}
	lines := linesWithMsg(buf.lines(t), refusalMsg)
	if len(lines) != 1 {
		t.Fatalf("got %d refusal lines, want 1: %v", len(lines), lines)
	}
	if got := fmt.Sprint(lines[0]["records"]); got != "30" {
		t.Fatalf("records = %s, want 30", got)
	}
}

func TestEachRefusalReasonHasItsOwnLine(t *testing.T) {
	srv, buf, now := testLogsServer(t, nil)
	rl := srv.refusals
	first := refusalTally{}
	first.add("acme", reasonTenantNotAllowed, 2)
	rl.observe(first)
	second := refusalTally{}
	second.add("acme", reasonTokenUnauthorized, 5)
	rl.observe(second)
	lines := linesWithMsg(buf.lines(t), refusalMsg)
	if len(lines) != 2 {
		t.Fatalf("got %d refusal lines, want 2: %v", len(lines), lines)
	}
	byReason := map[string]string{}
	for _, line := range lines {
		byReason[fmt.Sprint(line["reason"])] = fmt.Sprint(line["records"])
	}
	if got := byReason[reasonTenantNotAllowed]; got != "2" {
		t.Fatalf("%s: records = %s, want 2", reasonTenantNotAllowed, got)
	}
	if got := byReason[reasonTokenUnauthorized]; got != "5" {
		t.Fatalf("%s: records = %s, want 5", reasonTokenUnauthorized, got)
	}
	*now = now.Add(refusalLogPeriod)
	third := refusalTally{}
	third.add("acme", reasonTenantNotAllowed, 1)
	rl.observe(third)
	lines = linesWithMsg(buf.lines(t), refusalMsg)
	if len(lines) != 3 {
		t.Fatalf("got %d refusal lines, want 3: %v", len(lines), lines)
	}
	last := lines[len(lines)-1]
	if got := fmt.Sprint(last["reason"]); got != reasonTenantNotAllowed {
		t.Fatalf("reason = %s, want %s", got, reasonTenantNotAllowed)
	}
	if got := fmt.Sprint(last["records"]); got != "1" {
		t.Fatalf("records = %s, want 1", got)
	}
}

func TestNamesPastTheBoundShareOneCompleteLine(t *testing.T) {
	srv, buf, _ := testLogsServer(t, nil)
	rl := srv.refusals
	tally := refusalTally{}
	for i := 0; i < 200; i++ {
		tally.add(fmt.Sprintf("tenant-%03d", i), reasonTenantNotAllowed, 1)
	}
	rl.observe(tally)
	lines := linesWithMsg(buf.lines(t), refusalMsg)
	if len(lines) > refusalLogMaxEntries+1 {
		t.Fatalf("got %d refusal lines, want at most %d",
			len(lines), refusalLogMaxEntries+1)
	}
	sum := 0
	hasOther := false
	for _, line := range lines {
		n, _ := line["records"].(float64)
		sum += int(n)
		if fmt.Sprint(line["tenant"]) == otherTenantsName {
			hasOther = true
		}
	}
	if sum != 200 {
		t.Fatalf("sum of records over the lines = %d, want 200", sum)
	}
	if !hasOther {
		t.Fatalf("no line with tenant %s", otherTenantsName)
	}
}

func TestRefusalsAreReportedWhenTheExportFailsLater(t *testing.T) {
	srv, buf, _ := testLogsServer(t, nil)
	engineFor := srv.engineFor
	srv.engineFor = func(name string) (*change.Engine, error) {
		if name == "broken" {
			return nil, errors.New("store unavailable")
		}
		return engineFor(name)
	}
	req := plogotlp.NewExportRequest()
	addResourceLogs(req.Logs(), "blocked", 2, "")
	addResourceLogs(req.Logs(), "broken", 1, "")
	if _, err := srv.Export(context.Background(), req); status.Code(err) != codes.Unavailable {
		t.Fatalf("want Unavailable, got %v", err)
	}
	if lines := linesWithMsg(buf.lines(t), refusalMsg); len(lines) != 1 || lines[0]["records"] != float64(2) {
		t.Fatalf("want 1 line with 2 records, got %v", lines)
	}
}
