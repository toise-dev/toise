package graphql

import (
	"context"
	"testing"

	gql "github.com/99designs/gqlgen/graphql"
)

// TestTracingWithoutOperationContext pins the error path: gqlgen calls the
// response interceptor for a request that failed before an operation context
// existed, and the span code must not panic there.
func TestTracingWithoutOperationContext(t *testing.T) {
	called := false
	resp := tracing{}.InterceptResponse(context.Background(), func(context.Context) *gql.Response {
		called = true
		return &gql.Response{}
	})
	if !called || resp == nil {
		t.Fatalf("next not called through (called=%v, resp=%v)", called, resp)
	}
}
