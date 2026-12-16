package graphql_test

import (
	"strings"
	"testing"
	"time"

	"github.com/99designs/gqlgen/client"

	"github.com/toise-dev/toise/internal/change"
	"github.com/toise-dev/toise/internal/model"
)

const pathQuery = `query($from:ID!,$to:ID!,$maxHops:Int,$rel:String,$asOf:String){
	path(from:$from,to:$to,maxHops:$maxHops,relationType:$rel,asOf:$asOf){
		from{ id } to{ id } reachable hops maxHops
		path{ entity{ id } viaRelation direction }
		convergences{ id } convergenceTotal convergenceNote
	}
}`

type pathResp struct {
	Path *struct {
		From      struct{ ID string }
		To        struct{ ID string }
		Reachable bool
		Hops      int
		MaxHops   int
		Path      []struct {
			Entity      struct{ ID string }
			ViaRelation *string
			Direction   *string
		}
		Convergences     []struct{ ID string }
		ConvergenceTotal int
		ConvergenceNote  *string
	}
}

func TestPathQuery(t *testing.T) {
	s := newStack(t)
	c := s.client(t)
	var resp pathResp
	c.MustPost(pathQuery, &resp, client.Var("from", "process:pid=100"), client.Var("to", "host:host.id=h1"))
	p := resp.Path
	if p == nil {
		t.Fatal("path = null, want an answer")
	}
	if !p.Reachable {
		t.Fatal("process runs_on host: must be reachable")
	}
	if p.Hops != 1 {
		t.Errorf("hops = %d, want 1", p.Hops)
	}
	if p.MaxHops != 10 {
		t.Errorf("maxHops = %d, want the default 10", p.MaxHops)
	}
	if p.From.ID != string(s.procID) || p.To.ID != string(s.hostID) {
		t.Errorf("from/to = %s/%s, want %s/%s", p.From.ID, p.To.ID, s.procID, s.hostID)
	}
	if len(p.Path) != 2 {
		t.Fatalf("path entries = %d, want 2", len(p.Path))
	}
	if p.Path[0].ViaRelation != nil || p.Path[0].Direction != nil {
		t.Errorf("start hop = (%v, %v), want null viaRelation/direction", p.Path[0].ViaRelation, p.Path[0].Direction)
	}
	if p.Path[1].ViaRelation == nil || *p.Path[1].ViaRelation != model.RelRunsOn {
		t.Errorf("hop 1 viaRelation = %v, want runs_on", p.Path[1].ViaRelation)
	}
	if p.Path[1].Direction == nil || *p.Path[1].Direction != "outgoing" {
		t.Errorf("hop 1 direction = %v, want outgoing", p.Path[1].Direction)
	}
}

func TestPathQueryReverseDirection(t *testing.T) {
	s := newStack(t)
	c := s.client(t)
	var resp pathResp
	c.MustPost(pathQuery, &resp, client.Var("from", "host:host.id=h1"), client.Var("to", "process:pid=100"))
	p := resp.Path
	if p == nil || !p.Reachable || p.Hops != 1 {
		t.Fatalf("path = %+v, want a reachable 1-hop answer", p)
	}
	if p.Path[1].ViaRelation == nil || *p.Path[1].ViaRelation != model.RelRunsOn {
		t.Errorf("hop 1 viaRelation = %v, want runs_on", p.Path[1].ViaRelation)
	}
	if p.Path[1].Direction == nil || *p.Path[1].Direction != "incoming" {
		t.Errorf("hop 1 direction = %v, want incoming", p.Path[1].Direction)
	}
}

func TestPathQueryFromEqualsTo(t *testing.T) {
	s := newStack(t)
	c := s.client(t)
	var resp pathResp
	c.MustPost(pathQuery, &resp, client.Var("from", "process:pid=100"), client.Var("to", "process:pid=100"))
	p := resp.Path
	if p == nil || !p.Reachable {
		t.Fatal("from == to must be a reachable answer")
	}
	if p.Hops != 0 {
		t.Errorf("hops = %d, want 0", p.Hops)
	}
	if len(p.Path) != 1 {
		t.Fatalf("path entries = %d, want just the start entity", len(p.Path))
	}
	if p.Path[0].ViaRelation != nil {
		t.Errorf("start hop viaRelation = %v, want null", p.Path[0].ViaRelation)
	}
}

