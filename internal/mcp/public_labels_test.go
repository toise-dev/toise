package mcp

import (
	"context"
	"strings"
	"testing"

	"github.com/toise-dev/toise/internal/model"
)

func TestLabelUsesPublicTypeAndKeys(t *testing.T) {
	cases := []struct {
		name string
		e    model.Entity
		want string
		not  string
	}{
		{"neighbor", model.Entity{Type: "network.neighbor", Identity: []model.KeyValue{{Key: "mac", Value: model.StringValue("aa:bb")}}}, "toise.mac=aa:bb", " mac="},
		{"vm", model.Entity{Type: "compute.vm", Identity: []model.KeyValue{{Key: "vmid", Value: model.StringValue("101")}}}, "toise.vmid=101", " vmid="},
		{"pod", model.Entity{Type: "pod", Identity: []model.KeyValue{{Key: "k8s.pod.uid", Value: model.StringValue("p1")}}}, "k8s.pod ", ""},
	}
	for _, c := range cases {
		got := entityOutV(c.e, false, false).Label
		if !strings.Contains(got, c.want) {
			t.Errorf("%s: label = %q, want it to contain %q", c.name, got, c.want)
		}
		if c.not != "" && strings.Contains(got, c.not) {
			t.Errorf("%s: label = %q still shows the stored spelling %q", c.name, got, c.not)
		}
	}
	if got := entityOutV(cases[2].e, false, false).Label; !strings.HasPrefix(got, "k8s.pod") {
		t.Errorf("pod label = %q, want it to start with k8s.pod", got)
	}
}

func TestDescribeTypePublicNamesInTextAndSamples(t *testing.T) {
	g, st := newFixture()
	addPod(g)
	g.entities["01NEIGH"] = model.Entity{ID: "01NEIGH", Type: "network.neighbor",
		Identity: []model.KeyValue{{Key: "mac", Value: model.StringValue("aa:bb")}}}
	s := New(g, st)

	_, pod, err := s.describeType(context.Background(), nil, DescribeTypeInput{Type: "k8s.pod"})
	if err != nil {
		t.Fatalf("describeType k8s.pod: %v", err)
	}
	if !strings.Contains(pod.Description, `"k8s.pod" is an entity type`) {
		t.Errorf("description = %q, want it to name k8s.pod", pod.Description)
	}
	if len(pod.Samples) != 1 || !strings.HasPrefix(pod.Samples[0], "k8s.pod") {
		t.Errorf("samples = %v, want public type", pod.Samples)
	}

	_, nb, err := s.describeType(context.Background(), nil, DescribeTypeInput{Type: "network.neighbor"})
	if err != nil {
		t.Fatalf("describeType neighbor: %v", err)
	}
	if len(nb.Samples) != 1 || !strings.Contains(nb.Samples[0], "toise.mac=") {
		t.Errorf("samples = %v, want public key toise.mac", nb.Samples)
	}
	if !strings.Contains(nb.Description, "toise.mac") || strings.Contains(nb.Description, " mac") {
		t.Errorf("description = %q, want identified by toise.mac", nb.Description)
	}
}
