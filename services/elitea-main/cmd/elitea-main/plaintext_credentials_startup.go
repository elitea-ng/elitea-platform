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
	"golang.org/x/sync/singleflight"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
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
	// plaintextPostureTTL is how long the posture check reuses a scan, and
	// plaintextPostureFailureTTL how long it reuses a failed one.
	plaintextPostureTTL        = time.Minute
	plaintextPostureFailureTTL = 5 * time.Second
	// plaintextPostureScanTimeout bounds one scan, whoever asked for it.
	plaintextPostureScanTimeout = 30 * time.Second
	// plaintextSealLockKey is the session advisory lock of the start-up
	// pass (a constant no other lock uses).
	plaintextSealLockKey int64 = 0x706c61696e736c // "plainsl"
	// mcpClientSecretSealLockKey is the lock of the MCP credential move
	// (#4043, #4088), its own so it never waits on the AI provider pass.
	mcpClientSecretSealLockKey int64 = 0x6d63707365616c // "mcpseal"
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
	runStartupSeal(ctx, pool, lookup, logger, startupSeal{
		lockKey: plaintextSealLockKey,
		name:    "plain-text credential seal",
		done:    "sealed plain-text AI provider credentials into the project vault",
		run:     plaintextRun{section: plaintextProviderSection},
	})
}

// sealMCPCredentialsOnStart moves the client secret and the typed header
// values of every MCP toolkit (`mcp`, `mcp_<server>`, `mcp_config`) still
// stored with the ordinary settings into the project vault (#4043, #4088).
// Until #4043 the Remote MCP schema did not mark client_secret secret, so a
// save kept it in plain text; the run and the OAuth token exchange now redeem
// the field from the vault, and a run refuses a plain-text value. Until #4088
// a save kept a typed header (a personal token) in plain text, every read hid
// it, and the next save dropped it; a save now seals it, and this pass moves
// the rows saved before, so their next read serves the reference and the
// edit keeps it. It is the same pass as the AI provider seal, over the MCP
// toolkit rows only, under its own lock (the same key as before #4088, so
// replicas of both releases never run it twice at once): idempotent (a
// reference is skipped), one row per transaction, counts-only logging, and
// the same ELITEA_SEAL_PLAINTEXT_CREDENTIALS_ON_START switch.
func sealMCPCredentialsOnStart(ctx context.Context, pool *pgxpool.Pool, lookup func(string) (string, bool), logger *slog.Logger) {
	runStartupSeal(ctx, pool, lookup, logger, startupSeal{
		lockKey: mcpClientSecretSealLockKey,
		name:    "MCP credential move",
		done:    "moved plain-text MCP client secrets and header values into the project vault",
		run:     plaintextRun{mcpToolkits: true},
		// Only the client secrets and the header values are this pass's:
		// another credential in an MCP row (an operator parameter) is not
		// counted as left.
		secretFieldsOnly: true,
		unmoved: "MCP toolkits hold a client secret or a header value in plain text: a run of one with a " +
			"client secret is refused (secret_not_sealed) and an edit drops a hidden header until it is moved: " +
			"run `elitea-main plaintext-credentials seal --apply`",
	})
}

// startupSeal is one start-up seal pass: its lock, the words its log lines
// use, and the rows it reads (run's filters; the rest is filled in).
type startupSeal struct {
	lockKey int64
	name    string
	done    string
	run     plaintextRun
	// secretFieldsOnly counts only the declared secret fields in the outcome.
	secretFieldsOnly bool
	// unmoved, when set, is the warning logged with a count when the pass
	// cannot move anything (switched off, or no vault key) and rows wait.
	unmoved string
}

