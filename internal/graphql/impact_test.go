package graphql_test

import (
	"strings"
	"testing"

	"github.com/99designs/gqlgen/client"
)

func TestImpactFromHost(t *testing.T) {
	c := newStack(t).client(t)

	var resp struct {
		Impact struct {
			Root      struct{ Type string }
			Total     int
			Truncated bool
			Aliases   int
			Impacted  []struct {
				Depth  int
				Via    string
				Entity struct{ Type string }
			}
			ByType []struct {
				Type  string
				Count int
			}
		}
	}
	c.MustPost(`query($id: ID!) { impact(id: $id) { root { type } total truncated aliases impacted { depth via entity { type } } byType { type count } } }`,
		&resp, client.Var("id", "host:host.id=h1"))

	if got := resp.Impact.Root.Type; got != "host" {
		t.Fatalf("root.type = %q, want host", got)
	}
	if resp.Impact.Total != 1 {
		t.Fatalf("total = %d, want 1", resp.Impact.Total)
	}
	if resp.Impact.Truncated {
		t.Fatal("truncated = true, want false")
	}
	if resp.Impact.Aliases != 0 {
		t.Fatalf("aliases = %d, want 0", resp.Impact.Aliases)
	}
	if len(resp.Impact.Impacted) != 1 {
		t.Fatalf("impacted length = %d, want 1", len(resp.Impact.Impacted))
	}
	e := resp.Impact.Impacted[0]
	if e.Depth != 1 || e.Via != "runs_on" || e.Entity.Type != "process" {
		t.Fatalf("impacted[0] = %+v, want depth 1 via runs_on type process", e)
	}
	if len(resp.Impact.ByType) != 1 || resp.Impact.ByType[0].Type != "process" || resp.Impact.ByType[0].Count != 1 {
		t.Fatalf("byType = %+v, want [{process 1}]", resp.Impact.ByType)
	}
}

func TestImpactUnknownIsNull(t *testing.T) {
	c := newStack(t).client(t)

	var resp struct {
		Impact *struct{ Total int }
	}
	c.MustPost(`query($id: ID!) { impact(id: $id) { total } }`,
		&resp, client.Var("id", "host:host.id=nope"))

	if resp.Impact != nil {
		t.Fatalf("impact = %+v, want null", resp.Impact)
	}
}

func TestImpactBounds(t *testing.T) {
	c := newStack(t).client(t)

	var resp struct{}
	err := c.Post(`query($id: ID!, $maxDepth: Int) { impact(id: $id, maxDepth: $maxDepth) { total } }`,
		&resp, client.Var("id", "host:host.id=h1"), client.Var("maxDepth", 0))
	if err == nil || !strings.Contains(err.Error(), "maxDepth") {
		t.Fatalf("err = %v, want mention of maxDepth", err)
	}

	err = c.Post(`query($id: ID!, $limit: Int) { impact(id: $id, limit: $limit) { total } }`,
		&resp, client.Var("id", "host:host.id=h1"), client.Var("limit", 201))
	if err == nil || !strings.Contains(err.Error(), "200") {
		t.Fatalf("err = %v, want mention of 200", err)
	}
}
