package main

import (
	"reflect"
	"testing"
	"time"

	"github.com/toise-dev/toise/internal/model"
	"github.com/toise-dev/toise/internal/projection"
)

type identityClaimsHosts map[string][]string

func (f identityClaimsHosts) AgentsOf(hostID string) []string {
	return f[hostID]
}

type identityClaimsConflicts map[string][]string

func (f identityClaimsConflicts) ConflictingHosts(producer string) []string {
	return f[producer]
}

func TestMergedHostClaims(t *testing.T) {
	graph := newIdentityClaimsGraph(t)
	tests := []struct {
		name string
		live identityClaimsHosts
		want []string
	}{
		{
			name: "reconstruction answers when ingestion is empty",
			live: identityClaimsHosts{},
			want: []string{"p-a", "p-b"},
		},
		{
			name: "live ingestion wins on divergence",
			live: identityClaimsHosts{"h-shared": {"x", "y"}},
			want: []string{"x", "y"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			lookup := mergedHostClaims{live: tt.live, graph: graph}
			if got := lookup.AgentsOf("h-shared"); !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("AgentsOf(h-shared) = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestMergedProducerConflicts(t *testing.T) {
	graph := newIdentityClaimsGraph(t)
	tests := []struct {
		name string
		live identityClaimsConflicts
		want []string
	}{
		{
			name: "reconstruction answers when ingestion is empty",
			live: identityClaimsConflicts{},
			want: []string{"h-other", "h-shared"},
		},
		{
			name: "live ingestion wins on divergence",
			live: identityClaimsConflicts{"p-a": {"x", "y"}},
			want: []string{"x", "y"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			lookup := mergedProducerConflicts{live: tt.live, graph: graph}
			if got := lookup.ConflictingHosts("p-a"); !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("ConflictingHosts(p-a) = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestMergeProducerClaimCounts(t *testing.T) {
	claims := projection.ProducerHostClaims{
		SharedHost: map[string][]string{
			"h-1": nil,
			"h-2": nil,
			"h-3": nil,
		},
		SharedInstance: map[string][]string{
			"p-a": nil,
		},
		Indeterminate: []string{"p-b", "p-c"},
	}
	counts := map[string]map[string]int{
		"live": {
			"shared_host_id":     1,
			"shared_instance_id": 0,
		},
		"log": {
			"shared_host_id":     0,
			"shared_instance_id": 0,
		},
	}

	mergeProducerClaimCounts(counts, "live", claims)
	mergeProducerClaimCounts(counts, "log", claims)
	mergeProducerClaimCounts(counts, "missing", claims)

	want := map[string]map[string]int{
		"live": {
			"shared_host_id":          1,
			"shared_instance_id":      1,
			"indeterminate_producers": 2, "producer_claims_truncated": 0,
		},
		"log": {
			"shared_host_id":          3,
			"shared_instance_id":      1,
			"indeterminate_producers": 2, "producer_claims_truncated": 0,
		},
		"missing": {
			"shared_host_id":          3,
			"shared_instance_id":      1,
			"indeterminate_producers": 2, "producer_claims_truncated": 0,
		},
	}
	if !reflect.DeepEqual(counts, want) {
		t.Fatalf("counts = %#v, want %#v", counts, want)
	}
}

func newIdentityClaimsGraph(t *testing.T) *projection.Graph {
	t.Helper()
	graph := projection.New()
	now := time.Now()
	apply := func(ev model.Event) {
		graph.Apply(identityClaimsTestEvent(now, ev))
	}

	apply(identityClaimsTestHost("host-h-shared", "h-shared"))
	apply(identityClaimsTestHost("host-h-other", "h-other"))
	for _, producer := range []string{"p-a", "p-b"} {
		instance := identityClaimsTestInstance(producer)
		apply(instance)
		apply(identityClaimsTestRunsOn(
			"runs-on-shared-"+producer,
			"instance-"+producer,
			"host-h-shared",
			producer,
		))
		if producer == "p-a" {
			apply(identityClaimsTestRunsOn(
				"runs-on-other-p-a",
				"instance-p-a",
				"host-h-other",
				producer,
			))
		}
		apply(instance)
	}

	claims := graph.ProducerHostClaims()
	if got, want := claims.SharedHost["h-shared"], []string{"p-a", "p-b"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("SharedHost[h-shared] = %v, want %v", got, want)
	}
	if got, want := claims.SharedInstance["p-a"], []string{"h-other", "h-shared"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("SharedInstance[p-a] = %v, want %v", got, want)
	}
	return graph
}

func identityClaimsTestEvent(at time.Time, ev model.Event) model.Event {
	switch {
	case ev.Entity != nil:
		ev.Entity.EventTime = at
		ev.Entity.RecordedAt = at
	case ev.Relation != nil:
		ev.Relation.EventTime = at
		ev.Relation.RecordedAt = at
	}
	return ev
}

func identityClaimsTestInstance(producer string) model.Event {
	return model.Event{Entity: &model.EntityEvent{
		ChangeType: model.EntityUnchanged,
		Entity: model.Entity{
			ID:   model.EntityID("instance-" + producer),
			Type: model.TypeServiceInstance,
			Identity: []model.KeyValue{{
				Key:   "service.instance.id",
				Value: model.StringValue(producer),
			}},
		},
		Producer: producer,
	}}
}

func identityClaimsTestHost(entityID, hostID string) model.Event {
	return model.Event{Entity: &model.EntityEvent{
		ChangeType: model.EntityCreated,
		Entity: model.Entity{
			ID:   model.EntityID(entityID),
			Type: model.TypeHost,
			Identity: []model.KeyValue{{
				Key:   "host.id",
				Value: model.StringValue(hostID),
			}},
		},
		Producer: "p-a",
	}}
}

func identityClaimsTestRunsOn(relationID, fromEntityID, toEntityID, producer string) model.Event {
	return model.Event{Relation: &model.RelationEvent{
		ChangeType: model.RelationAdded,
		Relation: model.Relation{
			ID:   model.RelationID(relationID),
			Type: model.RelRunsOn,
			From: model.EntityID(fromEntityID),
			To:   model.EntityID(toEntityID),
		},
		Producer: producer,
	}}
}

func TestMergeProducerClaimCountsShowsTruncation(t *testing.T) {
	counts := map[string]map[string]int{}
	mergeProducerClaimCounts(counts, "t", projection.ProducerHostClaims{Truncated: true})
	if got := counts["t"]["producer_claims_truncated"]; got != 1 {
		t.Fatalf("producer_claims_truncated = %d, want 1", got)
	}
	mergeProducerClaimCounts(counts, "t", projection.ProducerHostClaims{})
	if got := counts["t"]["producer_claims_truncated"]; got != 0 {
		t.Fatalf("producer_claims_truncated = %d, want 0", got)
	}
}
