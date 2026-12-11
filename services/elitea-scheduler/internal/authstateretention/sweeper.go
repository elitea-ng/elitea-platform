// Package authstateretention bounds the browser sign-in state tables of
// elitea-main with batched deletes:
//
//   - elitea_auth.form_sessions, form_login_transactions and
//     browser_attempt_windows (shared migration 0153): the Form graph's
//     sessions, one-time login transactions and attempt windows;
//   - elitea_auth.browser_sessions (shared migration 0117): the OIDC and
//     SAML planes' sessions. Its store has a DeleteExpired that nothing ever
//     called, so until this sweeper the table grew without bound;
//   - public.auth_core__token rows the platform minted for its own use
//     (shared 0375, issue 2961: purpose run, project_system or callback).
//     elitea-main mints one per run and per callback, each expiring within
//     a day, so without this step the table grows with every run. A token a
//     person created (purpose NULL) is never touched here.
//
// Correctness never depends on this sweeper. Every read in elitea-main
// filters on the expiry column, so an expired row is already absent to it.
// What the sweeper adds is that the tables stop growing.
//
// A Form session row that still owes a session audit event is kept (shared
// 0340, ADR-0058 E10.3b): elitea-main's lifecycle relay
// (main.browser_session_audit) records a Form sign-in, sign-out and expiry
// from the row, and marks it when it has. So an expired Form row goes only
// when it names no person (a pre-login row) or both its start and its end
// are marked. On a database where elitea-main has not applied 0340 yet, the
// row has no marks to wait for, and the statement of the previous release
// runs.
//
// It honours the maintenance gate like the audit and sync sweepers: an
// operator who froze writes for maintenance gets no deletes from here either.
package authstateretention

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/routines"
	"github.com/jackc/pgx/v5"
)

// Defaults.
const (
	DefaultInterval          = 5 * time.Minute
	DefaultBatchSize         = 1000
	DefaultMaxBatchesPerPass = 50
	// expiryGrace keeps an expired Form row an hour past its expiry, so a
	// request racing the boundary and an operator reading a just-failed
	// sign-in still find it.
	expiryGrace = time.Hour
	// BrowserSessionGrace keeps an expired OIDC or SAML session a day, so a
	// support question about a sign-out ("why was I signed out?") still has
	// the row (0117's header).
	BrowserSessionGrace = 24 * time.Hour
	// PurposeTokenGrace keeps an expired purpose token a day, so a question
	// about a run that just ended ("which token did it use?") still finds
	// the row.
	PurposeTokenGrace = 24 * time.Hour
)

// purposeTokenDependents are the tables that name an auth_core__token row
// by token_id. Each is deleted from only when it exists.
var purposeTokenDependents = []string{
	"elitea_identity.token_project_binding",
	"elitea_identity.token_lifecycle",
	"elitea_identity.callback_token_grant",
}

// purposeTokenSQL deletes a batch of expired purpose tokens and the rows of
// the present dependents that name them.
func purposeTokenSQL(present []string) string {
	statement := `
			WITH doomed AS (
			    SELECT id FROM public.auth_core__token
			    WHERE purpose IS NOT NULL AND expires < $1
			    ORDER BY expires LIMIT $2 FOR UPDATE SKIP LOCKED
			)`
	for i, table := range present {
		statement += `, dependent_` + string(rune('a'+i)) + ` AS (
			    DELETE FROM ` + table + ` AS dependent USING doomed
			    WHERE dependent.token_id = doomed.id RETURNING 1
			)`
	}
	return statement + `, gone AS (
			    DELETE FROM public.auth_core__token AS victim
			    USING doomed WHERE victim.id = doomed.id RETURNING 1
			)
			SELECT count(*) FROM gone`
}

// Store is the database seam (a *pgxpool.Pool satisfies it).
type Store interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Gate reports an active maintenance window (maintenance.(*Switch).Active).
type Gate func(ctx context.Context) bool

// Config tunes the sweeper.
type Config struct {
	Interval          time.Duration
	BatchSize         int
	MaxBatchesPerPass int
}

type step struct {
	// name is the table's qualified name; to_regclass reads it.
	name string
	sql  string
	// grace is how long past its expiry a row is kept.
	grace time.Duration
	// column, when set, is a column sql needs. A table without it (an
	// older elitea-main schema) runs unmarkedSQL instead.
	column      string
	unmarkedSQL string
}

