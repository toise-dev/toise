package auth

import (
	"context"
	"net/http"
	"testing"
)

const oboOffRelayTok = "obo-off-relay-token"

func TestOnBehalfOfAcceptedWhenAuthOff(t *testing.T) {
	a := New(nil).SetDelegatingTokens([]string{oboOffRelayTok})
	var seen context.Context
	var called bool
	rec := oboServe(a, oboHandler(&seen, &called), oboOffRelayTok, []string{"alice"})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 for a delegating bearer with the header", rec.Code)
	}
	if !called {
		t.Fatal("the handler was not reached")
	}
	if got := OnBehalfOf(seen); got != "alice" {
		t.Errorf("OnBehalfOf = %q, want %q", got, "alice")
	}
	if got := Principal(seen); got != "unauthenticated" {
		t.Errorf("Principal = %q, want %q; a delegating token must not authenticate", got, "unauthenticated")
	}
}

// A delegated call carries an explicit act of attribution, so it is writable
// regardless of the unauthenticated-writes opt-in.
func TestDelegatedCallWritableWhenAuthOff(t *testing.T) {
	for _, allow := range []bool{false, true} {
		a := New(nil).
			SetDelegatingTokens([]string{oboOffRelayTok}).
			SetUnauthenticatedWrites(allow)
		var seen context.Context
		var called bool
		rec := oboServe(a, oboHandler(&seen, &called), oboOffRelayTok, []string{"alice"})
		if rec.Code != http.StatusOK {
			t.Fatalf("unauthenticated writes %v: status = %d, want 200", allow, rec.Code)
		}
		if !CanWrite(seen) {
			t.Errorf("unauthenticated writes %v: a delegated call must be writable", allow)
		}
	}
}

func TestUndelegatedWritesFollowOptInWhenAuthOff(t *testing.T) {
	cases := []struct {
		name   string
		token  string
		values []string
	}{
		{"delegating bearer without header", oboOffRelayTok, nil},
		{"no bearer no header", "", nil},
	}
	for _, tc := range cases {
		for _, allow := range []bool{false, true} {
			a := New(nil).
				SetDelegatingTokens([]string{oboOffRelayTok}).
				SetUnauthenticatedWrites(allow)
			var seen context.Context
			var called bool
			rec := oboServe(a, oboHandler(&seen, &called), tc.token, tc.values)
			if rec.Code != http.StatusOK {
				t.Fatalf("%s (writes %v): status = %d, want 200", tc.name, allow, rec.Code)
			}
			if got := CanWrite(seen); got != allow {
				t.Errorf("%s (writes %v): CanWrite = %v", tc.name, allow, got)
			}
		}
	}
}

func TestHeaderRefusedWithoutDelegatingBearerWhenAuthOff(t *testing.T) {
	cases := []struct {
		name  string
		token string
	}{
		{"no bearer", ""},
		{"non-delegating bearer", "obo-off-plain-token"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a := New(nil).SetDelegatingTokens([]string{oboOffRelayTok})
			var called bool
			rec := oboServe(a, oboHandler(nil, &called), tc.token, []string{"alice"})
			if rec.Code != http.StatusForbidden {
				t.Fatalf("status = %d, want 403 for the header without a delegating bearer", rec.Code)
			}
			if called {
				t.Error("the handler ran despite the refused header")
			}
		})
	}
}

func TestInvalidOnBehalfOfRefusedWhenAuthOff(t *testing.T) {
	for _, v := range []string{"  alice", "a,b", ""} {
		a := New(nil).SetDelegatingTokens([]string{oboOffRelayTok})
		var called bool
		rec := oboServe(a, oboHandler(nil, &called), oboOffRelayTok, []string{v})
		if rec.Code != http.StatusBadRequest {
			t.Errorf("value %q: status = %d, want 400", v, rec.Code)
		}
		if called {
			t.Errorf("value %q: the handler ran", v)
		}
	}
}

func TestMultipleOnBehalfOfValuesRefusedWhenAuthOff(t *testing.T) {
	a := New(nil).SetDelegatingTokens([]string{oboOffRelayTok})
	var called bool
	rec := oboServe(a, oboHandler(nil, &called), oboOffRelayTok, []string{"alice", "bob"})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 for multiple header values", rec.Code)
	}
	if called {
		t.Error("the handler ran despite multiple header values")
	}
}

func TestDelegatingBearerWithoutHeaderWhenAuthOff(t *testing.T) {
	a := New(nil).SetDelegatingTokens([]string{oboOffRelayTok})
	var seen context.Context
	var called bool
	rec := oboServe(a, oboHandler(&seen, &called), oboOffRelayTok, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 for a bare delegating bearer", rec.Code)
	}
	if got := OnBehalfOf(seen); got != "" {
		t.Errorf("OnBehalfOf = %q, want empty without the header", got)
	}
	if got := Principal(seen); got != "unauthenticated" {
		t.Errorf("Principal = %q, want %q", got, "unauthenticated")
	}
}

func TestDelegatingTokensAloneKeepAuthOff(t *testing.T) {
	a := New(nil).SetDelegatingTokens([]string{oboOffRelayTok})
	if a.Enabled() {
		t.Error("Enabled() = true; delegating tokens must not turn auth on")
	}
	if !a.AllowedForTenantGRPC(context.Background(), "t") {
		t.Error("AllowedForTenantGRPC = false without any bearer; auth off must allow the ingest")
	}
	if err := a.checkContext(context.Background()); err != nil {
		t.Errorf("checkContext = %v, want nil without any bearer", err)
	}
}
