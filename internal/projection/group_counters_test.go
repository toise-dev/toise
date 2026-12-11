package projection

import (
	"fmt"
	"math/rand/v2"
	"reflect"
	"testing"

	"github.com/toise-dev/toise/internal/groups"
	"github.com/toise-dev/toise/internal/model"
)

var counterSites = []string{"paris", "tokyo", "nyc", "sydney"}

// withAttrs returns a copy of e whose attribute set replaces the given keys
// (a key listed with an empty value is dropped entirely).
func withAttrs(e model.Entity, kvs ...model.KeyValue) model.Entity {
	replaced := map[string]bool{}
	for _, kv := range kvs {
		replaced[kv.Key] = true
	}
	attrs := make([]model.KeyValue, 0, len(e.Attributes)+len(kvs))
	for _, a := range e.Attributes {
		if !replaced[a.Key] {
			attrs = append(attrs, a)
		}
	}
	for _, kv := range kvs {
		if kv.Value.Display() != "" {
			attrs = append(attrs, kv)
		}
	}
	e.Attributes = attrs
	return e
}

func newCountedEntity(id, typ string, attrs ...model.KeyValue) model.Event {
	ev := entityCreated(model.EntityID(id), typ, kv("name", id))
	ev.Entity.Entity = withAttrs(ev.Entity.Entity, attrs...)
	return ev
}

func liveEntity(g *Graph, id model.EntityID) model.Entity {
	for _, e := range g.ListEntities("") {
		if e.ID == id {
			return e
		}
	}
	return model.Entity{}
}

func checkAgainstSummarize(t *testing.T, g *Graph, keys []string) {
	t.Helper()
	opts := []groups.Options{
		{},
		{Include: map[string]struct{}{"host": {}}},
		{Exclude: map[string]struct{}{"host.service": {}}},
	}
	for _, key := range keys {
		for _, o := range opts {
			opt := groups.Options{Key: key, Include: o.Include, Exclude: o.Exclude}
			got, ok := g.GroupSummaryCounted(opt)
			if !ok {
				t.Fatalf("GroupSummaryCounted declined key %q", key)
			}
			want := groups.Summarize(g.ListEntities(""), g.ListRelations("", "", ""), opt)
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("key %q: counted summary differs\n got: %+v\nwant: %+v", key, got, want)
			}
		}
	}
}