// Each statement takes $1 (the cutoff) and $2 (the batch size), deletes at
// most $2 rows, and answers how many it deleted. SKIP LOCKED leaves a row that
// a sign-in holds right now for the next pass.
var steps = []step{
	{
		name: "elitea_auth.form_sessions",
		sql: `
			WITH doomed AS (
			    SELECT id_hash FROM elitea_auth.form_sessions
			    WHERE expires_at < $1
			      AND (user_id IS NULL
			           OR (start_audited_at IS NOT NULL AND ended_at IS NOT NULL
			               AND end_audited_at IS NOT NULL))
			    ORDER BY expires_at LIMIT $2 FOR UPDATE SKIP LOCKED
			), gone AS (
			    DELETE FROM elitea_auth.form_sessions AS victim
			    USING doomed WHERE victim.id_hash = doomed.id_hash RETURNING 1
			)
			SELECT count(*) FROM gone`,
		grace:  expiryGrace,
		column: "end_audited_at",
		unmarkedSQL: `
			WITH doomed AS (
			    SELECT id_hash FROM elitea_auth.form_sessions
			    WHERE expires_at < $1 ORDER BY expires_at LIMIT $2 FOR UPDATE SKIP LOCKED
			), gone AS (
			    DELETE FROM elitea_auth.form_sessions AS victim
			    USING doomed WHERE victim.id_hash = doomed.id_hash RETURNING 1
			)
			SELECT count(*) FROM gone`,
	},
	{
		name: "elitea_auth.form_login_transactions",
		sql: `
			WITH doomed AS (
			    SELECT id FROM elitea_auth.form_login_transactions
			    WHERE expires_at < $1 ORDER BY expires_at LIMIT $2 FOR UPDATE SKIP LOCKED
			), gone AS (
			    DELETE FROM elitea_auth.form_login_transactions AS victim
			    USING doomed WHERE victim.id = doomed.id RETURNING 1
			)
			SELECT count(*) FROM gone`,
		grace: expiryGrace,
	},
	{
		name: "elitea_auth.browser_attempt_windows",
		sql: `
			WITH doomed AS (
			    SELECT key FROM elitea_auth.browser_attempt_windows
			    WHERE window_ends_at < $1 ORDER BY window_ends_at LIMIT $2 FOR UPDATE SKIP LOCKED
			), gone AS (
			    DELETE FROM elitea_auth.browser_attempt_windows AS victim
			    USING doomed WHERE victim.key = doomed.key RETURNING 1
			)
			SELECT count(*) FROM gone`,
		grace: expiryGrace,
	},
	{
		// The platform's own short-lived tokens. The rows that name a token
		// (its project binding, lifecycle stamp and callback grant) are
		// deleted with it in the same statement: their foreign keys cascade
		// only where the guarded migrations that add them found the table,
		// so the sweep does not rely on them. A table this database does not
		// have is not named: purposeTokenSQL is built for the tables present.
		name:   "public.auth_core__token",
		column: "purpose",
		grace:  PurposeTokenGrace,
	},
	{
		name: "elitea_auth.browser_sessions",
		sql: `
			WITH doomed AS (
			    SELECT id FROM elitea_auth.browser_sessions
			    WHERE expires_at < $1 ORDER BY expires_at LIMIT $2 FOR UPDATE SKIP LOCKED
			), gone AS (
			    DELETE FROM elitea_auth.browser_sessions AS victim
			    USING doomed WHERE victim.id = doomed.id RETURNING 1
			)
			SELECT count(*) FROM gone`,
		grace: BrowserSessionGrace,
	},
}

// probeSQL answers whether the table $1 exists and whether it has the
// column $2 (false for an empty $2).
const probeSQL = `
SELECT to_regclass($1::text) IS NOT NULL,
       EXISTS (
           SELECT 1 FROM pg_attribute
           WHERE attrelid = to_regclass($1::text) AND attname = $2::text
             AND attnum > 0 AND NOT attisdropped)`

// Sweeper runs the passes.
type Sweeper struct {
	store  Store
	gate   Gate
	cfg    Config
	logger *slog.Logger
	now    func() time.Time
}

