package auth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const (
	oboFullTok   = "obo-full-token"
	oboReaderTok = "obo-reader-token"
)

func oboHandler(seen *context.Context, called *bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*called = true
		if seen != nil {
			*seen = r.Context()
		}
		w.WriteHeader(http.StatusOK)
	})
}

func oboServe(a *Authenticator, h http.Handler, token string, values []string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if values != nil {
		// Assign directly so invalid bytes and multiple values survive without
		// canonicalization or client-side munging.
		req.Header[OnBehalfOfHeader] = values
	}
	rec := httptest.NewRecorder()
	a.HTTPMiddleware(nil)(h).ServeHTTP(rec, req)
	return rec
}

func TestOnBehalfOfHeaderName(t *testing.T) {
	if OnBehalfOfHeader != "Toise-On-Behalf-Of" {
		t.Errorf("OnBehalfOfHeader = %q, want %q", OnBehalfOfHeader, "Toise-On-Behalf-Of")
	}
}

func TestOnBehalfOfContextAccessors(t *testing.T) {
	ctx := context.Background()
	if v := OnBehalfOf(ctx); v != "" {
		t.Errorf("OnBehalfOf(empty context) = %q, want empty", v)
	}
	if v := Author(ctx); v != Principal(ctx) {
		t.Errorf("Author(empty context) = %q, want it to fall back to Principal %q", v, Principal(ctx))
	}
	delegated := WithOnBehalfOf(ctx, "alice")
	if v := OnBehalfOf(delegated); v != "alice" {
		t.Errorf("OnBehalfOf = %q, want %q", v, "alice")
	}
	if v := Author(delegated); v != "alice" {
		t.Errorf("Author = %q, want the delegated user %q", v, "alice")
	}
	if v := OnBehalfOf(WithOnBehalfOf(delegated, "bob")); v != "bob" {
		t.Errorf("OnBehalfOf after re-wrapping = %q, want the latest value %q", v, "bob")
	}
}

func TestHTTPMiddlewareOnBehalfOfDelegatingToken(t *testing.T) {
	a := NewWithRoles([]string{oboFullTok}, nil, nil, nil).SetDelegatingTokens([]string{oboFullTok})
	var seen context.Context
	called := false
	rec := oboServe(a, oboHandler(&seen, &called), oboFullTok, []string{"alice"})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body: %s)", rec.Code, rec.Body.String())
	}
	if !called {
		t.Fatal("handler was not invoked")
	}
	if v := OnBehalfOf(seen); v != "alice" {
		t.Errorf("OnBehalfOf = %q, want %q", v, "alice")
	}
	if v := Author(seen); v != "alice" {
		t.Errorf("Author = %q, want the delegated user %q", v, "alice")
	}
	if v := Principal(seen); v != tokenPrincipal("Bearer "+oboFullTok) {
		t.Errorf("Principal = %q, want the token principal %q", v, tokenPrincipal("Bearer "+oboFullTok))
	}
}

func TestHTTPMiddlewareOnBehalfOfRejectsNonDelegatingToken(t *testing.T) {
	a := NewWithRoles([]string{oboFullTok}, []string{oboReaderTok}, nil, nil).SetDelegatingTokens([]string{oboReaderTok})
	called := false
	rec := oboServe(a, oboHandler(nil, &called), oboFullTok, []string{"alice"})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403 for a header from a non-delegating token", rec.Code)
	}
	if called {
		t.Error("handler was invoked despite the rejected delegation header")
	}
	if body := rec.Body.String(); !strings.Contains(body, "delegating token") {
		t.Errorf("403 body %q does not explain the delegating-token requirement", body)
	}
	called = false
	if rec := oboServe(a, oboHandler(nil, &called), oboFullTok, nil); rec.Code != http.StatusOK || !called {
		t.Errorf("same token without the header: status = %d called = %v, want 200 and called", rec.Code, called)
	}
}

func TestHTTPMiddlewareOnBehalfOfReadOnlyToken(t *testing.T) {
	a := NewWithRoles([]string{oboFullTok}, []string{oboReaderTok}, nil, nil).SetDelegatingTokens([]string{oboReaderTok})
	var seen context.Context
	called := false
	rec := oboServe(a, oboHandler(&seen, &called), oboReaderTok, []string{"bob"})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 for a delegating read-only token", rec.Code)
	}
	if !called {
		t.Fatal("handler was not invoked")
	}
	if v := OnBehalfOf(seen); v != "bob" {
		t.Errorf("OnBehalfOf = %q, want %q", v, "bob")
	}
	if v := Author(seen); v != "bob" {
		t.Errorf("Author = %q, want the delegated user %q", v, "bob")
	}
	if v := Principal(seen); v != tokenPrincipal("Bearer "+oboReaderTok) {
		t.Errorf("Principal = %q, want the read-only token principal %q", v, tokenPrincipal("Bearer "+oboReaderTok))
	}
}

func TestHTTPMiddlewareOnBehalfOfRejectsOIDCCaller(t *testing.T) {
	a := NewWithRoles([]string{oboFullTok}, nil, nil, nil).SetOIDC(fakeOIDC{tenant: "acme", role: "full", ok: true})
	called := false
	rec := oboServe(a, oboHandler(nil, &called), "oidc-jwt", []string{"alice"})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403 for a header from an OIDC caller", rec.Code)
	}
	if called {
		t.Error("handler was invoked despite the rejected delegation header")
	}
	called = false
	if rec := oboServe(a, oboHandler(nil, &called), "oidc-jwt", nil); rec.Code != http.StatusOK || !called {
		t.Errorf("OIDC caller without the header: status = %d called = %v, want 200 and called", rec.Code, called)
	}
}