func TestGroupCountersMatchSummarize(t *testing.T) {
	g := New()

	var hosts, services []model.EntityID
	aliveHost := map[model.EntityID]bool{}
	aliveService := map[model.EntityID]bool{}
	template := map[model.EntityID]model.Entity{}

	for i := range 30 {
		id := model.EntityID(fmt.Sprintf("host-%d", i))
		var ev model.Event
		if i%3 == 0 {
			ev = newCountedEntity(string(id), "host")
		} else {
			ev = newCountedEntity(string(id), "host", kv("senhub.location.site", counterSites[i%len(counterSites)]))
		}
		g.Apply(ev)
		hosts = append(hosts, id)
		aliveHost[id] = true
		template[id] = ev.Entity.Entity
	}
	for i := range 20 {
		id := model.EntityID(fmt.Sprintf("svc-%d", i))
		var ev model.Event
		switch i % 3 {
		case 0:
			ev = newCountedEntity(string(id), "service.instance")
		case 1:
			ev = newCountedEntity(string(id), "service.instance", kv("service.criticality", "high"))
		case 2:
			ev = newCountedEntity(string(id), "service.instance",
				kv("service.criticality", "low"), kv("senhub.location.site", counterSites[i%len(counterSites)]))
		}
		g.Apply(ev)
		services = append(services, id)
		aliveService[id] = true
		template[id] = ev.Entity.Entity
	}
	listener := newCountedEntity("lis-0", "service.listener", kv("service.criticality", "high"))
	g.Apply(listener)
	hs := newCountedEntity("hs-0", "host.service", kv("senhub.location.site", "paris"))
	g.Apply(hs)

	for i, svc := range services {
		g.Apply(model.Event{Relation: &model.RelationEvent{ChangeType: model.RelationAdded,
			Relation: model.NewRelation("runs_on", svc, hosts[i%len(hosts)])}})
		if i > 0 {
			g.Apply(model.Event{Relation: &model.RelationEvent{ChangeType: model.RelationAdded,
				Relation: model.NewRelation("depends_on", svc, services[i-1])}})
		}
	}
	// Self-loop and a relation whose far end does not exist.
	g.Apply(model.Event{Relation: &model.RelationEvent{ChangeType: model.RelationAdded,
		Relation: model.NewRelation("runs_on", hosts[0], hosts[0])}})
	g.Apply(model.Event{Relation: &model.RelationEvent{ChangeType: model.RelationAdded,
		Relation: model.NewRelation("has_interface", services[0], model.EntityID("ghost-1"))}})

	keys := []string{"senhub.location.site", "service.criticality"}
	checkAgainstSummarize(t, g, keys)

	rng := rand.New(rand.NewPCG(7, 11))
	for range 300 {
		switch rng.IntN(7) {
		case 0: // attribute update, possibly clearing the site
			id := hosts[rng.IntN(len(hosts))]
			if !aliveHost[id] {
				continue
			}
			e := liveEntity(g, id)
			if rng.IntN(4) == 0 {
				e = withAttrs(e, kv("senhub.location.site", ""))
			} else {
				e = withAttrs(e, kv("senhub.location.site", counterSites[rng.IntN(len(counterSites))]))
			}
			g.Apply(model.Event{Entity: &model.EntityEvent{ChangeType: model.EntityAttributeUpdated, Entity: e}})
		case 1: // delete an entity
			if rng.IntN(2) == 0 {
				id := hosts[rng.IntN(len(hosts))]
				if aliveHost[id] {
					g.Apply(model.Event{Entity: &model.EntityEvent{ChangeType: model.EntityDeleted, Entity: liveEntity(g, id)}})
					aliveHost[id] = false
				}
			} else {
				id := services[rng.IntN(len(services))]
				if aliveService[id] {
					g.Apply(model.Event{Entity: &model.EntityEvent{ChangeType: model.EntityDeleted, Entity: liveEntity(g, id)}})
					aliveService[id] = false
				}
			}
		case 2: // resurrect a deleted entity
			id := hosts[rng.IntN(len(hosts))]
			if !aliveHost[id] {
				e := withAttrs(template[id], kv("senhub.location.site", counterSites[rng.IntN(len(counterSites))]))
				g.Apply(model.Event{Entity: &model.EntityEvent{ChangeType: model.EntityCreated, Entity: e}})
				aliveHost[id] = true
			}
		case 3: // add a relation
			a, b := services[rng.IntN(len(services))], hosts[rng.IntN(len(hosts))]
			g.Apply(model.Event{Relation: &model.RelationEvent{ChangeType: model.RelationAdded,
				Relation: model.NewRelation("depends_on", a, b)}})
		case 4: // re-add an existing relation, then poke its attributes
			r := model.NewRelation("depends_on", services[0], hosts[0])
			g.Apply(model.Event{Relation: &model.RelationEvent{ChangeType: model.RelationAdded, Relation: r}})
			g.Apply(model.Event{Relation: &model.RelationEvent{ChangeType: model.RelationAttributeChanged, Relation: r}})
		case 5: // remove a relation
			a, b := services[0], hosts[0]
			g.Apply(model.Event{Relation: &model.RelationEvent{ChangeType: model.RelationRemoved,
				Relation: model.NewRelation("runs_on", a, b)}})
		case 6: // remove a relation that was never added
			g.Apply(model.Event{Relation: &model.RelationEvent{ChangeType: model.RelationRemoved,
				Relation: model.NewRelation("has_interface", hosts[1], hosts[2])}})
		}
		checkAgainstSummarize(t, g, keys)
	}
	checkAgainstSummarize(t, g, keys)
}

func TestGroupCountersSelfLoop(t *testing.T) {
	g := New()
	g.Apply(newCountedEntity("h0", "host", kv("senhub.location.site", "paris")))
	g.Apply(model.Event{Relation: &model.RelationEvent{ChangeType: model.RelationAdded,
		Relation: model.NewRelation("runs_on", model.EntityID("h0"), model.EntityID("h0"))}})
	g.Apply(newCountedEntity("s0", "service.instance"))
	g.Apply(model.Event{Relation: &model.RelationEvent{ChangeType: model.RelationAdded,
		Relation: model.NewRelation("depends_on", model.EntityID("s0"), model.EntityID("h0"))}})
	keys := []string{"senhub.location.site"}
	checkAgainstSummarize(t, g, keys)

	// (2) attribute update of h0.
	e := withAttrs(liveEntity(g, "h0"), kv("senhub.location.site", "tokyo"))
	g.Apply(model.Event{Entity: &model.EntityEvent{ChangeType: model.EntityAttributeUpdated, Entity: e}})
	checkAgainstSummarize(t, g, keys)

	// (3) delete h0 (which carries the self-loop).
	g.Apply(model.Event{Entity: &model.EntityEvent{ChangeType: model.EntityDeleted, Entity: liveEntity(g, "h0")}})
	checkAgainstSummarize(t, g, keys)

	// (4) resurrect h0 with a new site.
	g.Apply(model.Event{Entity: &model.EntityEvent{ChangeType: model.EntityCreated,
		Entity: newCountedEntity("h0", "host", kv("senhub.location.site", "nyc")).Entity.Entity}})
	checkAgainstSummarize(t, g, keys)

	// (5) remove the self-loop.
	g.Apply(model.Event{Relation: &model.RelationEvent{ChangeType: model.RelationRemoved,
		Relation: model.NewRelation("runs_on", model.EntityID("h0"), model.EntityID("h0"))}})
	checkAgainstSummarize(t, g, keys)
}

