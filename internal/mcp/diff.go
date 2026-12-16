package mcp

import (
	"context"
	"fmt"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/toise-dev/toise/internal/model"
	"github.com/toise-dev/toise/internal/netdiff"
)

// --- graph_diff ---

// GraphDiffInput selects the two instants to diff between. Give either a
// window (shorthand for "the last X") or an explicit from (with an optional
// to, defaulting to now).
type GraphDiffInput struct {
	Window string `json:"window,omitempty" jsonschema:"a positive Go duration looking back from now, e.g. 1h or 24h (shorthand for from=now-window)"`
	From   string `json:"from,omitempty" jsonschema:"RFC 3339 start instant (use either window or from, not both)"`
	To     string `json:"to,omitempty" jsonschema:"RFC 3339 end instant (default now; only valid with from)"`
	Limit  int    `json:"limit,omitempty" jsonschema:"maximum items per bucket (default 50, max 200); totals always cover everything"`
	Around string `json:"around,omitempty" jsonschema:"restrict the diff to the neighborhood of this entity, given as identity_fingerprint (preferred), identity written inline as type:key=value, or id. The neighborhood is taken in the live graph now (relations of any type, both directions, up to depth hops), plus the other ends of relations that changed in the window; an entity that was not linked within depth at any point the live graph or the window shows is not included. Totals, limits and truncated then describe the neighborhood only. Fails if the entity is not in the live graph"`
	Depth  int    `json:"depth,omitempty" jsonschema:"hops of neighborhood when around is set: 1 to 4, default 2; an error without around"`
}

// EntityDiff is a changed entity with what changed.
type EntityDiff struct {
	Entity
	ChangedKeys   []string      `json:"changed_keys" jsonschema:"union of the attribute keys that changed in the window"`
	StateChanged  bool          `json:"state_changed" jsonschema:"true if a state-flagged attribute changed"`
	ChangedValues []ValueChange `json:"changed_values,omitempty" jsonschema:"for each changed key, the value before the window's first change to this entity and the value at the end of the window; a key that changed and changed back appears with before equal to after"`
}

// DiffTotals counts every bucket before the per-bucket limit.
type DiffTotals struct {
	EntitiesCreated    int `json:"entities_created"`
	EntitiesDeleted    int `json:"entities_deleted"`
	EntitiesChanged    int `json:"entities_changed"`
	EntitiesTransient  int `json:"entities_transient"`
	RelationsAdded     int `json:"relations_added"`
	RelationsRemoved   int `json:"relations_removed"`
	RelationsChanged   int `json:"relations_changed"`
	RelationsTransient int `json:"relations_transient"`
}

// GraphDiffAround echoes a neighborhood restriction when around was given.
type GraphDiffAround struct {
	Entity           Entity `json:"entity" jsonschema:"the entity the diff was restricted to"`
	Depth            int    `json:"depth" jsonschema:"neighborhood depth in hops that was used"`
	NeighborhoodSize int    `json:"neighborhood_size" jsonschema:"how many entities the neighborhood holds, including the other ends of relations that changed in the window"`
}

// GraphDiffOutput is the folded net difference between the two instants.
type GraphDiffOutput struct {
	Graph   GraphMeta `json:"graph" jsonschema:"what the answering graph holds and how fresh it is; read this before treating absence as fact"`
	From    string    `json:"from"`
	To      string    `json:"to"`
	Summary string    `json:"summary" jsonschema:"a one-line natural-language summary of the net difference"`
	// Covered is set when retention cut the window short: a diff whose from
	// instant lies before the prune horizon compares against a baseline rather
	// than against reality at that instant, and a reader must not take the
	// result as the change over the period they asked for.
	Covered string           `json:"covered,omitempty" jsonschema:"set when retention cut the asked-for window: which period this answer can actually speak for. A small diff here is NOT evidence that little changed"`
	Around  *GraphDiffAround `json:"around,omitempty" jsonschema:"set when the diff was restricted with around: the resolved entity, the depth used and how many entities the neighborhood holds"`

	EntitiesCreated   []Entity        `json:"entities_created,omitempty" jsonschema:"entities present at to but not at from"`
	EntitiesDeleted   []DeletedEntity `json:"entities_deleted,omitempty" jsonschema:"entities present at from but not at to"`
	EntitiesChanged   []EntityDiff    `json:"entities_changed,omitempty" jsonschema:"entities present at both instants whose attributes changed"`
	EntitiesTransient []DeletedEntity `json:"entities_transient,omitempty" jsonschema:"entities that appeared AND disappeared within the window (flapping)"`

	RelationsAdded     []Relation `json:"relations_added,omitempty"`
	RelationsRemoved   []Relation `json:"relations_removed,omitempty"`
	RelationsChanged   []Relation `json:"relations_changed,omitempty"`
	RelationsTransient []Relation `json:"relations_transient,omitempty" jsonschema:"relations that appeared AND disappeared within the window (flapping)"`

	Totals    DiffTotals `json:"totals"`
	Truncated bool       `json:"truncated" jsonschema:"true if any bucket was cut to the limit; totals still cover everything"`
}

