package ingest

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"

	"github.com/toise-dev/toise/internal/change"
	"github.com/toise-dev/toise/internal/model"
)

// embeddedReconciler ingests the OTel entity-events spec's embedded relationship
// model (spec PR #4836): an entity *state* event carries an `entity.relationships`
// array, and the relationship lifecycle is the source entity's — a relation a
// producer stops listing on its entity's state is removed (no explicit
// relation-delete on the wire).
//
// Per ADR 0022 this lives at the ingest boundary: it translates the embedded wire
// form into the engine's first-class relation events (ObserveRelation /
// RemoveRelation), leaving the engine unchanged. Embedded relationships are the
// sole on-wire relationship form.
//
// State is the set of embedded relations each source entity currently asserts,
// keyed by a stable wire-identity string (source → relation key → observation),
// so the removal diff needs no resolved entity IDs. It is in-memory; after a
// restart, an empty memory is completed from the engine's per-speaker relation
// references, which the snapshot keeps, so the first emit still retracts what the
// source no longer lists.
type embeddedReconciler struct {
	mu    sync.Mutex
	state map[string]map[string]change.RelationObservation
}

func newEmbeddedReconciler() *embeddedReconciler {
	return &embeddedReconciler{state: make(map[string]map[string]change.RelationObservation)}
}

// handle reconciles the embedded relationships carried by one entity-event record.
// It is a no-op for non-entity records (those are routed by routeRecord). It
// returns the dotted keys of any non-scalar or malformed descriptor values it
// dropped, so the caller can surface the loss rather than discard it silently.
func (r *embeddedReconciler) handle(e engine, lr plog.LogRecord, producer, scope string) (dropped []string, beliefs []beliefNote, err error) {
	return r.handleVocab(e, lr, producer, scope, true)
}

// handleVocab is handle with the vocabulary check selectable, mirroring
// routeRecordVocab: with strictVocab false (accept_unknown_types, #141) an
// unknown relationship.type passes as long as the descriptor's shape is sound.
func (r *embeddedReconciler) handleVocab(e engine, lr plog.LogRecord, producer, scope string, strictVocab bool) (dropped []string, beliefs []beliefNote, err error) {
	return r.handleVocabHost(e, lr, producer, "", scope, strictVocab)
}

