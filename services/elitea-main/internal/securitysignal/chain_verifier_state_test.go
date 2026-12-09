package securitysignal

// The verifier's record of full checks (shared 0360) and its pass budget
// (E3.12, issue 2386), over fakes: no database.

import (
	"context"
	"errors"
	"testing"
	"time"
)

// memState is a ChainVerificationState in memory.
type memState struct {
	at      map[string]map[string]time.Time
	absent  bool
	readErr error
}

func newMemState() *memState {
	return &memState{at: map[string]map[string]time.Time{}}
}

func (m *memState) LastFull(_ context.Context, chain string) (map[string]time.Time, bool, error) {
	if m.readErr != nil {
		return nil, false, m.readErr
	}
	if m.absent {
		return nil, false, nil
	}
	out := map[string]time.Time{}
	for p, at := range m.at[chain] {
		out[p] = at
	}
	return out, true, nil
}

func (m *memState) put(chain, partition string, at time.Time) {
	if m.at == nil {
		m.at = map[string]map[string]time.Time{}
	}
	if m.at[chain] == nil {
		m.at[chain] = map[string]time.Time{}
	}
	m.at[chain][partition] = at
}

func (m *memState) RecordFull(_ context.Context, chain, partition string, at time.Time) error {
	m.put(chain, partition, at)
	return nil
}

func (m *memState) Seed(_ context.Context, chain, partition string, at time.Time) error {
	if _, ok := m.at[chain][partition]; !ok {
		m.put(chain, partition, at)
	}
	return nil
}

// The latest start of a partition's slice hour is today's when the hour has
// begun, else yesterday's.
func TestChainSliceStartIsTheLatestStartOfTheSliceHour(t *testing.T) {
	hour := chainSliceOf(ChainSignalLedger, "12")
	inside := time.Date(2026, 12, 9, hour, 20, 0, 0, time.UTC)
	if got := chainSliceStart(ChainSignalLedger, "12", inside); !got.Equal(time.Date(2026, 12, 9, hour, 0, 0, 0, time.UTC)) {
		t.Fatalf("slice start in the hour = %s", got)
	}
	before := time.Date(2026, 12, 9, hour, 0, 0, 0, time.UTC).Add(-time.Minute)
	if got := chainSliceStart(ChainSignalLedger, "12", before); !got.Equal(time.Date(2026, 12, 8, hour, 0, 0, 0, time.UTC)) {
		t.Fatalf("slice start a minute before the hour = %s", got)
	}
}

// A partition whose slice hour passed with no pass in it (maintenance, a
// longer schedule, an error) is verified in full by the next pass, and not
// again until its next slice hour.
func TestAMissedSliceHourIsMadeUpByTheNextPass(t *testing.T) {
	const chain, partition = ChainSecurityAudit, "7"
	hour := chainSliceOf(chain, partition)
	sliceStart := time.Date(2026, 12, 9, hour, 0, 0, 0, time.UTC)
	clock := sliceStart.Add(-30 * time.Minute)
	now := func() time.Time { return clock }
	state := newMemState()
	fulls := map[string]int{}
	v := &ChainVerifier{
		Checks: []ChainCheck{{
			Chain:      chain,
			Partitions: func(context.Context) ([]string, error) { return []string{partition}, nil },
			Verify: func(_ context.Context, p string, full bool) (*ChainFault, error) {
				if full {
					fulls[p]++
				}
				return nil, nil
			},
		}},
		State:  state,
		Now:    now,
		Logger: quietChainLogger(),
	}
	// First sight, outside the slice hour: seeded, not verified in full.
	if got, err := v.Pass(context.Background()); err != nil || got.Full != 0 {
		t.Fatalf("first pass: %s %v, want no full check", got, err)
	}
	if at := state.at[chain][partition]; !at.Equal(sliceStart.AddDate(0, 0, -1)) {
		t.Fatalf("seeded at %s, want the previous slice start", at)
	}
	// The whole slice hour passes with no pass; the next pass, two hours
	// later, verifies it in full.
	clock = sliceStart.Add(2 * time.Hour)
	if got, err := v.Pass(context.Background()); err != nil || got.Full != 1 {
		t.Fatalf("pass after the missed hour: %s %v, want one full check", got, err)
	}
	// Recorded: the passes after it, the same day, check only the tail.
	for range 4 {
		clock = clock.Add(15 * time.Minute)
		if got, err := v.Pass(context.Background()); err != nil || got.Full != 0 {
			t.Fatalf("later pass: %s %v, want no full check", got, err)
		}
	}
	// Its next slice hour makes it due again.
	clock = sliceStart.AddDate(0, 0, 1).Add(time.Minute)
	if got, err := v.Pass(context.Background()); err != nil || got.Full != 1 {
		t.Fatalf("next day's slice hour: %s %v, want one full check", got, err)
	}
	if fulls[partition] != 2 {
		t.Fatalf("full checks = %d, want 2", fulls[partition])
	}
}

