package model

import (
	"os"
	"regexp"
	"sort"
	"strings"
	"testing"
)

func identityKeysOf(row semconvRow) []string {
	var keys []string
	for _, k := range strings.Split(row.identity, ",") {
		keys = append(keys, strings.TrimSpace(k))
	}
	return keys
}

func entityWithKeys(typ string, keys []string) Entity {
	var ident []KeyValue
	for _, k := range keys {
		ident = append(ident, KeyValue{Key: k, Value: StringValue("v")})
	}
	return Entity{Type: typ, Identity: ident}
}

func TestSemconvTypesRefuseAnIdentityThatIsNotTheirKeySet(t *testing.T) {
	for _, row := range semconvEntityRows {
		keys := identityKeysOf(row)
		if err := CheckIdentityKeys(row.typ, entityWithKeys(row.typ, keys).Identity); err != nil {
			t.Errorf("%s: its own key set %v refused: %v", row.typ, keys, err)
		}
		if err := CheckIdentityKeys(row.typ, entityWithKeys(row.typ, []string{"not.an.identity.key"}).Identity); err == nil {
			t.Errorf("%s: identity {not.an.identity.key} accepted, want it refused (identity is %v)", row.typ, keys)
		}
		if len(keys) > 1 {
			if err := CheckIdentityKeys(row.typ, entityWithKeys(row.typ, keys[:1]).Identity); err == nil {
				t.Errorf("%s: identity %v accepted, want the full set %v", row.typ, keys[:1], keys)
			}
		}
	}
}

func TestServiceWithServiceIDIsRefused(t *testing.T) {
	if err := CheckIdentityKeys("service", entityWithKeys("service", []string{"service.id"}).Identity); err == nil {
		t.Error("service with {service.id} accepted; the identity of service is {service.name}")
	}
}

func TestSemconvIdentityKeysAgreeWithTheDocumentRowForRow(t *testing.T) {
	raw, err := os.ReadFile("../../docs/data-model/otel-semconv-types.md")
	if err != nil {
		t.Fatal(err)
	}
	_, table, _ := strings.Cut(string(raw), "## Entity types")
	row := regexp.MustCompile("^\\| `([^`]+)` \\| `\\{([^}]*)\\}` \\|")
	seen := map[string]bool{}
	for _, line := range strings.Split(table, "\n") {
		m := row.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		var want []string
		for _, k := range strings.Split(m[2], ",") {
			want = append(want, strings.TrimSpace(k))
		}
		sort.Strings(want)
		got, ok := SemconvIdentityKeys(m[1])
		if !ok || strings.Join(got, ",") != strings.Join(want, ",") {
			t.Errorf("%s: map has %v (present %v), document says %v", m[1], got, ok, want)
		}
		seen[m[1]] = true
	}
	if len(seen) != len(semconvIdentityKeys) {
		t.Errorf("document lists %d types, map holds %d", len(seen), len(semconvIdentityKeys))
	}
}
