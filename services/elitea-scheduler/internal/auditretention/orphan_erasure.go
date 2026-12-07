package auditretention

import (
	"context"
	"fmt"
)

// OrphanErasurePeoplePerCall bounds one catch-up statement: people, not
// rows. Each person's erasure joins one scan of the audit table per call,
// so the batch is small and each call commits on its own; a pass cut short
// by its timeout keeps the calls it finished.
const OrphanErasurePeoplePerCall = 10

// orphanErasureFnSQL reports whether shared migration 0345 created the
// catch-up function; a pass against an older schema skips the step.
const orphanErasureFnSQL = `SELECT to_regprocedure('centry.audit_events_erase_orphans(integer)') IS NOT NULL`

// eraseOrphansSQL erases the audit addresses of at most $1 people whose
// account no longer exists (E11.1c #2710 catch-up). The function takes a
// transaction-level advisory lock it does not wait for, so every replica may
// call it: the loser gets locked = false and does nothing.
const eraseOrphansSQL = `SELECT locked, people, erased FROM centry.audit_events_erase_orphans($1)`

// OrphanStats is what the catch-up step of one pass did.
type OrphanStats struct {
	// Skipped is true when the schema has no catch-up function yet.
	Skipped bool
	// Contended is true when another replica held the lock.
	Contended bool
	// People counts the deleted accounts whose addresses were erased.
	People int64
	// Erased counts the audit rows the erasure changed.
	Erased int64
	// Drained is false when the step stopped at its batch ceiling.
	Drained bool
}

// EraseOrphans erases the audit addresses an account delete left behind:
// accounts deleted before 0345 ran, or by a replica on the previous release
// during the rollout. It goes through the same SQL erasure path as the
// account delete, so the chain erasure records are written, skips a person
// an active `user` legal hold names, and finishes a pending erasure whose
// hold is gone. Batched (OrphanErasurePeoplePerCall people per statement,
// at most MaxBatchesPerPass statements) and idempotent: an erased row no
// longer matches.
func (s *Sweeper) EraseOrphans(ctx context.Context) (OrphanStats, error) {
	stats := OrphanStats{}
	var present bool
	if err := s.store.QueryRow(ctx, orphanErasureFnSQL).Scan(&present); err != nil {
		return stats, fmt.Errorf("check the audit erasure catch-up: %w", err)
	}
	if !present {
		stats.Skipped = true
		return stats, nil
	}
	for batch := 0; batch < s.cfg.MaxBatchesPerPass; batch++ {
		if err := ctx.Err(); err != nil {
			return stats, err
		}
		var (
			locked bool
			people int32
			erased int64
		)
		if err := s.store.QueryRow(ctx, eraseOrphansSQL, OrphanErasurePeoplePerCall).Scan(&locked, &people, &erased); err != nil {
			return stats, fmt.Errorf("erase the audit addresses of deleted accounts: %w", err)
		}
		if !locked {
			stats.Contended = true
			stats.Drained = true
			return stats, nil
		}
		stats.People += int64(people)
		stats.Erased += erased
		if int(people) < OrphanErasurePeoplePerCall {
			stats.Drained = true
			return stats, nil
		}
	}
	return stats, nil
}

// catchUpErasure runs EraseOrphans under its own timeout and logs what it
// did; a failure is logged and left to the next pass.
func (s *Sweeper) catchUpErasure(ctx context.Context) {
	stepCtx, cancel := context.WithTimeout(ctx, s.passTimeout())
	defer cancel()
	orphans, err := s.EraseOrphans(stepCtx)
	switch {
	case err != nil:
		s.logger.Error("auditretention: erasure catch-up failed; the next pass continues it",
			"err", err, "people", orphans.People, "erased_rows", orphans.Erased)
	case orphans.Skipped || orphans.Contended:
	case !orphans.Drained:
		s.logger.Warn("auditretention: erasure catch-up ended at its batch ceiling with deleted accounts still to erase",
			"people", orphans.People, "erased_rows", orphans.Erased)
	default:
		s.logger.Info("auditretention: erasure catch-up complete",
			"people", orphans.People, "erased_rows", orphans.Erased)
	}
}