func TestPathQueryMaxHopsBounds(t *testing.T) {
	s := newStack(t)
	c := s.client(t)
	for _, bad := range []int{0, 11} {
		var resp pathResp
		err := c.Post(pathQuery, &resp,
			client.Var("from", "process:pid=100"), client.Var("to", "host:host.id=h1"), client.Var("maxHops", bad))
		if err == nil {
			t.Fatalf("maxHops %d must be rejected", bad)
		}
		if !strings.Contains(err.Error(), "maxHops must be between 1 and 10") {
			t.Fatalf("maxHops %d error = %q, want the 1..10 bounds message", bad, err.Error())
		}
	}
}

func TestPathQueryUnknownHandleIsNull(t *testing.T) {
	s := newStack(t)
	c := s.client(t)
	var resp pathResp
	if err := c.Post(pathQuery, &resp, client.Var("from", "host:host.id=no-such-host"), client.Var("to", "host:host.id=h1")); err != nil {
		t.Fatalf("unknown handle must be a null path, not an error: %v", err)
	}
	if resp.Path != nil {
		t.Fatalf("path = %+v, want null for an unknown endpoint", resp.Path)
	}
}

func TestPathQueryRelationTypeFilter(t *testing.T) {
	s := newStack(t)
	c := s.client(t)
	var resp pathResp
	c.MustPost(pathQuery, &resp,
		client.Var("from", "process:pid=100"), client.Var("to", "host:host.id=h1"), client.Var("rel", "depends_on"))
	p := resp.Path
	if p == nil {
		t.Fatal("path = null, want a filtered answer")
	}
	if p.Reachable {
		t.Fatal("the only edge is runs_on; a depends_on filter must make the path unreachable")
	}
	if len(p.Path) != 0 {
		t.Errorf("path entries = %d, want empty when unreachable", len(p.Path))
	}
}

// TestPathQueryConvergence pins the GraphQL half of #442: two hosts whose
// services share an endpoint are not connected — the shared endpoint is
// reported as the finding.
func TestPathQueryConvergence(t *testing.T) {
	s := newStack(t)
	c := s.client(t)
	epIdentity := []model.KeyValue{
		kv("server.address", "217.182.253.243"),
		{Key: "server.port", Value: model.IntValue(9000)},
		kv("network.transport", "tcp"),
	}
	for _, e := range []change.EntityObservation{
		{Type: model.TypeHost, Identity: []model.KeyValue{kv("host.id", "h2")}, EventTime: t0},
		{Type: model.TypeHost, Identity: []model.KeyValue{kv("host.id", "h3")}, EventTime: t0},
		{Type: "service.instance", Identity: []model.KeyValue{kv("service.instance.id", "svc-a")}, EventTime: t0},
		{Type: "service.instance", Identity: []model.KeyValue{kv("service.instance.id", "svc-b")}, EventTime: t0},
		{Type: "network.endpoint", Identity: epIdentity, EventTime: t0},
	} {
		if _, err := s.engine.ObserveEntity(e); err != nil {
			t.Fatal(err)
		}
	}
	svc := func(id string) change.EndpointRef {
		return change.EndpointRef{Type: "service.instance", Identity: []model.KeyValue{kv("service.instance.id", id)}}
	}
	host := func(id string) change.EndpointRef {
		return change.EndpointRef{Type: model.TypeHost, Identity: []model.KeyValue{kv("host.id", id)}}
	}
	ep := change.EndpointRef{Type: "network.endpoint", Identity: epIdentity}
	for _, r := range []change.RelationObservation{
		{Type: model.RelRunsOn, From: svc("svc-a"), To: host("h2"), EventTime: t0},
		{Type: model.RelRunsOn, From: svc("svc-b"), To: host("h3"), EventTime: t0},
		{Type: "depends_on", From: svc("svc-a"), To: ep, EventTime: t0},
		{Type: "depends_on", From: svc("svc-b"), To: ep, EventTime: t0},
	} {
		if _, _, err := s.engine.ObserveRelation(r); err != nil {
			t.Fatal(err)
		}
	}

	var resp pathResp
	c.MustPost(pathQuery, &resp, client.Var("from", "host:host.id=h2"), client.Var("to", "host:host.id=h3"))
	p := resp.Path
	if p == nil {
		t.Fatal("path = null, want an unreachable answer with convergences")
	}
	if p.Reachable {
		t.Fatal("hosts meeting at a shared endpoint are not connected")
	}
	if p.ConvergenceTotal != 1 || len(p.Convergences) != 1 {
		t.Fatalf("convergences: total=%d listed=%d, want 1/1", p.ConvergenceTotal, len(p.Convergences))
	}
	if p.ConvergenceNote == nil || !strings.Contains(*p.ConvergenceNote, "not evidence") {
		t.Fatalf("convergenceNote = %v, want text containing \"not evidence\"", p.ConvergenceNote)
	}
}

