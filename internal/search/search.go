// Package search provides a bounded, case-insensitive text search over the
// live entity graph.
package search

import (
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/toise-dev/toise/internal/model"
)

// MinTextLen is the minimum number of runes a search text must have after
// trimming.
const MinTextLen = 2

// MaxTextLen is the maximum number of runes a search text may have after
// trimming.
const MaxTextLen = 128

// DefaultLimit is the number of hits returned when limit is 0.
const DefaultLimit = 20

// MaxLimit is the largest limit Search accepts.
const MaxLimit = 50

// Lister is the only thing Search needs from the graph (projection.Graph
// satisfies it).
type Lister interface {
	// ListEntities returns the live (non-deleted) entities of a STORED type
	// name; "" means all types.
	ListEntities(typ string) []model.Entity
}

// Hit is a single search result.
type Hit struct {
	// Entity is the matched entity.
	Entity model.Entity
	// MatchedOn is "display_name", an identity key in its PUBLIC name
	// (model.PublicKey(e.Type, key)), or "identity_fingerprint".
	MatchedOn string
	// Rank is 0 for an exact match, 1 for a prefix match, 2 for a substring match.
	Rank int
}

// Search returns hits ordered by Rank, then model.DisplayName, then Entity.ID;
// total counts ALL matches before the limit is applied. limit 0 means
// DefaultLimit; limit < 0 or > MaxLimit is an error. Text is
// strings.TrimSpace'd; its length in runes (utf8.RuneCountInString) after
// trimming must be MinTextLen..MaxTextLen, otherwise an error whose message
// states the rule. types holds exact PUBLIC type names; each is mapped with
// model.StoredType before listing; nil or empty means all types. An unknown
// type simply yields no hits (no error).
//
// Search does one pass over the tenant's live entities: linear cost, entirely
// in memory, with no log replay. Only the live graph is searched; there is
// deliberately no as-of variant, because a past-instant search would replay
// the whole log on every keystroke.
func Search(g Lister, text string, types []string, limit int) (hits []Hit, total int, err error) {
	text = strings.TrimSpace(text)
	n := utf8.RuneCountInString(text)
	if n < MinTextLen || n > MaxTextLen {
		return nil, 0, fmt.Errorf("text must be %d to %d characters after trimming, got %d", MinTextLen, MaxTextLen, n)
	}
	if limit == 0 {
		limit = DefaultLimit
	}
	if limit < 0 || limit > MaxLimit {
		return nil, 0, fmt.Errorf("limit must be between 1 and %d, got %d", MaxLimit, limit)
	}
	needle := strings.ToLower(text)

	storedTypes := make([]string, 0, len(types))
	seen := make(map[string]bool, len(types))
	for _, t := range types {
		if strings.TrimSpace(t) == "" {
			continue // an empty name would mean "every type" and scan twice
		}
		st := model.StoredType(t)
		if seen[st] {
			continue
		}
		seen[st] = true
		storedTypes = append(storedTypes, st)
	}
	if len(storedTypes) == 0 {
		storedTypes = []string{""}
	}

	var matches []Hit
	for _, st := range storedTypes {
		for _, e := range g.ListEntities(st) {
			rank, matchedOn, ok := bestMatch(e, needle)
			if !ok {
				continue
			}
			matches = append(matches, Hit{Entity: e, MatchedOn: matchedOn, Rank: rank})
		}
	}

	total = len(matches)
	sort.SliceStable(matches, func(i, j int) bool {
		if matches[i].Rank != matches[j].Rank {
			return matches[i].Rank < matches[j].Rank
		}
		di, dj := model.DisplayName(matches[i].Entity), model.DisplayName(matches[j].Entity)
		if di != dj {
			return di < dj
		}
		return matches[i].Entity.ID < matches[j].Entity.ID
	})
	if total > limit {
		matches = matches[:limit]
	}
	if matches == nil {
		matches = []Hit{}
	}
	return matches, total, nil
}

// bestMatch returns the best (lowest) rank for e against needle, scanning
// candidates in the fixed order display name, identity values, fingerprint.
// Ties keep the earlier candidate.
func bestMatch(e model.Entity, needle string) (rank int, matchedOn string, ok bool) {
	rank = 3
	if dn := model.DisplayName(e); dn != "" {
		if r, m := rankText(strings.ToLower(dn), needle); m && r < rank {
			rank, matchedOn, ok = r, "display_name", true
		}
	}
	for _, kv := range e.Identity {
		lowered := strings.ToLower(kv.Value.Display())
		if r, m := rankText(lowered, needle); m && r < rank {
			rank, matchedOn, ok = r, model.PublicKey(e.Type, kv.Key), true
		}
	}
	fp := e.IdentityHash()
	if fp != "" {
		lowered := strings.ToLower(fp)
		if lowered == needle {
			if 0 < rank {
				rank, matchedOn, ok = 0, "identity_fingerprint", true
			}
		} else if strings.HasPrefix(lowered, needle) {
			if 1 < rank {
				rank, matchedOn, ok = 1, "identity_fingerprint", true
			}
		}
	}
	return rank, matchedOn, ok
}

// rankText classifies lowered against needle: 0 exact, 1 prefix, 2 substring,
// or -1 when there is no match.
func rankText(lowered, needle string) (rank int, matched bool) {
	switch {
	case lowered == needle:
		return 0, true
	case strings.HasPrefix(lowered, needle):
		return 1, true
	case strings.Contains(lowered, needle):
		return 2, true
	default:
		return -1, false
	}
}
