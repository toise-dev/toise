package model

import (
	"sort"
	"testing"
)

type aliasRow struct {
	entityType, stored, public string
}

var wantAliasRows = []aliasRow{
	{"network.interface", "oper_state", "network.interface.operational_state"},
	{"network.interface", "admin_state", "network.interface.admin_state"},
	{"network.interface", "mtu", "network.interface.mtu"},
	{"network.interface", "speed", "network.interface.bandwidth"},
	{"network.interface", "mac", "network.interface.physical_address"},
	{"network.interface", "duplex", "toise.duplex"},
	{"network.neighbor", "mac", "toise.mac"},
	{"compute.vm", "vmid", "toise.vmid"},
	{"network.device", "sys.name", "toise.sys.name"},
	{"", "confidence", "toise.relationship.confidence"},
	{"", "basis", "toise.relationship.basis"},
}

func TestKeyAliasesEntityKeysBothDirections(t *testing.T) {
	for _, r := range wantAliasRows {
		if r.entityType == "" {
			continue
		}
		if got := PublicKey(r.entityType, r.stored); got != r.public {
			t.Errorf("PublicKey(%q, %q) = %q, want %q", r.entityType, r.stored, got, r.public)
		}
		if got := StoredKey(r.entityType, r.public); got != r.stored {
			t.Errorf("StoredKey(%q, %q) = %q, want %q", r.entityType, r.public, got, r.stored)
		}
		if got := StoredKey(r.entityType, r.stored); got != r.stored {
			t.Errorf("StoredKey(%q, %q) = %q, want the historic key unchanged", r.entityType, r.stored, got)
		}
	}
}

func TestKeyAliasesRelationKeysBothDirections(t *testing.T) {
	for _, r := range wantAliasRows {
		if r.entityType != "" {
			continue
		}
		if got := PublicRelationKey(r.stored); got != r.public {
			t.Errorf("PublicRelationKey(%q) = %q, want %q", r.stored, got, r.public)
		}
		if got := StoredRelationKey(r.public); got != r.stored {
			t.Errorf("StoredRelationKey(%q) = %q, want %q", r.public, got, r.stored)
		}
		if got := StoredRelationKey(r.stored); got != r.stored {
			t.Errorf("StoredRelationKey(%q) = %q, want unchanged", r.stored, got)
		}
	}
	if got := PublicRelationKey("weight"); got != "weight" {
		t.Errorf("PublicRelationKey(weight) = %q, want unchanged", got)
	}
	if got := StoredRelationKey("weight"); got != "weight" {
		t.Errorf("StoredRelationKey(weight) = %q, want unchanged", got)
	}
}

func TestKeyAliasesArePerEntityType(t *testing.T) {
	cases := []struct {
		entityType, key, wantPublic string
	}{
		{"network.interface", "mac", "network.interface.physical_address"},
		{"network.neighbor", "mac", "toise.mac"},
		{"host", "mac", "mac"},
		{"network.neighbor", "mtu", "mtu"},
		{"network.interface", "vmid", "vmid"},
		{"compute.vm", "oper_state", "oper_state"},
	}
	for _, c := range cases {
		if got := PublicKey(c.entityType, c.key); got != c.wantPublic {
			t.Errorf("PublicKey(%q, %q) = %q, want %q", c.entityType, c.key, got, c.wantPublic)
		}
		if got := StoredKey(c.entityType, c.wantPublic); got != c.key {
			t.Errorf("StoredKey(%q, %q) = %q, want %q", c.entityType, c.wantPublic, got, c.key)
		}
	}
	// A new spelling declared for one type is not an alias on another.
	if got := StoredKey("host", "toise.mac"); got != "toise.mac" {
		t.Errorf("StoredKey(host, toise.mac) = %q, want unchanged", got)
	}
	if got := StoredKey("network.interface", "toise.mac"); got != "toise.mac" {
		t.Errorf("StoredKey(network.interface, toise.mac) = %q, want unchanged", got)
	}
}

