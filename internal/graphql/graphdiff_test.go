package graphql_test

import (
	"strings"
	"testing"
	"time"

	"github.com/99designs/gqlgen/client"
)

const graphDiffQuery = `
query($from: String!, $to: String, $entityType: String, $relationType: String, $limit: Int) {
  graphDiff(from: $from, to: $to, entityType: $entityType, relationType: $relationType, limit: $limit) {
    summary
    truncated
    totals { entitiesCreated relationsAdded }
    entitiesCreated { id type }
  }
}`

type graphDiffResp struct {
	GraphDiff struct {
		Summary   string
		Truncated bool
		Totals    struct {
			EntitiesCreated int
			RelationsAdded  int
		}
		EntitiesCreated []struct {
			ID   string
			Type string
		}
	}
}

func TestGraphDiffWindow(t *testing.T) {
	s := newStack(t)
	c := s.client(t)

	var resp graphDiffResp
	c.MustPost(graphDiffQuery, &resp,
		client.Var("from", t0.Add(-time.Minute).Format(time.RFC3339)),
		client.Var("to", t0.Add(2*time.Minute).Format(time.RFC3339)),
	)

	gd := resp.GraphDiff
	if gd.Totals.EntitiesCreated != 2 {
		t.Fatalf("entitiesCreated total = %d, want 2", gd.Totals.EntitiesCreated)
	}
	if gd.Totals.RelationsAdded != 1 {
		t.Fatalf("relationsAdded total = %d, want 1", gd.Totals.RelationsAdded)
	}
	if len(gd.EntitiesCreated) != 2 {
		t.Fatalf("len(entitiesCreated) = %d, want 2", len(gd.EntitiesCreated))
	}
	for _, e := range gd.EntitiesCreated {
		if e.ID == "" || e.Type == "" {
			t.Errorf("created entity has empty id or type: %+v", e)
		}
	}
	if gd.Summary == "" {
		t.Error("summary is empty")
	}
	if gd.Truncated {
		t.Error("truncated = true, want false")
	}
}

func TestGraphDiffEntityTypeFilter(t *testing.T) {
	s := newStack(t)
	c := s.client(t)
	from := t0.Add(-time.Minute).Format(time.RFC3339)
	to := t0.Add(2 * time.Minute).Format(time.RFC3339)

	var resp graphDiffResp
	c.MustPost(graphDiffQuery, &resp,
		client.Var("from", from),
		client.Var("to", to),
		client.Var("entityType", "process"),
	)
	if resp.GraphDiff.Totals.EntitiesCreated != 1 {
		t.Fatalf("entitiesCreated total = %d, want 1", resp.GraphDiff.Totals.EntitiesCreated)
	}
	if len(resp.GraphDiff.EntitiesCreated) != 1 || resp.GraphDiff.EntitiesCreated[0].Type != "process" {
		t.Fatalf("entitiesCreated = %+v, want one process", resp.GraphDiff.EntitiesCreated)
	}

	resp = graphDiffResp{}
	c.MustPost(graphDiffQuery, &resp,
		client.Var("from", from),
		client.Var("to", to),
		client.Var("entityType", "nothing"),
		client.Var("relationType", "runs_on"),
	)
	if resp.GraphDiff.Totals.EntitiesCreated != 0 {
		t.Fatalf("entitiesCreated total = %d, want 0", resp.GraphDiff.Totals.EntitiesCreated)
	}
	if resp.GraphDiff.Totals.RelationsAdded != 1 {
		t.Fatalf("relationsAdded total = %d, want 1", resp.GraphDiff.Totals.RelationsAdded)
	}
}

func TestGraphDiffLimit(t *testing.T) {
	s := newStack(t)
	c := s.client(t)
	from := t0.Add(-time.Minute).Format(time.RFC3339)
	to := t0.Add(2 * time.Minute).Format(time.RFC3339)

	var resp graphDiffResp
	c.MustPost(graphDiffQuery, &resp,
		client.Var("from", from),
		client.Var("to", to),
		client.Var("limit", 1),
	)
	if len(resp.GraphDiff.EntitiesCreated) != 1 {
		t.Fatalf("len(entitiesCreated) = %d, want 1", len(resp.GraphDiff.EntitiesCreated))
	}
	if resp.GraphDiff.Totals.EntitiesCreated != 2 {
		t.Fatalf("entitiesCreated total = %d, want 2", resp.GraphDiff.Totals.EntitiesCreated)
	}
	if !resp.GraphDiff.Truncated {
		t.Error("truncated = false, want true")
	}

	err := c.Post(graphDiffQuery, &resp,
		client.Var("from", from),
		client.Var("to", to),
		client.Var("limit", 201),
	)
	if err == nil || !strings.Contains(err.Error(), "200") {
		t.Fatalf("limit 201 error = %v, want one mentioning 200", err)
	}

	err = c.Post(graphDiffQuery, &resp,
		client.Var("from", to),
		client.Var("to", from),
	)
	if err == nil {
		t.Error("to before from: got no error")
	}
}

func TestRecentChangesEntityType(t *testing.T) {
	s := newStack(t)
	c := s.client(t)
	from := t0.Add(-time.Minute).Format(time.RFC3339)
	to := t0.Add(2 * time.Minute).Format(time.RFC3339)
	const q = `query($from: String!, $to: String, $entityType: String) {
		recentChanges(from: $from, to: $to, entityType: $entityType) { edges { node { entity { type } } } }
	}`

	for _, typ := range []string{"process", "host"} {
		var resp struct {
			RecentChanges struct {
				Edges []struct {
					Node struct {
						Entity *struct{ Type string }
					}
				}
			}
		}
		c.MustPost(q, &resp, client.Var("from", from), client.Var("to", to), client.Var("entityType", typ))
		if len(resp.RecentChanges.Edges) == 0 {
			t.Fatalf("recentChanges(entityType: %s) returned no edges", typ)
		}
		for _, e := range resp.RecentChanges.Edges {
			if e.Node.Entity == nil || e.Node.Entity.Type != typ {
				t.Errorf("entityType %s kept a change to %+v", typ, e.Node.Entity)
			}
		}
	}
}