// handleVocabHost is handleVocab with the host (machine) the export's Resource
// names folded into the reconciler key, so producers on distinct machines do not
// retract each other's embedded edges.
func (r *embeddedReconciler) handleVocabHost(e engine, lr plog.LogRecord, producer, hostID, scope string, strictVocab bool) (dropped []string, beliefs []beliefNote, err error) {
	attrs := lr.Attributes()
	et := lr.EventName()
	if et != evEntityState && et != evEntityDelete {
		return nil, nil, nil // not an entity event
	}
	sourceType, okT := strAttr(attrs, attrEntityType)
	sourceID, idDropped, okI := mapAttr(attrs, attrEntityID, false)
	if !okT || !okI || len(sourceID) == 0 {
		// malformed/incomplete entity event — routeRecord surfaces the error; we
		// have no source to key on, so there is nothing to reconcile.
		return idDropped, nil, nil
	}
	sourceType = model.StoredType(sourceType)
	sourceID = model.NormalizeKVs(sourceType, sourceID)
	source := change.EndpointRef{Type: sourceType, Identity: sourceID}
	// Keyed by COLLECTION METHOD, producer AND entity, because each of the three
	// has been the missing half of this key once.
	//
	// Keyed by entity alone, a producer that merely references the entity — and
	// so carries no descriptor for it — removed every edge another producer had
	// declared on it, once per emission (toise-dev/toise#396). Adding the producer
	// fixed that, and left the same defect one level down: a producer running
	// several collection methods shares one entry, so each method's complete set
	// retracts the others'. Measured on a bench as a bound_to flipping every one
	// to three minutes between a host's interface and the same interface polled
	// over SNMP, and as relations retracted for 120 s after every restart
	// (toise-dev/toise#455).
	//
	// With the scope in the key, a method diffs against what IT last asserted, so
	// a producer emits the complete set PER METHOD — which is what it observes
	// anyway — instead of a union it has to assemble and keep.
	//
	// The key also carries the machine (host.id) when the export's Resource names
	// one, because two machines sharing one service.instance.id are one producer
	// to the engine and would otherwise retract each other's embedded edges
	// (toise-dev/toise#630); without host.id the key is unchanged.
	keyProducer := producer
	if hostID != "" {
		keyProducer = producer + "\x00host.id=" + hostID
	}
	sk := producerKey(keyProducer, scope, source)

	switch et {
	case evEntityDelete:
		// the entity is gone; the engine cascades its incident relations. Drop our
		// bookkeeping for it so a later re-creation starts clean.
		r.mu.Lock()
		prev, had := r.state[sk]
		delete(r.state, sk)
		r.mu.Unlock()
		if had {
			e.OnRollback(func() {
				r.mu.Lock()
				r.state[sk] = prev
				r.mu.Unlock()
			})
		}
		return idDropped, nil, nil
	case evEntityState:
		when := eventTimeOf(lr)
		rels, relDropped, relBeliefs, relErr := embeddedRelations(attrs, source, producer, when, strictVocab)
		dropped = append(dropped, idDropped...)
		dropped = append(dropped, relDropped...)
		beliefs = append(beliefs, relBeliefs...)
		// The valid descriptors are still reconciled when one is rejected: the
		// record's good edges (and absence-based removals) must not be held
		// hostage by a sibling descriptor that can never become valid.
		if rerr := r.reconcile(e, sk, source, producer, rels, when); rerr != nil {
			return dropped, beliefs, rerr
		}
		return dropped, beliefs, relErr
	default:
		return idDropped, nil, nil
	}
}

// reconcile observes the desired relations and removes any the source previously
// asserted via embedded relationships but no longer lists. Removals are stamped
// with the current record's event time.
// staleRelationLister is implemented by engines that can name the relations a
// speaker still references beyond what a single emit lists; it lets the
// reconciler recover removals after losing its in-memory state.
type staleRelationLister interface {
	StaleAssertedRelations(source change.EndpointRef, producer string, keep []change.RelationObservation) []change.RelationObservation
}

func (r *embeddedReconciler) reconcile(e engine, sourceKey string, source change.EndpointRef, producer string, desired []change.RelationObservation, when time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	prevState, hadPrev := r.state[sourceKey]
	want := make(map[string]change.RelationObservation, len(desired))
	var errs []error
	for i := range desired {
		want[relationKey(desired[i])] = desired[i]
		if _, _, err := e.ObserveRelation(desired[i]); err != nil {
			errs = append(errs, err)
		}
	}
	for k := range prevState {
		if _, keep := want[k]; keep {
			continue
		}
		prev := prevState[k]
		prev.EventTime = when // the removal happens now, not when it was first seen
		if _, _, err := e.RemoveRelation(prev); err != nil {
			errs = append(errs, err)
		}
	}
	if !hadPrev {
		if lister, ok := e.(staleRelationLister); ok {
			// The memory of what this source last listed is per process; after
			// a restart it is empty, so the first emit could add the new edge
			// and never remove the old one. The engine's references survive the
			// restart and name what this speaker still asserts.
			stale := lister.StaleAssertedRelations(source, producer, desired)
			for i := range stale {
				stale[i].EventTime = when
				if _, _, err := e.RemoveRelation(stale[i]); err != nil {
					errs = append(errs, err)
				}
			}
		}
	}
	// The state always advances to what the source just asserted, even when an
	// observe/remove failed: keeping a stale entry would replay the same failure
	// on every subsequent export from that producer (#110).
	if len(want) == 0 {
		delete(r.state, sourceKey)
	} else {
		r.state[sourceKey] = want
	}
	// A failed batch flush discards the events this diff produced; restore the
	// pre-diff assertion set so the producer's retry re-derives the same
	// removals. Embedded edges carry no liveness interval, so a removal lost
	// here would otherwise never be retried (#108).
	e.OnRollback(func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		if hadPrev {
			r.state[sourceKey] = prevState
		} else {
			delete(r.state, sourceKey)
		}
	})
	return errors.Join(errs...)
}

