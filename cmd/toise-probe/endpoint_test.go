package main

import (
	"bytes"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/collector/pdata/plog"

	"github.com/toise-dev/toise/internal/model"
)

var updateProbeFixture = flag.Bool("update-probe-fixture", false, "regenerate internal/ingest/testdata/probe/endpoint.json")

const probeFixture = "../../internal/ingest/testdata/probe/endpoint.json"

func TestEndpointFixtureCurrent(t *testing.T) {
	logs := buildLogs("toise-probe-endpoint", endpointTopology("toise-probe-endpoint"), nil, 30*time.Second, time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC))
	want, err := (&plog.JSONMarshaler{}).MarshalLogs(logs)
	if err != nil {
		t.Fatalf("marshal logs: %v", err)
	}

	if *updateProbeFixture {
		if mkErr := os.MkdirAll(filepath.Dir(probeFixture), 0o755); mkErr != nil {
			t.Fatalf("create fixture directory: %v", mkErr)
		}
		if wErr := os.WriteFile(probeFixture, want, 0o644); wErr != nil {
			t.Fatalf("write fixture: %v", wErr)
		}
	}

	got, err := os.ReadFile(probeFixture)
	if err != nil {
		t.Fatalf("read fixture (regenerate with -update-probe-fixture): %v", err)
	}
	if !bytes.Equal(got, want) {
		t.Fatal("fixture stale, regenerate with -update-probe-fixture")
	}
}

func TestEndpointTopologyDependsOn(t *testing.T) {
	topo := endpointTopology("p")

	workloadID := id("service.instance.id", "orders-api-1")
	wantEndpoint := map[string]any{
		"server.address":    "10.0.2.10",
		"server.port":       "5432",
		"network.transport": "tcp",
	}

	found := false
	for _, h := range topo.relOrder {
		r := topo.rels[h]
		if r.typ != model.RelDependsOn {
			continue
		}
		if !sameID(r.fromID, workloadID) {
			continue
		}
		if r.fromType != model.TypeServiceInstance || r.toType != model.TypeNetworkEndpoint {
			t.Fatalf("depends_on endpoints types = %s -> %s, want service.instance -> network.endpoint", r.fromType, r.toType)
		}
		if !sameID(r.toID, wantEndpoint) {
			t.Fatalf("depends_on target = %v, want %v", r.toID, wantEndpoint)
		}
		for _, v := range r.toID {
			if _, ok := v.(string); !ok {
				t.Errorf("depends_on identity value %v is %T, want string", v, v)
			}
		}
		found = true
	}
	if !found {
		t.Fatal("no depends_on relation from orders-api-1 to a network.endpoint")
	}

	// The endpoint must also exist as state, not just as a relation target.
	epState := false
	for _, h := range topo.order {
		if e := topo.ents[h]; e.typ == model.TypeNetworkEndpoint && sameID(e.id, wantEndpoint) {
			epState = true
		}
	}
	if !epState {
		t.Error("network.endpoint is not emitted as entity state")
	}
}

func TestEndpointTopologyListenerRunsOnServer(t *testing.T) {
	topo := endpointTopology("p")
	listenerID := id("service.endpoint", "srv-db-1:5432/tcp")
	srvHost := id("host.id", "srv-db-1")

	found := false
	for _, h := range topo.relOrder {
		r := topo.rels[h]
		if r.typ == model.RelRunsOn && sameID(r.fromID, listenerID) {
			if !sameID(r.toID, srvHost) {
				t.Fatalf("listener runs_on %v, want %v", r.toID, srvHost)
			}
			found = true
		}
	}
	if !found {
		t.Error("listener has no runs_on relation to srv-db-1")
	}
}

func TestEndpointTopologyAddressInterfaceHostChain(t *testing.T) {
	topo := endpointTopology("p")
	addr := id("network.address", "10.0.2.10")
	iface := id("host.id", "srv-db-1", "interface.name", "eth0")
	srvHost := id("host.id", "srv-db-1")

	var bound, hasIface bool
	for _, h := range topo.relOrder {
		r := topo.rels[h]
		if r.typ == model.RelBoundTo && sameID(r.fromID, addr) && sameID(r.toID, iface) {
			bound = true
		}
		if r.typ == model.RelHasInterface && sameID(r.fromID, srvHost) && sameID(r.toID, iface) {
			hasIface = true
		}
	}
	if !bound {
		t.Error("address 10.0.2.10 is not bound_to interface eth0")
	}
	if !hasIface {
		t.Error("host srv-db-1 does not have_interface eth0")
	}
}

func TestPickScenarioUnknownRejected(t *testing.T) {
	_, _, err := pickScenario("bogus", 1, 0)
	if err == nil {
		t.Fatal("pickScenario accepted an unknown scenario")
	}
	for _, want := range []string{"narrative", "fabric", "endpoint"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not name allowed value %q", err, want)
		}
	}
}

func TestPickScenarioSelection(t *testing.T) {
	if _, step, err := pickScenario("endpoint", 1, 0); err != nil || step == nil {
		t.Errorf("endpoint scenario: step set=%t err=%v", step != nil, err)
	}
	if build, _, err := pickScenario("narrative", 4, 2); err != nil || build("p").hosts != 4 {
		t.Errorf("narrative with hosts>1 should build a fabric, err=%v", err)
	}
	if build, _, err := pickScenario("narrative", 1, 0); err != nil || build("p").hosts != 0 {
		t.Errorf("narrative with hosts==1 should build the narrative topology, err=%v", err)
	}
}

func TestCheckTokenTransport(t *testing.T) {
	cases := []struct {
		addr    string
		tls     bool
		token   string
		wantErr bool
	}{
		{"toise.example:4317", false, "", false},
		{"toise.example:4317", true, "secret", false},
		{"127.0.0.1:4317", false, "secret", false},
		{"[::1]:4317", false, "secret", false},
		{"localhost:4317", false, "secret", false},
		{"toise.example:4317", false, "secret", true},
		{"10.0.0.5:4317", false, "secret", true},
	}
	for _, c := range cases {
		err := checkTokenTransport(c.addr, c.tls, c.token)
		if (err != nil) != c.wantErr {
			t.Errorf("checkTokenTransport(%q, %t, token set=%t) err=%v, want error %t", c.addr, c.tls, c.token != "", err, c.wantErr)
		}
		if err != nil && strings.Contains(err.Error(), c.token) {
			t.Errorf("error message leaks the token: %v", err)
		}
	}
}
