package graphql_test

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/toise-dev/toise/internal/change"
	"github.com/toise-dev/toise/internal/model"
)

func TestAsOfProducerAttribution(t *testing.T) {
	s := newStack(t)

	procEv, err := s.engine.ObserveEntity(change.EntityObservation{
		Type:      model.TypeProcess,
		Identity:  []model.KeyValue{kv("pid", "200")},
		EventTime: t0,
		Producer:  "agent-a",
	})
	if err != nil {
		t.Fatalf("observe process: %v", err)
	}

	hostObs := change.EntityObservation{
		Type:      model.TypeHost,
		Identity:  []model.KeyValue{kv("host.id", "h-asof")},
		EventTime: t0,
		Producer:  "agent-a",
	}
	hostEv, err := s.engine.ObserveEntity(hostObs)
	if err != nil {
		t.Fatalf("observe host as agent-a: %v", err)
	}

	hostObs.EventTime = t0.Add(30 * time.Minute)
	hostObs.Producer = "agent-b"
	if _, err := s.engine.ObserveEntity(hostObs); err != nil {
		t.Fatalf("observe host as agent-b: %v", err)
	}

	relationObs := change.RelationObservation{
		Type: model.RelRunsOn,
		From: change.EndpointRef{
			Type:     model.TypeProcess,
			Identity: []model.KeyValue{kv("pid", "200")},
		},
		To: change.EndpointRef{
			Type:     model.TypeHost,
			Identity: []model.KeyValue{kv("host.id", "h-asof")},
		},
		EventTime: t0,
		Producer:  "agent-a",
	}
	if _, _, err := s.engine.ObserveRelation(relationObs); err != nil {
		t.Fatalf("observe relation as agent-a: %v", err)
	}

	relationObs.EventTime = t0.Add(30 * time.Minute)
	relationObs.Producer = "agent-b"
	if _, _, err := s.engine.ObserveRelation(relationObs); err != nil {
		t.Fatalf("observe relation as agent-b: %v", err)
	}

	const hostHandle = "host:host.id=h-asof"
	hostID, processID := string(hostEv.Entity.Entity.ID), string(procEv.Entity.Entity.ID)
	asOf := t0.Add(10 * time.Minute).Format(time.RFC3339Nano)

	var historical struct {
		Entity struct {
			AssertedBy  []string                              `json:"assertedBy"`
			CollectedBy []string                              `json:"collectedBy"`
			Provenance  string                                `json:"provenance"`
			Resolution  *struct{ ObservationInterval string } `json:"resolution"`
		} `json:"entity"`
	}
	s.client(t).MustPost(fmt.Sprintf(`
		{
		  entity(id: %q, asOf: %q) {
		    assertedBy
		    collectedBy
		    provenance
		    resolution { observationInterval }
		  }
		}`, hostHandle, asOf), &historical)

	if want := []string{"agent-a"}; !reflect.DeepEqual(historical.Entity.AssertedBy, want) {
		t.Fatalf("historical assertedBy = %v, want %v", historical.Entity.AssertedBy, want)
	}
	if historical.Entity.CollectedBy == nil {
		t.Fatal("historical collectedBy is null, want an empty list")
	}
	if len(historical.Entity.CollectedBy) != 0 {
		t.Fatalf("historical collectedBy = %v, want an empty list", historical.Entity.CollectedBy)
	}
	if historical.Entity.Provenance == "" {
		t.Fatal("historical provenance is empty")
	}
	if !strings.Contains(historical.Entity.Provenance, "PAST instant") {
		t.Fatalf("historical provenance %q does not contain %q", historical.Entity.Provenance, "PAST instant")
	}
	if historical.Entity.Resolution != nil {
		t.Fatalf("historical resolution = %+v, want null", *historical.Entity.Resolution)
	}

	var live struct {
		Entity struct {
			AssertedBy []string `json:"assertedBy"`
		} `json:"entity"`
	}
	s.client(t).MustPost(fmt.Sprintf(`
		{
		  entity(id: %q) { assertedBy }
		}`, hostHandle), &live)

	if want := []string{"agent-a", "agent-b"}; !reflect.DeepEqual(live.Entity.AssertedBy, want) {
		t.Fatalf("live assertedBy = %v, want sorted %v", live.Entity.AssertedBy, want)
	}

	var relations struct {
		Relations struct {
			Edges []struct {
				Node struct {
					FromID     string   `json:"fromId"`
					ToID       string   `json:"toId"`
					AssertedBy []string `json:"assertedBy"`
				} `json:"node"`
			} `json:"edges"`
		} `json:"relations"`
	}
	s.client(t).MustPost(fmt.Sprintf(`
		{
		  relations(asOf: %q) {
		    edges {
		      node {
		        fromId
		         toId
		        assertedBy
		      }
		    }
		  }
		}`, asOf), &relations)

	found := false
	for _, edge := range relations.Relations.Edges {
		node := edge.Node
		if node.FromID != processID || node.ToID != hostID {
			continue
		}
		found = true
		if want := []string{"agent-a"}; !reflect.DeepEqual(node.AssertedBy, want) {
			t.Fatalf("historical relation assertedBy = %v, want %v", node.AssertedBy, want)
		}
	}
	if !found {
		t.Fatalf("relation %s -> %s not found in historical relations", processID, hostID)
	}
}

func TestAsOfProducerlessSpeakerProvenance(t *testing.T) {
	s := newStack(t)

	if _, err := s.engine.ObserveEntity(change.EntityObservation{
		Type:      model.TypeHost,
		Identity:  []model.KeyValue{kv("host.id", "h-no-producer")},
		EventTime: t0,
		Producer:  "",
	}); err != nil {
		t.Fatalf("observe host without producer: %v", err)
	}

	var got struct {
		Entity struct {
			Provenance string `json:"provenance"`
		} `json:"entity"`
	}
	asOf := t0.Add(10 * time.Minute).Format(time.RFC3339Nano)
	s.client(t).MustPost(fmt.Sprintf(`
		{
		  entity(id: %q, asOf: %q) { provenance }
		}`, "host:host.id=h-no-producer", asOf), &got)

	if got.Entity.Provenance == "" {
		t.Fatal("provenance is empty")
	}
	for _, want := range []string{"1 speaker", "carry no producer"} {
		if !strings.Contains(got.Entity.Provenance, want) {
			t.Errorf("provenance %q does not contain %q", got.Entity.Provenance, want)
		}
	}
}
