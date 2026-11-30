package mcp

import (
	"strings"
	"testing"

	"github.com/toise-dev/toise/internal/model"
)

type fakeContested map[model.EntityID][]string

func (f fakeContested) ContestedDisplayNamesOf(id model.EntityID) []string {
	return f[id]
}

var contestedEntity = model.Entity{
	ID:       "01HOST_FLIP",
	Type:     model.TypeHost,
	Identity: []model.KeyValue{{Key: "host.id", Value: model.StringValue("flip")}},
}

func TestGetEntityContestedName(t *testing.T) {
	g, st := newFixture()
	g.entities[contestedEntity.ID] = contestedEntity
	s := New(g, st)
	s.SetContestedNames(fakeContested{"01HOST_FLIP": {"sw1", "sw2"}})

	_, out, err := s.getEntity(t.Context(), nil, GetEntityInput{EntityID: "01HOST_FLIP"})
	if err != nil {
		t.Fatalf("getEntity: %v", err)
	}
	if out.ContestedName == nil {
		t.Fatal("ContestedName is nil, want non-nil")
	}
	if len(out.ContestedName.Names) != 2 || out.ContestedName.Names[0] != "sw1" || out.ContestedName.Names[1] != "sw2" {
		t.Errorf("ContestedName.Names = %v, want [sw1 sw2]", out.ContestedName.Names)
	}
	msg := strings.ToLower(out.ContestedName.Message)
	if !strings.Contains(msg, "sw1") || !strings.Contains(msg, "sw2") || !strings.Contains(msg, "alternat") {
		t.Errorf("ContestedName.Message = %q, want sw1, sw2 and \"alternat\"", out.ContestedName.Message)
	}
}

func TestContestedNameForAsOf(t *testing.T) {
	g, st := newFixture()
	s := New(g, st)
	s.SetContestedNames(fakeContested{"01HOST_FLIP": {"sw1", "sw2"}})
	if got := s.contestedNameFor(contestedEntity, ""); got == nil {
		t.Fatal("contestedNameFor live = nil, want the block")
	}
	if got := s.contestedNameFor(contestedEntity, "2026-05-29T13:00:00Z"); got != nil {
		t.Errorf("contestedNameFor asOf = %v, want nil", got)
	}
}

func TestGetEntityContestedNameNotWired(t *testing.T) {
	g, st := newFixture()
	g.entities[contestedEntity.ID] = contestedEntity
	s := New(g, st)

	_, out, err := s.getEntity(t.Context(), nil, GetEntityInput{EntityID: "01HOST_FLIP"})
	if err != nil {
		t.Fatalf("getEntity: %v", err)
	}
	if out.ContestedName != nil {
		t.Errorf("ContestedName = %v, want nil", out.ContestedName)
	}
}

func TestGetEntityContestedNameEmpty(t *testing.T) {
	g, st := newFixture()
	g.entities[contestedEntity.ID] = contestedEntity
	s := New(g, st)
	s.SetContestedNames(fakeContested{"01HOST_FLIP": {}})

	_, out, err := s.getEntity(t.Context(), nil, GetEntityInput{EntityID: "01HOST_FLIP"})
	if err != nil {
		t.Fatalf("getEntity: %v", err)
	}
	if out.ContestedName != nil {
		t.Errorf("ContestedName = %v, want nil", out.ContestedName)
	}
}
