package securitysignal

// The reconcile window clamp (ADR-0058 section 4 "The reconcile window never
// bricks a start", story E1.9b, issue 2649).
//
// The reconcile window is the gateway signal stream's max_age, which the
// chart computes as min(7 days, natsBootstrap.securitySignals.retentionDays)
// and gives to elitea-main as ELITEA_SECURITY_SIGNAL_STREAM_MAX_AGE. A
// deployment that keeps its request log for 3 days gets a 3-day window: the
// gateway and Main start as usual, and the shorter window is made visible
// instead of refused.
//
//   - Posture. ReconcileWindowPosture answers the posture entries the
//     console's posture card (E5.3, #2405) renders, like keys.Set.KeyPosture:
//     "reconcile window shortened to N days by the retention setting" when
//     the window is under 7 days, and reconcile_window_exceeds_retention when
//     the stored gateway_request_log maximum is shorter than the window (a
//     policy that was shorter before the upgrade, with the chart value left
//     empty: the retention write guard refuses every new one,
//     retention.SignalStreamWindowCheck). elitea-main logs both at start-up.
//   - Signal. The reconcile routine raises platform.control_disabled with
//     the change kind reconcile_window_shortened once per window value: its
//     event id is derived from the value (ReconcileWindowEventID), so every
//     replica and every restart raises it at most once per distinct window
//     and ingest drops the repeats as duplicates. A window that goes back to
//     an earlier value is not raised again (the ledger already holds that
//     fact).
//
// The verdict rows follow the request log's retention, so one class,
// gateway_request_log, is checked (see retention.SignalStreamWindowCheck).

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/retention"
)

// ChangeReconcileWindowShortened is the change kind of platform.control_disabled
// when the reconcile window is shorter than DefaultGatewaySignalMaxAge
// (ADR-0058 decision 8 table); it is high, as every change kind but
// break_glass_approval_off.
const ChangeReconcileWindowShortened = "reconcile_window_shortened"

// LabelWindow carries the reconcile window of a reconcile_window_shortened
// signal: whole hours as "72h", any other window as its duration
// ("90m0s"), so two windows never share a label.
const LabelWindow = "window:"

// windowLabel is the value of the LabelWindow label.
func windowLabel(window time.Duration) string {
	if window%time.Hour == 0 {
		return fmt.Sprintf("%dh", int64(window/time.Hour))
	}
	return window.String()
}

// The reasons of a reconcile window posture entry.
const (
	// PostureReconcileWindowShortened: the window is under 7 days.
	PostureReconcileWindowShortened = "reconcile_window_shortened"
	// PostureReconcileWindowExceedsRetention: the stored gateway_request_log
	// maximum is shorter than the window, so reconcile cannot rebuild a
	// signal whose rows were already deleted.
	PostureReconcileWindowExceedsRetention = "reconcile_window_exceeds_retention"
)

// WindowPostureEntry is one posture entry of the reconcile window.
type WindowPostureEntry struct {
	Reason string
	// Window is the reconcile window (the stream's max_age).
	Window time.Duration
	// RetentionDays is the stored gateway_request_log maximum, for
	// PostureReconcileWindowExceedsRetention; 0 otherwise.
	RetentionDays int
	// Message is the sentence the posture card shows.
	Message string
}

// RowQuerier reads one row (a pool or a transaction).
type RowQuerier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// requestLogMaxAgeQuery reads the platform maximum of gateway_request_log:
// the retention the verdict rows follow too.
const requestLogMaxAgeQuery = `SELECT max_age_days FROM elitea_runtime.retention_policy
 WHERE scope = 'platform' AND data_class = 'gateway_request_log'`

// RequestLogRetentionDays reads the stored platform maximum of
// gateway_request_log; nil when there is no row or it keeps forever.
func RequestLogRetentionDays(ctx context.Context, db RowQuerier) (*int, error) {
	var days *int
	err := db.QueryRow(ctx, requestLogMaxAgeQuery).Scan(&days)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the gateway_request_log retention: %w", err)
	}
	return days, nil
}

