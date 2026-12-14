package mcp

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/toise-dev/toise/internal/model"
	"github.com/toise-dev/toise/internal/projection"
)

func entEv(ct model.ChangeType, id, typ, key string, val model.Value, producer, scope string, at time.Time) model.Event {
	return model.Event{
		Entity: &model.EntityEvent{
			EventID:    "ev-" + string(id) + "-" + producer + "-" + scope,
			ChangeType: ct,
			Entity: model.Entity{
				ID:       model.EntityID(id),
				Type:     typ,
				Identity: []model.KeyValue{{Key: key, Value: val}},
			},
			EventTime:  at,
			RecordedAt: at,
			Producer:   producer,
			Scope:      scope,
		},
	}
}

func relEv(id, typ string, from, to model.EntityID, producer, scope string, at time.Time) model.Event {
	return model.Event{
		Relation: &model.RelationEvent{
			EventID:    id,
			ChangeType: model.RelationAdded,
			Relation: model.Relation{
				ID:   model.RelationID(id),
				Type: typ,
				From: from,
				To:   to,
			},
			EventTime:  at,
			RecordedAt: at,
			Producer:   producer,
			Scope:      scope,
		},
	}
}

// eventList is the smallest reader projection.At accepts: events in slice
// order, no pruning horizon.
type eventList []model.Event

func (evs eventList) ScanByTimeRange(ctx context.Context, start, end time.Time, fn func(model.Event) error) error {
	for _, ev := range evs {
		if et, _ := ev.Times(); !et.Before(start) && et.Before(end) {
			if err := fn(ev); err != nil {
				return err
			}
		}
	}
	return nil
}

func (evs eventList) PruneHorizon() time.Time { return time.Time{} }

func pastProvenanceBase() time.Time {
	return time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
}

func pastProvenanceEvents(base time.Time) []model.Event {
	host := model.EntityID("e1")
	proc := model.EntityID("e2")
	return []model.Event{
		entEv(model.EntityCreated, "e1", "host", "host.id", model.StringValue("h1"), "agent-a", "scope-x", base),
		entEv(model.EntityCreated, "e2", "process", "process.pid", model.IntValue(1), "agent-a", "scope-x", base),
		relEv("r1", "runs_on", proc, host, "agent-a", "scope-x", base.Add(time.Minute)),
		entEv(model.EntityUnchanged, "e1", "host", "host.id", model.StringValue("h1"), "agent-b", "scope-y", base.Add(5*time.Minute)),
	}
}

func TestAsOfNamesPastProducers(t *testing.T) {
	base := pastProvenanceBase()
	past, err := projection.At(t.Context(), eventList(pastProvenanceEvents(base)), base.Add(10*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	s := New(past, nil)

	var out Entity
	s.attachProducers(past, &out, "e1", false, base.Add(10*time.Minute).Format(time.RFC3339))

	if want := []string{"agent-a", "agent-b"}; !reflect.DeepEqual(out.AssertedBy, want) {
		t.Errorf("AssertedBy = %v, want %v", out.AssertedBy, want)
	}
	if want := []string{"scope-x", "scope-y"}; !reflect.DeepEqual(out.CollectedBy, want) {
		t.Errorf("CollectedBy = %v, want %v", out.CollectedBy, want)
	}
	if !strings.Contains(out.Provenance, "PAST instant") {
		t.Errorf("Provenance = %q, want it to mention a PAST instant", out.Provenance)
	}
	if strings.Contains(out.Provenance, "carry no producer") {
		t.Errorf("Provenance = %q, no unattributed sentence expected", out.Provenance)
	}
}

func TestAsOfCountsUnattributedEvents(t *testing.T) {
	base := pastProvenanceBase()
	evs := pastProvenanceEvents(base)
	evs = append(evs, entEv(model.EntityUnchanged, "e1", "host", "host.id", model.StringValue("h1"), "", "scope-z", base.Add(6*time.Minute)))
	past, err := projection.At(t.Context(), eventList(evs), base.Add(10*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	s := New(past, nil)

	var out Entity
	s.attachProducers(past, &out, "e1", false, base.Add(10*time.Minute).Format(time.RFC3339))

	if !strings.Contains(out.Provenance, "1 speaker") {
		t.Errorf("Provenance = %q, want it to count 1 unattributed speaker", out.Provenance)
	}
}

func TestAsOfEdgeNamesPastProducers(t *testing.T) {
	base := pastProvenanceBase()
	past, err := projection.At(t.Context(), eventList(pastProvenanceEvents(base)), base.Add(10*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	s := New(past, nil)

	var nb Neighbor
	s.attachEdgeProvenance(past, &nb, "r1", base.Add(10*time.Minute).Format(time.RFC3339))

	if want := []string{"agent-a"}; !reflect.DeepEqual(nb.ViaAssertedBy, want) {
		t.Errorf("ViaAssertedBy = %v, want %v", nb.ViaAssertedBy, want)
	}
	if nb.ViaCollectedBy != nil {
		t.Errorf("ViaCollectedBy = %v, want nil on a past read", nb.ViaCollectedBy)
	}
	if nb.ViaProvenance == "" {
		t.Error("ViaProvenance is empty, want a sentence explaining the past read")
	}
}

func TestAsOfWithoutTrackingStaysWithheld(t *testing.T) {
	base := pastProvenanceBase()
	live := projection.New()
	for _, ev := range pastProvenanceEvents(base) {
		live.Apply(ev)
	}
	s := New(live, nil).SetCadence(fakeCadence{})

	var out Entity
	s.attachProducers(live, &out, "e1", false, base.Add(10*time.Minute).Format(time.RFC3339))

	if out.AssertedBy != nil {
		t.Errorf("AssertedBy = %v, want nil on a graph without past tracking", out.AssertedBy)
	}
	if out.Provenance != asOfWithheldProducers {
		t.Errorf("Provenance = %q, want the withholding sentence", out.Provenance)
	}
}
