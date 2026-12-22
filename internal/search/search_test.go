package search

import (
	"fmt"
	"strings"
	"testing"

	"github.com/toise-dev/toise/internal/model"
	"github.com/toise-dev/toise/internal/projection"
)

func hostEntity(id, identVal, name string) model.Entity {
	e := model.Entity{ID: model.EntityID(id), Type: model.TypeHost}
	if identVal != "" {
		e.Identity = []model.KeyValue{{Key: "host.id", Value: model.StringValue(identVal)}}
	}
	if name != "" {
		e.Attributes = []model.KeyValue{{Key: "host.name", Value: model.StringValue(name)}}
	}
	return e
}

func serviceEntity(id, identVal string) model.Entity {
	return model.Entity{
		ID:       model.EntityID(id),
		Type:     model.TypeServiceInstance,
		Identity: []model.KeyValue{{Key: "service.instance.id", Value: model.StringValue(identVal)}},
	}
}

func entityEvent(eventID string, ct model.ChangeType, e model.Entity) model.Event {
	return model.Event{Entity: &model.EntityEvent{EventID: eventID, ChangeType: ct, Entity: e}}
}

func entityByID(t *testing.T, g Lister, id string) model.Entity {
	t.Helper()
	for _, e := range g.ListEntities("") {
		if string(e.ID) == id {
			return e
		}
	}
	t.Fatalf("entity %q not found in graph", id)
	return model.Entity{}
}

func TestSearchOrdersByRankThenDisplayNameThenID(t *testing.T) {
	g := projection.New()
	specs := []struct {
		id   string
		name string
	}{
		{"06", "someweb"},
		{"05", "web"},
		{"04", "web02"},
		{"03", "web01"},
		{"02", "web00"},
		{"01", "web00"},
	}
	for _, s := range specs {
		g.Apply(entityEvent("create-"+s.id, model.EntityCreated, hostEntity(s.id, "h"+s.id, s.name)))
	}

	hits, total, err := Search(g, "web", nil, 0)
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if total != 6 {
		t.Fatalf("total = %d, want 6", total)
	}
	wantIDs := []string{"05", "01", "02", "03", "04", "06"}
	wantRanks := []int{0, 1, 1, 1, 1, 2}
	if len(hits) != len(wantIDs) {
		t.Fatalf("got %d hits, want %d", len(hits), len(wantIDs))
	}
	for i, hit := range hits {
		if string(hit.Entity.ID) != wantIDs[i] {
			t.Errorf("hits[%d].Entity.ID = %q, want %q", i, hit.Entity.ID, wantIDs[i])
		}
		if hit.Rank != wantRanks[i] {
			t.Errorf("hits[%d].Rank = %d, want %d", i, hit.Rank, wantRanks[i])
		}
		if hit.MatchedOn != "display_name" {
			t.Errorf("hits[%d].MatchedOn = %q, want display_name", i, hit.MatchedOn)
		}
	}
}

func TestSearchIsCaseInsensitive(t *testing.T) {
	g := projection.New()
	g.Apply(entityEvent("e1", model.EntityCreated, hostEntity("01A", "h1", "web01")))

	hits, total, err := Search(g, "WEB", nil, 0)
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if total != 1 || len(hits) != 1 {
		t.Fatalf("total = %d, len(hits) = %d, want 1, 1", total, len(hits))
	}
	if hits[0].Entity.ID != "01A" || hits[0].Rank != 1 || hits[0].MatchedOn != "display_name" {
		t.Errorf("hit = {ID: %q, Rank: %d, MatchedOn: %q}, want {01A, 1, display_name}",
			hits[0].Entity.ID, hits[0].Rank, hits[0].MatchedOn)
	}

	g2 := projection.New()
	g2.Apply(entityEvent("e2", model.EntityCreated, hostEntity("01A", "h1", "Éclair-01")))

	hits, total, err = Search(g2, "éCLAIR", nil, 0)
	if err != nil {
		t.Fatalf("Search éCLAIR: %v", err)
	}
	if total != 1 || len(hits) != 1 {
		t.Fatalf("éCLAIR: total = %d, len(hits) = %d, want 1, 1", total, len(hits))
	}
	if hits[0].Entity.ID != "01A" || hits[0].Rank != 1 || hits[0].MatchedOn != "display_name" {
		t.Errorf("éCLAIR hit = {ID: %q, Rank: %d, MatchedOn: %q}, want {01A, 1, display_name}",
			hits[0].Entity.ID, hits[0].Rank, hits[0].MatchedOn)
	}

	hits, _, err = Search(g2, "ÉCLAIR-01", nil, 0)
	if err != nil {
		t.Fatalf("Search ÉCLAIR-01: %v", err)
	}
	if len(hits) != 1 || hits[0].Rank != 0 {
		t.Errorf("ÉCLAIR-01: got %d hits, first rank %d, want 1 hit with rank 0", len(hits), hits[0].Rank)
	}
}