func TestHTTPMiddlewareOnBehalfOfRejectedWhenAuthDisabled(t *testing.T) {
	a := New(nil)
	called := false
	rec := oboServe(a, oboHandler(nil, &called), "", []string{"alice"})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403 for a delegation header with auth disabled", rec.Code)
	}
	if called {
		t.Error("handler was invoked despite the rejected delegation header")
	}
	called = false
	if rec := oboServe(a, oboHandler(nil, &called), "", nil); rec.Code != http.StatusOK || !called {
		t.Errorf("no header with auth disabled: status = %d called = %v, want 200 and called", rec.Code, called)
	}
}

func TestHTTPMiddlewareOnBehalfOfInvalidBearerStillUnauthorized(t *testing.T) {
	a := NewWithRoles([]string{oboFullTok}, nil, nil, nil).SetDelegatingTokens([]string{oboFullTok})
	called := false
	rec := oboServe(a, oboHandler(nil, &called), "wrong-token", []string{"alice"})
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401 for an invalid bearer even with a delegation header", rec.Code)
	}
	if called {
		t.Error("handler was invoked despite the invalid bearer")
	}
}

func TestHTTPMiddlewareDelegatingFlagGrantsNoAuthentication(t *testing.T) {
	a := NewWithRoles([]string{oboFullTok}, nil, nil, nil).SetDelegatingTokens([]string{"ghost"})
	called := false
	rec := oboServe(a, oboHandler(nil, &called), "ghost", []string{"alice"})
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401: a delegating token must still authenticate on its own", rec.Code)
	}
	if called {
		t.Error("handler was invoked for a bearer that only appears in the delegating set")
	}
}

func TestHTTPMiddlewareOnBehalfOfRejectsInvalidValues(t *testing.T) {
	a := NewWithRoles([]string{oboFullTok}, nil, nil, nil).SetDelegatingTokens([]string{oboFullTok})
	cases := []struct {
		name   string
		values []string
	}{
		{"empty value", []string{""}},
		{"257 bytes", []string{strings.Repeat("x", 257)}},
		{"NUL byte", []string{"a\x00b"}},
		{"newline", []string{"a\nb"}},
		{"invalid utf-8", []string{"\xff\xfe"}},
		{"two header values", []string{"alice", "bob"}},
		{"token principal", []string{"token:abcd1234"}},
		{"bare token prefix", []string{"token:"}},
		{"oidc principal with subject", []string{"oidc:alice"}},
		{"oidc principal", []string{"oidc"}},
		{"unauthenticated principal", []string{"unauthenticated"}},
		{"local principal", []string{"local"}},
		{"comma-separated pair", []string{"a,b"}},
		{"lone comma", []string{","}},
		{"leading space", []string{" alice"}},
		{"trailing space", []string{"alice "}},
		{"whitespace only", []string{"   "}},
		{"leading non-breaking space", []string{"\u00a0alice"}},
		{"trailing em space", []string{"alice\u2003"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			called := false
			rec := oboServe(a, oboHandler(nil, &called), oboFullTok, tc.values)
			if rec.Code != http.StatusBadRequest {
				t.Errorf("status = %d, want 400 for %s", rec.Code, tc.name)
			}
			if called {
				t.Error("handler was invoked despite the invalid delegation header")
			}
		})
	}
}

func TestHTTPMiddlewareOnBehalfOfAcceptsValidValues(t *testing.T) {
	a := NewWithRoles([]string{oboFullTok}, nil, nil, nil).SetDelegatingTokens([]string{oboFullTok})
	cases := []struct {
		name  string
		value string
	}{
		{"max length", strings.Repeat("x", 256)},
		{"multi-byte utf-8", "Zoé Müller"},
		{"contains token without prefix", "tokenizer"},
		{"contains oidc without prefix", "oidc-bot"},
		{"contains local as substring", "localhost"},
		{"case differs from local", "Local"},
		{"interior space", "alice smith"},
		{"dotted name", "alice.smith"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var seen context.Context
			called := false
			rec := oboServe(a, oboHandler(&seen, &called), oboFullTok, []string{tc.value})
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200 for a valid delegation value", rec.Code)
			}
			if !called {
				t.Fatal("handler was not invoked")
			}
			if v := OnBehalfOf(seen); v != tc.value {
				t.Errorf("OnBehalfOf = %q, want %q", v, tc.value)
			}
		})
	}
}

func TestHTTPMiddlewareWithoutOnBehalfOfHeader(t *testing.T) {
	a := NewWithRoles([]string{oboFullTok}, nil, nil, nil).SetDelegatingTokens([]string{oboFullTok})
	var seen context.Context
	called := false
	rec := oboServe(a, oboHandler(&seen, &called), oboFullTok, nil)
	if rec.Code != http.StatusOK || !called {
		t.Fatalf("status = %d called = %v, want 200 and called", rec.Code, called)
	}
	if v := OnBehalfOf(seen); v != "" {
		t.Errorf("OnBehalfOf = %q, want empty when the header is absent", v)
	}
	if v := Author(seen); v != Principal(seen) {
		t.Errorf("Author = %q, want it to equal Principal %q when no delegation is present", v, Principal(seen))
	}
}