// DeletedEntity is an entity render for a disappearance surface: the entity plus
// the producer's open-enum motive (entity.delete.reason), when one was given.
type DeletedEntity struct {
	Entity
	// DeleteReason is the last delete motive seen for this entity in the window;
	// empty when the producer gave none or the entity expired by liveness.
	DeleteReason string `json:"delete_reason,omitempty" jsonschema:"why the entity disappeared, e.g. terminated/expired/evicted; open enum, may be empty"`
	// DeleteSource attributes the author of the disappearance: producer,
	// liveness_expiry, or cascade; empty when the event predates provenance.
	DeleteSource string `json:"delete_source,omitempty" jsonschema:"who authored the disappearance: producer, liveness_expiry (missed heartbeat) or cascade; empty on older events"`
}

func (s *Server) graphDiff(ctx context.Context, _ *mcpsdk.CallToolRequest, in GraphDiffInput) (*mcpsdk.CallToolResult, GraphDiffOutput, error) {
	// Validate the neighborhood inputs before anything else so bad input fails fast.
	depthEff, err := netdiff.AroundDepth(in.Around, in.Depth)
	if err != nil {
		return nil, GraphDiffOutput{}, err
	}
	var aroundEnt model.Entity
	var set map[model.EntityID]struct{}
	if in.Around != "" {
		ent, resolveErr := netdiff.ResolveAround(s.graph, in.Around)
		if resolveErr != nil {
			return nil, GraphDiffOutput{}, resolveErr
		}
		aroundEnt = ent
		nb, nbErr := netdiff.Neighborhood(s.graph, ent.ID, depthEff)
		if nbErr != nil {
			return nil, GraphDiffOutput{}, nbErr
		}
		set = nb
	}

	from, to, err := s.diffBounds(in)
	if err != nil {
		return nil, GraphDiffOutput{}, err
	}
	limit := clampLimit(in.Limit)
	ents, err := netdiff.Collect(ctx, s.store, from, to)
	if err != nil {
		return nil, GraphDiffOutput{}, err
	}
	if in.Around != "" {
		ext, extErr := netdiff.ExtendByWindow(set, ents)
		if extErr != nil {
			return nil, GraphDiffOutput{}, extErr
		}
		set = ext
	}
	res := netdiff.Fold(ents, netdiff.Filter{Entities: set}, limit)
	if fillErr := netdiff.FillValues(ctx, s.store, &res); fillErr != nil {
		return nil, GraphDiffOutput{}, fillErr
	}

	out := GraphDiffOutput{From: formatTime(from), To: formatTime(to)}
	if in.Around != "" {
		out.Around = &GraphDiffAround{
			Entity:           entityOut(aroundEnt, false),
			Depth:            depthEff,
			NeighborhoodSize: len(set),
		}
	}
	for _, ent := range res.EntitiesCreated {
		out.EntitiesCreated = append(out.EntitiesCreated, entityOut(ent, false))
	}
	for i := range res.EntitiesDeleted {
		d := &res.EntitiesDeleted[i]
		out.EntitiesDeleted = append(out.EntitiesDeleted, DeletedEntity{Entity: entityOut(d.Entity, true), DeleteReason: d.DeleteReason, DeleteSource: string(d.DeleteSource)})
	}
	for i := range res.EntitiesTransient {
		d := &res.EntitiesTransient[i]
		out.EntitiesTransient = append(out.EntitiesTransient, DeletedEntity{Entity: entityOut(d.Entity, true), DeleteReason: d.DeleteReason, DeleteSource: string(d.DeleteSource)})
	}
	for i := range res.EntitiesChanged {
		c := &res.EntitiesChanged[i]
		out.EntitiesChanged = append(out.EntitiesChanged, EntityDiff{
			Entity: entityOut(c.Entity, false), ChangedKeys: c.ChangedKeys, StateChanged: c.StateChanged,
			ChangedValues: valueChangesOut(c.Values),
		})
	}
	fp := windowFingerprintLookup(netdiff.Events(ents), graphFingerprintLookup(s.graph))
	for _, rel := range res.RelationsAdded {
		out.RelationsAdded = append(out.RelationsAdded, relationOut(rel, fp))
	}
	for _, rel := range res.RelationsRemoved {
		out.RelationsRemoved = append(out.RelationsRemoved, relationOut(rel, fp))
	}
	for _, rel := range res.RelationsChanged {
		out.RelationsChanged = append(out.RelationsChanged, relationOut(rel, fp))
	}
	for _, rel := range res.RelationsTransient {
		out.RelationsTransient = append(out.RelationsTransient, relationOut(rel, fp))
	}
	out.Totals = DiffTotals{
		EntitiesCreated:    res.Totals.EntitiesCreated,
		EntitiesDeleted:    res.Totals.EntitiesDeleted,
		EntitiesChanged:    res.Totals.EntitiesChanged,
		EntitiesTransient:  res.Totals.EntitiesTransient,
		RelationsAdded:     res.Totals.RelationsAdded,
		RelationsRemoved:   res.Totals.RelationsRemoved,
		RelationsChanged:   res.Totals.RelationsChanged,
		RelationsTransient: res.Totals.RelationsTransient,
	}
	out.Truncated = res.Truncated

	out.Summary = diffSummary(out)
	if w := s.horizonWarning(from, to); w != "" {
		out.Covered = w
	}
	out.Graph = s.graphMeta(s.graph, "")
	return nil, out, nil
}

