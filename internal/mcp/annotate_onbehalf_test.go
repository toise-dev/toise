package mcp

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/toise-dev/toise/internal/annotations"
	"github.com/toise-dev/toise/internal/audit"
	"github.com/toise-dev/toise/internal/auth"
)

// ctxWithHeader mirrors ctxWith but also sets one extra request header, and
// reports the middleware's status so refusal paths are observable: when the
// middleware rejects the request the handler context is never produced.
func ctxWithHeader(t *testing.T, a *auth.Authenticator, token, header, value string) (context.Context, int) {
	t.Helper()
	var got context.Context
	next := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { got = r.Context() })
	req := httptest.NewRequest(http.MethodPost, "/mcp", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set(header, value)
	rec := httptest.NewRecorder()
	a.HTTPMiddleware(nil)(next).ServeHTTP(rec, req)
	return got, rec.Code
}

func delegatingAuth() *auth.Authenticator {
	return auth.NewWithRoles([]string{"relay-full", "plain-full"}, nil, nil, nil).
		SetDelegatingTokens([]string{"relay-full"})
}

func TestAnnotateEntityOnBehalfOfAuthor(t *testing.T) {
	s := newTestServer()
	store, err := annotations.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open annotations: %v", err)
	}
	defer func() { _ = store.Close() }()
	s.SetAnnotations(store)

	var buf bytes.Buffer
	s.audit = audit.New(&buf, nil)

	ctx, code := ctxWithHeader(t, delegatingAuth(), "relay-full", auth.OnBehalfOfHeader, "alice")
	if code != http.StatusOK {
		t.Fatalf("middleware status = %d, want 200", code)
	}

	_, out, err := s.annotateEntity(ctx, nil, AnnotateEntityInput{
		EntityID:    "01HOST_WEB",
		Annotations: map[string]string{"owner": "team-sre"},
	})
	if err != nil {
		t.Fatalf("annotateEntity: %v", err)
	}
	if out.Annotation.Author != "alice" {
		t.Fatalf("annotation author = %q, want the on-behalf-of user %q", out.Annotation.Author, "alice")
	}

	line := strings.TrimSpace(buf.String())
	if line == "" {
		t.Fatal("audit sink recorded no event")
	}
	if want := `"actor":"` + tokenAuthor("relay-full") + `"`; !strings.Contains(line, want) {
		t.Errorf("audit line %q lacks %q", line, want)
	}
	if want := `"on_behalf_of":"alice"`; !strings.Contains(line, want) {
		t.Errorf("audit line %q lacks %q", line, want)
	}
}

func TestAnnotateEntityWithoutOnBehalfOfHeader(t *testing.T) {
	s := newTestServer()
	store, err := annotations.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open annotations: %v", err)
	}
	defer func() { _ = store.Close() }()
	s.SetAnnotations(store)

	var buf bytes.Buffer
	s.audit = audit.New(&buf, nil)

	ctx := ctxWith(t, delegatingAuth(), "relay-full")

	_, out, err := s.annotateEntity(ctx, nil, AnnotateEntityInput{
		EntityID:    "01HOST_WEB",
		Annotations: map[string]string{"owner": "team-sre"},
	})
	if err != nil {
		t.Fatalf("annotateEntity: %v", err)
	}
	want := tokenAuthor("relay-full")
	if out.Annotation.Author != want {
		t.Fatalf("annotation author = %q, want the token principal %q", out.Annotation.Author, want)
	}

	line := strings.TrimSpace(buf.String())
	if line == "" {
		t.Fatal("audit sink recorded no event")
	}
	if strings.Contains(line, "on_behalf_of") {
		t.Fatalf("audit line %q carries on_behalf_of without the header", line)
	}
	if !strings.Contains(line, `"actor":"`+want+`"`) {
		t.Errorf("audit line %q does not name the token principal as actor", line)
	}
}

func TestAnnotateEntityRejectsHeaderFromPlainToken(t *testing.T) {
	ctx, code := ctxWithHeader(t, delegatingAuth(), "plain-full", auth.OnBehalfOfHeader, "alice")
	if code != http.StatusForbidden {
		t.Fatalf("middleware status = %d, want 403 for a non-delegating token with the header", code)
	}
	if ctx != nil {
		t.Fatal("middleware produced a handler context for a request it refused")
	}
}

func TestAnnotateEntityOnBehalfOfStdioContext(t *testing.T) {
	s := newTestServer()
	store, err := annotations.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open annotations: %v", err)
	}
	defer func() { _ = store.Close() }()
	s.SetAnnotations(store)

	ctx := auth.WithPrincipal(auth.WithWritable(context.Background(), true), "local")

	_, out, err := s.annotateEntity(ctx, nil, AnnotateEntityInput{
		EntityID:    "01HOST_WEB",
		Annotations: map[string]string{"owner": "team-sre"},
	})
	if err != nil {
		t.Fatalf("annotateEntity: %v", err)
	}
	if out.Annotation.Author != "local" {
		t.Fatalf("annotation author = %q, want the principal %q", out.Annotation.Author, "local")
	}
}