// embeddedRelations parses an entity-state record's `entity.relationships` array
// into relation observations: From is the source entity, To is the descriptor
// target. A malformed descriptor (non-map element, missing/empty fields) is
// dropped (its key surfaced), never silently merged. With strictVocab, a
// descriptor whose relationship.type is not registered makes the record invalid
// (errInvalidRecord): validating here, before staging, bounds the blast radius —
// the store would otherwise reject the producer's whole batch for one bad
// descriptor, and the retryable failure would poison every subsequent export.
func embeddedRelations(attrs pcommon.Map, source change.EndpointRef, producer string, when time.Time, strictVocab bool) (rels []change.RelationObservation, dropped []string, beliefs []beliefNote, err error) {
	v, ok := attrs.Get(attrEntityRelationships)
	if !ok || v.Type() != pcommon.ValueTypeSlice {
		return nil, nil, nil, nil
	}
	srcInterval := reportEntityInterval(attrs)
	sl := v.Slice()
	for i := 0; i < sl.Len(); i++ {
		key := fmt.Sprintf("%s[%d]", attrEntityRelationships, i)
		el := sl.At(i)
		if el.Type() != pcommon.ValueTypeMap {
			dropped = append(dropped, key)
			continue
		}
		m := el.Map()
		relType, okT := strFromMap(m, relDescType)
		toType, okTT := strFromMap(m, relDescEntityType)
		idv, hasID := m.Get(relDescEntityID)
		if !okT || relType == "" || !okTT || !hasID || idv.Type() != pcommon.ValueTypeMap {
			dropped = append(dropped, key)
			continue
		}
		if strictVocab {
			if _, known := model.RelationDef(relType); !known {
				if err == nil {
					err = fmt.Errorf("%w: unknown %s %q", errInvalidRecord, relDescType, relType)
				}
				continue
			}
		}
		if eerr := model.CheckRelationEndpoints(relType, source.Type, model.StoredType(toType)); eerr != nil {
			if err == nil {
				err = fmt.Errorf("%w: %w", errInvalidRecord, eerr)
			}
			continue
		}
		toID, idDropped := kvsFromMap(idv.Map(), key+"."+relDescEntityID, false)
		dropped = append(dropped, idDropped...)
		if len(toID) == 0 {
			dropped = append(dropped, key+"."+relDescEntityID)
			continue
		}
		toType = model.StoredType(toType)
		toID = model.NormalizeKVs(toType, toID)
		obs := change.RelationObservation{
			Type:           relType,
			From:           source,
			To:             change.EndpointRef{Type: toType, Identity: toID},
			EventTime:      when,
			SourceInterval: srcInterval,
			Producer:       producer,
		}
		// Belief attributes (confidence, basis) are carried only on the two BELIEF
		// edges, same_as and resolves_to (ADR 0020). On same_as they are the input
		// the read-time canonical overlay collapses on; on resolves_to they say how
		// strongly a neighbor was tied to the interface owning its MAC, and a path
		// crossing an fdb-based resolution is weaker than one crossing an
		// lldp-based one. On any other edge type they are meaningless and left off,
		// keeping embedded edges attribute-free.
		//
		// This list is the exception ADR 0022 allows, and it is a list rather than
		// a general mechanism on purpose: an edge carrying arbitrary attributes is
		// what that ADR refuses.
		if relType == model.RelSameAs || relType == model.RelResolvesTo {
			var reason string
			obs.Attributes, reason = beliefAttributes(m, relType)
			if reason != "" {
				beliefs = append(beliefs, beliefNote{relType: relType, reason: reason})
			}
		}
		rels = append(rels, obs)
	}
	return rels, dropped, beliefs, err
}

