package graphql_test

import (
	"strings"
	"testing"

	"github.com/toise-dev/toise/internal/change"
	"github.com/toise-dev/toise/internal/model"
)

func TestProducersAgentEntity(t *testing.T) {
	s := newStack(t)

	observe := func(observation change.EntityObservation) {
		t.Helper()
		if _, err := s.engine.ObserveEntity(observation); err != nil {
			t.Fatalf("ObserveEntity() error = %v", err)
		}
	}

	observe(change.EntityObservation{
		Type:      model.TypeHost,
		Identity:  []model.KeyValue{kv("host.id", "h-producers-agent-a")},
		EventTime: t0,
		Producer:  "agent-a",
	})
	observe(change.EntityObservation{
		Type:       model.TypeServiceInstance,
		Identity:   []model.KeyValue{kv("service.instance.id", "agent-a")},
		Attributes: []model.KeyValue{kv("service.version", "0.7.2")},
		EventTime:  t0,
		Producer:   "agent-a",
	})

	observe(change.EntityObservation{
		Type:      model.TypeHost,
		Identity:  []model.KeyValue{kv("host.id", "h-producers-agent-b")},
		EventTime: t0,
		Producer:  "agent-b",
	})
	observe(change.EntityObservation{
		Type:      model.TypeServiceInstance,
		Identity:  []model.KeyValue{kv("service.instance.id", "agent-b")},
		EventTime: t0,
		Producer:  "agent-b",
	})

	observe(change.EntityObservation{
		Type:      model.TypeHost,
		Identity:  []model.KeyValue{kv("host.id", "h-producers-agent-c")},
		EventTime: t0,
		Producer:  "agent-c",
	})

	type producerSeen struct {
		Producer          string  `json:"producer"`
		Version           *string `json:"version"`
		EntityFingerprint *string `json:"entityFingerprint"`
	}

	var resp struct {
		Producers []producerSeen `json:"producers"`
	}
	s.client(t).MustPost(`{ producers { producer version entityFingerprint } }`, &resp)

	byProducer := make(map[string]producerSeen, len(resp.Producers))
	for _, row := range resp.Producers {
		byProducer[row.Producer] = row
	}

	agentA, ok := byProducer["agent-a"]
	if !ok {
		t.Fatal("producers does not contain agent-a")
	}
	if agentA.Version == nil || *agentA.Version != "0.7.2" {
		t.Errorf("agent-a version = %v, want 0.7.2", agentA.Version)
	}
	if agentA.EntityFingerprint == nil || !strings.HasPrefix(*agentA.EntityFingerprint, "service.instance:") {
		t.Errorf("agent-a entityFingerprint = %v, want a service.instance fingerprint", agentA.EntityFingerprint)
	}
	var ent struct {
		Entity struct {
			IdentityFingerprint string `json:"identityFingerprint"`
		} `json:"entity"`
	}
	s.client(t).MustPost(`{ entity(id: "service.instance:service.instance.id=agent-a") { identityFingerprint } }`, &ent)
	if agentA.EntityFingerprint != nil && *agentA.EntityFingerprint != ent.Entity.IdentityFingerprint {
		t.Errorf("agent-a entityFingerprint = %q, want the agent's own entity %q", *agentA.EntityFingerprint, ent.Entity.IdentityFingerprint)
	}

	agentB, ok := byProducer["agent-b"]
	if !ok {
		t.Fatal("producers does not contain agent-b")
	}
	if agentB.Version != nil {
		t.Errorf("agent-b version = %q, want null", *agentB.Version)
	}
	if agentB.EntityFingerprint == nil || !strings.HasPrefix(*agentB.EntityFingerprint, "service.instance:") {
		t.Errorf("agent-b entityFingerprint = %v, want a service.instance fingerprint", agentB.EntityFingerprint)
	}

	agentC, ok := byProducer["agent-c"]
	if !ok {
		t.Fatal("producers does not contain agent-c")
	}
	if agentC.Version != nil {
		t.Errorf("agent-c version = %q, want null", *agentC.Version)
	}
	if agentC.EntityFingerprint != nil {
		t.Errorf("agent-c entityFingerprint = %q, want null", *agentC.EntityFingerprint)
	}
}