func TestSearchIdentityValueMatchReportsPublicKey(t *testing.T) {
	g := projection.New()
	g.Apply(entityEvent("e1", model.EntityCreated, hostEntity("01A", "H-7f3a", "acme")))

	hits, total, err := Search(g, "7f3a", nil, 0)
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if total != 1 || len(hits) != 1 {
		t.Fatalf("total = %d, len(hits) = %d, want 1, 1", total, len(hits))
	}
	if hits[0].Entity.ID != "01A" {
		t.Errorf("hit ID = %q, want 01A", hits[0].Entity.ID)
	}
	if hits[0].MatchedOn != "host.id" {
		t.Errorf("MatchedOn = %q, want host.id", hits[0].MatchedOn)
	}
	if hits[0].Rank != 2 {
		t.Errorf("Rank = %d, want 2 (substring)", hits[0].Rank)
	}

	hits, total, err = Search(g, "h-7f3a", nil, 0)
	if err != nil {
		t.Fatalf("Search h-7f3a: %v", err)
	}
	if total != 1 || len(hits) != 1 {
		t.Fatalf("h-7f3a: total = %d, len(hits) = %d, want 1, 1", total, len(hits))
	}
	if hits[0].Rank != 0 || hits[0].MatchedOn != "host.id" {
		t.Errorf("h-7f3a hit = {Rank: %d, MatchedOn: %q}, want {0, host.id}", hits[0].Rank, hits[0].MatchedOn)
	}
}

func TestSearchFingerprint(t *testing.T) {
	g := projection.New()
	g.Apply(entityEvent("e1", model.EntityCreated, hostEntity("01A", "h1", "globex")))
	e := entityByID(t, g, "01A")
	fp := strings.ToLower(e.IdentityHash())
	if len(fp) < 24 {
		t.Fatalf("fingerprint too short to test mid-fragment: %q", fp)
	}

	hits, total, err := Search(g, fp, nil, 0)
	if err != nil {
		t.Fatalf("Search full fingerprint: %v", err)
	}
	if total != 1 || len(hits) != 1 {
		t.Fatalf("full fingerprint: total = %d, len(hits) = %d, want 1, 1", total, len(hits))
	}
	if hits[0].Entity.ID != "01A" || hits[0].Rank != 0 || hits[0].MatchedOn != "identity_fingerprint" {
		t.Errorf("full fingerprint hit = {ID: %q, Rank: %d, MatchedOn: %q}, want {01A, 0, identity_fingerprint}",
			hits[0].Entity.ID, hits[0].Rank, hits[0].MatchedOn)
	}

	prefix := fp[:8]
	hits, total, err = Search(g, prefix, nil, 0)
	if err != nil {
		t.Fatalf("Search fingerprint prefix: %v", err)
	}
	if total != 1 || len(hits) != 1 {
		t.Fatalf("fingerprint prefix: total = %d, len(hits) = %d, want 1, 1", total, len(hits))
	}
	if hits[0].Entity.ID != "01A" || hits[0].Rank != 1 || hits[0].MatchedOn != "identity_fingerprint" {
		t.Errorf("fingerprint prefix hit = {ID: %q, Rank: %d, MatchedOn: %q}, want {01A, 1, identity_fingerprint}",
			hits[0].Entity.ID, hits[0].Rank, hits[0].MatchedOn)
	}

	mid := fp[10:20]
	if strings.HasPrefix(fp, mid) {
		mid = fp[11:21]
	}
	hits, total, err = Search(g, mid, nil, 0)
	if err != nil {
		t.Fatalf("Search mid-string fragment: %v", err)
	}
	if total != 0 || len(hits) != 0 {
		t.Errorf("mid-string fragment %q matched %d entities, want 0", mid, total)
	}
	if hits == nil {
		t.Error("hits slice is nil, want non-nil empty slice")
	}
}

