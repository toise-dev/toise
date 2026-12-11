package groups

import (
	"math/rand/v2"
	"reflect"
	"testing"
)

type hintedStreamer struct {
	*sliceStreamer
	ents, rels int
}

func (h hintedStreamer) StreamSizes() (entities, relations int) {
	return h.ents, h.rels
}

func TestWrongSizeHintsChangeNothing(t *testing.T) {
	opts := []Options{
		{Key: "k", Inherit: true},
		{Key: "k"},
	}
	for seed := uint64(0); seed < 50; seed++ {
		rnd := rand.New(rand.NewPCG(seed, seed))
		entities, relations := randomGraph(rnd)
		for _, opt := range opts {
			want := referenceSummarize(entities, relations, opt)
			hints := [][2]int{
				{-1, -1},
				{0, 0},
				{1, 1},
				{len(entities), len(relations)},
				{10*len(entities) + 7, 10*len(relations) + 7},
				{len(entities) / 2, 0},
			}
			for _, hint := range hints {
				e, r := hint[0], hint[1]
				got := SummarizeStream(hintedStreamer{newSliceStreamer(t, entities, relations), e, r}, opt)
				if !reflect.DeepEqual(got, want) {
					t.Fatalf("seed %d: hint (%d, %d) opt %+v: got %+v, want %+v", seed, e, r, opt, got, want)
				}
			}
		}
	}
}