// TestPathQueryAsOf mirrors TestEntitiesAsOf: asOf folds the log to the
// requested instant, so a relation observed later does not exist yet.
func TestPathQueryAsOf(t *testing.T) {
	s := newStack(t)
	c := s.client(t)
	if _, err := s.engine.ObserveEntity(change.EntityObservation{
		Type: model.TypeHost, Identity: []model.KeyValue{kv("host.id", "h9")}, EventTime: t0}); err != nil {
		t.Fatal(err)
	}
	// The relation only exists from t0+90s onward.
	if _, _, err := s.engine.ObserveRelation(change.RelationObservation{
		Type:      model.RelRunsOn,
		From:      change.EndpointRef{Type: model.TypeProcess, Identity: []model.KeyValue{kv("pid", "100")}},
		To:        change.EndpointRef{Type: model.TypeHost, Identity: []model.KeyValue{kv("host.id", "h9")}},
		EventTime: t0.Add(90 * time.Second),
	}); err != nil {
		t.Fatal(err)
	}

	var resp pathResp
	c.MustPost(pathQuery, &resp,
		client.Var("from", "process:pid=100"), client.Var("to", "host:host.id=h9"),
		client.Var("asOf", t0.Add(30*time.Second).Format(time.RFC3339)))
	if resp.Path == nil || resp.Path.Reachable {
		t.Fatal("30s in, the relation does not exist yet: path must be unreachable")
	}

	c.MustPost(pathQuery, &resp, client.Var("from", "process:pid=100"), client.Var("to", "host:host.id=h9"))
	if resp.Path == nil || !resp.Path.Reachable || resp.Path.Hops != 1 {
		t.Fatalf("live path = %+v, want reachable with 1 hop", resp.Path)
	}
}

// TestPathQuerySameAsThreshold: GraphQL must gate same_as crossings on the
// configured confidence, exactly like MCP.
func TestPathQuerySameAsThreshold(t *testing.T) {
	s := newStack(t)
	c := s.client(t)
	observeAlias := func(id string, conf float64) {
		t.Helper()
		if _, err := s.engine.ObserveEntity(change.EntityObservation{
			Type: model.TypeHost, Identity: []model.KeyValue{kv("host.id", id)}, EventTime: t0}); err != nil {
			t.Fatal(err)
		}
		if _, _, err := s.engine.ObserveRelation(change.RelationObservation{
			Type: model.RelSameAs,
			From: change.EndpointRef{Type: model.TypeHost, Identity: []model.KeyValue{kv("host.id", id)}},
			To:   change.EndpointRef{Type: model.TypeHost, Identity: []model.KeyValue{kv("host.id", "h1")}},
			Attributes: []model.KeyValue{
				{Key: "confidence", Value: model.DoubleValue(conf)},
				{Key: "basis", Value: model.StringValue("hyperv-kvp")},
			},
			EventTime: t0,
		}); err != nil {
			t.Fatal(err)
		}
	}
	observeAlias("h1-alias", 0.95)
	observeAlias("h1-weak", 0.5)

	var resp pathResp
	c.MustPost(pathQuery, &resp, client.Var("from", "host:host.id=h1-alias"), client.Var("to", "process:pid=100"))
	if resp.Path == nil || !resp.Path.Reachable {
		t.Fatal("the strong alias must reach the process through same_as then runs_on")
	}
	sawSameAs := false
	for _, h := range resp.Path.Path {
		if h.ViaRelation != nil && *h.ViaRelation == model.RelSameAs {
			sawSameAs = true
		}
	}
	if !sawSameAs {
		t.Error("path must contain a same_as hop")
	}

	c.MustPost(pathQuery, &resp, client.Var("from", "host:host.id=h1-weak"), client.Var("to", "process:pid=100"))
	if resp.Path == nil || resp.Path.Reachable {
		t.Fatal("0.5 confidence is below the default 0.9 threshold: weak alias must not connect")
	}

	// The same edge connects for a deployment that lowered the bar.
	s.res.IdentityThreshold = 0.4
	c.MustPost(pathQuery, &resp, client.Var("from", "host:host.id=h1-weak"), client.Var("to", "process:pid=100"))
	if resp.Path == nil || !resp.Path.Reachable {
		t.Fatal("at threshold 0.4 the weak alias must connect")
	}
}

