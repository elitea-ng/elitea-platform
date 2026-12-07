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
	state := &chainState{broken: map[string][]brokenSpan{}, unverifiable: map[chainKey]chainKey{}}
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

// ADR-0058 E4.15a (issue 2571): a re-anchored break marks the events from
// the break to the acknowledged position and none after it; a break after
// the re-anchor is recorded again and marks from its own position.
func TestAReanchoredBreakStopsMarkingAfterTheAcknowledgedPosition(t *testing.T) {
	at := func(seq int64) chainKey { return chainKey{partition: "0", seq: seq} }
	state := &chainState{broken: map[string][]brokenSpan{}, unverifiable: map[chainKey]chainKey{}}
	ack := at(7)
	state.addBroken(at(4), &ack)
	for seq, want := range map[int64]string{3: "", 4: "broken_since=4", 7: "broken_since=4", 8: "", 20: ""} {
		if got := state.status(at(seq)); got != want {
			t.Fatalf("sequence %d: %q, want %q", seq, got, want)
		}
	}
	// Inside the acknowledged span: no new break. After it: a new one.
	if !state.brokenAt(at(6)) {
		t.Fatal("a finding inside the acknowledged span would record a second break")
	}
	if state.brokenAt(at(9)) {
		t.Fatal("a finding after the re-anchor is not recorded")
	}
	state.add(chainFinding{key: at(9), status: chainStateBroken})
	for seq, want := range map[int64]string{5: "broken_since=4", 8: "", 9: "broken_since=9", 30: "broken_since=9"} {
		if got := state.status(at(seq)); got != want {
			t.Fatalf("after the new break, sequence %d: %q, want %q", seq, got, want)
		}
	}
	// On the signal ledger the span crosses epochs.
	led := func(epoch, seq int64) chainKey { return chainKey{partition: "3", epoch: epoch, seq: seq} }
	ackLed := led(3, 2)
	state.addBroken(led(2, 5), &ackLed)
	if state.status(led(3, 1)) != "broken_since=5" || state.status(led(3, 3)) != "" || state.status(led(2, 4)) != "" {
		t.Fatal("an acknowledged span across epochs marks the wrong rows")
	}
}
