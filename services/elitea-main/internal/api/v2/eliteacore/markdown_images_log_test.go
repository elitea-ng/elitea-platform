package eliteacore

import (
	"testing"
	"time"
)

// The read-failure log of the image host list writes one line a minute and
// counts the rest, so an outage does not write a line per platform settings
// call.
func TestReadFailureLogLetsOneLineThroughPerInterval(t *testing.T) {
	var gate readFailureLog
	start := time.Unix(1_800_000_000, 0)
	if !gate.allow(start) {
		t.Fatal("the first failure is not logged")
	}
	for i := 1; i <= 5; i++ {
		if gate.allow(start.Add(time.Duration(i) * time.Second)) {
			t.Fatalf("failure %d within the interval is logged", i)
		}
	}
	if got := gate.suppressed.Load(); got != 5 {
		t.Fatalf("suppressed = %d, want 5", got)
	}
	if !gate.allow(start.Add(readFailureLogInterval)) {
		t.Fatal("the first failure after the interval is not logged")
	}
}
