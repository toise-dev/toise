package projection

import (
	"crypto/sha256"
	"flag"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/toise-dev/toise/internal/groups"
	"github.com/toise-dev/toise/internal/model"
)

var updateGolden = flag.Bool("update-golden", false, "rewrite testdata/projection_golden.txt")

const (
	goldenPath   = "testdata/projection_golden.txt"
	goldenSeeds  = 6
	goldenEvents = 3000
	goldenStep   = 300
)

var goldenTypes = []string{"host", "container", "process", "service.instance", "network.address"}

var goldenIdentityKeys = map[string]string{
	"host":             "host.id",
	"container":        "container.id",
	"process":          "process.pid",
	"service.instance": "service.instance.id",
	"network.address":  "network.address",
}

var goldenIdentityValues = func() []string {
	vals := make([]string, 12)
	for i := range vals {
		vals[i] = fmt.Sprintf("val%02d", i)
	}
	return vals
}()

var goldenEnvs = []string{"prod", "dev", ""}
var goldenSites = []string{"s1", "s2"}

var goldenRelTypes = []string{"runs_on", "hosts", "contains", "depends_on", "connects_to"}

var goldenIDs = func() []model.EntityID {
	ids := make([]model.EntityID, 80)
	for i := range ids {
		ids[i] = model.EntityID(fmt.Sprintf("e%02d", i))
	}
	return ids
}()

var goldenNbrIDs = func() []model.EntityID {
	ids := make([]model.EntityID, 10)
	for i := range ids {
		ids[i] = model.EntityID(fmt.Sprintf("e%02d", i*7))
	}
	return ids
}()

var goldenMethodNames = []string{"get", "rel", "counts", "list", "page", "nbr", "match", "snap", "byval", "sum", "idx"}

type namedDigest struct {
	name string
	sum  [sha256.Size]byte
}

func TestProjectionGolden(t *testing.T) {
	lines := make([]string, 0, goldenSeeds*(goldenEvents/goldenStep))
	for seed := uint64(1); seed <= goldenSeeds; seed++ {
		lines = append(lines, runGoldenSeed(seed)...)
	}
	if *updateGolden {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatalf("create testdata dir: %v", err)
		}
		if err := os.WriteFile(goldenPath, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
			t.Fatalf("write golden file: %v", err)
		}
		return
	}
	data, err := os.ReadFile(goldenPath)
	if err != nil {
		if os.IsNotExist(err) {
			t.Fatalf("golden file %s not found; run go test ./internal/projection -update-golden to generate it", goldenPath)
		}
		t.Fatalf("read golden file: %v", err)
	}
	want := strings.Split(strings.TrimRight(string(data), "\n"), "\n")
	if len(want) != len(lines) {
		t.Fatalf("golden file %s has %d lines, current code produced %d checkpoints; run with -update-golden if this change is intentional", goldenPath, len(want), len(lines))
	}
	for i := range lines {
		if lines[i] == want[i] {
			continue
		}
		fields := strings.Fields(lines[i])
		seedTok, stepTok := "?", "?"
		if len(fields) >= 2 {
			seedTok, stepTok = fields[0], fields[1]
		}
		got := methodTokens(lines[i])
		wantM := methodTokens(want[i])
		var diffs []string
		for _, name := range goldenMethodNames {
			if got[name] != wantM[name] {
				diffs = append(diffs, name)
			}
		}
		t.Fatalf("golden mismatch at %s %s (line %d): differing read methods: %s", seedTok, stepTok, i+1, strings.Join(diffs, ","))
	}
}

func methodTokens(line string) map[string]string {
	m := make(map[string]string)
	fields := strings.Fields(line)
	if len(fields) < 3 {
		return m
	}
	for _, f := range fields[3:] {
		if i := strings.IndexByte(f, '='); i >= 0 {
			m[f[:i]] = f[i+1:]
		}
	}
	return m
}

func runGoldenSeed(seed uint64) []string {
	var g *Graph
	if seed <= 3 {
		g = New()
	} else {
		g = NewWithTombstoneCap(5)
	}
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	g.SetClock(func() time.Time { return now })
	r := rand.New(rand.NewPCG(seed, seed*7919))
	relIDs := make(map[model.RelationID]struct{})
	var lines []string
	for i := 1; i <= goldenEvents; i++ {
		now = now.Add(7 * time.Second)
		if r.IntN(150) == 0 {
			now = now.Add(20 * time.Minute)
			g.PruneTombstones()
		}
		g.Apply(genEvent(r, now, relIDs))
		if i%goldenStep == 0 {
			digests := checkpointDigests(g, sortedRelationIDs(relIDs), now)
			lines = append(lines, formatGoldenLine(seed, i, digests))
		}
	}
	return lines
}

func genEvent(r *rand.Rand, now time.Time, relIDs map[model.RelationID]struct{}) model.Event {
	n := r.IntN(100)
	if n >= 80 {
		return genRelationEvent(r, now, relIDs)
	}
	return genEntityEvent(r, now, n)
}

