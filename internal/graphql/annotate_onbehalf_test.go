package graphql_test

import (
	"crypto/sha256"
	"encoding/hex"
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

// tokenAuthor mirrors the auth middleware's principal derivation for a static
// token, so the tests can state the expected actor without reaching into the
// auth package.
func tokenAuthor(token string) string {
	sum := sha256.Sum256([]byte(token))
	return "token:" + hex.EncodeToString(sum[:])[:8]
}

// delegatingHandler wires the real auth middleware in front of the GraphQL
// handler with one delegating token, which is the deployment shape the
// on-behalf-of header is designed for.
func (s *stack) delegatingHandler() http.Handler {
	a := auth.NewWithRoles([]string{"relay-full", "plain-full"}, nil, nil, nil).
		SetDelegatingTokens([]string{"relay-full"})
	return a.HTTPMiddleware(nil)(graphql.NewHandler(s.res, graphql.Config{}))
}

const annotateMutation = `mutation($id:ID!){ annotateEntity(id:$id, annotations:[{key:"owner",value:"sre"}]){ author } }`

// TestAnnotateEntityOnBehalfOfAuthor: a delegating token that also presents
// the on-behalf-of header records the delegated user as the annotation
// author, while the audit event keeps the token principal as the actor and
// carries the delegated user in on_behalf_of.
func TestAnnotateEntityOnBehalfOfAuthor(t *testing.T) {
	s := newStack(t)
	s.res.Annotations = openAnnotations(t)
	var buf strings.Builder
	s.res.Audit = audit.New(&buf, nil)
	h := s.delegatingHandler()
	c := client.New(h,
		client.AddHeader("Authorization", "Bearer relay-full"),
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
	if want := tokenAuthor("relay-full"); ev.Actor != want {
		t.Errorf("audit actor = %q, want the token principal %q", ev.Actor, want)
	}
	if ev.OnBehalfOf != "alice" {
		t.Errorf("audit on_behalf_of = %q, want %q", ev.OnBehalfOf, "alice")
	}
}

// TestAnnotateEntityWithoutOnBehalfOfHeader: the same delegating token
// without the header annotates as itself, and the audit event carries no
// on_behalf_of key at all.
func TestAnnotateEntityWithoutOnBehalfOfHeader(t *testing.T) {
	s := newStack(t)
	s.res.Annotations = openAnnotations(t)
	var buf strings.Builder
	s.res.Audit = audit.New(&buf, nil)
	h := s.delegatingHandler()
	c := client.New(h, client.AddHeader("Authorization", "Bearer relay-full"))

	var mut struct {
		AnnotateEntity struct {
			Author *string
		}
	}
	c.MustPost(annotateMutation, &mut, client.Var("id", string(s.hostID)))
	want := tokenAuthor("relay-full")
	if mut.AnnotateEntity.Author == nil || *mut.AnnotateEntity.Author != want {
		t.Fatalf("author = %v, want the token principal %q", mut.AnnotateEntity.Author, want)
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
	if actor != want {
		t.Errorf("audit actor = %q, want %q", actor, want)
	}
}

// TestAnnotateEntityRejectsHeaderFromPlainToken: a token that authenticates
// but is not delegating cannot act on behalf of anyone; the middleware
// refuses the request outright and the annotation store stays untouched.
func TestAnnotateEntityRejectsHeaderFromPlainToken(t *testing.T) {
	s := newStack(t)
	s.res.Annotations = openAnnotations(t)
	h := s.delegatingHandler()

	body := fmt.Sprintf(
		`{"query":%q,"variables":{"id":%q}}`, annotateMutation, string(s.hostID))
	req := httptest.NewRequest(http.MethodPost, "/query", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer plain-full")
	req.Header.Set(auth.OnBehalfOfHeader, "alice")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403 for a non-delegating token with the header", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "delegating") {
		t.Errorf("body %q does not explain the refusal", rec.Body.String())
	}

	c := client.New(h, client.AddHeader("Authorization", "Bearer relay-full"))
	var q struct {
		Entity struct {
			Annotations *struct {
				Values []struct{ Key string }
			}
		}
	}
	c.MustPost(`query($id:ID!){ entity(id:$id){ annotations { values { key } } } }`,
		&q, client.Var("id", string(s.hostID)))
	if q.Entity.Annotations != nil && len(q.Entity.Annotations.Values) != 0 {
		t.Fatalf("refused request left %d annotations behind", len(q.Entity.Annotations.Values))
	}
}

// TestAnnotateEntityRejectsInvalidOnBehalfOfValue: even a delegating token
// cannot push a malformed on-behalf-of value; control characters are refused
// before the resolver runs.
func TestAnnotateEntityRejectsInvalidOnBehalfOfValue(t *testing.T) {
	s := newStack(t)
	s.res.Annotations = openAnnotations(t)
	var buf strings.Builder
	s.res.Audit = audit.New(&buf, nil)
	h := s.delegatingHandler()

	body := fmt.Sprintf(
		`{"query":%q,"variables":{"id":%q}}`, annotateMutation, string(s.hostID))
	req := httptest.NewRequest(http.MethodPost, "/query", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer relay-full")
	req.Header.Set(auth.OnBehalfOfHeader, "bad\x01value")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 for an invalid on-behalf-of value", rec.Code)
	}
	if buf.Len() != 0 {
		t.Fatalf("audit sink recorded %q for a request that never reached the resolver", buf.String())
	}
}
