package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/routines"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/scheduledeval"
)

// Maintenance pauses the scheduled evaluation, and a switch that cannot be
// read does too: the pass spends money with nobody watching.
func TestScheduledEvaluationPausesInMaintenance(t *testing.T) {
	unreadable := errors.New("unreadable")
	for name, test := range map[string]struct {
		paused  bool
		err     error
		outcome string
		passes  int
	}{
		"off":        {outcome: routines.OutcomeOK, passes: 1},
		"on":         {paused: true, outcome: routines.OutcomeMaintenance},
		"unreadable": {err: unreadable, outcome: routines.OutcomeError},
	} {
		passes := 0
		run := scheduledEvaluationPass(
			func(context.Context) (bool, error) { return test.paused, test.err },
			func(context.Context) (scheduledeval.Result, error) { passes++; return scheduledeval.Result{}, nil },
			slog.New(slog.NewTextHandler(io.Discard, nil)))
		outcome, err := run(context.Background())
		if outcome != test.outcome || !errors.Is(err, test.err) || passes != test.passes {
			t.Errorf("%s: outcome %q, error %v, %d passes", name, outcome, err, passes)
		}
	}
}
