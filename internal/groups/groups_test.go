package groups

import (
	"fmt"
	"testing"

	"github.com/toise-dev/toise/internal/model"
)

const siteKey = "senhub.location.site"

// ent builds an entity whose identity is its id, so fingerprints differ.
func ent(typ, id string, attrs ...model.KeyValue) model.Entity {
	return model.Entity{
		ID: model.EntityID(id), Type: typ,
		Identity:   []model.KeyValue{{Key: "id", Value: model.StringValue(id)}},
		Attributes: attrs,
	}
}

func rel(typ, from, to string) model.Relation {
	return model.Relation{ID: model.ComputeRelationID(typ, model.EntityID(from), model.EntityID(to)), Type: typ, From: model.EntityID(from), To: model.EntityID(to)}
}

func site(v string) model.KeyValue {
	return model.KeyValue{Key: siteKey, Value: model.StringValue(v)}
}

// summarize runs Summarize and checks the two invariants every answer keeps.
func summarize(t *testing.T, es []model.Entity, rs []model.Relation, opt Options) Summary {
	t.Helper()
	s := Summarize(es, rs, opt)
	ents, rels := 0, 0
	for _, g := range s.Groups {
		ents += g.Count
		rels += g.InternalRelations
		if g.ByType == nil {
			t.Fatalf("group %q has a nil ByType", g.Value)
		}
	}
	for _, l := range s.Links {
		rels += l.Count
	}
	if ents != s.TotalEntities || rels != s.TotalRelations {
		t.Fatalf("invariants: groups sum %d vs %d entities, relations sum %d vs %d", ents, s.TotalEntities, rels, s.TotalRelations)
	}
	if s.Groups == nil || s.Links == nil {
		t.Fatal("nil slices in the summary")
	}
	return s
}

func groupOf(s Summary, value string) (Group, bool) {
	for _, g := range s.Groups {
		if g.Value == value {
			return g, true
		}
	}
	return Group{}, false
}

func TestOwnValueWinsOverInheritance(t *testing.T) {
	s := summarize(t,
		[]model.Entity{ent(model.TypeHost, "h1", site("paris")), ent(model.TypeProcess, "p1", site("berlin"))},
		[]model.Relation{rel(model.RelRunsOn, "p1", "h1")},
		Options{Key: siteKey, Inherit: true})
	if g, _ := groupOf(s, "berlin"); g.Count != 1 || g.Direct != 1 {
		t.Fatalf("own value lost: %+v", s.Groups)
	}
	if len(s.Links) != 1 || s.Links[0].From != "berlin" || s.Links[0].To != "paris" {
		t.Fatalf("link = %+v, want berlin -> paris", s.Links)
	}
}

func TestChainOfEightInherits(t *testing.T) {
	es := []model.Entity{ent(model.TypeHost, "h", site("paris"))}
	var rs []model.Relation
	prev := "h"
	for i := 1; i <= 8; i++ {
		id := fmt.Sprintf("c%d", i)
		es = append(es, ent("container", id))
		rs = append(rs, rel(model.RelRunsOn, id, prev))
		prev = id
	}
	// Reverse the relations so a single pass cannot settle the chain.
	for i, j := 0, len(rs)-1; i < j; i, j = i+1, j-1 {
		rs[i], rs[j] = rs[j], rs[i]
	}
	s := summarize(t, es, rs, Options{Key: siteKey, Inherit: true})
	if len(s.Groups) != 1 || s.Groups[0].Value != "paris" || s.Groups[0].Count != 9 || s.Groups[0].Direct != 1 || s.Groups[0].InternalRelations != 8 {
		t.Fatalf("chain not inherited end to end: %+v", s.Groups)
	}
}

func TestHasInterfaceInheritsTowardTarget(t *testing.T) {
	s := summarize(t,
		[]model.Entity{ent(model.TypeHost, "h1", site("paris")), ent(model.TypeNetworkInterface, "i1")},
		[]model.Relation{rel(model.RelHasInterface, "h1", "i1")},
		Options{Key: siteKey, Inherit: true})
	if g, _ := groupOf(s, "paris"); g.Count != 2 || g.Direct != 1 {
		t.Fatalf("interface did not inherit from its host: %+v", s.Groups)
	}
}

func TestDependsOnNeverCarriesValue(t *testing.T) {
	s := summarize(t,
		[]model.Entity{ent(model.TypeProcess, "p1", site("paris")), ent(model.TypeProcess, "p2")},
		[]model.Relation{rel(model.RelDependsOn, "p2", "p1")},
		Options{Key: siteKey, Inherit: true})
	if g, ok := groupOf(s, ""); !ok || g.Count != 1 {
		t.Fatalf("depends_on carried a value: %+v", s.Groups)
	}
}

