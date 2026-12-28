package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/libs/go/routines"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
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

// The resolver answers a removed or suspended user with ErrPermissionDenied.
// That is a refusal; any other error stays an error.
func TestARemovedUserIsRefused(t *testing.T) {
	down := errors.New("down")
	for name, test := range map[string]struct {
		allowed bool
		err     error
		want    bool
		wantErr error
	}{
		"allowed":        {allowed: true, want: true},
		"no permission":  {},
		"removed":        {err: fmt.Errorf("resolve: %w", auth.ErrPermissionDenied)},
		"database error": {err: down, wantErr: down},
	} {
		check := deniedIsRefused(func(context.Context, objectids.ProjectID, objectids.UserID) (bool, error) {
			return test.allowed, test.err
		})
		if allowed, err := check(context.Background(), objectids.ProjectIDFromTestNumber(1), objectids.UserIDFromTestNumber(11)); allowed != test.want || !errors.Is(err, test.wantErr) {
			t.Errorf("%s: %v, %v", name, allowed, err)
		}
	}
}
