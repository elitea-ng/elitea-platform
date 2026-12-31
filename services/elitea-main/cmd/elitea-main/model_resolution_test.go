package main

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// Until the gateway client is bound, and on an install with no gateway, the
// source says nothing about any row and does not fail the catalogue.
func TestModelResolutionSourceIsSilentWithoutAGateway(t *testing.T) {
	source := &modelResolutionSource{}
	rows := []objectids.ConfigurationID{objectids.ConfigurationIDFromTestNumber(1)}
	got, err := source.ModelRowResolution(t.Context(), objectids.ProjectIDFromTestNumber(7), rows)
	if err != nil || got != nil {
		t.Fatalf("answer = %v, %v; want nil and no error", got, err)
	}
	source.bind(nil)
	got, err = source.ModelRowResolution(t.Context(), objectids.ProjectIDFromTestNumber(7), rows)
	if err != nil || got != nil {
		t.Fatalf("answer after a nil bind = %v, %v; want nil and no error", got, err)
	}
}

// fakeResolver records each call and answers from a script.
type fakeResolver struct {
	calls  [][]string
	err    error
	answer func(ids []string) map[string]string
}

func (f *fakeResolver) ResolveModelRows(_ context.Context, _ string, ids []string) (map[string]string, error) {
	f.calls = append(f.calls, ids)
	if f.err != nil {
		return nil, f.err
	}
	if f.answer == nil {
		return nil, nil
	}
	return f.answer(ids), nil
}

func rowsOf(n int) []objectids.ConfigurationID {
	rows := make([]objectids.ConfigurationID, n)
	for index := range rows {
		rows[index] = objectids.ConfigurationIDFromTestNumber(uint64(index + 1))
	}
	return rows
}

// More rows than the gateway takes in one call are asked in chunks of 500, and
// the answers are joined: the loser of the last row is still marked.
func TestModelResolutionAsksInChunksAndJoinsTheAnswers(t *testing.T) {
	rows := rowsOf(1001)
	winner := rows[0]
	fake := &fakeResolver{answer: func(ids []string) map[string]string {
		out := map[string]string{}
		for _, id := range ids {
			if id == rows[1000].String() || id == rows[10].String() {
				out[id] = winner.String()
			}
		}
		return out
	}}
	source := &modelResolutionSource{resolver: fake}
	got, err := source.ModelRowResolution(t.Context(), objectids.ProjectIDFromTestNumber(7), rows)
	if err != nil {
		t.Fatal(err)
	}
	if len(fake.calls) != 3 || len(fake.calls[0]) != 500 || len(fake.calls[1]) != 500 || len(fake.calls[2]) != 1 {
		t.Fatalf("calls of %d: want 500, 500, 1", len(fake.calls))
	}
	if len(got) != 2 || got[rows[1000]] != winner || got[rows[10]] != winner {
		t.Fatalf("answer = %v", got)
	}
}

// After a failed call the source asks nothing for ten seconds, says nothing
// about any row, and asks again when the period is over.
func TestModelResolutionPausesAfterAFailure(t *testing.T) {
	clock := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	fake := &fakeResolver{err: errors.New("unavailable")}
	source := &modelResolutionSource{resolver: fake, now: func() time.Time { return clock }}
	project, rows := objectids.ProjectIDFromTestNumber(7), rowsOf(3)
	for range 5 {
		got, err := source.ModelRowResolution(t.Context(), project, rows)
		if got != nil || err != nil {
			t.Fatalf("answer = %v, %v; want nil and no error", got, err)
		}
	}
	if len(fake.calls) != 1 {
		t.Fatalf("%d calls in the pause, want 1", len(fake.calls))
	}
	clock = clock.Add(resolutionPause - time.Second)
	_, _ = source.ModelRowResolution(t.Context(), project, rows)
	if len(fake.calls) != 1 {
		t.Fatalf("%d calls just before the end of the pause, want 1", len(fake.calls))
	}
	clock = clock.Add(2 * time.Second)
	_, _ = source.ModelRowResolution(t.Context(), project, rows)
	if len(fake.calls) != 2 {
		t.Fatalf("%d calls after the pause, want 2", len(fake.calls))
	}
}

// A caller that went away is not a gateway failure and starts no pause.
func TestModelResolutionIgnoresACancelledCaller(t *testing.T) {
	fake := &fakeResolver{err: context.Canceled}
	source := &modelResolutionSource{resolver: fake}
	_, _ = source.ModelRowResolution(t.Context(), objectids.ProjectIDFromTestNumber(7), rowsOf(1))
	fake.err = nil
	_, _ = source.ModelRowResolution(t.Context(), objectids.ProjectIDFromTestNumber(7), rowsOf(1))
	if len(fake.calls) != 2 {
		t.Fatalf("%d calls, want 2", len(fake.calls))
	}
}