func runStartupSeal(ctx context.Context, pool *pgxpool.Pool, lookup func(string) (string, bool), logger *slog.Logger, pass startupSeal) {
	if pool == nil {
		return
	}
	enabled, err := sealPlaintextOnStartFromEnv(lookup)
	if err != nil {
		logger.ErrorContext(ctx, "the "+pass.name+" at start-up is off", "error", err)
		return
	}
	ctx, cancel := context.WithTimeout(ctx, plaintextStartupTimeout)
	defer cancel()
	if !enabled {
		warnUnmoved(ctx, pool, logger, pass)
		return
	}
	conn, err := pool.Acquire(ctx)
	if err != nil {
		logger.ErrorContext(ctx, "the "+pass.name+" at start-up could not take a connection", "error", err)
		return
	}
	defer conn.Release()
	var locked bool
	if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock($1)`, pass.lockKey).Scan(&locked); err != nil {
		logger.ErrorContext(ctx, "the "+pass.name+" at start-up could not take its lock", "error", err)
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
		if _, err := conn.Exec(unlock, `SELECT pg_advisory_unlock($1)`, pass.lockKey); err != nil {
			_ = conn.Conn().Close(unlock) // a session that cannot unlock is closed, which frees the lock
		}
	}()

	schemas, err := loadPinnedPlaintextSchemas()
	if err != nil {
		logger.ErrorContext(ctx, "the "+pass.name+" at start-up could not load the schemas", "error", err)
		return
	}
	sealer, err := plaintextSealerFromEnv(lookup, pool, repos.WithProjectVaultCreator(secrets.NewHandler(pool)))
	if err != nil {
		// No usable vault key: nothing can be sealed. The posture check keeps
		// listing the rows.
		logger.WarnContext(ctx, "the "+pass.name+" at start-up has no project vault to write to", "error", err)
		warnUnmoved(ctx, pool, logger, pass)
		return
	}
	run := pass.run
	run.pool, run.schemas, run.seal, run.apply = pool, schemas, true, true
	run.sealer, run.newID = sealer, newPlaintextSecretID
	findings, err := run.run(ctx)
	if pass.secretFieldsOnly {
		findings = secretFieldFindings(findings)
	}
	sealed, left := countSealOutcome(findings)
	if err != nil {
		logger.ErrorContext(ctx, "the "+pass.name+" at start-up did not finish; the next start continues",
			"sealed_fields", sealed, "left_fields", left, "error", err)
		return
	}
	if sealed == 0 && left == 0 {
		return
	}
	logger.InfoContext(ctx, pass.done, "sealed_fields", sealed, "left_fields", left)
}

// secretFieldFindings keeps the findings of declared secret fields: the
// ones a seal moves, or failed to.
func secretFieldFindings(findings []plaintextFinding) []plaintextFinding {
	kept := findings[:0:0]
	for _, f := range findings {
		if f.Reason == reasonSecretNotSealed {
			kept = append(kept, f)
		}
	}
	return kept
}

// warnUnmoved logs pass.unmoved with the number of secret fields still in
// plain text, read without writing anything, when the pass cannot move
// them. It logs counts only.
func warnUnmoved(ctx context.Context, pool *pgxpool.Pool, logger *slog.Logger, pass startupSeal) {
	if pass.unmoved == "" {
		return
	}
	schemas, err := loadPinnedPlaintextSchemas()
	if err != nil {
		return
	}
	run := pass.run
	run.pool, run.schemas = pool, schemas
	findings, _ := run.run(ctx)
	if waiting := len(secretFieldFindings(findings)); waiting > 0 {
		logger.WarnContext(ctx, pass.unmoved, "unmoved_fields", waiting)
	}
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
		key := rowKey{f.ProjectID.Int64(), f.Table, f.RowID}
		if seen[key] {
			continue
		}
		seen[key] = true
		if byProject[f.ProjectID.Int64()] == 0 {
			order = append(order, f.ProjectID.Int64())
		}
		byProject[f.ProjectID.Int64()]++
	}
	out := make([]adminaccess.PlaintextCredentialCount, 0, len(order))
	for _, project := range order {
		out = append(out, adminaccess.PlaintextCredentialCount{ProjectID: objectids.ProjectIDFromInt64(project), Rows: byProject[project]})
	}
	return out
}

// plaintextPostureSource is the posture check's reader: a read-only scan of
// the AI provider rows, shared by every caller and reused for a minute so a
// console refresh does not read every project again. The scan runs outside
// the cache lock and under its own context, so a caller whose request ends
// stops waiting without cancelling it, and a failed scan is remembered for
// a few seconds so a refresh loop does not repeat it. A scan that fails in
// part still counts the rows it read; the error is returned with them only
// when nothing could be read. Nil without a pool.
func plaintextPostureSource(pool *pgxpool.Pool) func(context.Context) ([]adminaccess.PlaintextCredentialCount, error) {
	if pool == nil {
		return nil
	}
	type cached struct {
		counts []adminaccess.PlaintextCredentialCount
		err    error
		at     time.Time
	}
	var (
		mu      sync.Mutex
		last    *cached
		flight  singleflight.Group
		schemas plaintextSchemas
	)
	scan := func() (any, error) {
		ctx, cancel := context.WithTimeout(context.Background(), plaintextPostureScanTimeout)
		defer cancel()
		mu.Lock()
		loaded := schemas
		mu.Unlock()
		if loaded == nil {
			pinned, err := loadPinnedPlaintextSchemas()
			if err != nil {
				return &cached{err: err, at: time.Now()}, nil
			}
			loaded = pinned
			mu.Lock()
			schemas = loaded
			mu.Unlock()
		}
		run := &plaintextRun{pool: pool, schemas: loaded, section: plaintextProviderSection}
		findings, err := run.run(ctx)
		result := &cached{counts: plaintextRowsByProject(findings), at: time.Now()}
		if err != nil && len(findings) == 0 {
			result.err = err
		}
		mu.Lock()
		last = result
		mu.Unlock()
		return result, nil
	}
	return func(ctx context.Context) ([]adminaccess.PlaintextCredentialCount, error) {
		mu.Lock()
		hit := last
		mu.Unlock()
		if hit != nil {
			ttl := plaintextPostureTTL
			if hit.err != nil {
				ttl = plaintextPostureFailureTTL
			}
			if time.Since(hit.at) < ttl {
				return hit.counts, hit.err
			}
		}
		select {
		case res := <-flight.DoChan("scan", scan):
			got := res.Val.(*cached)
			return got.counts, got.err
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}