// beliefNote records that a belief attribute was accepted and will change no
// answer. It is not an error and does not reject anything: ADR 0022 stores the
// value exactly as the producer sent it. It is reported because the producer
// cannot otherwise tell a belief that was used from one that was not (#544).
type beliefNote struct {
	relType string
	reason  string
}

// beliefAttributes extracts a belief descriptor's confidence and basis into
// relation attributes, and names the reason the belief will change no answer,
// or "" when it will.
//
// Confidence keeps its numeric type (double or int); the canonical overlay
// validates the [0,1] range at read time (ADR 0022 stores the value as-is). A
// missing or non-scalar value is simply not carried.
//
// The reasons are deliberately the same four cases the conformance kit reports,
// in the same words, so that the producer-side check and the server-side counter
// cannot describe one defect two ways. And the two relation types carry
// DIFFERENT statements: on same_as the confidence is unreadable, so the edge is
// stored and the overlay ignores it; on resolves_to any confidence is readable
// and read by nothing, because every reader gates on same_as. A resolves_to
// carrying no confidence is not reported at all — the basis alone is the useful
// half, and demanding a value nothing reads would be worse than saying nothing.
func beliefAttributes(m pcommon.Map, relType string) (attrs []model.KeyValue, reason string) {
	var out []model.KeyValue
	v, present := beliefValue(m, relDescConfidence)
	usable := false
	if present {
		switch v.Type() {
		case pcommon.ValueTypeDouble:
			c := v.Double()
			out = append(out, model.KeyValue{Key: relDescConfidence, Value: model.DoubleValue(c)})
			usable = c >= 0 && c <= 1
			if !usable {
				reason = "confidence_out_of_range"
			}
		case pcommon.ValueTypeInt:
			c := float64(v.Int())
			out = append(out, model.KeyValue{Key: relDescConfidence, Value: model.IntValue(v.Int())})
			usable = c >= 0 && c <= 1
			if !usable {
				reason = "confidence_out_of_range"
			}
		default:
			reason = "confidence_not_numeric"
		}
	} else {
		reason = "no_confidence"
	}
	if relType == model.RelResolvesTo {
		// Nothing reads a resolution belief's confidence, so its readability is
		// beside the point: what the producer needs told is that the value is
		// consumed by no decision. Absent means nothing to say.
		reason = ""
		if present {
			reason = "relation_has_no_reader"
		}
	}
	if v, ok := beliefValue(m, relDescBasis); ok && v.Type() == pcommon.ValueTypeStr && v.Str() != "" {
		out = append(out, model.KeyValue{Key: relDescBasis, Value: model.StringValue(v.Str())})
	}
	return out, reason
}

// beliefValue reads a belief attribute under either spelling; the prefixed
// spelling wins when a producer sends both.
func beliefValue(m pcommon.Map, key string) (pcommon.Value, bool) {
	if v, ok := m.Get(model.PublicRelationKey(key)); ok {
		return v, true
	}
	return m.Get(key)
}

func strFromMap(m pcommon.Map, key string) (string, bool) {
	v, ok := m.Get(key)
	if !ok || v.Type() != pcommon.ValueTypeStr {
		return "", false
	}
	return v.Str(), true
}

// endpointKey is a stable wire-identity string for a relation endpoint.
func endpointKey(ep change.EndpointRef) string {
	return ep.Type + "|" + canonicalIdentity(ep.Identity)
}

// producerKey scopes a source's assertion set to the producer that made it. The
// separator is a NUL so it cannot occur in a producer id or an identity value.
func producerKey(producer, scope string, ep change.EndpointRef) string {
	return producer + "\x00" + scope + "\x00" + endpointKey(ep)
}

// relationKey identifies an embedded relation within its source (From is always
// the source), so it keys on the relation type and the target endpoint.
func relationKey(o change.RelationObservation) string {
	return o.Type + "=>" + endpointKey(o.To)
}

func canonicalIdentity(kvs []model.KeyValue) string {
	parts := make([]string, len(kvs))
	for i, kv := range kvs {
		parts[i] = kv.Key + "=" + kv.Value.String()
	}
	sort.Strings(parts)
	return strings.Join(parts, ",")
}