// The path query accepts identity fingerprints in place of ids for both
// endpoints, and mixes them freely with inline handles (ADR 0035).
func TestPathQueryAcceptsFingerprintHandles(t *testing.T) {
	s := newStack(t)
	c := s.client(t)

	var proc struct {
		Entity struct{ IdentityFingerprint string }
	}
	c.MustPost(`query($id:ID!){ entity(id:$id){ identityFingerprint } }`, &proc, client.Var("id", string(s.procID)))
	if proc.Entity.IdentityFingerprint == "" {
		t.Fatalf("process %s carries no identityFingerprint", s.procID)
	}

	var host struct {
		Entity struct{ IdentityFingerprint string }
	}
	c.MustPost(`query($id:ID!){ entity(id:$id){ identityFingerprint } }`, &host, client.Var("id", string(s.hostID)))
	if host.Entity.IdentityFingerprint == "" {
		t.Fatalf("host %s carries no identityFingerprint", s.hostID)
	}

	assertDirectPath := func(name, from, to string) {
		t.Helper()
		var resp pathResp
		c.MustPost(pathQuery, &resp, client.Var("from", from), client.Var("to", to))
		if resp.Path == nil {
			t.Fatalf("%s: no path in answer", name)
		}
		if !resp.Path.Reachable {
			t.Fatalf("%s: path is not reachable", name)
		}
		if resp.Path.Hops != 1 {
			t.Fatalf("%s: hops = %d, want 1", name, resp.Path.Hops)
		}
		if got := resp.Path.From.ID; got != string(s.procID) {
			t.Fatalf("%s: from = %q, want %q", name, got, s.procID)
		}
		if got := resp.Path.To.ID; got != string(s.hostID) {
			t.Fatalf("%s: to = %q, want %q", name, got, string(s.hostID))
		}
	}

	// Both endpoints given as fingerprints.
	assertDirectPath("fingerprint to fingerprint", proc.Entity.IdentityFingerprint, host.Entity.IdentityFingerprint)

	// A fingerprint mixed with an inline handle.
	assertDirectPath("fingerprint to inline handle", proc.Entity.IdentityFingerprint, "host:host.id=h1")
}

