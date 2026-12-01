package conformance

import (
	"strings"
	"testing"

	"go.opentelemetry.io/collector/pdata/plog"
)

// TestFrozenVocabularyAppliesToNewSpellings checks that the same frozen value sets apply to the new key spellings.
func TestFrozenVocabularyAppliesToNewSpellings(t *testing.T) {
	tests := []struct {
		key  string
		good string
		bad  string
	}{
		{"network.interface.operational_state", "lower_layer_down", "lowerLayerDown"},
		{"network.interface.admin_state", "testing", "enabled"},
		{"toise.duplex", "full", "auto"},
	}
	for _, tt := range tests {
		for _, val := range frozenValues(tt.key) {
			if probs := Check(vocabRecord(tt.key, val)); hasIssueMentioning(probs, tt.key) {
				t.Errorf("%s = %q: unexpected problem %v", tt.key, val, probs)
			}
		}
		probs := Check(vocabRecord(tt.key, tt.bad))
		if len(probs) == 0 {
			t.Errorf("%s = %q: expected a problem", tt.key, tt.bad)
			continue
		}
		found := false
		for _, p := range probs {
			if !p.Advisory && strings.Contains(p.Issue, tt.key) && strings.Contains(p.Issue, tt.bad) {
				found = true
			}
		}
		if !found {
			t.Errorf("%s = %q: expected non-advisory problem mentioning %q and the value; got %v", tt.key, tt.bad, tt.key, probs)
		}
	}
}

func frozenValues(key string) []string {
	switch key {
	case "network.interface.operational_state":
		return []string{"up", "down", "testing", "unknown", "dormant", "not_present", "lower_layer_down"}
	case "network.interface.admin_state":
		return []string{"up", "down", "testing"}
	case "toise.duplex":
		return []string{"full", "half", "unknown"}
	}
	return nil
}

func hasIssueMentioning(probs []Problem, substr string) bool {
	for _, p := range probs {
		if strings.Contains(p.Issue, substr) {
			return true
		}
	}
	return false
}

// TestMACRenderingAppliesToNewSpellings checks the MAC rendering rule on the new key spellings.
func TestMACRenderingAppliesToNewSpellings(t *testing.T) {
	tests := []struct {
		entityType string
		place      string // "id" or "description"
		key        string
	}{
		{"network.neighbor", "id", "toise.mac"},
		{"network.interface", "description", "network.interface.physical_address"},
	}
	for _, tt := range tests {
		for _, value := range []string{"AA-BB-CC-DD-EE-FF", "aa:bb:cc:dd:ee:ff"} {
			logs := plog.NewLogs()
			lr := logs.ResourceLogs().AppendEmpty().ScopeLogs().AppendEmpty().LogRecords().AppendEmpty()
			lr.SetEventName("entity.state")
			a := lr.Attributes()
			a.PutStr("entity.type", tt.entityType)
			if tt.place == "id" {
				a.PutEmptyMap("entity.id").PutStr(tt.key, value)
			} else {
				a.PutEmptyMap("entity.id").PutStr("network.interface.name", "eth0")
				a.PutEmptyMap("entity.description").PutStr(tt.key, value)
			}
			probs := Check(logs)
			flagged := false
			for _, p := range probs {
				if strings.Contains(p.Issue, "IEEE RA hexadecimal") {
					flagged = true
				}
			}
			if value == "AA-BB-CC-DD-EE-FF" && flagged {
				t.Errorf("%s %s = %q: unexpectedly flagged: %v", tt.entityType, tt.key, value, probs)
			}
			if value == "aa:bb:cc:dd:ee:ff" && !flagged {
				t.Errorf("%s %s = %q: expected MAC rendering problem, got %v", tt.entityType, tt.key, value, probs)
			}
		}
	}
}

// TestSameAsBeliefAcceptsNewSpellings checks that checkSameAsBelief handles the new relationship attribute keys.
func TestSameAsBeliefAcceptsNewSpellings(t *testing.T) {
	build := func(confidence float64, basis string) plog.Logs {
		logs := plog.NewLogs()
		lr := logs.ResourceLogs().AppendEmpty().ScopeLogs().AppendEmpty().LogRecords().AppendEmpty()
		lr.SetEventName("entity.state")
		a := lr.Attributes()
		a.PutStr("entity.type", "host")
		a.PutEmptyMap("entity.id").PutStr("host.id", "11111111-2222-3333-4444-555555555555")
		rel := a.PutEmptySlice("entity.relationships").AppendEmpty().SetEmptyMap()
		rel.PutStr("relationship.type", "same_as")
		rel.PutStr("entity.type", "host")
		rel.PutEmptyMap("entity.id").PutStr("host.id", "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee")
		rel.PutDouble("toise.relationship.confidence", confidence)
		rel.PutStr("toise.relationship.basis", basis)
		return logs
	}

	probs := Check(build(1.0, "lldp_chassis"))
	for _, p := range probs {
		if strings.Contains(p.Issue, "has no confidence") || strings.Contains(p.Issue, "has no basis") {
			t.Errorf("same_as with new spellings: unexpected problem %q", p.Issue)
		}
	}

	probs = Check(build(1.7, "lldp_chassis"))
	found := false
	for _, p := range probs {
		if strings.Contains(p.Issue, "outside [0,1]") {
			found = true
		}
	}
	if !found {
		t.Errorf("same_as confidence 1.7: expected problem mentioning outside [0,1]; got %v", probs)
	}
}

// TestBothSpellingsOnOneRecord pins that a value cannot escape a check by
// traveling under the spelling that is not looked at first.
func TestBothSpellingsOnOneRecord(t *testing.T) {
	ld := vocabRecord("oper_state", "up")
	desc, _ := ld.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0).Attributes().Get("entity.description")
	desc.Map().PutStr("network.interface.operational_state", "bogus")
	var hit bool
	for _, p := range Check(ld) {
		if strings.Contains(p.Issue, "network.interface.operational_state") && strings.Contains(p.Issue, "bogus") && !p.Advisory {
			hit = true
		}
	}
	if !hit {
		t.Error("a bad value under the new spelling passed because the historic spelling was valid")
	}
}