func TestSmallestFingerprintWinsWhateverTheOrder(t *testing.T) {
	a, b, p := ent(model.TypeHost, "a", site("paris")), ent(model.TypeHost, "b", site("berlin")), ent(model.TypeProcess, "p")
	want := "paris"
	if b.IdentityHash() < a.IdentityHash() {
		want = "berlin"
	}
	ra, rb := rel(model.RelRunsOn, "p", "a"), rel(model.RelRunsOn, "p", "b")
	for _, order := range []struct {
		es []model.Entity
		rs []model.Relation
	}{
		{[]model.Entity{a, b, p}, []model.Relation{ra, rb}},
		{[]model.Entity{p, b, a}, []model.Relation{rb, ra}},
	} {
		s := summarize(t, order.es, order.rs, Options{Key: siteKey, Inherit: true})
		if g, _ := groupOf(s, want); g.Count != 2 || g.Direct != 1 {
			t.Fatalf("want the process in %q (smaller fingerprint): %+v", want, s.Groups)
		}
	}
}

func TestRenamedKeyReadsEverySpelling(t *testing.T) {
	old := ent(model.TypeHost, "h1", model.KeyValue{Key: "entity.location.site", Value: model.StringValue("paris")})
	cur := ent(model.TypeHost, "h2", site("lyon"))
	for _, key := range []string{"senhub.location.site", "entity.location.site"} {
		s := summarize(t, []model.Entity{old, cur}, nil, Options{Key: key})
		if _, ok := groupOf(s, "paris"); !ok {
			t.Fatalf("key %q missed the old spelling: %+v", key, s.Groups)
		}
		if _, ok := groupOf(s, "lyon"); !ok {
			t.Fatalf("key %q missed the current spelling: %+v", key, s.Groups)
		}
	}
}

func TestExcludedHostStillPassesItsValue(t *testing.T) {
	s := summarize(t,
		[]model.Entity{ent(model.TypeHost, "h1", site("paris")), ent(model.TypeProcess, "p1")},
		[]model.Relation{rel(model.RelRunsOn, "p1", "h1")},
		Options{Key: siteKey, Inherit: true, Exclude: map[string]struct{}{model.TypeHost: {}}})
	if s.TotalEntities != 1 || len(s.Groups) != 1 || s.Groups[0].Value != "paris" || s.Groups[0].Direct != 0 {
		t.Fatalf("want only the process, in paris by inheritance: %+v", s)
	}
	if s.TotalRelations != 0 {
		t.Fatalf("a relation with an excluded end was counted: %+v", s)
	}
}

func TestIncludeLimitsCounts(t *testing.T) {
	s := summarize(t,
		[]model.Entity{ent(model.TypeHost, "h1", site("paris")), ent(model.TypeProcess, "p1", site("paris"))},
		[]model.Relation{rel(model.RelRunsOn, "p1", "h1")},
		Options{Key: siteKey, Include: map[string]struct{}{model.TypeHost: {}}})
	if s.TotalEntities != 1 || s.Groups[0].ByType[0].Type != model.TypeHost || s.TotalRelations != 0 {
		t.Fatalf("include ignored: %+v", s)
	}
}

func TestSortingPutsNoValueLast(t *testing.T) {
	s := summarize(t, []model.Entity{
		ent(model.TypeHost, "h1"), ent(model.TypeHost, "h2"), ent(model.TypeHost, "h3"),
		ent(model.TypeHost, "h4", site("paris")), ent(model.TypeHost, "h5", site("lyon")), ent(model.TypeHost, "h6", site("lyon")),
	}, nil, Options{Key: siteKey})
	got := []string{}
	for _, g := range s.Groups {
		got = append(got, g.Value)
	}
	if fmt.Sprint(got) != fmt.Sprint([]string{"lyon", "paris", ""}) {
		t.Fatalf("order = %q, want [lyon paris \"\"]", got)
	}
}

func TestNoInheritKeepsOwnValuesOnly(t *testing.T) {
	s := summarize(t,
		[]model.Entity{ent(model.TypeHost, "h1", site("paris")), ent(model.TypeProcess, "p1")},
		[]model.Relation{rel(model.RelRunsOn, "p1", "h1")},
		Options{Key: siteKey, Inherit: false})
	if len(s.Groups) != 2 || len(s.Links) != 1 || s.Links[0].From != "" || s.Links[0].To != "paris" {
		t.Fatalf("unexpected inheritance: %+v", s)
	}
}

