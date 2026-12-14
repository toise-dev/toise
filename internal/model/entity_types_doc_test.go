package model

import (
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

var entityTypeRowRe = regexp.MustCompile("^\\| `([^`]+)` \\|")

var semconvRowRe = regexp.MustCompile("^\\| `([^`]+)` \\| `\\{([^}]*)\\}` \\|$")

func readEntityTypesPage(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "docs", "user-guide", "docs", "entity-types.md"))
	if err != nil {
		t.Fatalf("read page: %v", err)
	}
	return string(data)
}

func sectionRows(t *testing.T, page, start, end string) []string {
	t.Helper()
	i := strings.Index(page, start)
	if i < 0 {
		t.Fatalf("entity types page has no %q heading", start)
	}
	body := page[i+len(start):]
	if end != "" {
		j := strings.Index(body, end)
		if j < 0 {
			t.Fatalf("entity types page has no %q heading after %q", end, start)
		}
		body = body[:j]
	}
	return strings.Split(body, "\n")
}

func rowTypes(lines []string) []string {
	var types []string
	for _, line := range lines {
		m := entityTypeRowRe.FindStringSubmatch(line)
		if m != nil {
			types = append(types, m[1])
		}
	}
	return types
}

// The page is what non-Go producers read, so drift costs them a rejected batch.
func TestEntityTypesPageListsEveryRegisteredType(t *testing.T) {
	page := readEntityTypesPage(t)
	listed := map[string]bool{}
	for _, typ := range rowTypes(sectionRows(t, page, "## Entity types", "## Relation types")) {
		listed[typ] = true
	}
	registered := map[string]bool{}
	for _, typ := range EntityTypes() {
		registered[typ] = true
	}
	var misses []string
	for typ := range registered {
		if !listed[typ] {
			misses = append(misses, typ)
		}
	}
	for typ := range listed {
		if !registered[typ] {
			misses = append(misses, typ)
		}
	}
	sort.Strings(misses)
	for _, typ := range misses {
		t.Errorf("entity types page out of sync for %q (registered=%v listed=%v)", typ, registered[typ], listed[typ])
	}
}

func TestEntityTypesPageListsEveryRelationType(t *testing.T) {
	page := readEntityTypesPage(t)
	section := sectionRows(t, page, "## Relation types", "")
	sectionText := strings.Join(section, "\n")
	listed := map[string]bool{}
	for _, typ := range rowTypes(section) {
		listed[typ] = true
	}
	deprecated := map[string]bool{"routes_via": true, "forwards_to": true, "adjacent_to": true}
	registered := map[string]bool{}
	for _, def := range RelationTypes() {
		registered[def.Type] = true
	}
	var misses []string
	for typ := range registered {
		if deprecated[typ] {
			if !strings.Contains(sectionText, "`"+typ+"`") {
				misses = append(misses, typ)
			}
			if listed[typ] {
				misses = append(misses, typ)
			}
			continue
		}
		if !listed[typ] {
			misses = append(misses, typ)
		}
	}
	for typ := range listed {
		if !registered[typ] {
			misses = append(misses, typ)
		}
	}
	sort.Strings(misses)
	for _, typ := range misses {
		t.Errorf("relation types page out of sync for %q (registered=%v listedAsRow=%v deprecated=%v)", typ, registered[typ], listed[typ], deprecated[typ])
	}
}

func TestEntityTypesPageSemconvIdentities(t *testing.T) {
	page := readEntityTypesPage(t)
	for _, line := range strings.Split(page, "\n") {
		m := semconvRowRe.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		typ := m[1]
		keys, ok := SemconvIdentityKeys(typ)
		if !ok {
			continue
		}
		parts := strings.Split(m[2], ",")
		var pageKeys []string
		for _, p := range parts {
			pageKeys = append(pageKeys, strings.TrimSpace(p))
		}
		if strings.Join(pageKeys, ", ") != strings.Join(keys, ", ") {
			t.Errorf("page identity keys for %q = %q, want %q", typ, pageKeys, keys)
		}
	}
}
