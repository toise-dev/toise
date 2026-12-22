package resolvers

import (
	"context"

	"github.com/toise-dev/toise/internal/graphql/generated"
	"github.com/toise-dev/toise/internal/hostclaim"
	"github.com/toise-dev/toise/internal/model"
)

func (r *entityResolver) HostClaim(ctx context.Context, obj *generated.Entity) (*generated.HostClaim, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ent, found, deleted := r.Graph.GetEntity(model.EntityID(obj.ID))
	if !found || deleted {
		return nil, nil
	}
	claim := hostclaim.For(ent, r.HostClaims, r.Graph)
	if claim == nil {
		return nil, nil
	}
	return &generated.HostClaim{
		Message:       claim.Message,
		Producers:     hostClaimValues(claim.Producers),
		HostIds:       hostClaimValues(claim.HostIDs),
		FormerHostIds: hostClaimValues(claim.FormerIDs),
	}, nil
}

func hostClaimValues(values []string) []string {
	if values == nil {
		return []string{}
	}
	return values
}
