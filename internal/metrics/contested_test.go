package metrics

import (
	"net/http"
	"strings"
	"testing"
)

func TestNewContestedDisplayNamesAllTenants(t *testing.T) {
	counts := func() map[string]int {
		return map[string]int{"t1": 2, "t2": 0}
	}
	h := ScopedHandler(func(*http.Request) (string, bool) { return "", true },
		NewCollector(fakeGraph{}, fakeStore{}, "1.2.3", "abc123"),
		NewContestedDisplayNames(counts),
	)
	body := scrape(t, h)
	for _, line := range []string{
		`toise_entities_display_name_contested{tenant="t1"} 2`,
		`toise_entities_display_name_contested{tenant="t2"} 0`,
	} {
		if !strings.Contains(body, line) {
			t.Errorf("missing %q in scrape output:\n%s", line, body)
		}
	}
}

func TestNewContestedDisplayNamesScopedTenant(t *testing.T) {
	counts := func() map[string]int {
		return map[string]int{"t1": 2, "t2": 0}
	}
	h := ScopedHandler(func(*http.Request) (string, bool) { return "t1", false },
		NewCollector(fakeGraph{}, fakeStore{}, "1.2.3", "abc123"),
		NewContestedDisplayNames(counts),
	)
	body := scrape(t, h)
	if strings.Contains(body, `tenant="t2"`) {
		t.Errorf("scrape output contains t2 series:\n%s", body)
	}
	if !strings.Contains(body, `toise_entities_display_name_contested{tenant="t1"} 2`) {
		t.Errorf("missing t1 series in scrape output:\n%s", body)
	}
}

func TestNewContestedDisplayNamesNilCounts(t *testing.T) {
	h := ScopedHandler(func(*http.Request) (string, bool) { return "", true },
		NewCollector(fakeGraph{}, fakeStore{}, "1.2.3", "abc123"),
		NewContestedDisplayNames(nil),
	)
	body := scrape(t, h)
	if strings.Contains(body, "toise_entities_display_name_contested") {
		t.Errorf("scrape output contains contested series:\n%s", body)
	}
}
