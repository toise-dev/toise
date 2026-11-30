package metrics

import (
	"net/http"
	"strings"
	"testing"
)

func artifactTypesCounts() map[string]map[string]int {
	return map[string]map[string]int{
		"t1": {"deb": 5, "rpm": 1, "snap": 2, "winget": 1, "pkgsrc": 3, "": 1},
		"t2": {},
	}
}

func TestArtifactTypesSeries(t *testing.T) {
	h := ScopedHandler(func(*http.Request) (string, bool) { return "", true },
		NewCollector(fakeGraph{}, fakeStore{}, "1.2.3", "abc123"),
		NewArtifactTypes(artifactTypesCounts))
	body := scrape(t, h)

	for _, line := range []string{
		`toise_host_software_entities{tenant="t1"} 13`,
		`toise_host_software_entities{tenant="t2"} 0`,
		`toise_host_software_artifact_type_outside_list{artifact_type="snap",tenant="t1"} 2`,
		`toise_host_software_artifact_type_outside_list{artifact_type="flatpak",tenant="t1"} 0`,
		`toise_host_software_artifact_type_outside_list{artifact_type="winget",tenant="t1"} 1`,
		`toise_host_software_artifact_type_outside_list{artifact_type="other",tenant="t1"} 4`,
		`toise_host_software_artifact_type_outside_list{artifact_type="snap",tenant="t2"} 0`,
		`toise_host_software_artifact_type_outside_list{artifact_type="flatpak",tenant="t2"} 0`,
		`toise_host_software_artifact_type_outside_list{artifact_type="winget",tenant="t2"} 0`,
		`toise_host_software_artifact_type_outside_list{artifact_type="other",tenant="t2"} 0`,
	} {
		if !strings.Contains(body, line) {
			t.Errorf("body does not contain %q", line)
		}
	}
	for _, bad := range []string{`artifact_type="deb"`, `artifact_type="pkgsrc"`, `artifact_type=""`} {
		if strings.Contains(body, bad) {
			t.Errorf("body contains %q", bad)
		}
	}
}

func TestArtifactTypesScopedPerTenant(t *testing.T) {
	h := ScopedHandler(func(*http.Request) (string, bool) { return "t1", false },
		NewCollector(fakeGraph{}, fakeStore{}, "1.2.3", "abc123"),
		NewArtifactTypes(artifactTypesCounts))
	body := scrape(t, h)

	if !strings.Contains(body, `toise_host_software_entities{tenant="t1"} 13`) {
		t.Error("scoped body missing t1 entities series")
	}
	if !strings.Contains(body, `toise_host_software_artifact_type_outside_list{artifact_type="snap",tenant="t1"} 2`) {
		t.Error("scoped body missing t1 artifact type series")
	}
	if strings.Contains(body, `tenant="t2"`) {
		t.Error("scoped body contains tenant t2")
	}
}

func TestArtifactTypesNilSource(t *testing.T) {
	h := ScopedHandler(func(*http.Request) (string, bool) { return "", true },
		NewCollector(fakeGraph{}, fakeStore{}, "1.2.3", "abc123"),
		NewArtifactTypes(nil))
	body := scrape(t, h)

	if strings.Contains(body, "toise_host_software_") {
		t.Error("body contains toise_host_software_ series with nil source")
	}
}
