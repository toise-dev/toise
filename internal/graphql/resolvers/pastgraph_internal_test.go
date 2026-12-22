package resolvers

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/toise-dev/toise/internal/projection"
)

func TestPastGraphCacheBound(t *testing.T) {
	ctx := WithPastGraphs(context.Background())
	cache := pastGraphCache(ctx)

	cachedAt := time.Date(2025, time.January, 2, 3, 4, 5, 0, time.UTC)
	cachedKey := pastGraphCacheKey(cachedAt)
	cachedGraph := projection.New()

	for i := 0; i < maxPastGraphsPerOperation; i++ {
		key := fmt.Sprintf("dummy-%d", i)
		if i == 0 {
			key = cachedKey
		}
		cache.m[key] = cachedGraph
	}

	missing := cachedAt.Add(time.Hour).Format(time.RFC3339)
	if _, err := (&Resolver{}).graphAt(ctx, &missing); err == nil || !strings.Contains(err.Error(), "distinct asOf instants") {
		t.Fatalf("graphAt with a full cache: got %v, want the bound error", err)
	}

	cached := cachedAt.Format(time.RFC3339)
	if _, err := (&Resolver{}).graphAt(ctx, &cached); err != nil {
		t.Fatalf("graphAt returned an error for an instant already in cache: %v", err)
	}
}