// diffBounds resolves the window/from/to inputs into the two instants.
func (s *Server) diffBounds(in GraphDiffInput) (from, to time.Time, err error) {
	switch {
	case in.Window != "" && in.From != "":
		return time.Time{}, time.Time{}, fmt.Errorf("give either window or from, not both")
	case in.Window != "":
		d, derr := time.ParseDuration(in.Window)
		if derr != nil || d <= 0 {
			return time.Time{}, time.Time{}, fmt.Errorf("invalid window %q: use a positive Go duration like 1h or 24h", in.Window)
		}
		now := s.now()
		return now.Add(-d), now, nil
	case in.From != "":
		from, err = parseOptTime(in.From, "from")
		if err != nil {
			return time.Time{}, time.Time{}, err
		}
		to = s.now()
		if in.To != "" {
			to, err = parseOptTime(in.To, "to")
			if err != nil {
				return time.Time{}, time.Time{}, err
			}
		}
		if !to.After(from) {
			return time.Time{}, time.Time{}, fmt.Errorf("to (%s) must be after from (%s)", formatTime(to), formatTime(from))
		}
		return from, to, nil
	default:
		return time.Time{}, time.Time{}, fmt.Errorf("give a window (e.g. 24h) or a from instant")
	}
}

// diffSummary summarizes a diff output via the shared netdiff summary.
func diffSummary(o GraphDiffOutput) string {
	t := o.Totals
	return netdiff.Summary(netdiff.Totals{
		EntitiesCreated:    t.EntitiesCreated,
		EntitiesDeleted:    t.EntitiesDeleted,
		EntitiesChanged:    t.EntitiesChanged,
		EntitiesTransient:  t.EntitiesTransient,
		RelationsAdded:     t.RelationsAdded,
		RelationsRemoved:   t.RelationsRemoved,
		RelationsChanged:   t.RelationsChanged,
		RelationsTransient: t.RelationsTransient,
	})
}
