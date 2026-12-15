package main

// The start-up half of `elitea-main plaintext-credentials` (issue #3719).
//
// Switching ELITEA_GATEWAY_LITERAL_CREDENTIALS to reject refuses every AI
// provider credential row that still holds its secret in plain text. So that
// the switch is safe, Main runs the same seal as `plaintext-credentials seal
// --apply` for those rows (section ai_credentials) once per start, and the
// admin posture counts what is left (plaintext_provider_credentials).
//
// The seal is the CLI's: one row per transaction, the row read again FOR
// UPDATE, a field that already holds a {{secret.NAME}} reference skipped, so
// a second run, or one after an interruption, changes nothing it did before.
// One replica runs it: it holds a session advisory lock for the pass, and a
// replica that cannot take the lock skips the pass. A row it cannot move (a
// field the type does not declare secret, a type this release does not
// describe, an undeclared credential field) is left where it is and stays in
// the posture count. It logs counts only, never a project field or a value.
//
// Rolling back is safe: a sealed row holds {{secret.NAME}}, which every
// earlier release resolves from the project vault the same way. Setting
// ELITEA_SEAL_PLAINTEXT_CREDENTIALS_ON_START=false stops further sealing.

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/secrets"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
)

const (
	// sealPlaintextOnStartEnv switches the start-up seal; unset means on.
	sealPlaintextOnStartEnv = "ELITEA_SEAL_PLAINTEXT_CREDENTIALS_ON_START"
	// plaintextProviderSection is the section of the AI provider rows the
	// gateway reads (and the one ELITEA_GATEWAY_LITERAL_CREDENTIALS judges).
	plaintextProviderSection = "ai_credentials"
	// plaintextStartupTimeout bounds one start-up pass.
	plaintextStartupTimeout = 2 * time.Minute
	// plaintextPostureTTL is how long the posture check reuses a scan.
	plaintextPostureTTL = time.Minute
	// plaintextSealLockKey is the session advisory lock of the start-up
	// pass (a constant no other lock uses).
	plaintextSealLockKey int64 = 0x706c61696e736c // "plainsl"
)

// sealPlaintextOnStartFromEnv reads the switch: true (the default) or false.
func sealPlaintextOnStartFromEnv(lookup func(string) (string, bool)) (bool, error) {
	value, _ := lookup(sealPlaintextOnStartEnv)
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "", "true":
		return true, nil
	case "false":
		return false, nil
	}
	return false, fmt.Errorf("%s must be true or false", sealPlaintextOnStartEnv)
}

