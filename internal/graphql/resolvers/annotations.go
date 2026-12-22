package resolvers

import (
	"context"
	"fmt"
	"sort"
	"time"

	"github.com/toise-dev/toise/internal/annotations"
	"github.com/toise-dev/toise/internal/audit"
	"github.com/toise-dev/toise/internal/auth"
	"github.com/toise-dev/toise/internal/graphql/generated"
	"github.com/toise-dev/toise/internal/model"
	"github.com/toise-dev/toise/internal/projection"
	"github.com/toise-dev/toise/internal/tenant"
)

// Mutation returns the mutation resolver.
func (r *Resolver) Mutation() generated.MutationResolver { return &mutationResolver{r} }

// Entity returns the entity field resolver (for the annotations overlay).
func (r *Resolver) Entity() generated.EntityResolver { return &entityResolver{r} }

type mutationResolver struct{ *Resolver }
type entityResolver struct{ *Resolver }

// AnnotateEntity merges operator annotations onto an entity. Annotations are an
// overlay, NOT producer truth: they live in the per-tenant sidecar, never the
// event log. As the one write the read surface exposes, it requires a
// write-capable (full or tenant-scoped) token — a read-only token is refused.
func (r *mutationResolver) AnnotateEntity(ctx context.Context, id string, in []generated.AnnotationInput) (*generated.Annotation, error) {
	if r.Annotations == nil {
		return nil, fmt.Errorf("annotations are not enabled on this server")
	}
	if !auth.CanWrite(ctx) {
		return nil, fmt.Errorf("this caller may not annotate: a write needs a write-capable credential (a full or tenant-scoped token), and where none can be presented it needs allow_unauthenticated_writes, which the production profile forces off and no credential can override")
	}
	if len(in) == 0 {
		return nil, fmt.Errorf("at least one annotation is required (an empty value removes a key)")
	}
	eid, ok := r.Graph.ResolveHandle(id)
	if !ok {
		return nil, fmt.Errorf("no entity for handle %q", id)
	}
	ent, ok, _ := r.Graph.GetEntity(eid)
	if !ok {
		return nil, fmt.Errorf("no entity with id %q; annotate a known entity", id)
	}
	values := make(map[string]string, len(in))
	for _, e := range in {
		values[e.Key] = e.Value
	}
	a, err := r.Annotations.SetAt(ent.IdentityHash(), id, values, auth.Author(ctx), r.now())
	if err != nil {
		return nil, err
	}
	r.Audit.Record(audit.Event{
		Time: r.now(), Tenant: tenant.FromContext(ctx), Surface: "graphql",
		Action: "annotate_entity", Target: id, Actor: auth.Principal(ctx),
		OnBehalfOf: auth.OnBehalfOf(ctx),
	})
	return annotationToGQL(a), nil
}

// Annotations resolves an entity's operator annotations, or null when it has
// none or the sidecar is not enabled.
func (r *entityResolver) Annotations(_ context.Context, obj *generated.Entity) (*generated.Annotation, error) {
	if r.Resolver.Annotations == nil {
		return nil, nil
	}
	key := obj.ID
	if ent, found, _ := r.Graph.GetEntity(model.EntityID(obj.ID)); found {
		key = ent.IdentityHash()
	}
	a, ok, err := r.Resolver.Annotations.GetAt(key, obj.ID)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, nil
	}
	return annotationToGQL(a), nil
}

func annotationToGQL(a annotations.Annotation) *generated.Annotation {
	keys := make([]string, 0, len(a.Values))
	for k := range a.Values {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	entries := make([]generated.AnnotationEntry, len(keys))
	for i, k := range keys {
		entries[i] = generated.AnnotationEntry{Key: k, Value: a.Values[k]}
	}
	out := &generated.Annotation{Values: entries}
	if a.Author != "" {
		author := a.Author
		out.Author = &author
	}
	if !a.UpdatedAt.IsZero() {
		s := a.UpdatedAt.UTC().Format(time.RFC3339Nano)
		out.UpdatedAt = &s
	}
	return out
}

// AssertedBy names the producers currently asserting an entity, and CollectedBy
// the collection methods they used (#359, #394).
//
// GraphQL carried neither: it had no provenance on an entity at all, while MCP
// has had asserted_by since the per-producer reference counting shipped. That is
// the divergence #346 documented with heartbeats — a consumer on one surface
// falling into a trap the other had already fixed — and a source that cannot
// declare where its facts came from loses an arbitration by default.
//
// Both return an empty list rather than an error when the engine is absent: a
// read surface wired without the engine is a configuration, not a failure, and
// an empty list reads as "not recorded" where an error would read as broken.
func (r *entityResolver) AssertedBy(ctx context.Context, obj *generated.Entity) ([]string, error) {
	asOf, g, past, err := r.pastAssertions(ctx)
	if err != nil {
		return nil, err
	}
	if past {
		if obj == nil {
			return []string{}, nil
		}
		assertion, tracked, err := pastEntityAssertion(g, asOf, model.EntityID(obj.ID))
		if err != nil {
			return nil, err
		}
		if !tracked {
			return []string{}, nil
		}
		return pastList(assertion.Producers), nil
	}

	if r.Engine == nil || obj == nil {
		return []string{}, nil
	}
	out := r.Engine.AssertingProducers(model.EntityID(obj.ID))
	if out == nil {
		return []string{}, nil
	}
	return out, nil
}

func (r *entityResolver) CollectedBy(ctx context.Context, obj *generated.Entity) ([]string, error) {
	asOf, g, past, err := r.pastAssertions(ctx)
	if err != nil {
		return nil, err
	}
	if past {
		if obj == nil {
			return []string{}, nil
		}
		assertion, tracked, err := pastEntityAssertion(g, asOf, model.EntityID(obj.ID))
		if err != nil {
			return nil, err
		}
		if !tracked {
			return []string{}, nil
		}
		return pastList(assertion.Scopes), nil
	}

	if r.Engine == nil || obj == nil {
		return []string{}, nil
	}
	out := r.Engine.AssertingScopes(model.EntityID(obj.ID))
	if out == nil {
		return []string{}, nil
	}
	return out, nil
}

func (r *entityResolver) Provenance(ctx context.Context, obj *generated.Entity) (*string, error) {
	asOf, g, past, err := r.pastAssertions(ctx)
	if err != nil {
		return nil, err
	}
	if past {
		if obj == nil {
			return nil, nil
		}
		assertion, tracked, err := pastEntityAssertion(g, asOf, model.EntityID(obj.ID))
		if err != nil {
			return nil, err
		}
		var s string
		if tracked {
			s = projection.PastProvenance("assertedBy and collectedBy", assertion.Unattributed)
		} else {
			s = pastProvenanceWithheld
		}
		return &s, nil
	}

	if r.Engine == nil || obj == nil {
		return nil, nil
	}
	id := model.EntityID(obj.ID)
	if len(r.Engine.AssertingProducers(id)) > 0 {
		return nil, nil
	}
	count := r.Engine.AnonymousReferences(id)
	if count == 0 {
		return nil, nil
	}
	noun := "reference"
	if count != 1 {
		noun = "references"
	}
	s := fmt.Sprintf("assertedBy is empty and that does NOT mean unclaimed: %d %s on this entity "+
		"carry no producer identity. Something is asserting it and sent no name, so there is nobody "+
		"to ask about a suspect value, and no named producer can ever release it — only a delete that "+
		"also carries no identity reaches it. Treat this as a PRODUCER DEFECT to report, not as an "+
		"entity nobody wants.", count, noun)
	return &s, nil
}