func TestSearchExcludesDeletedEntities(t *testing.T) {
	g := projection.New()
	g.Apply(entityEvent("e1", model.EntityCreated, hostEntity("01A", "h1", "web01")))
	g.Apply(entityEvent("e2", model.EntityCreated, hostEntity("01B", "h2", "web02")))
	g.Apply(entityEvent("e3", model.EntityDeleted, hostEntity("01A", "h1", "web01")))

	hits, total, err := Search(g, "web", nil, 0)
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if total != 1 || len(hits) != 1 {
		t.Fatalf("total = %d, len(hits) = %d, want 1, 1", total, len(hits))
	}
	if hits[0].Entity.ID != "01B" {
		t.Errorf("hit ID = %q, want 01B (deleted 01A must be absent)", hits[0].Entity.ID)
	}

	hits, total, err = Search(g, "web01", nil, 0)
	if err != nil {
		t.Fatalf("Search web01: %v", err)
	}
	if total != 0 || len(hits) != 0 {
		t.Errorf("web01: total = %d, len(hits) = %d, want 0, 0", total, len(hits))
	}
}

func TestSearchTypeFilter(t *testing.T) {
	g := projection.New()
	g.Apply(entityEvent("e1", model.EntityCreated, hostEntity("01A", "h1", "web01")))
	g.Apply(entityEvent("e2", model.EntityCreated, hostEntity("01B", "h2", "web02")))
	g.Apply(entityEvent("e3", model.EntityCreated, serviceEntity("02A", "web-svc-01")))

	hits, total, err := Search(g, "web", []string{model.TypeHost}, 0)
	if err != nil {
		t.Fatalf("Search host only: %v", err)
	}
	if total != 2 || len(hits) != 2 {
		t.Fatalf("host only: total = %d, len(hits) = %d, want 2, 2", total, len(hits))
	}
	if hits[0].Entity.ID != "01A" || hits[1].Entity.ID != "01B" {
		t.Errorf("host only IDs = %q, %q, want 01A, 01B", hits[0].Entity.ID, hits[1].Entity.ID)
	}

	hits, total, err = Search(g, "web", []string{model.TypeHost, model.TypeHost}, 0)
	if err != nil {
		t.Fatalf("Search repeated host: %v", err)
	}
	if total != 2 || len(hits) != 2 {
		t.Fatalf("repeated host: total = %d, len(hits) = %d, want 2, 2 (no duplicates)", total, len(hits))
	}
	if hits[0].Entity.ID != "01A" || hits[1].Entity.ID != "01B" {
		t.Errorf("repeated host IDs = %q, %q, want 01A, 01B", hits[0].Entity.ID, hits[1].Entity.ID)
	}

	hits, total, err = Search(g, "web", []string{model.TypeServiceInstance}, 0)
	if err != nil {
		t.Fatalf("Search service only: %v", err)
	}
	if total != 1 || len(hits) != 1 {
		t.Fatalf("service only: total = %d, len(hits) = %d, want 1, 1", total, len(hits))
	}
	if hits[0].Entity.ID != "02A" {
		t.Errorf("service only ID = %q, want 02A", hits[0].Entity.ID)
	}

	hits, total, err = Search(g, "web", []string{"nosuchtype"}, 0)
	if err != nil {
		t.Fatalf("Search unknown type: unexpected error %v", err)
	}
	if total != 0 || len(hits) != 0 {
		t.Errorf("unknown type: total = %d, len(hits) = %d, want 0, 0", total, len(hits))
	}

	if _, total, _ = Search(g, "web", []string{"", model.TypeHost}, 0); total != 2 {
		t.Errorf("empty name beside host: total = %d, want 2 (an empty name must not widen the filter)", total)
	}

	_, total, err = Search(g, "web", nil, 0)
	if err != nil {
		t.Fatalf("Search all types: %v", err)
	}
	if total != 3 {
		t.Errorf("all types: total = %d, want 3", total)
	}
}

func TestSearchTotalCountsBeyondLimit(t *testing.T) {
	g := projection.New()
	for i := 1; i <= 8; i++ {
		id := fmt.Sprintf("%02d", i)
		g.Apply(entityEvent(fmt.Sprintf("e-%02d", i), model.EntityCreated, hostEntity(id, "h"+id, "web"+id)))
	}

	hits, total, err := Search(g, "web", nil, 3)
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if total != 8 {
		t.Fatalf("total = %d, want 8 (total must count all matches)", total)
	}
	if len(hits) != 3 {
		t.Fatalf("len(hits) = %d, want 3 (limit)", len(hits))
	}
	wantIDs := []string{"01", "02", "03"}
	for i, want := range wantIDs {
		if string(hits[i].Entity.ID) != want {
			t.Errorf("hits[%d].Entity.ID = %q, want %q", i, hits[i].Entity.ID, want)
		}
	}
}

