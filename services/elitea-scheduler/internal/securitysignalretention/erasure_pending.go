package securitysignalretention

// Completion of a deferred erasure (ADR-0058 decision 7 "Legal hold on a
// surrogate subject", story E0.7d1, issue 2334).
//
// When a person is deleted while an active `user` legal hold names them,
// elitea-main keeps their mapping row in
// elitea_runtime.security_signal_subjects (shared 0295), marked
// erasure_pending, and keeps the clear client keys on their access.*
// ledger rows with the held rows. This pass finishes the erasure once no
// active `user` hold names the person any more ("after the release the next
// sweep deletes the mapping row"): in ONE transaction per person it nulls
// those client keys and deletes the mapping row, so a failure leaves both
// or neither. A `project` or `agent` hold never keeps a mapping row.
//
// The statements restate elitea-main's (internal/securitysignal subjects.go
// Delete): the same per-user advisory lock, so the pass and a first use of
// the user never interleave, and the same client key UPDATE (a side column
// outside the chained form, which the append-only trigger admits; epoch link
// rows are left out). The pass talks to Postgres only, does not depend on
// the retention policy and runs under the maintenance gate. It never logs a
// surrogate or a user id.

import (
	"context"
	"fmt"
)

// erasurePassPresentSQL: the subjects table, the ledger and the holds table
// exist. Without the holds table no mapping row can be pending for a hold.
const erasurePassPresentSQL = `SELECT to_regclass('elitea_runtime.security_signal_subjects') IS NOT NULL
	AND to_regclass('elitea_runtime.security_signals') IS NOT NULL
	AND to_regclass('elitea_runtime.legal_holds') IS NOT NULL`

// releasedPendingSQL lists erasure-pending users no active `user` hold
// names.
const releasedPendingSQL = `
SELECT ss.user_id FROM elitea_runtime.security_signal_subjects AS ss
 WHERE ss.erasure_pending
   AND NOT EXISTS (SELECT 1 FROM elitea_runtime.legal_holds AS lh
                    WHERE lh.scope = 'user' AND lh.user_id = ss.user_id AND lh.released_at IS NULL)
 ORDER BY ss.user_id
 LIMIT $1`

// subjectLockSQL is elitea-main's lockSubjectUserSQL (subjects.go).
const subjectLockSQL = `
SELECT pg_advisory_xact_lock(hashtextextended('elitea.security_signal_subject:' || $1::bigint::text, 0))`

// lockPendingSQL locks the mapping row, read again in this transaction:
// still pending and still not held. A `user` hold placed after this
// decision resolves to nothing (the person is erased: the documented
// limit).
const lockPendingSQL = `
SELECT ss.surrogate::text FROM elitea_runtime.security_signal_subjects AS ss
 WHERE ss.user_id = $1 AND ss.erasure_pending
   AND NOT EXISTS (SELECT 1 FROM elitea_runtime.legal_holds AS lh
                    WHERE lh.scope = 'user' AND lh.user_id = ss.user_id AND lh.released_at IS NULL)
   FOR UPDATE OF ss`

// clearClientKeysSQL is elitea-main's clearSubjectClientKeysSQL
// (subjects.go).
const clearClientKeysSQL = `
UPDATE elitea_runtime.security_signals
   SET client_key = NULL
 WHERE client_key IS NOT NULL
   AND signal_type <> 'chain.epoch_link'
   AND (convert_from(canonical, 'UTF8')::jsonb #>> '{actor,id}' = $1
        OR convert_from(canonical, 'UTF8')::jsonb #>> '{target,id}' = $1)`

const deletePendingSQL = `
DELETE FROM elitea_runtime.security_signal_subjects WHERE user_id = $1 AND erasure_pending`

// ErasureStats is what one erasure-completion pass did.
type ErasureStats struct {
	Suppressed bool
	// Absent: the subjects, ledger or holds table does not exist yet.
	Absent bool
	// Erased counts mapping rows deleted; ClientKeys the ledger rows whose
	// clear client key was nulled with them.
	Erased     int
	ClientKeys int64
}

// SweepErasurePending runs one erasure-completion pass.
func (s *Sweeper) SweepErasurePending(ctx context.Context) (ErasureStats, error) {
	var stats ErasureStats
	if s.gate(ctx) {
		stats.Suppressed = true
		return stats, nil
	}
	var present bool
	if err := s.store.QueryRow(ctx, erasurePassPresentSQL).Scan(&present); err != nil {
		return stats, fmt.Errorf("check the security signal subjects: %w", err)
	}
	if !present {
		stats.Absent = true
		return stats, nil
	}
	users, err := s.releasedPending(ctx)
	if err != nil {
		return stats, err
	}
	for _, id := range users {
		if err := ctx.Err(); err != nil {
			return stats, err
		}
		keys, erased, err := s.erasePending(ctx, id)
		if err != nil {
			return stats, err
		}
		if erased {
			stats.Erased++
			stats.ClientKeys += keys
		}
	}
	return stats, nil
}

func (s *Sweeper) releasedPending(ctx context.Context) ([]int64, error) {
	rows, err := s.store.Query(ctx, releasedPendingSQL, candidatesPerScan)
	if err != nil {
		return nil, fmt.Errorf("list released erasure-pending subjects: %w", err)
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("list released erasure-pending subjects: %w", err)
		}
		out = append(out, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list released erasure-pending subjects: %w", err)
	}
	return out, nil
}

// erasePending nulls the person's clear client keys and deletes the
// mapping row in one transaction. erased false: the row is no longer
// pending, or a hold names the person again.
func (s *Sweeper) erasePending(ctx context.Context, userID int64) (int64, bool, error) {
	tx, err := s.store.Begin(ctx)
	if err != nil {
		return 0, false, fmt.Errorf("begin an erasure: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, subjectLockSQL, userID); err != nil {
		return 0, false, fmt.Errorf("lock an erasure-pending subject: %w", err)
	}
	var surrogate string
	err = tx.QueryRow(ctx, lockPendingSQL, userID).Scan(&surrogate)
	if isNoRows(err) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("read an erasure-pending subject: %w", err)
	}
	tag, err := tx.Exec(ctx, clearClientKeysSQL, surrogate)
	if err != nil {
		return 0, false, fmt.Errorf("null the client keys of an erased subject: %w", err)
	}
	if _, err := tx.Exec(ctx, deletePendingSQL, userID); err != nil {
		return 0, false, fmt.Errorf("delete an erasure-pending subject: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, false, fmt.Errorf("commit an erasure: %w", err)
	}
	return tag.RowsAffected(), true, nil
}