// ReconcileWindowPosture answers the posture entries of a reconcile window
// (zero: DefaultGatewaySignalMaxAge) against the stored request-log
// retention: none for the default window with a retention at least as long.
func ReconcileWindowPosture(ctx context.Context, db RowQuerier, window time.Duration) ([]WindowPostureEntry, error) {
	if window <= 0 {
		window = DefaultGatewaySignalMaxAge
	}
	days, err := RequestLogRetentionDays(ctx, db)
	if err != nil {
		return nil, err
	}
	return windowPosture(window, days), nil
}

// windowPosture is ReconcileWindowPosture on a known retention.
func windowPosture(window time.Duration, retentionDays *int) []WindowPostureEntry {
	var out []WindowPostureEntry
	if window < DefaultGatewaySignalMaxAge {
		out = append(out, WindowPostureEntry{
			Reason: PostureReconcileWindowShortened, Window: window,
			Message: fmt.Sprintf("reconcile window shortened to %s by the retention setting", retention.FormatWindow(window)),
		})
	}
	if retentionDays != nil && time.Duration(*retentionDays)*24*time.Hour < window {
		out = append(out, WindowPostureEntry{
			Reason: PostureReconcileWindowExceedsRetention, Window: window, RetentionDays: *retentionDays,
			Message: fmt.Sprintf("the gateway_request_log retention (%d days) is shorter than the reconcile window (%s): "+
				"signals whose rows were already deleted cannot be rebuilt; set %s to %d",
				*retentionDays, retention.FormatWindow(window), retention.SignalStreamRetentionValue, *retentionDays),
		})
	}
	return out
}

// ReconcileWindowEventID is the event id of the reconcile_window_shortened
// signal of a window: the same for every replica and restart, so the signal
// is stored once per window value.
func ReconcileWindowEventID(window time.Duration) string {
	return signalEventID(ChangeReconcileWindowShortened+"\x00"+window.String(), TypeControlDisabled)
}

// reconcileWindowInput is the platform.control_disabled signal of a
// shortened window.
func reconcileWindowInput(window time.Duration, at time.Time) Input {
	return Input{
		EventID:        ReconcileWindowEventID(window),
		Time:           at,
		Actor:          InputActor{Type: "system", ID: SignalProducerID},
		Type:           TypeControlDisabled,
		Disposition:    DispositionObserved,
		AttributeValue: ChangeReconcileWindowShortened,
		Labels: grammarLabels([]string{
			LabelChange + ChangeReconcileWindowShortened,
			LabelWindow + windowLabel(window),
		}),
	}
}

// raiseWindowShortened stores the reconcile_window_shortened signal of the
// routine's window when it is under 7 days, once per process (and, by its
// event id, once per window value across replicas and restarts). A failure
// leaves it for the next round.
func (r *Reconciler) raiseWindowShortened(ctx context.Context) error {
	if r.windowRaised || r.cfg.Window >= DefaultGatewaySignalMaxAge {
		return nil
	}
	tx, err := r.cfg.DB.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	ictx, counts := WithDeferredCounts(ctx, r.cfg.Metrics)
	results, err := r.cfg.Ingester.IngestBatch(ictx, tx, []Input{reconcileWindowInput(r.cfg.Window, r.cfg.Now())})
	switch {
	case err != nil:
	case len(results) != 1:
		err = fmt.Errorf("%d results for one signal", len(results))
	default:
		err = results[0].Err
	}
	if err != nil {
		counts.Discard()
		return fmt.Errorf("ingest: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		counts.Discard()
		return fmt.Errorf("commit: %w", err)
	}
	counts.Commit()
	r.windowRaised = true
	if !results[0].Outcome.Duplicate {
		r.cfg.Logger.Info("security signal reconcile: the window is shorter than 7 days; raised platform.control_disabled",
			"change", ChangeReconcileWindowShortened, "window", r.cfg.Window.String())
	}
	return nil
}
