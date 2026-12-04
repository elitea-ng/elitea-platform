package adminaccess_test

// The break-glass review signals of ADR-0059 R2.4 (issue #2518) from the
// reconciler's review deadline, with a test clock: the daily raise ingests
// the high access.break_glass_review_overdue through the review-overdue hook,
// in the raise's transaction; the move to unreviewed_no_reviewer derives the
// critical terminal one from its `unreviewed` audit event, and nothing
// follows it. A failing hook never fails the pass.
//
// Requires a PostgreSQL service (ELITEA_TEST_DATABASE_URL).

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/signaltest"
)

// installBreakGlassSignals installs the audit signal producers and the
// review-overdue hook (as cmd/elitea-main does) for the test.
func installBreakGlassSignals(t *testing.T) {
	t.Helper()
	ingester := securitysignal.NewIngester(securitysignal.IngesterConfig{Keys: signaltest.Keys()})
	signaltest.InstallWith(t, ingester)
	t.Cleanup(adminaccess.InstallReviewOverdueHook(func(ctx context.Context, tx pgx.Tx, raise adminaccess.ReviewOverdueRaise) error {
		return ingester.IngestReviewOverdue(ctx, tx, securitysignal.ReviewOverdue{
			ElevationID: raise.ElevationID, UserID: raise.UserID, Level: raise.Level, Path: raise.Path, At: raise.At,
		})
	}))
}

func reviewOverdueSignals(t *testing.T, q signaltest.Querier, elevation string) []signaltest.Signal {
	t.Helper()
	var out []signaltest.Signal
	for _, s := range signaltest.SignalsOf(t, q, securitysignal.TypeBreakGlassReviewOverdue) {
		if id, ok := s.Label(securitysignal.LabelElevation); ok && id == elevation {
			out = append(out, s)
		}
	}
	return out
}

func TestAnOverdueReviewRaisesItsSignalDailyAndTheMoveOnceAsTerminal(t *testing.T) {
	pool := newNoticeDatabase(t)
	signaltest.ApplyLedger(t, pool)
	installBreakGlassSignals(t)
	auditor := seedPerson(t, pool, adminaccess.RoleSecurityAuditor)
	base := time.Now().UTC().Truncate(time.Microsecond)
	elevation := endedElevation(t, pool, adminaccess.ElevationPathSealed, base)
	id := elevation.ID.String()

	if result := deadlinePass(t, pool, base.Add(25*time.Hour)); result.Overdue != 1 {
		t.Fatalf("pass at 25 h = %+v, want the review raised", result)
	}
	deadlinePass(t, pool, base.Add(26*time.Hour))
	got := reviewOverdueSignals(t, pool, id)
	if len(got) != 1 || got[0].Severity != securitysignal.SeverityHigh {
		t.Fatalf("signals %+v after the first day, want one high", got)
	}
	if rating, _ := got[0].Label(securitysignal.LabelRating); rating != securitysignal.RatingDefault {
		t.Fatalf("rating %q", rating)
	}
	if result := deadlinePass(t, pool, base.Add(50*time.Hour)); result.Overdue != 1 {
		t.Fatalf("pass on the next day = %+v, want the review raised again", result)
	}
	if got = reviewOverdueSignals(t, pool, id); len(got) != 2 {
		t.Fatalf("%d signals after the second day, want 2", len(got))
	}

	// The last reviewer leaves: the next pass moves the review to the
	// terminal state, one critical signal with the rating terminal.
	if _, err := pool.Exec(t.Context(), `UPDATE public.auth_core__user SET suspended = true WHERE id = $1`, auditor); err != nil {
		t.Fatal(err)
	}
	if result := deadlinePass(t, pool, base.Add(51*time.Hour)); result.Unreviewed != 1 {
		t.Fatalf("pass after the reviewer left = %+v, want the move", result)
	}
	got = reviewOverdueSignals(t, pool, id)
	if len(got) != 3 {
		t.Fatalf("%d signals after the move, want 3", len(got))
	}
	terminal := got[2]
	if rating, _ := terminal.Label(securitysignal.LabelRating); rating != securitysignal.RatingTerminal || terminal.Severity != securitysignal.SeverityCritical {
		t.Fatalf("terminal signal %+v", terminal)
	}
	// None on the following days.
	deadlinePass(t, pool, base.Add(75*time.Hour))
	deadlinePass(t, pool, base.Add(99*time.Hour))
	if got = reviewOverdueSignals(t, pool, id); len(got) != 3 {
		t.Fatalf("%d signals after the terminal move, want still 3", len(got))
	}
}

func TestAFailingReviewOverdueHookNeverFailsThePass(t *testing.T) {
	var out bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&out, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(previous) })
	for name, hook := range map[string]adminaccess.ReviewOverdueHook{
		"error": func(context.Context, pgx.Tx, adminaccess.ReviewOverdueRaise) error { return errors.New("refused") },
		"failed statement": func(ctx context.Context, tx pgx.Tx, _ adminaccess.ReviewOverdueRaise) error {
			_, err := tx.Exec(ctx, `SELECT 1/0`)
			return err
		},
		"panic": func(context.Context, pgx.Tx, adminaccess.ReviewOverdueRaise) error { panic("signal bug") },
	} {
		t.Run(name, func(t *testing.T) {
			pool := newNoticeDatabase(t)
			var calls int
			t.Cleanup(adminaccess.InstallReviewOverdueHook(func(ctx context.Context, tx pgx.Tx, raise adminaccess.ReviewOverdueRaise) error {
				calls++
				return hook(ctx, tx, raise)
			}))
			seedPerson(t, pool, adminaccess.RoleSecurityAuditor)
			base := time.Now().UTC().Truncate(time.Microsecond)
			elevation := endedElevation(t, pool, adminaccess.ElevationPathSealed, base)
			if result := deadlinePass(t, pool, base.Add(25*time.Hour)); result.Overdue != 1 {
				t.Fatalf("pass = %+v, want the review raised", result)
			}
			if calls != 1 {
				t.Fatalf("the hook ran %d times, want 1", calls)
			}
			if overdueItems(t, pool, elevation.ID) != 1 || noticesOfKind(t, pool, elevation.ID, adminaccess.NoticeReviewOverdue) == 0 {
				t.Fatal("the raise did not commit beside the failing hook")
			}
			// Every failure is logged, the hook's own error included.
			if got := out.String(); !strings.Contains(got, "review-overdue hook") || !strings.Contains(got, elevation.ID.String()) {
				t.Fatalf("log %q does not report the failure for %s", got, elevation.ID)
			}
			out.Reset()
		})
	}
}

// securitysignal mirrors the action of the refused sealed sign-in (it sits
// below this package): the two must agree.
func TestTheSignalProducerNamesTheSealedRefusalAction(t *testing.T) {
	if securitysignal.SealedSignInRefusedAction != adminaccess.SealedSignInRefusedAction {
		t.Fatalf("securitysignal %q, adminaccess %q", securitysignal.SealedSignInRefusedAction, adminaccess.SealedSignInRefusedAction)
	}
	if adminaccess.ElevationPathApproved != "approved" {
		t.Fatal("securitysignal reads approver:none from the path approved")
	}
}
