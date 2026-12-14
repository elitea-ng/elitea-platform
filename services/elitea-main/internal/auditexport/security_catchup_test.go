package auditexport

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
)

func chained(partition string, seq int64) Event {
	return Event{EventID: partition + ":" + string(rune('a'+seq)), Source: SourceSecurityAudit,
		Chain: &Chain{Partition: partition, Sequence: seq}}
}

// Issue 3628: an outbox batch reaches a sink only when it continues the
// sink's positions. Events the sink settled are skipped; an event above the
// next position of its partition (rows exported while the sink was not
// served) defers the whole batch for that sink to the catch-up; a
// partition the sink holds no position on is left to its filter.
func TestAfterPositionsDefersASinkBehindTheBatch(t *testing.T) {
	pos := map[string]securityPosition{"7": {lastID: 4}, "8": {lastID: 0}}
	got, err := afterPositions(pos, []Event{chained("7", 3), chained("7", 5), chained("8", 1), chained("9", 6), chained("7", 6)})
	if err != nil {
		t.Fatalf("a contiguous batch: %v", err)
	}
	var seqs []int64
	for _, e := range got {
		seqs = append(seqs, e.Chain.Sequence)
	}
	if !slices.Equal(seqs, []int64{5, 1, 6, 6}) {
		t.Fatalf("kept sequences %v, want 5 1 6 (partition 9) 6", seqs)
	}
	if _, err := afterPositions(pos, []Event{chained("7", 5), chained("8", 2)}); !errors.Is(err, errSinkBehind) {
		t.Fatalf("a batch above a position: %v, want errSinkBehind", err)
	}
	if _, err := afterPositions(pos, []Event{chained("7", 5), chained("7", 7)}); !errors.Is(err, errSinkBehind) {
		t.Fatalf("a gap inside the batch: %v, want errSinkBehind", err)
	}
}

// A dead-lettered record keeps its chain position in the per-sink batch
// (undecodablePlaceholder), so the hole it leaves is not read as a sink
// behind the batch, which would defer every sink to the catch-up.
func TestADeadLetteredRecordKeepsItsChainPosition(t *testing.T) {
	record := securityaudit.Record{Seq: 99, PartitionKey: "7", PartitionSeq: 12, EventID: "dead", Event: []byte("{")}
	placeholder := undecodablePlaceholder(record)
	if placeholder.Chain == nil || placeholder.Chain.Partition != "7" || placeholder.Chain.Sequence != 12 {
		t.Fatalf("placeholder chain %+v", placeholder.Chain)
	}
	if err := checkSecurityChains([]Event{placeholder}); err != nil {
		t.Fatalf("the placeholder's chain position: %v", err)
	}
	pos := map[string]securityPosition{"7": {lastID: 10}}
	got, err := afterPositions(pos, []Event{chained("7", 11), placeholder, chained("7", 13)})
	if err != nil || len(got) != 3 {
		t.Fatalf("a batch with a dead-lettered record: %d events, %v", len(got), err)
	}
	if _, err := afterPositions(pos, []Event{chained("7", 11), chained("7", 13)}); !errors.Is(err, errSinkBehind) {
		t.Fatalf("without the placeholder the hole reads as behind: %v", err)
	}
}

// A sink served for the first time on a replica is given its partitions at
// once; after that, once per catchUpEnsureInterval.
func TestCatchUpEnsureIsDuePerSink(t *testing.T) {
	var s catchUpState
	now := time.Unix(1_000_000, 0)
	if due := s.ensureDue([]string{"a"}, now); !slices.Equal(due, []string{"a"}) {
		t.Fatalf("first pass: %v", due)
	}
	// A pass that failed claimed nothing: it is due again at once.
	if due := s.ensureDue([]string{"a"}, now.Add(time.Second)); !slices.Equal(due, []string{"a"}) {
		t.Fatalf("after a failed pass: %v, want a again", due)
	}
	s.markEnsured([]string{"a"}, now)
	if due := s.ensureDue([]string{"a", "b"}, now.Add(time.Second)); !slices.Equal(due, []string{"b"}) {
		t.Fatalf("a newly served sink: %v, want b only", due)
	}
	s.markEnsured([]string{"b"}, now.Add(time.Second))
	if due := s.ensureDue([]string{"a", "b"}, now.Add(catchUpEnsureInterval)); !slices.Equal(due, []string{"a"}) {
		t.Fatalf("after the interval: %v, want a", due)
	}
	var none *catchUpState
	if due := none.ensureDue([]string{"a"}, now); !slices.Equal(due, []string{"a"}) {
		t.Fatalf("no state: %v", due)
	}
}
