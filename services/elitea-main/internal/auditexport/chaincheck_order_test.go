package auditexport

import (
	"slices"
	"testing"
)

// The findings of a batch are recorded earliest first per partition, so the
// first break of a partition is the one recorded and signalled, whatever
// order the batch (or the epoch map) produced them in.
func TestChainFindingsAreRecordedEarliestFirst(t *testing.T) {
	key := func(p string, epoch, seq int64) chainFinding {
		return chainFinding{key: chainKey{partition: p, epoch: epoch, seq: seq}, status: chainStateBroken}
	}
	got := []chainFinding{key("7", 3, 1), key("0", 0, 9), key("7", 2, 5), key("7", 2, 1), key("0", 0, 4)}
	slices.SortFunc(got, compareFindings)
	want := []chainFinding{key("0", 0, 4), key("0", 0, 9), key("7", 2, 1), key("7", 2, 5), key("7", 3, 1)}
	if !slices.Equal(got, want) {
		t.Fatalf("order = %v, want %v", got, want)
	}

	// Recorded in that order, the later break of a partition is skipped.
	state := &chainState{broken: map[string]chainKey{}, unverifiable: map[chainKey]chainKey{}}
	var recorded []chainKey
	for _, f := range got {
		if state.brokenAt(f.key) {
			continue
		}
		recorded = append(recorded, f.key)
		state.add(f)
	}
	if len(recorded) != 2 || recorded[0].seq != 4 || recorded[1] != (chainKey{partition: "7", epoch: 2, seq: 1}) {
		t.Fatalf("recorded %v, want the first break of each partition", recorded)
	}
}