func TestSearchLimitZeroUsesDefaultLimit(t *testing.T) {
	g := projection.New()
	n := DefaultLimit + 5
	for i := 1; i <= n; i++ {
		id := fmt.Sprintf("%02d", i)
		g.Apply(entityEvent(fmt.Sprintf("e-%02d", i), model.EntityCreated, hostEntity(id, "h"+id, "web"+id)))
	}

	hits, total, err := Search(g, "web", nil, 0)
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if total != n {
		t.Fatalf("total = %d, want %d", total, n)
	}
	if len(hits) != DefaultLimit {
		t.Fatalf("len(hits) = %d, want %d (DefaultLimit)", len(hits), DefaultLimit)
	}
	if hits[0].Entity.ID != "01" {
		t.Errorf("hits[0].Entity.ID = %q, want 01", hits[0].Entity.ID)
	}
	if got := hits[DefaultLimit-1].Entity.ID; got != "20" {
		t.Errorf("hits[%d].Entity.ID = %q, want 20", DefaultLimit-1, got)
	}
}

func TestSearchInputValidation(t *testing.T) {
	g := projection.New()

	_, _, err := Search(g, " a ", nil, 0)
	if err == nil {
		t.Error(`text " a " accepted, want rejection (1 rune after trimming)`)
	} else if !strings.Contains(err.Error(), "2") || !strings.Contains(err.Error(), "128") {
		t.Errorf("error %q does not state the length rule", err)
	}

	if _, _, err = Search(g, "   ", nil, 0); err == nil {
		t.Error("blank text accepted, want rejection")
	}

	long := strings.Repeat("é", MaxTextLen)
	if _, _, err = Search(g, long, nil, 0); err != nil {
		t.Errorf("text of %d multibyte runes rejected: %v", MaxTextLen, err)
	}

	over := strings.Repeat("é", MaxTextLen+1)
	_, _, err = Search(g, over, nil, 0)
	if err == nil {
		t.Errorf("text of %d runes accepted, want rejection", MaxTextLen+1)
	} else if !strings.Contains(err.Error(), "129") {
		t.Errorf("error %q does not mention the actual length", err)
	}

	_, _, err = Search(g, "web", nil, -1)
	if err == nil {
		t.Error("limit -1 accepted, want rejection")
	} else if !strings.Contains(err.Error(), "50") || !strings.Contains(err.Error(), "-1") {
		t.Errorf("error %q does not state the limit rule and offending value", err)
	}

	_, _, err = Search(g, "web", nil, MaxLimit+1)
	if err == nil {
		t.Error("limit 51 accepted, want rejection")
	} else if !strings.Contains(err.Error(), "50") || !strings.Contains(err.Error(), "51") {
		t.Errorf("error %q does not state the limit rule and offending value", err)
	}
}

func TestSearchPicksBestRankAcrossCandidates(t *testing.T) {
	g := projection.New()
	g.Apply(entityEvent("e1", model.EntityCreated, hostEntity("01A", "web01", "someweb01")))

	hits, total, err := Search(g, "web01", nil, 0)
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if total != 1 || len(hits) != 1 {
		t.Fatalf("total = %d, len(hits) = %d, want exactly 1, 1", total, len(hits))
	}
	if hits[0].Rank != 0 {
		t.Errorf("Rank = %d, want 0 (identity exact beats display-name substring)", hits[0].Rank)
	}
	if hits[0].MatchedOn != "host.id" {
		t.Errorf("MatchedOn = %q, want host.id", hits[0].MatchedOn)
	}

	g2 := projection.New()
	g2.Apply(entityEvent("e2", model.EntityCreated, hostEntity("01A", "web01", "web01")))

	hits, total, err = Search(g2, "web01", nil, 0)
	if err != nil {
		t.Fatalf("Search tie: %v", err)
	}
	if total != 1 || len(hits) != 1 {
		t.Fatalf("tie: total = %d, len(hits) = %d, want 1, 1", total, len(hits))
	}
	if hits[0].Rank != 0 || hits[0].MatchedOn != "display_name" {
		t.Errorf("tie hit = {Rank: %d, MatchedOn: %q}, want {0, display_name} (earlier candidate wins)",
			hits[0].Rank, hits[0].MatchedOn)
	}
}

func TestSearchNoMatchesReturnsEmptyNonNilSlice(t *testing.T) {
	g := projection.New()
	g.Apply(entityEvent("e1", model.EntityCreated, hostEntity("01A", "h1", "web01")))

	hits, total, err := Search(g, "zz", nil, 0)
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if total != 0 {
		t.Errorf("total = %d, want 0", total)
	}
	if hits == nil {
		t.Fatal("hits is nil, want non-nil empty slice")
	}
	if len(hits) != 0 {
		t.Errorf("len(hits) = %d, want 0", len(hits))
	}
}
