package registry

import (
	"reflect"
	"testing"
	"time"

	"github.com/toise-dev/toise/internal/change"
	"github.com/toise-dev/toise/internal/model"
	"github.com/toise-dev/toise/internal/store"
	"github.com/toise-dev/toise/internal/tenant"
)

func TestOpenStackRebuildsProducerClaimsAfterSnapshot(t *testing.T) {
	dataDir := t.TempDir()
	reg, err := Open(dataDir, store.DefaultConfig(), 0, discard())
	if err != nil {
		t.Fatal(err)
	}
	st, err := reg.For(tenant.Default)
	if err != nil {
		t.Fatal(err)
	}

	seedProducerClaims(t, st)
	requireSharedProducerHost(t, st)

	snapshotStack(t, st)
	if cerr := reg.Close(); cerr != nil {
		t.Fatal(cerr)
	}

	reg, err = Open(dataDir, store.DefaultConfig(), 0, discard())
	if err != nil {
		t.Fatal(err)
	}
	st, err = reg.For(tenant.Default)
	if err != nil {
		t.Fatal(err)
	}

	requireSharedProducerHost(t, st)
	if cerr := reg.Close(); cerr != nil {
		t.Fatal(cerr)
	}
}

func TestOpenStackRebuildsProducerClaimsWithoutSnapshot(t *testing.T) {
	dataDir := t.TempDir()
	reg, err := Open(dataDir, store.DefaultConfig(), 0, discard())
	if err != nil {
		t.Fatal(err)
	}
	st, err := reg.For(tenant.Default)
	if err != nil {
		t.Fatal(err)
	}

	seedProducerClaims(t, st)
	requireSharedProducerHost(t, st)
	if cerr := reg.Close(); cerr != nil {
		t.Fatal(cerr)
	}

	reg, err = Open(dataDir, store.DefaultConfig(), 0, discard())
	if err != nil {
		t.Fatal(err)
	}
	st, err = reg.For(tenant.Default)
	if err != nil {
		t.Fatal(err)
	}

	requireSharedProducerHost(t, st)
	if cerr := reg.Close(); cerr != nil {
		t.Fatal(cerr)
	}
}

func seedProducerClaims(t *testing.T, st *Stack) {
	t.Helper()

	hostIdent := []model.KeyValue{{Key: "host.id", Value: model.StringValue("h-shared")}}
	for _, producer := range []string{"p-a", "p-b"} {
		now := time.Now()
		ident := []model.KeyValue{{Key: "service.instance.id", Value: model.StringValue(producer)}}
		observation := change.EntityObservation{
			Type:      model.TypeServiceInstance,
			Identity:  ident,
			Interval:  time.Hour,
			Producer:  producer,
			EventTime: now,
		}

		_, err := st.Engine.ObserveEntity(observation)
		if err != nil {
			t.Fatal(err)
		}

		_, err = st.Engine.ObserveEntity(change.EntityObservation{
			Type:      model.TypeHost,
			Identity:  hostIdent,
			Interval:  time.Hour,
			Producer:  producer,
			EventTime: now,
		})
		if err != nil {
			t.Fatal(err)
		}

		_, _, err = st.Engine.ObserveRelation(change.RelationObservation{
			Type:      model.RelRunsOn,
			From:      change.EndpointRef{Type: model.TypeServiceInstance, Identity: ident},
			To:        change.EndpointRef{Type: model.TypeHost, Identity: hostIdent},
			Producer:  producer,
			EventTime: now,
		})
		if err != nil {
			t.Fatal(err)
		}

		observation.EventTime = now.Add(time.Second)
		_, err = st.Engine.ObserveEntity(observation)
		if err != nil {
			t.Fatal(err)
		}
	}
}

func requireSharedProducerHost(t *testing.T, st *Stack) {
	t.Helper()
	got := st.Graph.ProducerHostClaims().SharedHost["h-shared"]
	if !reflect.DeepEqual(got, []string{"p-a", "p-b"}) {
		t.Fatalf("SharedHost[h-shared] = %v, want [p-a p-b]", got)
	}
}
