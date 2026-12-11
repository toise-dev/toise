package model

// KeySpellings returns key followed by its other spellings: when key is a governance attribute's
// current key, its Was spellings; when key is one of a governance attribute's Was spellings, the
// current key then the other Was spellings. No duplicates.
func KeySpellings(key string) []string {
	out := []string{key}
	seen := map[string]struct{}{key: {}}
	add := func(k string) {
		if _, dup := seen[k]; dup || k == "" {
			return
		}
		seen[k] = struct{}{}
		out = append(out, k)
	}
	for _, attr := range governanceAttributes {
		if attr.Key == key {
			for _, was := range attr.Was {
				add(was)
			}
			return out
		}
		for _, was := range attr.Was {
			if was == key {
				add(attr.Key)
				for _, other := range attr.Was {
					add(other)
				}
				return out
			}
		}
	}
	return out
}

// GroupValue returns the entity's value for key: for each spelling in KeySpellings(key) order,
// map it with StoredKey(e.Type, spelling), look in e.Identity then e.Attributes; the first
// non-empty Value.Display() wins. ok=false when none.
func (e Entity) GroupValue(key string) (string, bool) {
	return e.GroupValueIn(KeySpellings(key))
}

// GroupValueIn is GroupValue with the key spellings supplied by the caller.
// The spellings must come from KeySpellings; it lets a caller walking many
// entities compute them once.
func (e Entity) GroupValueIn(spellings []string) (string, bool) {
	for _, spelling := range spellings {
		sk := StoredKey(e.Type, spelling)
		for _, kv := range e.Identity {
			if kv.Key == sk && kv.Value.Display() != "" {
				return kv.Value.Display(), true
			}
		}
		for _, kv := range e.Attributes {
			if kv.Key == sk && kv.Value.Display() != "" {
				return kv.Value.Display(), true
			}
		}
	}
	return "", false
}
