package resolvers

import (
	"context"
	"sync"
	"time"

	"github.com/99designs/gqlgen/graphql"

	"github.com/toise-dev/toise/internal/model"
	"github.com/toise-dev/toise/internal/projection"
)

type pastGraphs struct {
	mu sync.Mutex
	m  map[string]*projection.Graph
}

type pastGraphsContextKey struct{}

func WithPastGraphs(ctx context.Context) context.Context {
	return context.WithValue(ctx, pastGraphsContextKey{}, &pastGraphs{
		m: make(map[string]*projection.Graph),
	})
}

func pastGraphCache(ctx context.Context) *pastGraphs {
	cache, _ := ctx.Value(pastGraphsContextKey{}).(*pastGraphs)
	return cache
}

func pastGraphCacheKey(t time.Time) string {
	return t.UTC().Format(time.RFC3339Nano)
}

type pastAsserter interface {
	PastAssertingProducers(model.EntityID, time.Time) (projection.PastAssertion, bool)
	PastRelationAssertingProducers(model.RelationID, time.Time) (projection.PastAssertion, bool)
}

const pastProvenanceWithheld = "this answer reads a PAST instant and this graph cannot name who asserted the entity then; assertedBy and collectedBy are withheld, an empty list here does not mean nobody asserted it"

func (r *Resolver) pastAssertions(ctx context.Context) (asOf *string, g Graph, past bool, err error) {
	for field := graphql.GetFieldContext(ctx); field != nil; field = field.Parent {
		asOf, ok := field.Args["asOf"].(*string)
		if !ok || asOf == nil || *asOf == "" {
			continue
		}
		g, err = r.graphAt(ctx, asOf)
		return asOf, g, true, err
	}
	return nil, r.Graph, false, nil
}

func pastEntityAssertion(g Graph, asOf *string, id model.EntityID) (projection.PastAssertion, bool, error) {
	t, err := parseOptTime(asOf, "asOf")
	if err != nil {
		return projection.PastAssertion{}, false, err
	}
	asserter, ok := g.(pastAsserter)
	if !ok {
		return projection.PastAssertion{}, false, nil
	}
	assertion, tracked := asserter.PastAssertingProducers(id, t)
	return assertion, tracked, nil
}

func pastRelationAssertion(g Graph, asOf *string, id model.RelationID) (projection.PastAssertion, bool, error) {
	t, err := parseOptTime(asOf, "asOf")
	if err != nil {
		return projection.PastAssertion{}, false, err
	}
	asserter, ok := g.(pastAsserter)
	if !ok {
		return projection.PastAssertion{}, false, nil
	}
	assertion, tracked := asserter.PastRelationAssertingProducers(id, t)
	return assertion, tracked, nil
}

func pastList(values []string) []string {
	if values == nil {
		return []string{}
	}
	return values
}
