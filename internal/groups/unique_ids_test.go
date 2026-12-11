package groups

import (
	"math/rand/v2"
	"reflect"
	"testing"
)

type uniqueStreamer struct {
	*sliceStreamer
}

func (uniqueStreamer) UniqueEntityIDs() bool { return true }

func TestUniqueIDFastPathMatchesReference(t *testing.T) {
	opts := []Options{
		{Key: "k"},
		{Key: "k", Inherit: true},
		{Key: "k", Inherit: true, Include: map[string]struct{}{"host": {}, "container": {}}},
		{Key: "k", Inherit: true, Exclude: map[string]struct{}{"process": {}}},
	}
	for seed := uint64(0); seed < 200; seed++ {
		rnd := rand.New(rand.NewPCG(seed, seed))
		entities, relations := randomGraph(rnd)
		for _, opt := range opts {
			want := referenceSummarize(entities, relations, opt)
			got := SummarizeStream(uniqueStreamer{newSliceStreamer(t, entities, relations)}, opt)
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("seed %d, opt %+v: got %+v, want %+v", seed, opt, got, want)
			}
		}
	}
}
