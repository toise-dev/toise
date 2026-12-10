package resolvers

import (
	"context"
	"errors"

	"github.com/toise-dev/toise/internal/graphql/generated"
	"github.com/toise-dev/toise/internal/groups"
)

func (r *queryResolver) GroupSummary(ctx context.Context, key string, inherit *bool, includeTypes, excludeTypes []string, asOf *string) (*generated.GroupSummary, error) {
	if key == "" {
		return nil, errors.New("key: required, e.g. senhub.location.site")
	}
	g, err := r.graphAt(ctx, asOf)
	if err != nil {
		return nil, err
	}
	s := groups.Summarize(g.ListEntities(""), g.ListRelations("", "", ""), groups.Options{
		Key:     key,
		Inherit: inherit == nil || *inherit,
		Include: storedTypeSet(includeTypes),
		Exclude: storedTypeSet(excludeTypes),
	})
	out := &generated.GroupSummary{
		Key:            s.Key,
		TotalEntities:  s.TotalEntities,
		TotalRelations: s.TotalRelations,
		Groups:         make([]generated.EntityGroup, 0, len(s.Groups)),
		Links:          make([]generated.GroupLink, 0, len(s.Links)),
	}
	for _, gr := range s.Groups {
		out.Groups = append(out.Groups, generated.EntityGroup{
			Value: gr.Value, Count: gr.Count, Direct: gr.Direct,
			ByType: typeCountsToGQL(gr.ByType), InternalRelations: gr.InternalRelations,
		})
	}
	for _, l := range s.Links {
		out.Links = append(out.Links, generated.GroupLink{From: l.From, To: l.To, Count: l.Count, ByType: typeCountsToGQL(l.ByType)})
	}
	return out, nil
}

func typeCountsToGQL(in []groups.TypeCount) []generated.TypeCount {
	out := make([]generated.TypeCount, len(in))
	for i, tc := range in {
		out[i] = generated.TypeCount{Type: tc.Type, Count: tc.Count}
	}
	return out
}