// Every placement type carries the value toward its child end, and only there.
func TestPlacementDirections(t *testing.T) {
	for _, tc := range []struct {
		typ         string
		childIsFrom bool
	}{
		{model.RelRunsOn, true}, {model.RelScheduledOn, true}, {model.RelInstalledOn, true},
		{model.RelBoundTo, true}, {model.RelListensOn, true},
		{model.RelHasInterface, false}, {model.RelHasRoute, false},
	} {
		t.Run(tc.typ, func(t *testing.T) {
			from, to := ent("thing", "from"), ent("thing", "to")
			if tc.childIsFrom {
				to.Attributes = []model.KeyValue{site("paris")}
			} else {
				from.Attributes = []model.KeyValue{site("paris")}
			}
			s := summarize(t, []model.Entity{from, to}, []model.Relation{rel(tc.typ, "from", "to")}, Options{Key: siteKey, Inherit: true})
			if g, _ := groupOf(s, "paris"); g.Count != 2 || g.Direct != 1 || g.InternalRelations != 1 {
				t.Fatalf("%s did not carry the value to its child: %+v", tc.typ, s.Groups)
			}
			// The other way round, nothing is inherited.
			from.Attributes, to.Attributes = to.Attributes, from.Attributes
			s = summarize(t, []model.Entity{from, to}, []model.Relation{rel(tc.typ, "from", "to")}, Options{Key: siteKey, Inherit: true})
			if g, _ := groupOf(s, "paris"); g.Count != 1 {
				t.Fatalf("%s carried the value toward its parent: %+v", tc.typ, s.Groups)
			}
		})
	}
}

// A long placement chain settles in one walk, not one pass per link.
func TestLongChainSettlesInOneWalk(t *testing.T) {
	const n = 20000
	es := make([]model.Entity, 0, n+1)
	rs := make([]model.Relation, 0, n)
	es = append(es, ent(model.TypeHost, "h", site("paris")))
	prev := "h"
	for i := range n {
		id := fmt.Sprintf("c%d", i)
		es = append(es, ent("container", id))
		rs = append(rs, rel(model.RelRunsOn, id, prev))
		prev = id
	}
	s := summarize(t, es, rs, Options{Key: siteKey, Inherit: true})
	if len(s.Groups) != 1 || s.Groups[0].Count != n+1 || s.Groups[0].InternalRelations != n {
		t.Fatalf("chain of %d not settled: %+v", n, s.Groups)
	}
}

func TestCycleTerminatesAndInherits(t *testing.T) {
	entities := []model.Entity{
		ent(model.TypeHost, "h", site("paris")),
		ent(model.TypeHost, "a"),
		ent(model.TypeHost, "b"),
	}
	relations := []model.Relation{
		rel(model.RelRunsOn, "a", "b"),
		rel(model.RelRunsOn, "b", "a"),
		rel(model.RelRunsOn, "a", "h"),
	}

	s := summarize(t, entities, relations, Options{Key: siteKey, Inherit: true})

	g, ok := groupOf(s, "paris")
	if !ok {
		t.Fatalf("expected group %q, got %+v", "paris", s)
	}
	if g.Count != 3 {
		t.Errorf("Count = %d, want 3", g.Count)
	}
	if g.Direct != 1 {
		t.Errorf("Direct = %d, want 1", g.Direct)
	}
	if g.InternalRelations != 3 {
		t.Errorf("InternalRelations = %d, want 3", g.InternalRelations)
	}

	// A cycle with no valued entity at all settles in the empty group.
	entities = []model.Entity{
		ent(model.TypeHost, "x"),
		ent(model.TypeHost, "y"),
	}
	relations = []model.Relation{
		rel(model.RelRunsOn, "x", "y"),
		rel(model.RelRunsOn, "y", "x"),
	}

	s = summarize(t, entities, relations, Options{Key: siteKey, Inherit: true})

	g, ok = groupOf(s, "")
	if !ok {
		t.Fatalf("expected group %q, got %+v", "", s)
	}
	if g.Count != 2 {
		t.Errorf("Count = %d, want 2", g.Count)
	}
}

func TestLayerOrderDecidesNotParentOrder(t *testing.T) {
	entities := []model.Entity{
		ent(model.TypeHost, "h1", site("paris")),
		ent(model.TypeHost, "h2", site("lyon")),
		ent("container", "m"),
		ent("container", "c"),
	}
	base := []model.Relation{
		rel(model.RelRunsOn, "m", "h2"),
	}
	cToH1 := rel(model.RelRunsOn, "c", "h1")
	cToM := rel(model.RelRunsOn, "c", "m")

	for name, rs := range map[string][]model.Relation{
		"h1 first": append(append([]model.Relation{}, base...), cToH1, cToM),
		"m first":  append(append([]model.Relation{}, base...), cToM, cToH1),
	} {
		s := summarize(t, entities, rs, Options{Key: siteKey, Inherit: true})

		paris, ok := groupOf(s, "paris")
		if !ok {
			t.Fatalf("%s: expected group %q, got %+v", name, "paris", s)
		}
		if paris.Count != 2 {
			t.Errorf("%s: paris Count = %d, want 2", name, paris.Count)
		}
		lyon, ok := groupOf(s, "lyon")
		if !ok {
			t.Fatalf("%s: expected group %q, got %+v", name, "lyon", s)
		}
		if lyon.Count != 2 {
			t.Errorf("%s: lyon Count = %d, want 2", name, lyon.Count)
		}
	}
}
