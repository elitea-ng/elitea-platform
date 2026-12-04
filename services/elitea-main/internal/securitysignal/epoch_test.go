package securitysignal

import (
	"testing"
	"time"
)

// The platform partition opens a new epoch after a week and a project
// partition after a calendar month; a write one second before the boundary
// stays in the old epoch, a write at the boundary rotates.
func TestEpochRotationDue(t *testing.T) {
	start := time.Date(2026, 12, 4, 9, 30, 0, 0, time.UTC)
	for _, c := range []struct {
		name      string
		partition string
		boundary  time.Time
	}{
		{"platform, a week", PlatformPartition, start.Add(7 * 24 * time.Hour)},
		{"project, a month", "42", time.Date(2027, 1, 4, 9, 30, 0, 0, time.UTC)},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := EpochBoundary(c.partition, start); !got.Equal(c.boundary) {
				t.Fatalf("boundary %s, want %s", got, c.boundary)
			}
			if EpochRotationDue(c.partition, start, c.boundary.Add(-time.Second)) {
				t.Error("a write one second before the boundary rotated")
			}
			if !EpochRotationDue(c.partition, start, c.boundary) {
				t.Error("a write at the boundary did not rotate")
			}
			if !EpochRotationDue(c.partition, start, c.boundary.Add(time.Hour)) {
				t.Error("a write after the boundary did not rotate")
			}
		})
	}
	// A week is not enough for a project partition.
	if EpochRotationDue("42", start, start.Add(7*24*time.Hour)) {
		t.Error("a project partition rotated after a week")
	}
	// A month follows the calendar: February is shorter.
	feb := time.Date(2027, 2, 1, 0, 0, 0, 0, time.UTC)
	if got := EpochBoundary("42", feb); !got.Equal(time.Date(2027, 3, 1, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("February boundary %s", got)
	}
	// The boundary is taken in UTC whatever zone the start is read in.
	toronto, err := time.LoadLocation("America/Toronto")
	if err != nil {
		t.Skip(err)
	}
	if got := EpochBoundary("42", start.In(toronto)); !got.Equal(time.Date(2027, 1, 4, 9, 30, 0, 0, time.UTC)) {
		t.Errorf("boundary from a Toronto time %s", got)
	}
	// An empty epoch (no first row) never rotates.
	if EpochRotationDue(PlatformPartition, time.Time{}, start) {
		t.Error("an epoch with no first row rotated")
	}
}
