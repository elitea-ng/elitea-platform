package securitysignal

// The record of the last full verification of each chain partition (shared
// 0364, issue 2386). It turns "every partition in full once a day" from a
// hope (a pass happens to run in the partition's slice hour) into a rule: a
// partition is due for a full check from the start of its slice hour until
// a full check of it completes, so a slice hour missed to maintenance, an
// error, a longer schedule or the pass budget is made up on the next pass.

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// ChainVerificationState records when each partition was last verified in
// full. A nil state, or one that answers present=false (a database before
// shared 0364), leaves the verifier on the stateless slice rule.
type ChainVerificationState interface {
	// LastFull answers the last full verification (naive UTC) of each
	// recorded partition of chain; present is false when nothing can be
	// recorded.
	LastFull(ctx context.Context, chain string) (last map[string]time.Time, present bool, err error)
	// RecordFull records a completed full verification of partition by the
	// pass that started at at (the clock the due rule reads).
	RecordFull(ctx context.Context, chain, partition string, at time.Time) error
	// Seed records a partition not seen before as verified at at (fullDue
	// picks it), so the first pass after an upgrade is not a full check of
	// everything, and a partition first seen in its slice hour stays due
	// until a full check completes. An existing record is kept.
	Seed(ctx context.Context, chain, partition string, at time.Time) error
}

// chainSliceStart is the latest start of partition's slice hour at or
// before now (UTC).
func chainSliceStart(chain, partition string, now time.Time) time.Time {
	now = now.UTC()
	start := time.Date(now.Year(), now.Month(), now.Day(), chainSliceOf(chain, partition), 0, 0, 0, time.UTC)
	if start.After(now) {
		start = start.AddDate(0, 0, -1)
	}
	return start
}

// fullDue reports whether partition of chain is verified in full by the
// pass at now. Without a record (stateful false) it is the stateless slice
// rule. With one, it is due when its last full check is older than the
// start of its current slice hour. A partition with no record is due in its
// slice hour and gets a seed (seed non-nil): before that start when it is
// due, so it stays due until a full check completes, and at that start
// otherwise, so it is due at its next slice hour.
func fullDue(chain, partition string, now time.Time, last map[string]time.Time, stateful bool) (due bool, seed *time.Time) {
	inSlice := InChainSlice(chain, partition, ChainSlice(now))
	if !stateful {
		return inSlice, nil
	}
	start := chainSliceStart(chain, partition, now)
	at, ok := last[partition]
	if !ok {
		if inSlice {
			start = start.AddDate(0, 0, -1)
		}
		return inSlice, &start
	}
	return at.Before(start), nil
}

// chainVerificationTable is the record (shared 0364).
const chainVerificationTable = "elitea_runtime.security_chain_verifications"

// dbChainVerificationState is the record over the database.
type dbChainVerificationState struct{ db TxBeginner }

func (s dbChainVerificationState) LastFull(ctx context.Context, chain string) (map[string]time.Time, bool, error) {
	out := map[string]time.Time{}
	present := false
	err := readOnly(ctx, s.db, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, tablePresentSQL, chainVerificationTable).Scan(&present); err != nil || !present {
			return err
		}
		rows, err := tx.Query(ctx, `
SELECT partition_key, verified_at FROM elitea_runtime.security_chain_verifications WHERE chain = $1`, chain)
		if err != nil {
			return err
		}
		var (
			partition string
			at        time.Time
		)
		_, err = pgx.ForEachRow(rows, []any{&partition, &at}, func() error {
			out[partition] = at.UTC()
			return nil
		})
		return err
	})
	if err != nil {
		return nil, false, err
	}
	return out, present, nil
}

func (s dbChainVerificationState) RecordFull(ctx context.Context, chain, partition string, at time.Time) error {
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
INSERT INTO elitea_runtime.security_chain_verifications (chain, partition_key, verified_at)
VALUES ($1, $2, $3::timestamp)
ON CONFLICT (chain, partition_key) DO UPDATE
   SET verified_at = GREATEST(elitea_runtime.security_chain_verifications.verified_at, EXCLUDED.verified_at)`,
			chain, partition, naiveUTC(at))
		return err
	})
}

// naiveUTC is t as a naive UTC timestamp literal (the column's form).
func naiveUTC(t time.Time) string { return t.UTC().Format("2006-01-02 15:04:05.999999") }

func (s dbChainVerificationState) Seed(ctx context.Context, chain, partition string, at time.Time) error {
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
INSERT INTO elitea_runtime.security_chain_verifications (chain, partition_key, verified_at)
VALUES ($1, $2, $3::timestamp)
ON CONFLICT (chain, partition_key) DO NOTHING`, chain, partition, naiveUTC(at))
		return err
	})
}
