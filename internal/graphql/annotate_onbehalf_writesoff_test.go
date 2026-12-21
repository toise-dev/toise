package graphql_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/99designs/gqlgen/client"

	"github.com/toise-dev/toise/internal/audit"
	"github.com/toise-dev/toise/internal/auth"
	"github.com/toise-dev/toise/internal/graphql"
)

const entityByIDQuery = `query ($id: ID!) { entity(id: $id) { id } }`

func (s *stack) writesOffHandler() http.Handler {
	a := auth.New(nil)
	a.SetDelegatingTokens([]string{"proxy-relay"})
	a.SetUnauthenticatedWrites(false)
	return a.HTTPMiddleware(nil)(graphql.NewHandler(s.res, graphql.Config{}))
}

func TestAnnotateEntityDelegatedCallWritesWhenAnonymousWritesOff(t *testing.T) {
	s := newStack(t)
	s.res.Annotations = openAnnotations(t)
	var buf strings.Builder
	s.res.Audit = audit.New(&buf, nil)
	h := s.writesOffHandler()
	c := client.New(h,
		client.AddHeader("Authorization", "Bearer proxy-relay"),
		client.AddHeader(auth.OnBehalfOfHeader, "alice"))

	var mut struct {
		AnnotateEntity struct {
			Author *string
		}
	}
	c.MustPost(annotateMutation, &mut, client.Var("id", string(s.hostID)))
	if mut.AnnotateEntity.Author == nil || *mut.AnnotateEntity.Author != "alice" {
		t.Fatalf("author = %v, want the on-behalf-of user %q", mut.AnnotateEntity.Author, "alice")
	}

	line := strings.TrimSpace(buf.String())
	if line == "" {
		t.Fatal("the audit sink recorded nothing for the annotate mutation")
	}
	var ev struct {
		Actor      string `json:"actor"`
		OnBehalfOf string `json:"on_behalf_of"`
	}
	if err := json.Unmarshal([]byte(line), &ev); err != nil {
		t.Fatalf("decode audit line %q: %v", line, err)
	}
	if ev.Actor != "unauthenticated" {
		t.Errorf("audit actor = %q, want %q", ev.Actor, "unauthenticated")
	}
	if ev.OnBehalfOf != "alice" {
		t.Errorf("audit on_behalf_of = %q, want %q", ev.OnBehalfOf, "alice")
	}
}

func TestAnnotateEntityDelegatingBearerWithoutHeaderRefusedWhenAnonymousWritesOff(t *testing.T) {
	s := newStack(t)
	s.res.Annotations = openAnnotations(t)
	h := s.writesOffHandler()
	c := client.New(h, client.AddHeader("Authorization", "Bearer proxy-relay"))

	var mut struct {
		AnnotateEntity struct {
			Author *string
		}
	}
	if err := c.Post(annotateMutation, &mut, client.Var("id", string(s.hostID))); err == nil {
		t.Fatal("annotate mutation with a delegating bearer but no on-behalf-of header succeeded, want refused")
	}
	assertNoStoredAnnotations(t, h, string(s.hostID))
}

func TestAnnotateEntityNoBearerRefusedWhenAnonymousWritesOff(t *testing.T) {
	s := newStack(t)
	s.res.Annotations = openAnnotations(t)
	h := s.writesOffHandler()
	c := client.New(h)

	var mut struct {
		AnnotateEntity struct {
			Author *string
		}
	}
	if err := c.Post(annotateMutation, &mut, client.Var("id", string(s.hostID))); err == nil {
		t.Fatal("annotate mutation without a bearer succeeded, want refused")
	}
	assertNoStoredAnnotations(t, h, string(s.hostID))
}

func TestEntityReadPassesWithoutTokenWhenAnonymousWritesOff(t *testing.T) {
	s := newStack(t)
	s.res.Annotations = openAnnotations(t)
	h := s.writesOffHandler()
	c := client.New(h)

	var q struct {
		Entity struct {
			ID string
		}
	}
	c.MustPost(entityByIDQuery, &q, client.Var("id", string(s.hostID)))
	if q.Entity.ID != string(s.hostID) {
		t.Fatalf("entity id = %q, want %q", q.Entity.ID, string(s.hostID))
	}
}
