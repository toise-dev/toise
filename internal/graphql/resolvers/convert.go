package resolvers

import (
	"encoding/base64"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/toise-dev/toise/internal/graphql/generated"
	"github.com/toise-dev/toise/internal/model"
)

var changeTypeGQL = map[model.ChangeType]generated.ChangeType{
	model.EntityCreated:            generated.ChangeTypeEntityCreated,
	model.EntityDeleted:            generated.ChangeTypeEntityDeleted,
	model.EntityIdentityChanged:    generated.ChangeTypeEntityIdentityChanged,
	model.EntityAttributeUpdated:   generated.ChangeTypeEntityAttributeUpdated,
	model.EntityStateChanged:       generated.ChangeTypeEntityStateChanged,
	model.EntityUnchanged:          generated.ChangeTypeEntityUnchanged,
	model.RelationAdded:            generated.ChangeTypeRelationAdded,
	model.RelationRemoved:          generated.ChangeTypeRelationRemoved,
	model.RelationAttributeChanged: generated.ChangeTypeRelationAttributeChanged,
}

func valueToGQL(v model.Value) (string, generated.ValueType) {
	switch v.Kind() {
	case model.KindInt:
		return strconv.FormatInt(v.Int(), 10), generated.ValueTypeInt
	case model.KindDouble:
		return strconv.FormatFloat(v.Double(), 'g', -1, 64), generated.ValueTypeDouble
	case model.KindBool:
		return strconv.FormatBool(v.Bool()), generated.ValueTypeBool
	case model.KindArray:
		return v.Display(), generated.ValueTypeArray
	case model.KindKvlist:
		return v.Display(), generated.ValueTypeKvlist
	default:
		return v.Str(), generated.ValueTypeString
	}
}

func attrsToGQLWith(kvs []model.KeyValue, rename func(string) string) []generated.Attribute {
	out := make([]generated.Attribute, len(kvs))
	for i, kv := range kvs {
		val, vt := valueToGQL(kv.Value)
		out[i] = generated.Attribute{Key: rename(kv.Key), Value: val, Type: vt}
	}
	return out
}

func publicKeys(keys []string, rename func(string) string) []string {
	out := make([]string, len(keys))
	for i, k := range keys {
		out[i] = rename(k)
	}
	return out
}

func entityToGQL(e model.Entity, deleted bool) *generated.Entity {
	rename := func(k string) string { return model.PublicKey(e.Type, k) }
	var displayNameAbsentReason *string
	if reason, declared := model.DisplayNameAbsentReason(e.Type); declared {
		displayNameAbsentReason = &reason
	}
	return &generated.Entity{
		ID:                      string(e.ID),
		IdentityFingerprint:     e.IdentityHash(),
		DisplayName:             model.DisplayName(e),
		DisplayNameAbsentReason: displayNameAbsentReason,
		Type:                    model.PublicType(e.Type),
		Identity:                attrsToGQLWith(e.Identity, rename),
		Attributes:              attrsToGQLWith(e.Attributes, rename),
		SchemaURL:               e.SchemaURL,
		Deleted:                 deleted,
	}
}

// fingerprintOf resolves an endpoint id to the endpoint's identity
// fingerprint, or nil when the answering graph does not know the entity.
type fingerprintOf func(model.EntityID) *string

func graphFingerprints(g interface {
	GetEntity(model.EntityID) (model.Entity, bool, bool)
}) fingerprintOf {
	if g == nil {
		return func(model.EntityID) *string { return nil }
	}
	return func(id model.EntityID) *string {
		e, found, _ := g.GetEntity(id)
		if !found || len(e.Identity) == 0 {
			return nil
		}
		fp := e.IdentityHash()
		return &fp
	}
}

