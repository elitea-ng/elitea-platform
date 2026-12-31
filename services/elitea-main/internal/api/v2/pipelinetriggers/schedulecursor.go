package pipelinetriggers

// Where the next schedule pass starts (ADR-0078, issue 4875).
//
// The pass visits the tenant schemas in name order and examines at most
// maxSchedulesPerTick due schedules. A run that is refused is not stamped
// (recordScheduleOutcome moves last_run only on a dispatch), so a refused
// schedule is due again on the next pass. A pass that always started at the
// first tenant could therefore spend its whole budget on the same tenants for
// as long as the platform refused their runs, and the tenants after them would
// wait for ever. The pass now remembers the last tenant it finished and the
// next pass starts after it, wrapping around.
//
// The cursor only chooses the ORDER of a pass. It never makes a schedule
// not due and never stamps one, so a lost, stale or unreadable cursor costs
// fairness, not a run: the next pass starts at the beginning, which is what
// every pass did before the cursor existed. A schedule is dispatched at most
// once per due slot by the unchanged rule (last_run), whatever the order.

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// scheduleCursorTimeout bounds the read and the write of the cursor.
const scheduleCursorTimeout = 3 * time.Second

// rotateAfter returns the tenants (sorted by Name) that come after the name
// first, then the ones up to it: the order of one pass. An empty cursor, or one
// that is at or past the last tenant, is the plain order.
func rotateAfter(tenants []scheduleTenant, after string) []scheduleTenant {
	if after == "" {
		return tenants
	}
	start := len(tenants)
	for i, tenant := range tenants {
		if tenant.Name > after {
			start = i
			break
		}
	}
	if start == 0 || start == len(tenants) {
		return tenants
	}
	rotated := make([]scheduleTenant, 0, len(tenants))
	rotated = append(rotated, tenants[start:]...)
	return append(rotated, tenants[:start]...)
}

// nextScheduleCursor decides where the next pass starts.
//
//   - Every tenant was visited and nothing was refused for capacity: no cursor
//     (the next pass starts at the beginning).
//   - Every tenant was visited and a run was refused for capacity: where the
//     first refusal was (TickResult.resumeAfter), so the refused tenant gets the
//     next free place. Without this the first tenants in name order would take
//     every place that becomes free.
//   - The budget ran out: after the last tenant that was finished. When the
//     budget went before ANY tenant was finished, the first tenant alone has
//     more due schedules than one pass examines, and starting at it again would
//     repeat the same pass for ever; the cursor then moves past it and the rest
//     of its due schedules wait for the next round.
func nextScheduleCursor(finished, stoppedIn string, fullVisits int, result *TickResult) string {
	switch {
	case !result.Truncated:
		return result.resumeAfter
	case fullVisits == 0 && stoppedIn != "":
		return stoppedIn
	default:
		return finished
	}
}

const (
	scheduleCursorReadSQL  = `SELECT after_schema FROM elitea_runtime.schedule_pass_cursors WHERE job_id = $1`
	scheduleCursorWriteSQL = `
INSERT INTO elitea_runtime.schedule_pass_cursors (job_id, after_schema, updated_at)
VALUES ($1, $2, clock_timestamp())
ON CONFLICT (job_id) DO UPDATE SET after_schema = EXCLUDED.after_schema, updated_at = EXCLUDED.updated_at`
	scheduleCursorDeleteSQL = `DELETE FROM elitea_runtime.schedule_pass_cursors WHERE job_id = $1`
)

// loadScheduleCursor reads the cursor. Every failure reads as "no cursor": the
// pass starts at the beginning, as it did before.
func (h *Handler) loadScheduleCursor(ctx context.Context) string {
	ctx, cancel := context.WithTimeout(ctx, scheduleCursorTimeout)
	defer cancel()
	var after string
	err := h.pool.QueryRow(ctx, scheduleCursorReadSQL, ScheduleJobID).Scan(&after)
	switch {
	case err == nil:
		return after
	case errors.Is(err, pgx.ErrNoRows), isUndefinedTable(err):
		// No row, or a database that has not run shared 0457 yet.
		return ""
	default:
		h.log().Warn("pipelinetriggers: the schedule cursor could not be read; the pass starts at the first tenant", "err", err)
		return ""
	}
}

// saveScheduleCursor writes the cursor when it changed, and removes it when the
// pass visited every tenant. It does not stop the pass: a failure is logged and
// the next pass starts where the stored cursor says.
func (h *Handler) saveScheduleCursor(ctx context.Context, next string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), scheduleCursorTimeout)
	defer cancel()
	var err error
	if next == "" {
		_, err = h.pool.Exec(ctx, scheduleCursorDeleteSQL, ScheduleJobID)
	} else {
		_, err = h.pool.Exec(ctx, scheduleCursorWriteSQL, ScheduleJobID, next)
	}
	if err != nil && !isUndefinedTable(err) {
		h.log().Warn("pipelinetriggers: the schedule cursor could not be saved", "err", err)
	}
}

// isUndefinedTable reports SQLSTATE 42P01.
func isUndefinedTable(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "42P01"
}