func TestPathQueryMaxHopsBoundsTheSearch(t *testing.T) {
	s := newStack(t)
	c := s.client(t)

	if _, err := s.engine.ObserveEntity(change.EntityObservation{
		Type: model.TypeHost, Identity: []model.KeyValue{kv("host.id", "h2")}, EventTime: t0}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.engine.ObserveRelation(change.RelationObservation{
		Type:      model.RelConnectedTo,
		From:      change.EndpointRef{Type: model.TypeHost, Identity: []model.KeyValue{kv("host.id", "h1")}},
		To:        change.EndpointRef{Type: model.TypeHost, Identity: []model.KeyValue{kv("host.id", "h2")}},
		EventTime: t0,
	}); err != nil {
		t.Fatal(err)
	}

	// With maxHops 1, the 2-hop chain cannot be traversed.
	var resp pathResp
	c.MustPost(pathQuery, &resp,
		client.Var("from", "process:pid=100"), client.Var("to", "host:host.id=h2"),
		client.Var("maxHops", 1))
	if resp.Path == nil {
		t.Fatal("path must not be null")
	}
	if resp.Path.Reachable {
		t.Fatalf("with maxHops 1, 2-hop path must not be reachable: %+v", resp.Path)
	}
	if resp.Path.MaxHops != 1 {
		t.Fatalf("maxHops echoed = %d, want 1", resp.Path.MaxHops)
	}
	if len(resp.Path.Path) != 0 || resp.Path.Hops != 0 {
		t.Fatalf("unreachable path must be empty: path=%+v hops=%d", resp.Path.Path, resp.Path.Hops)
	}

	// With maxHops 2, the full chain process -> h1 -> h2 is reachable.
	c.MustPost(pathQuery, &resp,
		client.Var("from", "process:pid=100"), client.Var("to", "host:host.id=h2"),
		client.Var("maxHops", 2))
	if resp.Path == nil || !resp.Path.Reachable {
		t.Fatalf("with maxHops 2, path must be reachable: %+v", resp.Path)
	}
	if resp.Path.Hops != 2 {
		t.Fatalf("hops = %d, want 2", resp.Path.Hops)
	}
	if len(resp.Path.Path) != 3 {
		t.Fatalf("len(path) = %d, want 3 (process, h1, h2)", len(resp.Path.Path))
	}
	if resp.Path.MaxHops != 2 {
		t.Fatalf("maxHops echoed = %d, want 2", resp.Path.MaxHops)
	}
}

// TestPathQueryConvergenceNoteUsesGraphQLWords pins that the GraphQL surface
// words the convergence note in its own vocabulary: it speaks of maxHops and
// never of MCP's max_depth, and it does not point the caller at an MCP tool
// (get_neighbors) they do not have.
func TestPathQueryConvergenceNoteUsesGraphQLWords(t *testing.T) {
	s := newStack(t)
	c := s.client(t)
	epIdentity := []model.KeyValue{
		kv("server.address", "217.182.253.243"),
		{Key: "server.port", Value: model.IntValue(9000)},
		kv("network.transport", "tcp"),
	}
	for _, e := range []change.EntityObservation{
		{Type: model.TypeHost, Identity: []model.KeyValue{kv("host.id", "h2")}, EventTime: t0},
		{Type: model.TypeHost, Identity: []model.KeyValue{kv("host.id", "h3")}, EventTime: t0},
		{Type: "service.instance", Identity: []model.KeyValue{kv("service.instance.id", "svc-a")}, EventTime: t0},
		{Type: "service.instance", Identity: []model.KeyValue{kv("service.instance.id", "svc-b")}, EventTime: t0},
		{Type: "network.endpoint", Identity: epIdentity, EventTime: t0},
	} {
		if _, err := s.engine.ObserveEntity(e); err != nil {
			t.Fatal(err)
		}
	}
	svc := func(id string) change.EndpointRef {
		return change.EndpointRef{Type: "service.instance", Identity: []model.KeyValue{kv("service.instance.id", id)}}
	}
	host := func(id string) change.EndpointRef {
		return change.EndpointRef{Type: model.TypeHost, Identity: []model.KeyValue{kv("host.id", id)}}
	}
	ep := change.EndpointRef{Type: "network.endpoint", Identity: epIdentity}
	for _, r := range []change.RelationObservation{
		{Type: model.RelRunsOn, From: svc("svc-a"), To: host("h2"), EventTime: t0},
		{Type: model.RelRunsOn, From: svc("svc-b"), To: host("h3"), EventTime: t0},
		{Type: "depends_on", From: svc("svc-a"), To: ep, EventTime: t0},
		{Type: "depends_on", From: svc("svc-b"), To: ep, EventTime: t0},
	} {
		if _, _, err := s.engine.ObserveRelation(r); err != nil {
			t.Fatal(err)
		}
	}

	var resp pathResp
	c.MustPost(pathQuery, &resp, client.Var("from", "host:host.id=h2"), client.Var("to", "host:host.id=h3"))
	p := resp.Path
	if p == nil {
		t.Fatal("path = null, want an unreachable answer with convergences")
	}
	if p.Reachable {
		t.Fatal("hosts meeting at a shared endpoint are not connected")
	}
	if p.ConvergenceNote == nil {
		t.Fatal("convergenceNote = null, want the GraphQL-worded note")
	}
	note := *p.ConvergenceNote
	for _, want := range []string{"maxHops", "not evidence"} {
		if !strings.Contains(note, want) {
			t.Errorf("convergenceNote = %q, want it to contain %q", note, want)
		}
	}
	for _, banned := range []string{"max_depth", "get_neighbors"} {
		if strings.Contains(note, banned) {
			t.Errorf("convergenceNote = %q, must not contain MCP's %q", note, banned)
		}
	}
}