// windowFingerprints resolves first from the entity events of a diff window,
// because an endpoint created and deleted inside the window may be unknown to
// the graph that answers, then falls back. A deletion still names its entity:
// a removed relation is exactly the case whose endpoint is gone.
func windowFingerprints(evs []model.Event, fallback fingerprintOf) fingerprintOf {
	known := make(map[model.EntityID]string)
	for _, ev := range evs {
		if ev.Entity == nil || len(ev.Entity.Entity.Identity) == 0 {
			continue
		}
		known[ev.Entity.Entity.ID] = ev.Entity.Entity.IdentityHash()
	}
	return func(id model.EntityID) *string {
		if fp, ok := known[id]; ok {
			return &fp
		}
		return fallback(id)
	}
}

func relationToGQL(r model.Relation, fp fingerprintOf) *generated.Relation {
	return &generated.Relation{
		ID:              string(r.ID),
		Type:            r.Type,
		FromID:          string(r.From),
		ToID:            string(r.To),
		FromFingerprint: fp(r.From),
		ToFingerprint:   fp(r.To),
		Attributes:      attrsToGQLWith(r.Attributes, model.PublicRelationKey),
		Structural:      r.Structural,
	}
}

func eventToChangeGQL(ev model.Event, fp fingerprintOf) *generated.ChangeEvent {
	ce := &generated.ChangeEvent{ChangedKeys: []string{}, ChangedValues: []generated.ValueChange{}}
	switch {
	case ev.Entity != nil:
		ee := ev.Entity
		ce.ID = ee.EventID
		ce.ChangeType = changeTypeGQL[ee.ChangeType]
		ce.EventTime = ee.EventTime.UTC().Format(time.RFC3339Nano)
		ce.RecordedAt = ee.RecordedAt.UTC().Format(time.RFC3339Nano)
		ce.CommitSeq = commitSeqOf(ee.CommitSeq)
		ce.Scope = strPtrOrNil(ee.Scope)
		ce.SchemaVersion = ee.SchemaVersion
		if ee.ChangedKeys != nil {
			ce.ChangedKeys = publicKeys(ee.ChangedKeys, func(k string) string { return model.PublicKey(ee.Entity.Type, k) })
		}
		if ee.DeleteReason != "" {
			r := ee.DeleteReason
			ce.DeleteReason = &r
		}
		if ee.DeleteSource != model.DeleteSourceUnknown {
			src := string(ee.DeleteSource)
			ce.DeleteSource = &src
		}
		ce.Entity = entityToGQL(ee.Entity, ee.ChangeType == model.EntityDeleted)
	case ev.Relation != nil:
		re := ev.Relation
		ce.ID = re.EventID
		ce.ChangeType = changeTypeGQL[re.ChangeType]
		ce.EventTime = re.EventTime.UTC().Format(time.RFC3339Nano)
		ce.RecordedAt = re.RecordedAt.UTC().Format(time.RFC3339Nano)
		ce.CommitSeq = commitSeqOf(re.CommitSeq)
		ce.Scope = strPtrOrNil(re.Scope)
		ce.SchemaVersion = re.SchemaVersion
		if re.ChangedKeys != nil {
			ce.ChangedKeys = publicKeys(re.ChangedKeys, model.PublicRelationKey)
		}
		if re.DeleteSource != model.DeleteSourceUnknown {
			src := string(re.DeleteSource)
			ce.DeleteSource = &src
		}
		ce.Relation = relationToGQL(re.Relation, fp)
	}
	return ce
}

func eventID(ev model.Event) string {
	switch {
	case ev.Entity != nil:
		return ev.Entity.EventID
	case ev.Relation != nil:
		return ev.Relation.EventID
	default:
		return ""
	}
}

// --- Relay cursor pagination ---

func encodeCursor(id string) string {
	return base64.StdEncoding.EncodeToString([]byte(id))
}

func decodeCursor(c string) (string, error) {
	b, err := base64.StdEncoding.DecodeString(c)
	if err != nil {
		return "", fmt.Errorf("invalid cursor %q: pass an `endCursor` value returned by a previous page", c)
	}
	return string(b), nil
}

