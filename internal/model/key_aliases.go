package model

import "sort"

// KeyAlias describes one mapping between the historic (stored) spelling of a
// key and its public (display) spelling. Toise stores and hashes the historic
// spelling forever, so identities, fingerprints and history never move; answer
// surfaces show the public spelling; inputs accept both spellings.
type KeyAlias struct {
	EntityType string
	Stored     string
	Public     string
}

var keyAliasRows = []KeyAlias{
	{TypeNetworkInterface, "oper_state", "network.interface.operational_state"},
	{TypeNetworkInterface, "admin_state", "network.interface.admin_state"},
	{TypeNetworkInterface, "mtu", "network.interface.mtu"},
	{TypeNetworkInterface, "speed", "network.interface.bandwidth"},
	{TypeNetworkInterface, "mac", "network.interface.physical_address"},
	{TypeNetworkInterface, "duplex", "toise.duplex"},
	{TypeNetworkNeighbor, "mac", "toise.mac"},
	{TypeComputeVM, "vmid", "toise.vmid"},
	{TypeNetworkDevice, "sys.name", "toise.sys.name"},
	{"", "confidence", "toise.relationship.confidence"},
	{"", "basis", "toise.relationship.basis"},
}

var (
	storedKeyByPublic = map[string]map[string]string{}
	publicKeyByStored = map[string]map[string]string{}
	storedRelationKey = map[string]string{}
	publicRelationKey = map[string]string{}
	// pod is stored and hashed as "pod"; k8s.pod is its OpenTelemetry name.
	storedTypeAlias = map[string]string{"k8s.pod": TypePod}
	publicTypeAlias = map[string]string{TypePod: "k8s.pod"}
)

func buildKeyAliasMaps() bool {
	for _, r := range keyAliasRows {
		if r.EntityType == "" {
			storedRelationKey[r.Public] = r.Stored
			publicRelationKey[r.Stored] = r.Public
			continue
		}
		if storedKeyByPublic[r.EntityType] == nil {
			storedKeyByPublic[r.EntityType] = map[string]string{}
		}
		if publicKeyByStored[r.EntityType] == nil {
			publicKeyByStored[r.EntityType] = map[string]string{}
		}
		storedKeyByPublic[r.EntityType][r.Public] = r.Stored
		publicKeyByStored[r.EntityType][r.Stored] = r.Public
	}
	return true
}

// The maps are filled once, before main, and only read afterwards.
var _ = buildKeyAliasMaps()

// PublicKey returns the public spelling of a stored key for the given stored
// entity type. Unknown keys and types are returned unchanged.
func PublicKey(entityType, key string) string {
	entityType = StoredType(entityType)
	if m, ok := publicKeyByStored[entityType]; ok {
		if p, ok := m[key]; ok {
			return p
		}
	}
	return key
}

// StoredKey returns the historic spelling of a key for the given stored
// entity type. Unknown keys and types are returned unchanged.
func StoredKey(entityType, key string) string {
	entityType = StoredType(entityType)
	if m, ok := storedKeyByPublic[entityType]; ok {
		if s, ok := m[key]; ok {
			return s
		}
	}
	return key
}

// PublicRelationKey returns the public spelling of a stored relation
// attribute key. Unknown keys are returned unchanged.
func PublicRelationKey(key string) string {
	if p, ok := publicRelationKey[key]; ok {
		return p
	}
	return key
}

// StoredRelationKey returns the historic spelling of a relation attribute
// key. Unknown keys are returned unchanged.
func StoredRelationKey(key string) string {
	if s, ok := storedRelationKey[key]; ok {
		return s
	}
	return key
}

// PublicType returns the public spelling of an entity type name. Unknown
// types are returned unchanged.
func PublicType(entityType string) string {
	if p, ok := publicTypeAlias[entityType]; ok {
		return p
	}
	return entityType
}

// StoredType returns the historic spelling of an entity type name. Unknown
// types are returned unchanged.
func StoredType(entityType string) string {
	if s, ok := storedTypeAlias[entityType]; ok {
		return s
	}
	return entityType
}

// KeyAliases returns a copy of the key alias table.
func KeyAliases() []KeyAlias {
	out := make([]KeyAlias, len(keyAliasRows))
	copy(out, keyAliasRows)
	sort.Slice(out, func(i, j int) bool {
		if out[i].EntityType != out[j].EntityType {
			return out[i].EntityType < out[j].EntityType
		}
		if out[i].Stored != out[j].Stored {
			return out[i].Stored < out[j].Stored
		}
		return out[i].Public < out[j].Public
	})
	return out
}

// TypeAliases returns the entity type names that exist under two spellings, as
// stored to public pairs.
func TypeAliases() [][2]string {
	out := make([][2]string, 0, len(publicTypeAlias))
	for stored, public := range publicTypeAlias {
		out = append(out, [2]string{stored, public})
	}
	sort.Slice(out, func(i, j int) bool { return out[i][0] < out[j][0] })
	return out
}

// NormalizeKVs renames public key spellings to their stored spellings for the
// given entity type, which may be given in either spelling (it is normalized
// with StoredType first). When both spellings of one key are present, the
// public spelling's value wins and only one entry remains, at the position of
// the first occurrence. A new slice is returned; the input is never mutated.
func NormalizeKVs(entityType string, kvs []KeyValue) []KeyValue {
	entityType = StoredType(entityType)
	stored := storedKeyByPublic[entityType]
	if len(stored) == 0 || len(kvs) == 0 {
		out := make([]KeyValue, len(kvs))
		copy(out, kvs)
		return out
	}
	out := make([]KeyValue, 0, len(kvs))
	indexByStored := make(map[string]int, len(kvs))
	for _, kv := range kvs {
		key := kv.Key
		if s, ok := stored[key]; ok {
			key = s
		}
		if i, ok := indexByStored[key]; ok {
			// A previous spelling of this key exists; if the current entry
			// uses the public spelling, its value wins.
			if s, ok := stored[kv.Key]; ok && s == key {
				out[i] = KeyValue{Key: key, Value: kv.Value}
			}
			continue
		}
		indexByStored[key] = len(out)
		out = append(out, KeyValue{Key: key, Value: kv.Value})
	}
	return out
}

// MatchAllAliased is MatchAll for filters written in either spelling: each
// wanted key is mapped to the entity's stored spelling before comparing.
func (e Entity) MatchAllAliased(want map[string]string) bool {
	if len(want) == 0 {
		return true
	}
	stored := make(map[string]string, len(want))
	for k, v := range want {
		s := StoredKey(e.Type, k)
		// Both spellings of one key in a filter: the new one wins, as at ingest.
		if _, taken := stored[s]; taken && k == s {
			continue
		}
		stored[s] = v
	}
	return e.MatchAll(stored)
}