func TestKeyAliasesUnknownKeysUnchanged(t *testing.T) {
	for _, k := range []string{"", "host.id", "status", "something.else"} {
		if got := PublicKey("network.interface", k); got != k {
			t.Errorf("PublicKey(%q) = %q, want unchanged", k, got)
		}
		if got := StoredKey("network.interface", k); got != k {
			t.Errorf("StoredKey(%q) = %q, want unchanged", k, got)
		}
	}
}

func sv(k, v string) KeyValue { return KeyValue{Key: k, Value: StringValue(v)} }

func TestNormalizeKVsRenamesAndKeepsOrder(t *testing.T) {
	in := []KeyValue{
		sv("network.interface.operational_state", "up"),
		sv("status", "ok"),
		sv("mtu", "1500"),
		sv("network.interface.bandwidth", "1000"),
	}
	got := NormalizeKVs("network.interface", in)
	want := []string{"oper_state", "status", "mtu", "speed"}
	if len(got) != len(want) {
		t.Fatalf("len = %d, want %d: %+v", len(got), len(want), got)
	}
	for i, w := range want {
		if got[i].Key != w {
			t.Errorf("got[%d].Key = %q, want %q", i, got[i].Key, w)
		}
	}
	if v := got[0].Value.Str(); v != "up" {
		t.Errorf("value of renamed key = %q, want up", v)
	}
}

func TestNormalizeKVsNewSpellingWinsWhenBothPresent(t *testing.T) {
	for _, order := range [][]KeyValue{
		{sv("oper_state", "up"), sv("network.interface.operational_state", "down")},
		{sv("network.interface.operational_state", "down"), sv("oper_state", "up")},
	} {
		got := NormalizeKVs("network.interface", order)
		if len(got) != 1 {
			t.Fatalf("both spellings must collapse to one key, got %+v", got)
		}
		if v := got[0].Value.Str(); got[0].Key != "oper_state" || v != "down" {
			t.Errorf("got %s=%s, want oper_state=down (new spelling wins)", got[0].Key, v)
		}
	}
}

func TestNormalizeKVsLeavesOtherTypesAlone(t *testing.T) {
	in := []KeyValue{sv("toise.mac", "aa:bb"), sv("mac", "cc:dd")}
	got := NormalizeKVs("host", in)
	if len(got) != 2 || got[0].Key != "toise.mac" || got[1].Key != "mac" {
		t.Errorf("host kvs must be unchanged, got %+v", got)
	}
}

func TestKeyAliasesTableHasExactlyElevenRows(t *testing.T) {
	got := KeyAliases()
	if len(got) != len(wantAliasRows) {
		t.Fatalf("KeyAliases() has %d rows, want %d", len(got), len(wantAliasRows))
	}
	key := func(t, s, p string) string { return t + "|" + s + "|" + p }
	var have, want []string
	for _, a := range got {
		have = append(have, key(a.EntityType, a.Stored, a.Public))
	}
	for _, r := range wantAliasRows {
		want = append(want, key(r.entityType, r.stored, r.public))
	}
	sort.Strings(have)
	sort.Strings(want)
	for i := range want {
		if have[i] != want[i] {
			t.Errorf("row %d = %q, want %q", i, have[i], want[i])
		}
	}
}

func TestTypeAliasBothDirections(t *testing.T) {
	cases := []struct{ in, public, stored string }{
		{"pod", "k8s.pod", "pod"},
		{"k8s.pod", "k8s.pod", "pod"},
		{"host", "host", "host"},
		{"network.interface", "network.interface", "network.interface"},
		{"", "", ""},
	}
	for _, c := range cases {
		if got := PublicType(c.in); got != c.public {
			t.Errorf("PublicType(%q) = %q, want %q", c.in, got, c.public)
		}
		if got := StoredType(c.in); got != c.stored {
			t.Errorf("StoredType(%q) = %q, want %q", c.in, got, c.stored)
		}
	}
}

func TestKeyAliasesAreLookedUpWithTheStoredType(t *testing.T) {
	// The per-type table is keyed by the stored type; a public type name
	// must never be needed to resolve a key.
	if got := PublicKey(StoredType("pod"), "mac"); got != "mac" {
		t.Errorf("PublicKey(pod, mac) = %q, want unchanged", got)
	}
}
