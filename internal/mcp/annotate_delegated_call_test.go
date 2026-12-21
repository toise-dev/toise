package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/toise-dev/toise/internal/annotations"
	"github.com/toise-dev/toise/internal/audit"
	"github.com/toise-dev/toise/internal/auth"
)

// authRT authenticates every request but attaches the delegation header only
// to the requests it is configured for, so delegation can be present on
// initialize, on tools/call, or both, independently.
type authRT struct {
	token      string
	person     string // empty: never send Toise-On-Behalf-Of on tools/call
	initPerson string // empty: never send Toise-On-Behalf-Of on initialize
}

func (rt *authRT) RoundTrip(req *http.Request) (*http.Response, error) {
	var body []byte
	if req.Body != nil {
		var err error
		body, err = io.ReadAll(req.Body)
		req.Body.Close()
		if err != nil {
			return nil, err
		}
	}
	clone := req.Clone(req.Context())
	if body != nil {
		clone.Body = io.NopCloser(bytes.NewReader(body))
	}
	clone.Header.Set("Authorization", "Bearer "+rt.token)
	var env struct {
		Method string `json:"method"`
	}
	if json.Unmarshal(body, &env) == nil {
		switch {
		case rt.person != "" && env.Method == "tools/call":
			clone.Header.Set("Toise-On-Behalf-Of", rt.person)
		case rt.initPerson != "" && env.Method == "initialize":
			clone.Header.Set("Toise-On-Behalf-Of", rt.initPerson)
		}
	}
	return http.DefaultTransport.RoundTrip(clone)
}

func runDelegatedCall(t *testing.T, a *auth.Authenticator, token, person, initPerson string) (*mcpsdk.CallToolResult, string, error) {
	t.Helper()

	s := newTestServer()
	store, err := annotations.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open annotations store: %v", err)
	}
	t.Cleanup(func() { store.Close() })
	s.SetAnnotations(store)

	var buf bytes.Buffer
	s.audit = audit.New(&buf, nil)
	s.SetDelegation(a.DelegatedContext)

	srv := httptest.NewServer(a.HTTPMiddleware(nil)(s.HTTPHandler()))
	t.Cleanup(srv.Close)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)

	client := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "delegated-call-test", Version: "0"}, nil)
	sess, err := client.Connect(ctx, &mcpsdk.StreamableClientTransport{
		Endpoint: srv.URL,
		HTTPClient: &http.Client{Transport: &authRT{
			token:      token,
			person:     person,
			initPerson: initPerson,
		}},
	}, nil)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { _ = sess.Close() })

	res, err := sess.CallTool(ctx, &mcpsdk.CallToolParams{
		Name: "annotate_entity",
		Arguments: map[string]any{
			"entity_id":   "01HOST_WEB",
			"annotations": map[string]any{"owner": "team-sre"},
		},
	})
	return res, buf.String(), err
}

func annotationAuthor(t *testing.T, res *mcpsdk.CallToolResult) string {
	t.Helper()
	raw, err := json.Marshal(res.StructuredContent)
	if err != nil {
		t.Fatalf("marshal structured content: %v", err)
	}
	var out AnnotateEntityOutput
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decode AnnotateEntityOutput: %v", err)
	}
	return out.Annotation.Author
}

func resultText(res *mcpsdk.CallToolResult) string {
	var b strings.Builder
	for _, c := range res.Content {
		switch c := c.(type) {
		case *mcpsdk.TextContent:
			b.WriteString(c.Text)
		}
	}
	return b.String()
}

func TestAnnotateEntityDelegatedAuthOn(t *testing.T) {
	a := delegatingAuth()
	res, auditOut, err := runDelegatedCall(t, a, "relay-full", "alice", "")
	if err != nil {
		t.Fatalf("call tool: %v", err)
	}
	if res.IsError {
		t.Fatalf("tool error: %s", resultText(res))
	}
	if got := annotationAuthor(t, res); got != "alice" {
		t.Fatalf("annotation author = %q, want %q", got, "alice")
	}
	if !strings.Contains(auditOut, `"on_behalf_of":"alice"`) {
		t.Fatalf("audit missing on_behalf_of alice: %s", auditOut)
	}
	wantActor := `"actor":"` + tokenAuthor("relay-full") + `"`
	if !strings.Contains(auditOut, wantActor) {
		t.Fatalf("audit missing actor %s: %s", wantActor, auditOut)
	}
}