// localCursorPrefix marks cursors that carry the issuing journal's identity.
// The "j1:" tag leaves room for a future format bump without re-parsing old
// cursors.
const localCursorPrefix = "j1:"

// encodeLocalCursor wraps id in a cursor tagged with the issuing journal, so a
// cursor replayed on another replica is refused instead of silently paginating
// against a different journal. An empty journal (read-only store without an id)
// keeps the legacy unmarked form.
func encodeLocalCursor(journal, id string) string {
	if journal == "" {
		return encodeCursor(id)
	}
	return encodeCursor(localCursorPrefix + journal + ":" + id)
}

// decodeLocalCursor reverses encodeLocalCursor. A cursor from another journal is
// an error naming the remedy, because its id means nothing in this journal:
// feeds would return a silent empty page, relations an arbitrary position.
// Legacy unmarked cursors pass through unchanged for the transition.
func decodeLocalCursor(c, journal string) (string, error) {
	s, err := decodeCursor(c)
	if err != nil {
		return "", err
	}
	if !strings.HasPrefix(s, localCursorPrefix) {
		return s, nil
	}
	rest := s[len(localCursorPrefix):]
	// The journal id is exactly 32 hex chars followed by ":".
	if len(rest) < 33 || rest[32] != ':' {
		return "", fmt.Errorf("malformed cursor")
	}
	issuer := rest[:32]
	if issuer != journal {
		return "", fmt.Errorf("cursor was issued by another replica of this service and cannot be resolved here: restart the enumeration without after, and keep one enumeration on one endpoint")
	}
	return rest[33:], nil
}

// paginate returns a slice of items after the given cursor, capped at first
// (default 50), along with the end cursor and whether more pages remain.
// MaxPageSize bounds every connection on this surface. It is exported so the
// schema descriptions and the error message quote one number rather than three.
const MaxPageSize = 200

// paginate returns a slice of items after the given cursor, capped at first
// (default 50), along with the end cursor and whether more pages remain.
func paginate[T any](items []T, idOf func(T) string, first *int, after *string) (page []T, endCursor *string, hasNext bool, err error) {
	start := 0
	if after != nil && *after != "" {
		cur, derr := decodeCursor(*after)
		if derr != nil {
			return nil, nil, false, derr
		}
		start = len(items)
		for i, it := range items {
			if idOf(it) == cur {
				start = i + 1
				break
			}
		}
	}
	n, serr := pageSize(first)
	if serr != nil {
		return nil, nil, false, serr
	}
	if start > len(items) {
		start = len(items)
	}
	end := start + n
	if end > len(items) {
		end = len(items)
	}
	page = items[start:end]
	hasNext = end < len(items)
	if len(page) > 0 {
		c := encodeCursor(idOf(page[len(page)-1]))
		endCursor = &c
	}
	return page, endCursor, hasNext, nil
}

// commitSeqOf renders the commit grouping as a string, left null when unknown.
//
// A string rather than Int because GraphQL's Int is 32-bit signed and a sequence
// outgrows it on a busy tenant; rather than a value that silently wraps or
// overflows past two billion events, the grouping is an opaque token a consumer
// compares for equality — which is the only operation it is for (#407).
//
// Null, not "0", on an event older than the field: zero would compare equal to
// every other zero and manufacture a commit that groups every legacy event
// together, which is the exact false pairing this field exists to prevent.
func commitSeqOf(seq uint64) *string {
	if seq == 0 {
		return nil
	}
	s := strconv.FormatUint(seq, 10)
	return &s
}

// strPtrOrNil leaves an unknown value null rather than rendering an empty
// string. An empty scope would read as "observed by a collector with no name",
// where null reads as "not recorded" — and the difference decides whether a
// consumer treats the gap as a producer defect or as an old event.
func strPtrOrNil(v string) *string {
	if v == "" {
		return nil
	}
	return &v
}
