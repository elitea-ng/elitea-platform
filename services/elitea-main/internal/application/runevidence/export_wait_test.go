package runevidence

import (
	"context"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"testing"
	"time"
)

// waitSpy records the export wait the record pass hands the store.
type waitSpy struct {
	emptyRunStore
	waits []ExportWait
}

func (s *waitSpy) ExpiredRuns(_ context.Context, _ objectids.ProjectID, _ time.Time, wait ExportWait, _ int) ([]string, error) {
	s.waits = append(s.waits, wait)
	return nil, nil
}

// Expiry before export (ADR-0058 E4.9): the export holds an expired run
// until its step record cutoff minus the grace; a zero grace holds without
// limit.
func TestRecordPassHandsTheStoreTheExportGrace(t *testing.T) {
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		grace time.Duration
		until time.Time
	}{
		{72 * time.Hour, now.Add(-30*24*time.Hour - 72*time.Hour)},
		{0, time.Time{}},
	} {
		spy := &waitSpy{}
		sweeper, err := NewSweeper(memoryPolicies{maxDays: 30}, spy, nil,
			func(context.Context) (bool, error) { return false, nil },
			RetentionConfig{ExportSinks: []string{"webhook"}, ExportGrace: tc.grace}, nil)
		if err != nil {
			t.Fatal(err)
		}
		sweeper.now = func() time.Time { return now }
		if _, err := sweeper.SweepRecords(context.Background()); err != nil {
			t.Fatal(err)
		}
		if len(spy.waits) != 1 || !spy.waits[0].Until.Equal(tc.until) || len(spy.waits[0].Sinks) != 1 {
			t.Fatalf("grace %v: waits %+v, want until %v", tc.grace, spy.waits, tc.until)
		}
	}
}