func genEntityEvent(r *rand.Rand, now time.Time, n int) model.Event {
	typ := goldenTypes[r.IntN(len(goldenTypes))]
	e := model.Entity{
		ID:       goldenIDs[r.IntN(len(goldenIDs))],
		Type:     typ,
		Identity: []model.KeyValue{{Key: goldenIdentityKeys[typ], Value: model.StringValue(goldenIdentityValues[r.IntN(len(goldenIdentityValues))])}},
	}
	if r.IntN(3) == 0 {
		e.Attributes = append(e.Attributes, model.KeyValue{Key: "deployment.environment.name", Value: model.StringValue(goldenEnvs[r.IntN(len(goldenEnvs))])})
	}
	if r.IntN(3) == 0 {
		e.Attributes = append(e.Attributes, model.KeyValue{Key: "senhub.location.site", Value: model.StringValue(goldenSites[r.IntN(len(goldenSites))])})
	}
	var ct model.ChangeType
	switch {
	case n < 35:
		ct = model.EntityCreated
	case n < 50:
		ct = model.EntityAttributeUpdated
	case n < 55:
		ct = model.EntityStateChanged
	case n < 60:
		ct = model.EntityIdentityChanged
	case n < 75:
		ct = model.EntityDeleted
	default:
		ct = model.EntityUnchanged
	}
	return model.Event{Entity: &model.EntityEvent{ChangeType: ct, Entity: e, EventTime: now, RecordedAt: now}}
}

func genRelationEvent(r *rand.Rand, now time.Time, relIDs map[model.RelationID]struct{}) model.Event {
	typ := goldenRelTypes[r.IntN(len(goldenRelTypes))]
	from := goldenIDs[r.IntN(len(goldenIDs))]
	to := goldenIDs[r.IntN(len(goldenIDs))]
	rel := model.Relation{
		ID:   model.ComputeRelationID(typ, from, to),
		Type: typ,
		From: from,
		To:   to,
	}
	if r.IntN(2) == 0 {
		rel.Attributes = append(rel.Attributes, model.KeyValue{Key: "weight", Value: model.StringValue(goldenIdentityValues[r.IntN(len(goldenIdentityValues))])})
	}
	relIDs[rel.ID] = struct{}{}
	var ct model.ChangeType
	switch n := r.IntN(10); {
	case n < 6:
		ct = model.RelationAdded
	case n < 9:
		ct = model.RelationRemoved
	default:
		ct = model.RelationAttributeChanged
	}
	return model.Event{Relation: &model.RelationEvent{ChangeType: ct, Relation: rel, EventTime: now, RecordedAt: now}}
}