// New builds a sweeper.
func New(store Store, gate Gate, cfg Config, logger *slog.Logger) (*Sweeper, error) {
	if store == nil {
		return nil, errors.New("auth state retention sweep needs a store")
	}
	if gate == nil {
		return nil, errors.New("auth state retention sweep needs a maintenance gate")
	}
	if cfg.Interval <= 0 {
		cfg.Interval = DefaultInterval
	}
	if cfg.BatchSize <= 0 {
		cfg.BatchSize = DefaultBatchSize
	}
	if cfg.MaxBatchesPerPass <= 0 {
		cfg.MaxBatchesPerPass = DefaultMaxBatchesPerPass
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &Sweeper{store: store, gate: gate, cfg: cfg, logger: logger, now: time.Now}, nil
}

// Stats is one pass's result.
type Stats struct {
	// Deleted is rows deleted per table.
	Deleted map[string]int64
	// Absent names tables this database does not have yet (elitea-main has
	// not applied the migration that creates them). They are skipped.
	Absent []string
	// Drained is false when a table hit MaxBatchesPerPass with rows left.
	Drained bool
	// Suppressed is true when maintenance mode stopped the pass.
	Suppressed bool
}

// Sweep runs one pass.
func (s *Sweeper) Sweep(ctx context.Context) (Stats, error) {
	stats := Stats{Deleted: map[string]int64{}, Drained: true}
	if s.gate(ctx) {
		stats.Suppressed = true
		return stats, nil
	}
	now := s.now().UTC()
	for _, current := range steps {
		var present, hasColumn bool
		if err := s.store.QueryRow(ctx, probeSQL, current.name, current.column).Scan(&present, &hasColumn); err != nil {
			return stats, errors.Join(errors.New("authstateretention: probe "+current.name), err)
		}
		if !present {
			stats.Absent = append(stats.Absent, current.name)
			continue
		}
		statement := current.sql
		if current.column != "" && !hasColumn {
			statement = current.unmarkedSQL
		}
		if current.name == "public.auth_core__token" {
			if !hasColumn {
				// elitea-main has not applied shared 0375: no row has a
				// purpose, so there is nothing of this step's to delete.
				stats.Absent = append(stats.Absent, current.name+".purpose")
				continue
			}
			present, err := s.presentTables(ctx, purposeTokenDependents)
			if err != nil {
				return stats, err
			}
			statement = purposeTokenSQL(present)
		}
		cutoff := now.Add(-current.grace)
		drained := false
		for batch := 0; batch < s.cfg.MaxBatchesPerPass; batch++ {
			if err := ctx.Err(); err != nil {
				return stats, err
			}
			var deleted int64
			if err := s.store.QueryRow(ctx, statement, cutoff, s.cfg.BatchSize).Scan(&deleted); err != nil {
				return stats, errors.Join(errors.New("authstateretention: "+current.name), err)
			}
			stats.Deleted[current.name] += deleted
			if deleted < int64(s.cfg.BatchSize) {
				drained = true
				break
			}
		}
		stats.Drained = stats.Drained && drained
	}
	return stats, nil
}

// presentTables answers the tables of names that exist, in order.
func (s *Sweeper) presentTables(ctx context.Context, names []string) ([]string, error) {
	present := make([]string, 0, len(names))
	for _, name := range names {
		var exists, unused bool
		if err := s.store.QueryRow(ctx, probeSQL, name, "").Scan(&exists, &unused); err != nil {
			return nil, errors.Join(errors.New("authstateretention: probe "+name), err)
		}
		if exists {
			present = append(present, name)
		}
	}
	return present, nil
}

func (s *Sweeper) runOnce(ctx context.Context) (string, error) {
	timeout := s.cfg.Interval / 2
	if timeout < time.Minute {
		timeout = time.Minute
	}
	passCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	stats, err := s.Sweep(passCtx)
	if err != nil {
		s.logger.Error("authstateretention: sweep pass failed", "err", err)
		return routines.OutcomeError, err
	}
	if stats.Suppressed {
		s.logger.Info("authstateretention: maintenance mode is active; not sweeping")
		return routines.OutcomeMaintenance, nil
	}
	attributes := make([]any, 0, 2*len(stats.Deleted)+4)
	for name, count := range stats.Deleted {
		attributes = append(attributes, name, count)
	}
	attributes = append(attributes, "drained", stats.Drained)
	if len(stats.Absent) > 0 {
		// Not an error: the scheduler can start before elitea-main migrates.
		attributes = append(attributes, "absent_tables", stats.Absent)
	}
	s.logger.Info("authstateretention: sweep pass complete", attributes...)
	if !stats.Drained {
		s.logger.Warn("authstateretention: a table hit the batch ceiling with rows still expired",
			"max_batches_per_pass", s.cfg.MaxBatchesPerPass, "batch_size", s.cfg.BatchSize)
	}
	return routines.OutcomeOK, nil
}

// Pass runs one pass and reports its outcome word; the routine registry loop
// (libs/go/routines) calls it on the operator-configured schedule.
func (s *Sweeper) Pass(ctx context.Context) (string, error) { return s.runOnce(ctx) }
