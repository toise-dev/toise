package auth

import (
	"context"
	"net/http"
	"testing"
)

const (
	dcxRelayTok = "dcx-relay-tok"
	dcxPlainTok = "dcx-plain-tok"
	dcxOffTok   = "dcx-off-tok"
	dcxGhostTok = "dcx-ghost-tok"
)

func dcxHeader(onBehalfOf []string, bearer string) http.Header {
	h := http.Header{}
	if onBehalfOf != nil {
		h[OnBehalfOfHeader] = onBehalfOf
	}
	if bearer != "" {
		h.Set("Authorization", "Bearer "+bearer)
	}
	return h
}

func TestDelegatedContext(t *testing.T) {
	authOn := NewWithRoles([]string{dcxRelayTok, dcxPlainTok}, nil, nil, nil).SetDelegatingTokens([]string{dcxRelayTok})
	authOff := New(nil).SetDelegatingTokens([]string{dcxOffTok}).SetUnauthenticatedWrites(false)
	authOffWrites := New(nil).SetDelegatingTokens([]string{dcxOffTok}).SetUnauthenticatedWrites(true)

	t.Run("no header auth on clears session delegation", func(t *testing.T) {
		ctx := WithPrincipal(WithWritable(WithOnBehalfOf(context.Background(), "alice"), false), "token:x")
		got, err := authOn.DelegatedContext(ctx, dcxHeader(nil, dcxRelayTok))
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if OnBehalfOf(got) != "" {
			t.Fatalf("OnBehalfOf = %q, want empty", OnBehalfOf(got))
		}
		if CanWrite(got) {
			t.Fatal("session writable flag not preserved")
		}
		if Principal(got) != "token:x" {
			t.Fatalf("Principal = %q, want %q", Principal(got), "token:x")
		}
	})

	t.Run("no header auth off clears session delegation and writable", func(t *testing.T) {
		ctx := WithPrincipal(WithWritable(WithOnBehalfOf(context.Background(), "alice"), true), "unauthenticated")
		got, err := authOff.DelegatedContext(ctx, dcxHeader(nil, dcxOffTok))
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if OnBehalfOf(got) != "" {
			t.Fatalf("OnBehalfOf = %q, want empty", OnBehalfOf(got))
		}
		if CanWrite(got) {
			t.Fatal("CanWrite = true, want false")
		}
		if Principal(got) != "unauthenticated" {
			t.Fatalf("Principal = %q, want %q", Principal(got), "unauthenticated")
		}
	})

	t.Run("no header auth off unauthenticated writes allowed", func(t *testing.T) {
		ctx := WithPrincipal(WithWritable(WithOnBehalfOf(context.Background(), "alice"), false), "unauthenticated")
		got, err := authOffWrites.DelegatedContext(ctx, dcxHeader(nil, dcxOffTok))
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if OnBehalfOf(got) != "" {
			t.Fatalf("OnBehalfOf = %q, want empty", OnBehalfOf(got))
		}
		if !CanWrite(got) {
			t.Fatal("CanWrite = false, want true")
		}
		if Principal(got) != "unauthenticated" {
			t.Fatalf("Principal = %q, want %q", Principal(got), "unauthenticated")
		}
	})

	t.Run("delegating bearer sets on behalf of and preserves ctx", func(t *testing.T) {
		ctx := WithPrincipal(WithWritable(context.Background(), false), "token:x")
		got, err := authOn.DelegatedContext(ctx, dcxHeader([]string{"alice"}, dcxRelayTok))
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if OnBehalfOf(got) != "alice" {
			t.Fatalf("OnBehalfOf = %q, want %q", OnBehalfOf(got), "alice")
		}
		if CanWrite(got) {
			t.Fatal("writable flag not preserved")
		}
		if Principal(got) != "token:x" {
			t.Fatalf("Principal = %q, want %q", Principal(got), "token:x")
		}
	})

	t.Run("non delegating bearer with header errors", func(t *testing.T) {
		got, err := authOn.DelegatedContext(context.Background(), dcxHeader([]string{"alice"}, dcxPlainTok))
		if err == nil {
			t.Fatal("expected error")
		}
		if OnBehalfOf(got) != "" {
			t.Fatalf("OnBehalfOf = %q, want empty", OnBehalfOf(got))
		}
	})

	t.Run("header without bearer errors", func(t *testing.T) {
		if _, err := authOn.DelegatedContext(context.Background(), dcxHeader([]string{"alice"}, "")); err == nil {
			t.Fatal("expected error")
		}
	})

	t.Run("auth off unauthenticated writes despite SetUnauthenticatedWrites false", func(t *testing.T) {
		got, err := authOff.DelegatedContext(context.Background(), dcxHeader([]string{"alice"}, dcxOffTok))
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if OnBehalfOf(got) != "alice" {
			t.Fatalf("OnBehalfOf = %q, want %q", OnBehalfOf(got), "alice")
		}
		if !CanWrite(got) {
			t.Fatal("CanWrite = false, want true")
		}
		if Principal(got) != "unauthenticated" {
			t.Fatalf("Principal = %q, want %q", Principal(got), "unauthenticated")
		}
	})

	t.Run("auth off non delegating bearer errors and leaves ctx non writable", func(t *testing.T) {
		ctx := WithWritable(context.Background(), false)
		if _, err := authOff.DelegatedContext(ctx, dcxHeader([]string{"alice"}, dcxPlainTok)); err == nil {
			t.Fatal("expected error")
		}
		if CanWrite(ctx) {
			t.Fatal("input ctx writable flag mutated")
		}
	})

	badVals := []struct {
		name string
		vals []string
	}{
		{"two header values", []string{"alice", "bob"}},
		{"comma separated", []string{"a,b"}},
		{"empty value", []string{""}},
	}
	for _, tc := range badVals {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := authOn.DelegatedContext(context.Background(), dcxHeader(tc.vals, dcxRelayTok)); err == nil {
				t.Fatal("expected error")
			}
		})
	}

	t.Run("delegating token not a read credential errors", func(t *testing.T) {
		ghost := NewWithRoles([]string{dcxPlainTok}, nil, nil, nil).SetDelegatingTokens([]string{dcxGhostTok})
		if _, err := ghost.DelegatedContext(context.Background(), dcxHeader([]string{"alice"}, dcxGhostTok)); err == nil {
			t.Fatal("expected error")
		}
	})
}
