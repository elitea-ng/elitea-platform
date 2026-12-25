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
// those client keys, clears the triage notes on the reviews of their signals
// (a note written while the hold kept the person) and deletes the mapping
// row, so a failure leaves all or none. One person whose erasure fails does
// not hold back the others. A `project` or `agent` hold never keeps a
// mapping row.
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
	"errors"
	"fmt"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// erasurePassPresentSQL: the subjects table, the ledger and the holds table
// exist. Without the holds table no mapping row can be pending for a hold.
const erasurePassPresentSQL = `SELECT to_regclass('elitea_runtime.security_signal_subjects') IS NOT NULL
	AND to_regclass('elitea_runtime.security_signals') IS NOT NULL
	AND to_regclass('elitea_runtime.legal_holds') IS NOT NULL`

// releasedPendingSQL lists erasure-pending users no active `user` hold
// names, above the user id $1 (a keyset page, in the order of the GUID).
const releasedPendingSQL = `
SELECT ss.user_id FROM elitea_runtime.security_signal_subjects AS ss
 WHERE ss.erasure_pending AND ss.user_id > $1
   AND NOT EXISTS (SELECT 1 FROM elitea_runtime.legal_holds AS lh
                    WHERE lh.scope = 'user' AND lh.user_guid = ss.user_id AND lh.released_at IS NULL)
 ORDER BY ss.user_id
 LIMIT $2`

// subjectLockSQL is elitea-main's lockSubjectUserSQL (subjects.go).
const subjectLockSQL = `
SELECT pg_advisory_xact_lock(hashtextextended('elitea.security_signal_subject:' || $1::uuid::text, 0))`

// lockPendingSQL locks the mapping row, read again in this transaction:
// still pending and still not held. A `user` hold placed after this
// decision resolves to nothing (the person is erased: the documented
// limit).
const lockPendingSQL = `
SELECT ss.surrogate::text FROM elitea_runtime.security_signal_subjects AS ss
 WHERE ss.user_id = $1 AND ss.erasure_pending
   AND NOT EXISTS (SELECT 1 FROM elitea_runtime.legal_holds AS lh
                    WHERE lh.scope = 'user' AND lh.user_guid = ss.user_id AND lh.released_at IS NULL)
   FOR UPDATE OF ss`

// clearClientKeysSQL is elitea-main's clearSubjectClientKeysSQL
// (subjects.go): through the indexed hold key columns of shared 0308.
const clearClientKeysSQL = `
UPDATE elitea_runtime.security_signals
   SET client_key = NULL
 WHERE client_key IS NOT NULL
   AND signal_type <> 'chain.epoch_link'
   AND (actor_surrogate = $1::text::uuid OR target_surrogate = $1::text::uuid)`

// clearNotesSQL is elitea-main's ReviewColumns.clearNotesSQL (erasure.go)
// for the default reviews table: the triage notes on the reviews of every
// signal that names the surrogate. Elitea-main clears them when the account
// is deleted; a note written on a held signal afterwards is cleared here,
// while the surrogate still finds its signals.
const clearNotesSQL = `
UPDATE ` + reviewsTable + ` AS r SET note = NULL
 WHERE r.note IS NOT NULL
   AND r.signal_id IN (SELECT s.id FROM elitea_runtime.security_signals AS s
                        WHERE s.signal_type <> 'chain.epoch_link'
                          AND (s.actor_surrogate = $1::text::uuid
                               OR s.target_surrogate = $1::text::uuid
                               OR s.author_surrogate = $1::text::uuid))`

const reviewsPresentSQL = `SELECT to_regclass('` + reviewsTable + `') IS NOT NULL`

const deletePendingSQL = `
DELETE FROM elitea_runtime.security_signal_subjects WHERE user_id = $1 AND erasure_pending`

// ErasureStats is what one erasure-completion pass did.
type ErasureStats struct {
	Suppressed bool
	// Absent: the subjects, ledger or holds table does not exist yet.
	Absent bool
	// Erased counts mapping rows deleted; ClientKeys the ledger rows whose
	// clear client key was nulled with them, Notes the review notes cleared.
	Erased     int
	ClientKeys int64
	Notes      int64
	// Failed counts people whose erasure failed this pass; the others are
	// still erased and the error is returned at the end.
	Failed int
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
	var reviews bool
	if err := s.store.QueryRow(ctx, reviewsPresentSQL).Scan(&reviews); err != nil {
		return stats, fmt.Errorf("check the signal reviews table: %w", err)
	}
	// One person whose erasure fails never holds back the others: the
	// error is kept and the pass goes on.
	var failures []error
	var after objectids.UserID // the nil GUID sorts before every user
	for {
		users, err := s.releasedPending(ctx, after)
		if err != nil {
			return stats, errors.Join(append(failures, err)...)
		}
		for _, id := range users {
			after = id
			if err := ctx.Err(); err != nil {
				return stats, errors.Join(append(failures, err)...)
			}
			done, err := s.erasePending(ctx, id, reviews)
			if err != nil {
				stats.Failed++
				failures = append(failures, err)
				continue
			}
			if done.erased {
				stats.Erased++
				stats.ClientKeys += done.keys
				stats.Notes += done.notes
			}
		}
		if len(users) < candidatesPerScan {
			return stats, errors.Join(failures...)
		}
	}
}

func (s *Sweeper) releasedPending(ctx context.Context, after objectids.UserID) ([]objectids.UserID, error) {
	rows, err := s.store.Query(ctx, releasedPendingSQL, after, candidatesPerScan)
	if err != nil {
		return nil, fmt.Errorf("list released erasure-pending subjects: %w", err)
	}
	defer rows.Close()
	var out []objectids.UserID
	for rows.Next() {
		var id objectids.UserID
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

// erasureDone is what one person's erasure did.
type erasureDone struct {
	erased      bool
	keys, notes int64
}

// erasePending nulls the person's clear client keys, clears the notes on
// their signals' reviews (when the reviews table exists) and deletes the
// mapping row, in one transaction. erased false: the row is no longer
// pending, or a hold names the person again.
func (s *Sweeper) erasePending(ctx context.Context, userID objectids.UserID, reviews bool) (erasureDone, error) {
	var done erasureDone
	tx, err := s.store.Begin(ctx)
	if err != nil {
		return done, fmt.Errorf("begin an erasure: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, subjectLockSQL, userID); err != nil {
		return done, fmt.Errorf("lock an erasure-pending subject: %w", err)
	}
	var surrogate string
	err = tx.QueryRow(ctx, lockPendingSQL, userID).Scan(&surrogate)
	if isNoRows(err) {
		return done, nil
	}
	if err != nil {
		return done, fmt.Errorf("read an erasure-pending subject: %w", err)
	}
	keys, err := tx.Exec(ctx, clearClientKeysSQL, surrogate)
	if err != nil {
		return done, fmt.Errorf("null the client keys of an erased subject: %w", err)
	}
	if reviews {
		notes, err := tx.Exec(ctx, clearNotesSQL, surrogate)
		if err != nil {
			return done, fmt.Errorf("clear the review notes of an erased subject: %w", err)
		}
		done.notes = notes.RowsAffected()
	}
	if _, err := tx.Exec(ctx, deletePendingSQL, userID); err != nil {
		return done, fmt.Errorf("delete an erasure-pending subject: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return done, fmt.Errorf("commit an erasure: %w", err)
	}
	done.erased, done.keys = true, keys.RowsAffected()
	return done, nil
}
