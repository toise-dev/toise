package graphql_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/99designs/gqlgen/client"

	"github.com/toise-dev/toise/internal/audit"
	"github.com/toise-dev/toise/internal/auth"
	"github.com/toise-dev/toise/internal/graphql"
)

// authOffDelegatingHandler wires the auth middleware with auth disabled but a
// delegating token configured, which lets a relay attribute calls without
// turning authentication on.
func (s *stack) authOffDelegatingHandler() http.Handler {
	a := auth.New(nil).
		SetDelegatingTokens([]string{"proxy-relay"}).
		SetUnauthenticatedWrites(true)
	return a.HTTPMiddleware(nil)(graphql.NewHandler(s.res, graphql.Config{}))
}

func authOffPost(h http.Handler, id, bearer, onBehalfOf string) *httptest.ResponseRecorder {
	body := fmt.Sprintf(
		`{"query":%q,"variables":{"id":%q}}`, annotateMutation, id)
	req := httptest.NewRequest(http.MethodPost, "/query", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	if onBehalfOf != "" {
		req.Header.Set(auth.OnBehalfOfHeader, onBehalfOf)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func assertNoStoredAnnotations(t *testing.T, h http.Handler, id string) {
	t.Helper()
	c := client.New(h, client.AddHeader("Authorization", "Bearer proxy-relay"))
	var q struct {
		Entity struct {
			Annotations *struct {
				Values []struct{ Key string }
			}
		}
	}
	c.MustPost(`query($id:ID!){ entity(id:$id){ annotations { values { key } } } }`,
		&q, client.Var("id", id))
	if q.Entity.Annotations != nil && len(q.Entity.Annotations.Values) != 0 {
		t.Fatalf("refused request left %d annotations behind", len(q.Entity.Annotations.Values))
	}
}

// TestAnnotateEntityOnBehalfOfWhenAuthOff: with authentication off, a
// delegating bearer plus the header records the delegated user as the
// annotation author while the audit actor stays "unauthenticated".
func TestAnnotateEntityOnBehalfOfWhenAuthOff(t *testing.T) {
	s := newStack(t)
	s.res.Annotations = openAnnotations(t)
	var buf strings.Builder
	s.res.Audit = audit.New(&buf, nil)
	h := s.authOffDelegatingHandler()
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

func TestAnnotateEntityHeaderRefusedWithoutBearerWhenAuthOff(t *testing.T) {
	s := newStack(t)
	s.res.Annotations = openAnnotations(t)
	h := s.authOffDelegatingHandler()

	rec := authOffPost(h, string(s.hostID), "", "alice")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403 for the header without a bearer", rec.Code)
	}
	assertNoStoredAnnotations(t, h, string(s.hostID))
}

func TestAnnotateEntityHeaderRefusedFromPlainBearerWhenAuthOff(t *testing.T) {
	s := newStack(t)
	s.res.Annotations = openAnnotations(t)
	h := s.authOffDelegatingHandler()

	rec := authOffPost(h, string(s.hostID), "other-token", "alice")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403 for a non-delegating bearer with the header", rec.Code)
	}
	assertNoStoredAnnotations(t, h, string(s.hostID))
}

func TestAnnotateEntityInvalidOnBehalfOfWhenAuthOff(t *testing.T) {
	s := newStack(t)
	s.res.Annotations = openAnnotations(t)
	h := s.authOffDelegatingHandler()

	rec := authOffPost(h, string(s.hostID), "proxy-relay", "a,b")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 for a malformed on-behalf-of value", rec.Code)
	}
	assertNoStoredAnnotations(t, h, string(s.hostID))
}

func TestAnnotateEntityDelegatingBearerWithoutHeaderWhenAuthOff(t *testing.T) {
	s := newStack(t)
	s.res.Annotations = openAnnotations(t)
	var buf strings.Builder
	s.res.Audit = audit.New(&buf, nil)
	h := s.authOffDelegatingHandler()
	c := client.New(h, client.AddHeader("Authorization", "Bearer proxy-relay"))

	var mut struct {
		AnnotateEntity struct {
			Author *string
		}
	}
	c.MustPost(annotateMutation, &mut, client.Var("id", string(s.hostID)))
	if mut.AnnotateEntity.Author == nil || *mut.AnnotateEntity.Author != "unauthenticated" {
		t.Fatalf("author = %v, want %q", mut.AnnotateEntity.Author, "unauthenticated")
	}

	line := strings.TrimSpace(buf.String())
	if line == "" {
		t.Fatal("the audit sink recorded nothing for the annotate mutation")
	}
	var ev map[string]json.RawMessage
	if err := json.Unmarshal([]byte(line), &ev); err != nil {
		t.Fatalf("decode audit line %q: %v", line, err)
	}
	if _, ok := ev["on_behalf_of"]; ok {
		t.Fatalf("audit line %q carries on_behalf_of without the header", line)
	}
	var actor string
	if err := json.Unmarshal(ev["actor"], &actor); err != nil {
		t.Fatalf("decode audit actor: %v", err)
	}
	if actor != "unauthenticated" {
		t.Errorf("audit actor = %q, want %q", actor, "unauthenticated")
	}
}