func TestAnnotateEntityDelegatedAuthOff(t *testing.T) {
	newAuth := func() *auth.Authenticator {
		return auth.New(nil).SetDelegatingTokens([]string{"relay-off"}).SetUnauthenticatedWrites(false)
	}

	t.Run("delegating token with person header", func(t *testing.T) {
		res, auditOut, err := runDelegatedCall(t, newAuth(), "relay-off", "alice", "")
		if err != nil {
			t.Fatalf("call tool: %v", err)
		}
		if res.IsError {
			t.Fatalf("tool error: %s", resultText(res))
		}
		if got := annotationAuthor(t, res); got != "alice" {
			t.Fatalf("annotation author = %q, want %q", got, "alice")
		}
		if !strings.Contains(auditOut, `"actor":"unauthenticated"`) {
			t.Fatalf("audit missing unauthenticated actor: %s", auditOut)
		}
		if !strings.Contains(auditOut, `"on_behalf_of":"alice"`) {
			t.Fatalf("audit missing on_behalf_of alice: %s", auditOut)
		}
	})

	t.Run("no person header", func(t *testing.T) {
		res, auditOut, err := runDelegatedCall(t, newAuth(), "relay-off", "", "")
		if err != nil {
			t.Fatalf("call tool: %v", err)
		}
		if res == nil || !res.IsError {
			t.Fatalf("expected tool refusal, got res=%+v", res)
		}
		if text := resultText(res); !strings.Contains(text, "may not annotate") {
			t.Fatalf("error text = %q, want it to contain %q", text, "may not annotate")
		}
		if auditOut != "" {
			t.Fatalf("expected no audit output, got %q", auditOut)
		}
	})
}

func TestAnnotateEntityDelegatedNonDelegatingToken(t *testing.T) {
	a := delegatingAuth()
	res, auditOut, err := runDelegatedCall(t, a, "plain-full", "alice", "")
	if err == nil && (res == nil || !res.IsError) {
		t.Fatalf("expected refusal, got err=%v res=%+v", err, res)
	}
	if auditOut != "" {
		t.Fatalf("expected no audit output, got %q", auditOut)
	}
}

func TestAnnotateEntityDoesNotInheritSessionDelegation(t *testing.T) {
	t.Run("auth on", func(t *testing.T) {
		a := delegatingAuth()
		res, auditOut, err := runDelegatedCall(t, a, "relay-full", "", "mallory")
		if err != nil {
			t.Fatalf("call tool: %v", err)
		}
		if res.IsError {
			t.Fatalf("tool error: %s", resultText(res))
		}
		wantAuthor := tokenAuthor("relay-full")
		if got := annotationAuthor(t, res); got != wantAuthor {
			t.Fatalf("annotation author = %q, want %q", got, wantAuthor)
		}
		if strings.Contains(auditOut, `"on_behalf_of":"`) && !strings.Contains(auditOut, `"on_behalf_of":""`) {
			t.Fatalf("audit unexpectedly records on_behalf_of: %s", auditOut)
		}
		wantActor := `"actor":"` + wantAuthor + `"`
		if !strings.Contains(auditOut, wantActor) {
			t.Fatalf("audit missing actor %s: %s", wantActor, auditOut)
		}
	})

	t.Run("auth off", func(t *testing.T) {
		a := auth.New(nil).SetDelegatingTokens([]string{"relay-off"}).SetUnauthenticatedWrites(false)
		res, auditOut, err := runDelegatedCall(t, a, "relay-off", "", "mallory")
		if err != nil {
			t.Fatalf("call tool: %v", err)
		}
		if res == nil || !res.IsError {
			t.Fatalf("expected tool refusal, got res=%+v", res)
		}
		if text := resultText(res); !strings.Contains(text, "may not annotate") {
			t.Fatalf("error text = %q, want it to contain %q", text, "may not annotate")
		}
		if auditOut != "" {
			t.Fatalf("expected no audit output, got %q", auditOut)
		}
	})
}
