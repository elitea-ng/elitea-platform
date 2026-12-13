package auditexport

import (
	"testing"
	"time"
)

// ADR-0058 E4.15b (issue 2665): the no_checkpoint_receiver entry holds with
// no sink that receives checkpoints, and not with one. Checkpoints are never
// filtered, so any enabled, served, healthy sink receives them while the
// signing key is present.
func TestCheckpointReceiverPosture(t *testing.T) {
	for _, tc := range []struct {
		name       string
		sinks      []CheckpointSink
		signingKey bool
		held       bool
		cause      string
	}{
		{"no sink", nil, true, true, CheckpointReceiverNoSink},
		{"no sink and no key", nil, false, true, CheckpointReceiverNoSink},
		{"a healthy sink", []CheckpointSink{{Name: "siem"}}, true, false, ""},
		{"a healthy sink beside a paused one", []CheckpointSink{{Name: "a", Paused: true}, {Name: "b"}}, true, false, ""},
		{"every sink paused or failing", []CheckpointSink{{Name: "a", Paused: true}, {Name: "b", Failing: true}}, true, true,
			CheckpointReceiverSinksUnhealthy},
		{"a healthy sink but no signing key", []CheckpointSink{{Name: "siem"}}, false, true, CheckpointReceiverNoSigningKey},
	} {
		t.Run(tc.name, func(t *testing.T) {
			entry, held := CheckpointReceiverPosture(tc.sinks, tc.signingKey)
			if held != tc.held {
				t.Fatalf("held %v, want %v", held, tc.held)
			}
			if !held {
				return
			}
			if entry.Reason != PostureNoCheckpointReceive || entry.Detail != tc.cause || entry.Sink != "" {
				t.Fatalf("entry %+v, want %s with cause %s", entry, PostureNoCheckpointReceive, tc.cause)
			}
		})
	}
}

// An export that is not configured serves no sink: the entry holds.
func TestReadPostureOfAnExportThatIsOff(t *testing.T) {
	got, err := ReadPosture(t.Context(), nil, PostureConfig{Off: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Reason != PostureNoCheckpointReceive || got[0].Detail != CheckpointReceiverNoSink {
		t.Fatalf("posture %+v", got)
	}
}

// A failing sink stops counting as a receiver only once it has failed for
// CheckpointFailingFor after its last success: one failed delivery does not
// raise no_checkpoint_receiver.
func TestAFailingSinkStopsReceivingAfterTheWindow(t *testing.T) {
	success := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	if failingReceiver(success.Add(time.Minute), &success) {
		t.Fatal("one failure a minute after a success counts as a lost receiver")
	}
	if !failingReceiver(success.Add(CheckpointFailingFor), &success) {
		t.Fatal("a sink failing for the whole window still counts as a receiver")
	}
	if !failingReceiver(success, nil) {
		t.Fatal("a sink that never delivered counts as a receiver")
	}
}
