package resolvers

import (
	"reflect"
	"testing"

	"github.com/toise-dev/toise/internal/graphql/generated"
	"github.com/toise-dev/toise/internal/model"
)

func TestRecentChangesByChangeType(t *testing.T) {
	entries, events := buildMixedEvents()
	sum := func(c *generated.ChangeConnection) int {
		n := 0
		for _, x := range c.ByChangeType {
			n += x.Count
		}
		return n
	}
	call := func(scope *string, first int, after *string) (*generated.ChangeConnection, *fakeEventReader) {
		f := &fakeEventReader{entries: entries, events: events}
		c, err := newTestResolver(f).RecentChanges(testCtx, nil, &testFrom, &testTo, scope, nil, nil, false, &first, after)
		if err != nil {
			t.Fatalf("RecentChanges: %v", err)
		}
		return c, f
	}

	one, f1 := call(nil, 1, nil)
	want := []generated.ChangeTypeCount{
		{ChangeType: changeTypeGQL[model.EntityAttributeUpdated], Count: 60},
		{ChangeType: changeTypeGQL[model.EntityCreated], Count: 60},
		{ChangeType: changeTypeGQL[model.RelationAttributeChanged], Count: 60},
	}
	if !reflect.DeepEqual(one.ByChangeType, want) {
		t.Fatalf("byChangeType = %v, want %v", one.ByChangeType, want)
	}
	if sum(one) != one.TotalCount {
		t.Fatalf("sum %d != totalCount %d", sum(one), one.TotalCount)
	}
	// Untagged entries are resolved anyway; counting must add no resolution.
	if f1.resolves > 121 {
		t.Fatalf("resolves = %d, want <= 121", f1.resolves)
	}

	full, _ := call(nil, 200, nil)
	if !reflect.DeepEqual(full.ByChangeType, want) {
		t.Fatalf("first=200 byChangeType = %v, want %v", full.ByChangeType, want)
	}
	next, _ := call(nil, 1, one.PageInfo.EndCursor)
	if !reflect.DeepEqual(next.ByChangeType, want) {
		t.Fatalf("second page byChangeType = %v, want %v", next.ByChangeType, want)
	}

	a := "a"
	scoped, _ := call(&a, 200, nil)
	if sum(scoped) != scoped.TotalCount || scoped.TotalCount >= one.TotalCount {
		t.Fatalf("scope a: sum %d, totalCount %d (unscoped %d)", sum(scoped), scoped.TotalCount, one.TotalCount)
	}

	empty := sortChangeTypeCounts(nil)
	if empty == nil || len(empty) != 0 {
		t.Fatalf("no match must give an empty, non-nil list, got %#v", empty)
	}
}