// sealPlaintextCredentialsOnStart is the start-up pass. It never stops the
// service: a failure is logged (counts and the error only) and the next start
// tries again.
func sealPlaintextCredentialsOnStart(ctx context.Context, pool *pgxpool.Pool, lookup func(string) (string, bool), logger *slog.Logger) {
	if pool == nil {
		return
	}
	enabled, err := sealPlaintextOnStartFromEnv(lookup)
	if err != nil {
		logger.ErrorContext(ctx, "the plain-text credential seal at start-up is off", "error", err)
		return
	}
	if !enabled {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, plaintextStartupTimeout)
	defer cancel()
	conn, err := pool.Acquire(ctx)
	if err != nil {
		logger.ErrorContext(ctx, "the plain-text credential seal at start-up could not take a connection", "error", err)
		return
	}
	defer conn.Release()
	var locked bool
	if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock($1)`, plaintextSealLockKey).Scan(&locked); err != nil {
		logger.ErrorContext(ctx, "the plain-text credential seal at start-up could not take its lock", "error", err)
		return
	}
	if !locked {
		return // another replica is sealing
	}
	defer func() {
		// The lock is the session's: release it before the connection returns
		// to the pool, with a context that outlives a timed-out pass.
		unlock, stop := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer stop()
		if _, err := conn.Exec(unlock, `SELECT pg_advisory_unlock($1)`, plaintextSealLockKey); err != nil {
			_ = conn.Conn().Close(unlock) // a session that cannot unlock is closed, which frees the lock
		}
	}()

	schemas, err := loadPinnedPlaintextSchemas()
	if err != nil {
		logger.ErrorContext(ctx, "the plain-text credential seal at start-up could not load the schemas", "error", err)
		return
	}
	sealer, err := plaintextSealerFromEnv(lookup, pool, repos.WithProjectVaultCreator(secrets.NewHandler(pool)))
	if err != nil {
		// No usable vault key: nothing can be sealed. The posture check keeps
		// listing the rows.
		logger.WarnContext(ctx, "the plain-text credential seal at start-up has no project vault to write to", "error", err)
		return
	}
	run := &plaintextRun{pool: pool, schemas: schemas, seal: true, apply: true,
		section: plaintextProviderSection, sealer: sealer, newID: newPlaintextSecretID}
	findings, err := run.run(ctx)
	sealed, left := countSealOutcome(findings)
	if err != nil {
		logger.ErrorContext(ctx, "the plain-text credential seal at start-up did not finish; the next start continues",
			"sealed_fields", sealed, "left_fields", left, "error", err)
		return
	}
	if sealed == 0 && left == 0 {
		return
	}
	logger.InfoContext(ctx, "sealed plain-text AI provider credentials into the project vault",
		"sealed_fields", sealed, "left_fields", left)
}

// countSealOutcome counts the fields a pass sealed and the fields it left
// (the ones nothing moves: they stay in the posture count).
func countSealOutcome(findings []plaintextFinding) (sealed, left int) {
	for _, f := range findings {
		if f.Action == actionSealed {
			sealed++
		} else {
			left++
		}
	}
	return sealed, left
}

// plaintextRowsByProject counts, per project, the rows that still hold a
// credential outside the vault: one per row however many fields it has.
func plaintextRowsByProject(findings []plaintextFinding) []adminaccess.PlaintextCredentialCount {
	type rowKey struct {
		project int64
		table   string
		row     int64
	}
	seen := map[rowKey]bool{}
	byProject := map[int64]int{}
	var order []int64
	for _, f := range findings {
		if f.Action == actionSealed {
			continue
		}
		key := rowKey{f.ProjectID, f.Table, f.RowID}
		if seen[key] {
			continue
		}
		seen[key] = true
		if byProject[f.ProjectID] == 0 {
			order = append(order, f.ProjectID)
		}
		byProject[f.ProjectID]++
	}
	out := make([]adminaccess.PlaintextCredentialCount, 0, len(order))
	for _, project := range order {
		out = append(out, adminaccess.PlaintextCredentialCount{ProjectID: project, Rows: byProject[project]})
	}
	return out
}

// plaintextPostureSource is the posture check's reader: a read-only scan of
// the AI provider rows, reused for a minute so a console refresh does not
// read every project again. Nil without a pool.
func plaintextPostureSource(pool *pgxpool.Pool) func(context.Context) ([]adminaccess.PlaintextCredentialCount, error) {
	if pool == nil {
		return nil
	}
	var (
		mu      sync.Mutex
		at      time.Time
		counts  []adminaccess.PlaintextCredentialCount
		schemas plaintextSchemas
	)
	return func(ctx context.Context) ([]adminaccess.PlaintextCredentialCount, error) {
		mu.Lock()
		defer mu.Unlock()
		if !at.IsZero() && time.Since(at) < plaintextPostureTTL {
			return counts, nil
		}
		if schemas == nil {
			loaded, err := loadPinnedPlaintextSchemas()
			if err != nil {
				return nil, err
			}
			schemas = loaded
		}
		run := &plaintextRun{pool: pool, schemas: schemas, section: plaintextProviderSection}
		findings, err := run.run(ctx)
		if err != nil {
			return nil, err
		}
		counts, at = plaintextRowsByProject(findings), time.Now()
		return counts, nil
	}
}