func sortedRelationIDs(m map[model.RelationID]struct{}) []model.RelationID {
	out := make([]model.RelationID, 0, len(m))
	for id := range m {
		out = append(out, id)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

func checkpointDigests(g *Graph, relIDs []model.RelationID, now time.Time) []namedDigest {
	type entry struct {
		name string
		fn   func(w io.Writer)
	}
	entries := []entry{
		{"get", func(w io.Writer) {
			for _, id := range goldenIDs {
				e, ok, dead := g.GetEntity(id)
				fmt.Fprintf(w, "%s %+v %v %v\n", id, e, ok, dead)
			}
		}},
		{"rel", func(w io.Writer) {
			for _, id := range relIDs {
				rel, ok := g.GetRelation(id)
				fmt.Fprintf(w, "%s %+v %v\n", id, rel, ok)
			}
		}},
		{"counts", func(w io.Writer) {
			fmt.Fprintf(w, "entities=%d relations=%d\n", g.EntityCount(), g.RelationCount())
			writeCounts(w, g.CountByType())
		}},
		{"list", func(w io.Writer) {
			writeEntities(w, g.ListEntities(""))
			writeEntities(w, g.ListEntities("host"))
			writeRelations(w, g.ListRelations("", "", ""))
			writeRelations(w, g.ListRelations("runs_on", "", ""))
			writeEntities(w, g.ListEntitiesByFingerprint(""))
		}},
		{"page", func(w io.Writer) {
			after := ""
			for i := 0; i < 10000; i++ {
				page, next, total := g.PageEntitiesByFingerprint("", after, 7)
				writeEntities(w, page)
				fmt.Fprintf(w, "next=%q total=%d\n", next, total)
				if next == "" {
					break
				}
				after = next
			}
			after = ""
			for i := 0; i < 10000; i++ {
				page, next, total := g.PageRelations("", "", "", after, 5)
				writeRelations(w, page)
				fmt.Fprintf(w, "next=%q total=%d\n", next, total)
				if next == "" {
					break
				}
				after = next
			}
			after = ""
			for i := 0; i < 10000; i++ {
				page, next, total := g.PageEntitiesExcept("", map[string]struct{}{"process": {}}, after, 6)
				writeEntities(w, page)
				fmt.Fprintf(w, "next=%q total=%d\n", next, total)
				if next == "" {
					break
				}
				after = next
			}
		}},
		{"nbr", func(w io.Writer) {
			for _, id := range goldenNbrIDs {
				writeEntities(w, g.Neighbors(id, "", 2))
				writeRelations(w, g.RelationsTouching(id, ""))
			}
		}},
		{"match", func(w io.Writer) {
			for _, typ := range goldenTypes {
				key := goldenIdentityKeys[typ]
				for _, val := range goldenIdentityValues {
					ident := []model.KeyValue{{Key: key, Value: model.StringValue(val)}}
					id, ok := g.MatchIdentity(typ, ident)
					fmt.Fprintf(w, "MatchIdentity %s %s=%s -> %s %v\n", typ, key, val, id, ok)
					tid, tok := g.MatchTombstone(typ, ident)
					fmt.Fprintf(w, "MatchTombstone %s %s=%s -> %s %v\n", typ, key, val, tid, tok)
					rid, rok := g.ResolveIdentity(typ, map[string]string{key: val})
					fmt.Fprintf(w, "ResolveIdentity %s %s=%s -> %s %v\n", typ, key, val, rid, rok)
				}
			}
			for _, id := range goldenIDs {
				if e, ok, _ := g.GetEntity(id); ok {
					rid, rok := g.ResolveFingerprint(e.IdentityHash())
					fmt.Fprintf(w, "ResolveFingerprint %s -> %s %v\n", id, rid, rok)
				}
				hid, hok := g.ResolveHandle(string(id))
				fmt.Fprintf(w, "ResolveHandle %s -> %s %v\n", id, hid, hok)
			}
		}},
		{"snap", func(w io.Writer) {
			writeEvents(w, g.SnapshotEvents(now))
		}},
		{"byval", func(w io.Writer) {
			writeCounts(w, g.CountByIdentityValue("host", "host.id"))
			writeEntities(w, g.EntitiesOfType("process"))
		}},
		{"sum", func(w io.Writer) {
			fmt.Fprintf(w, "%+v\n", groups.SummarizeFrom(g, groups.Options{Key: "deployment.environment.name"}))
			fmt.Fprintf(w, "%+v\n", groups.SummarizeFrom(g, groups.Options{Key: "deployment.environment.name", Inherit: true}))
			fmt.Fprintf(w, "%+v\n", groups.SummarizeFrom(g, groups.Options{
				Key:     "senhub.location.site",
				Inherit: true,
				Include: map[string]struct{}{"host": {}, "container": {}},
			}))
		}},
		{"idx", func(w io.Writer) {
			for _, v := range goldenIdentityValues {
				writeEntities(w, g.HostsByHostID(v))
				writeEntities(w, g.AddressesByValue(v))
			}
		}},
	}
	out := make([]namedDigest, 0, len(entries))
	for _, e := range entries {
		h := sha256.New()
		e.fn(h)
		var d namedDigest
		d.name = e.name
		copy(d.sum[:], h.Sum(nil))
		out = append(out, d)
	}
	return out
}

func writeEntities(w io.Writer, ents []model.Entity) {
	s := append([]model.Entity(nil), ents...)
	sort.Slice(s, func(i, j int) bool { return s[i].ID < s[j].ID })
	for _, e := range s {
		fmt.Fprintf(w, "%+v\n", e)
	}
}

func writeRelations(w io.Writer, rels []model.Relation) {
	s := append([]model.Relation(nil), rels...)
	sort.Slice(s, func(i, j int) bool { return s[i].ID < s[j].ID })
	for _, r := range s {
		fmt.Fprintf(w, "%+v\n", r)
	}
}

func writeCounts(w io.Writer, m map[string]int) {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		fmt.Fprintf(w, "%s=%d\n", k, m[k])
	}
}

func writeEvents(w io.Writer, evs []model.Event) {
	// SnapshotEvents mints fresh event ids, and %+v would print the
	// addresses of the pointers instead of the events. Sorting the printed
	// lines leaves no tie to map order.
	lines := make([]string, 0, len(evs))
	for _, e := range evs {
		if e.Entity != nil {
			ee := *e.Entity
			ee.EventID = ""
			lines = append(lines, fmt.Sprintf("E %+v", ee))
		}
		if e.Relation != nil {
			re := *e.Relation
			re.EventID = ""
			lines = append(lines, fmt.Sprintf("R %+v", re))
		}
	}
	sort.Strings(lines)
	for _, l := range lines {
		fmt.Fprintln(w, l)
	}
}

func formatGoldenLine(seed uint64, step int, digests []namedDigest) string {
	var concat []byte
	for _, d := range digests {
		concat = append(concat, d.sum[:]...)
	}
	lineHash := sha256.Sum256(concat)
	var b strings.Builder
	fmt.Fprintf(&b, "seed=%d step=%d %x", seed, step, lineHash)
	for _, d := range digests {
		fmt.Fprintf(&b, " %s=%.8s", d.name, fmt.Sprintf("%x", d.sum))
	}
	return b.String()
}