// A partition first seen in its slice hour is verified in full at once; a
// full check that fails is not recorded (only the seed before the slice
// start is), so the partition stays due.
func TestAFailedFullCheckStaysDue(t *testing.T) {
	const chain, partition = ChainAuditTrail, "0"
	hour := chainSliceOf(chain, partition)
	clock := time.Date(2026, 12, 9, hour, 5, 0, 0, time.UTC)
	now := func() time.Time { return clock }
	state := newMemState()
	fail := true
	v := &ChainVerifier{
		Checks: []ChainCheck{{
			Chain:      chain,
			Partitions: func(context.Context) ([]string, error) { return []string{partition}, nil },
			Verify: func(_ context.Context, _ string, full bool) (*ChainFault, error) {
				if full && fail {
					return nil, errors.New("database unavailable")
				}
				return nil, nil
			},
		}},
		State:  state,
		Now:    now,
		Logger: quietChainLogger(),
	}
	if got, _ := v.Pass(context.Background()); got.Errors != 1 || got.Full != 0 {
		t.Fatalf("failing pass: %s", got)
	}
	if at := state.at[chain][partition]; !at.Before(time.Date(2026, 12, 9, hour, 0, 0, 0, time.UTC)) {
		t.Fatalf("a full check that could not run was recorded (%s)", at)
	}
	fail = false
	clock = clock.Add(2 * time.Hour)
	if got, _ := v.Pass(context.Background()); got.Full != 1 || got.Errors != 0 {
		t.Fatalf("pass after the failure: %s, want the full check made up", got)
	}
}

// Without the record (a database before shared 0360) or with an unreadable
// one, the pass keeps the stateless slice rule.
func TestWithoutTheRecordThePassKeepsTheSliceRule(t *testing.T) {
	clock := time.Date(2026, 12, 9, 3, 0, 0, 0, time.UTC)
	now := func() time.Time { return clock }
	for name, state := range map[string]*memState{
		"absent":     {absent: true},
		"unreadable": {readErr: errors.New("boom")},
	} {
		v := &ChainVerifier{
			Checks: fakeChecks(func(string, string, bool) (*ChainFault, error) { return nil, nil }),
			State:  state,
			Now:    now,
			Logger: quietChainLogger(),
		}
		got, err := v.Pass(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		want := 0
		for _, c := range v.Checks {
			parts, _ := c.Partitions(context.Background())
			for _, p := range parts {
				if InChainSlice(c.Chain, p, ChainSlice(clock)) {
					want++
				}
			}
		}
		if got.Full != want || got.Checked != 6 {
			t.Fatalf("%s: %s, want %d full of 6", name, got, want)
		}
		if name == "unreadable" && got.Errors != 3 {
			t.Fatalf("unreadable record: errors %d, want one per chain", got.Errors)
		}
	}
}

// A pass stops starting checks when its budget is spent and counts the rest
// as deferred; the next pass starts with them, so every partition is
// checked across passes.
func TestThePassBudgetDefersAndTheNextPassResumes(t *testing.T) {
	clock := time.Date(2026, 12, 9, 3, 0, 0, 0, time.UTC)
	seen := map[string]int{}
	v := &ChainVerifier{
		Checks: fakeChecks(func(chain, partition string, _ bool) (*ChainFault, error) {
			seen[chain+"/"+partition]++
			clock = clock.Add(4 * time.Minute)
			return nil, nil
		}),
		Now:    func() time.Time { return clock },
		Budget: 10 * time.Minute,
		Logger: quietChainLogger(),
	}
	first, err := v.Pass(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if first.Checked != 3 || first.Deferred != 3 {
		t.Fatalf("first pass: %s, want 3 checked and 3 deferred", first)
	}
	second, err := v.Pass(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if second.Checked != 3 || second.Deferred != 3 {
		t.Fatalf("second pass: %s, want 3 checked and 3 deferred", second)
	}
	if len(seen) != 6 {
		t.Fatalf("checked across two passes: %v, want all six partitions", seen)
	}
	for key, n := range seen {
		if n != 1 {
			t.Fatalf("%s checked %d times in two passes, want once", key, n)
		}
	}
}