func TestGroupCountersTypeChange(t *testing.T) {
	g := New()
	g.Apply(newCountedEntity("x", "service.instance", kv("senhub.location.site", "paris")))
	g.Apply(newCountedEntity("h", "host", kv("senhub.location.site", "paris")))
	g.Apply(model.Event{Relation: &model.RelationEvent{ChangeType: model.RelationAdded,
		Relation: model.NewRelation("runs_on", model.EntityID("x"), model.EntityID("h"))}})
	checkAgainstSummarize(t, g, []string{"senhub.location.site"})

	e := liveEntity(g, "x")
	e.Type = "service.listener"
	g.Apply(model.Event{Entity: &model.EntityEvent{ChangeType: model.EntityIdentityChanged, Entity: e}})
	checkAgainstSummarize(t, g, []string{"senhub.location.site"})
}

func TestGroupCountersAlternateSpelling(t *testing.T) {
	spellings := model.KeySpellings("senhub.location.site")
	if len(spellings) < 2 {
		t.Skip("no alternate spelling for senhub.location.site")
	}
	g := New()
	g.Apply(newCountedEntity("host-0", "host", kv("senhub.location.site", "paris")))
	g.Apply(newCountedEntity("svc-0", "service.instance"))
	g.Apply(model.Event{Relation: &model.RelationEvent{ChangeType: model.RelationAdded,
		Relation: model.NewRelation("runs_on", model.EntityID("svc-0"), model.EntityID("host-0"))}})

	q := spellings[1]
	opt := groups.Options{Key: q}
	got, ok := g.GroupSummaryCounted(opt)
	if !ok {
		t.Fatalf("alternate spelling %q was declined", q)
	}
	want := groups.Summarize(g.ListEntities(""), g.ListRelations("", "", ""), opt)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("alternate spelling summary differs\n got: %+v\nwant: %+v", got, want)
	}
}

func TestGroupCountersSpellingPrecedence(t *testing.T) {
	sp := model.KeySpellings("senhub.location.site")
	if len(sp) < 2 {
		t.Skip("no alternate spelling for senhub.location.site")
	}
	g := New()
	// h1 carries both spellings with different values: sp[0] must win.
	g.Apply(newCountedEntity("h1", "host", kv(sp[0], "paris"), kv(sp[1], "tokyo")))
	g.Apply(newCountedEntity("h2", "host", kv(sp[1], "nyc")))
	g.Apply(newCountedEntity("s", "service.instance", kv(sp[1], "paris")))
	g.Apply(model.Event{Relation: &model.RelationEvent{ChangeType: model.RelationAdded,
		Relation: model.NewRelation("runs_on", model.EntityID("s"), model.EntityID("h1"))}})
	checkAgainstSummarize(t, g, []string{"senhub.location.site"})

	// Removing the primary spelling makes h1 fall back to sp[1].
	e := withAttrs(liveEntity(g, "h1"), kv(sp[0], ""))
	g.Apply(model.Event{Entity: &model.EntityEvent{ChangeType: model.EntityAttributeUpdated, Entity: e}})
	checkAgainstSummarize(t, g, []string{"senhub.location.site"})
}

func TestGroupCountersDeclines(t *testing.T) {
	g := New()
	g.Apply(newCountedEntity("host-0", "host", kv("senhub.location.site", "paris")))

	if _, ok := g.GroupSummaryCounted(groups.Options{Key: "senhub.location.site", Inherit: true}); ok {
		t.Fatal("Inherit=true must be declined")
	}
	if _, ok := g.GroupSummaryCounted(groups.Options{Key: "host.name"}); ok {
		t.Fatal("untracked key must be declined")
	}
}
