package netdiff

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/toise-dev/toise/internal/model"
)

const (
	MinCountStep    = time.Minute
	MaxCountBuckets = 1000
	MaxCountScopes  = 50
)

type CountParams struct {
	From, To     time.Time // window [From, To): an event at To is excluded, one at From is included
	Step         time.Duration
	Scope        string // exact match on the event's Scope; empty = no filter
	EntityType   string // public type name, matched via model.StoredType; empty = no filter; entity events only
	RelationType string // exact match on Relation.Type; empty = no filter; relation events only
	GroupByScope bool
}

func ParseStep(s string) (time.Duration, error) {
	d, err := time.ParseDuration(s)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("invalid step %q: use a Go duration like 5m, 30m or 1h", s)
	}
	return d, nil
}

func (p CountParams) Buckets() int {
	if p.Step <= 0 {
		return 0
	}
	d := p.To.Sub(p.From)
	if d <= 0 {
		return 0
	}
	return int((d + p.Step - 1) / p.Step)
}

func (p CountParams) Validate() error {
	if !p.To.After(p.From) {
		return errors.New("to must be after from")
	}
	if p.Step < MinCountStep {
		return fmt.Errorf("step must be at least 1m (got %s)", p.Step)
	}
	n := p.Buckets()
	if n < 1 || n > MaxCountBuckets {
		return fmt.Errorf("the window needs between 1 and %d buckets of the given step (got %d): widen the step or narrow the window", MaxCountBuckets, n)
	}
	unix := time.Unix(0, 0)
	if p.From.Before(unix) || p.To.Before(unix) {
		return errors.New("from/to before 1970-01-01 not supported")
	}
	return nil
}

type CountTotals struct {
	EntitiesCreated, EntitiesDeleted, EntitiesChanged, EntitiesRecreated int
	RelationsAdded, RelationsRemoved, RelationsChanged                   int
}

func (t CountTotals) Events() int {
	return t.EntitiesCreated + t.EntitiesDeleted + t.EntitiesChanged +
		t.RelationsAdded + t.RelationsRemoved + t.RelationsChanged
}

func (t *CountTotals) add(d CountTotals) {
	t.EntitiesCreated += d.EntitiesCreated
	t.EntitiesDeleted += d.EntitiesDeleted
	t.EntitiesChanged += d.EntitiesChanged
	t.EntitiesRecreated += d.EntitiesRecreated
	t.RelationsAdded += d.RelationsAdded
	t.RelationsRemoved += d.RelationsRemoved
	t.RelationsChanged += d.RelationsChanged
}

type CountBucket struct {
	Start, End time.Time
	CountTotals
}

type DeleteSourceCount struct {
	Source string
	Count  int
}

type ScopeCount struct {
	Scope string
	CountTotals
}

type CountResult struct {
	Buckets         []CountBucket
	Totals          CountTotals
	DeleteSources   []DeleteSourceCount
	Scopes          []ScopeCount
	ScopesTruncated bool
}

func Count(ctx context.Context, r Reader, p CountParams) (CountResult, error) {
	if err := p.Validate(); err != nil {
		return CountResult{}, err
	}
	n := p.Buckets()
	res := CountResult{
		Buckets:       make([]CountBucket, n),
		DeleteSources: []DeleteSourceCount{{Source: "producer"}, {Source: "liveness_expiry"}, {Source: "cascade"}, {Source: "other"}},
	}
	for i := range res.Buckets {
		start := p.From.Add(time.Duration(i) * p.Step)
		end := start.Add(p.Step)
		if end.After(p.To) {
			end = p.To
		}
		res.Buckets[i].Start = start
		res.Buckets[i].End = end
	}

	deleted := make(map[string]struct{})
	var scopeTotals map[string]*CountTotals
	if p.GroupByScope {
		scopeTotals = make(map[string]*CountTotals)
	}
	var total CountTotals

	err := Walk(ctx, r, p.From, p.To, func(ev model.Event) error {
		et, _ := ev.Times()
		idx := int(et.Sub(p.From) / p.Step)
		if idx < 0 || idx >= n {
			return nil
		}
		var scope string
		switch {
		case ev.Entity != nil:
			scope = ev.Entity.Scope
		case ev.Relation != nil:
			scope = ev.Relation.Scope
		}
		if p.Scope != "" && scope != p.Scope {
			return nil
		}
		if ev.Entity != nil && p.EntityType != "" && ev.Entity.Entity.Type != model.StoredType(p.EntityType) {
			return nil
		}
		if ev.Relation != nil && p.RelationType != "" && ev.Relation.Relation.Type != p.RelationType {
			return nil
		}

		var d CountTotals
		switch {
		case ev.Entity != nil:
			switch ev.Entity.ChangeType {
			case model.EntityCreated:
				d.EntitiesCreated = 1
				fp := entityFingerprint(ev.Entity.Entity)
				if _, seen := deleted[fp]; seen {
					d.EntitiesRecreated = 1
					// Clear the mark so a later create without a fresh delete is not recounted.
					delete(deleted, fp)
				}
			case model.EntityDeleted:
				d.EntitiesDeleted = 1
				deleted[entityFingerprint(ev.Entity.Entity)] = struct{}{}
				res.DeleteSources[deleteSourceIndex(ev.Entity.DeleteSource)].Count++
			case model.EntityAttributeUpdated, model.EntityStateChanged:
				d.EntitiesChanged = 1
			default:
				return nil
			}
		case ev.Relation != nil:
			switch ev.Relation.ChangeType {
			case model.RelationAdded:
				d.RelationsAdded = 1
			case model.RelationRemoved:
				d.RelationsRemoved = 1
			case model.RelationAttributeChanged:
				d.RelationsChanged = 1
			default:
				return nil
			}
		default:
			return nil
		}

		res.Buckets[idx].add(d)
		total.add(d)
		if scopeTotals != nil {
			st := scopeTotals[scope]
			if st == nil {
				st = &CountTotals{}
				scopeTotals[scope] = st
			}
			st.add(d)
		}
		return nil
	})
	if err != nil {
		return CountResult{}, err
	}
	res.Totals = total

	if p.GroupByScope {
		list := make([]ScopeCount, 0, len(scopeTotals))
		for s, t := range scopeTotals {
			list = append(list, ScopeCount{Scope: s, CountTotals: *t})
		}
		sort.Slice(list, func(i, j int) bool {
			ei, ej := list[i].Events(), list[j].Events()
			if ei != ej {
				return ei > ej
			}
			return list[i].Scope < list[j].Scope
		})
		if len(list) > MaxCountScopes {
			res.ScopesTruncated = true
			list = list[:MaxCountScopes]
		}
		res.Scopes = list
	}
	return res, nil
}

func entityFingerprint(e model.Entity) string {
	if len(e.Identity) > 0 {
		return e.IdentityHash()
	}
	// The prefix keeps raw-ID fingerprints from colliding with identity hashes.
	return "id:" + string(e.ID)
}

func deleteSourceIndex(s model.DeleteSource) int {
	switch s {
	case model.DeleteSourceProducer:
		return 0
	case model.DeleteSourceLivenessExpiry:
		return 1
	case model.DeleteSourceCascade:
		return 2
	}
	return 3
}
