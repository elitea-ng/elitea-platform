package pipelinetriggers

// The vault entries of the legacy triggers (ADR-0069 decision 15, issue 4561).
//
// A legacy trigger kept its secret in the hidden vault, under a name that is
// built from the feature `pipeline_trigger` and the token id of the trigger
// (store.go: vaultSecretName), and the row of the trigger names it in
// `secret_name`. After the GUID switch the address of a legacy trigger ends
// (old_address.go), so nothing can use the entry, and an entry nobody can use is
// a secret nobody reviews. This pass deletes them.
//
// WHAT IT TOUCHES. Only a name that starts with `pipeline_trigger__`. The
// entries of a webhook (feature `inbound_webhook`), of the identity providers
// and of every other feature have other names, and a name that is not a
// legacy one is skipped even when a row names it, so a damaged row cannot send
// this pass to another feature's secret.
//
// WHAT IT LEAVES. The rows of `pipeline_triggers` stay as evidence, with their
// `secret_name` and `token_hash`. The pass reads that column and writes nothing
// to the table. A delete of a name that is not there succeeds, so the pass can
// run again and again and does nothing when the work is done.
//
// This is NOT part of the conversion of the switch (internal/guidswitch): the
// conversion keeps its own steps, and the cleanup is a job of the platform that
// runs after it, from the scheduled sweep.

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
)

// legacySecretPrefix is the start of every legacy trigger secret name.
const legacySecretPrefix = vaultFeature + "__"

// LegacySecretRetirement is what one pass did.
type LegacySecretRetirement struct {
	// Deleted is how many names the vault was asked to delete and did.
	Deleted int
	// Failed is how many deletes the vault refused, and how many projects could
	// not be read. The pass goes on after each of them.
	Failed int
}

// RetireLegacyTriggerSecrets deletes the vault entry of every legacy trigger,
// in every project that still has the table.
//
// A delete that fails, or a project that cannot be read, does not stop the
// pass: the rest is done, the failures are counted, and the error says how many
// there were, so the next sweep tries again. A pass that ends with no failure
// is remembered by this process, and the sweep does not delete the names again
// until the process restarts: the routes that made a legacy trigger are gone,
// so no entry can appear after a clean pass.
func (h *Handler) RetireLegacyTriggerSecrets(ctx context.Context) (LegacySecretRetirement, error) {
	var result LegacySecretRetirement
	if h == nil || h.pool == nil || h.vault == nil || h.legacySecretsRetired.Load() {
		return result, nil
	}
	schemas, err := h.legacyTriggerSchemas(ctx)
	if err != nil {
		return result, err
	}
	var first error
	fail := func(err error) {
		result.Failed++
		if first == nil {
			first = err
		}
	}
	for _, schema := range schemas {
		names, err := h.legacySecretNames(ctx, schema)
		if err != nil {
			fail(err)
			continue
		}
		for _, name := range names {
			if ctx.Err() != nil {
				return result, ctx.Err()
			}
			if !strings.HasPrefix(name, legacySecretPrefix) {
				continue
			}
			if err := h.vault.DeleteAdminHiddenSecret(ctx, name); err != nil {
				fail(fmt.Errorf("pipelinetriggers: delete a legacy trigger secret: %w", err))
				continue
			}
			result.Deleted++
		}
	}
	if result.Failed > 0 {
		return result, fmt.Errorf("pipelinetriggers: %d legacy trigger secret steps failed, the first: %w", result.Failed, first)
	}
	h.legacySecretsRetired.Store(true)
	return result, nil
}

// legacyTriggerSchemas lists the tenant schemas that hold the old table.
func (h *Handler) legacyTriggerSchemas(ctx context.Context) ([]string, error) {
	rows, err := h.pool.Query(ctx, `
SELECT namespace.nspname
  FROM pg_class AS relation
  JOIN pg_namespace AS namespace ON namespace.oid = relation.relnamespace
 WHERE relation.relname = 'pipeline_triggers' AND relation.relkind = 'r' AND namespace.nspname LIKE 'p\_%'`)
	if err != nil {
		return nil, fmt.Errorf("pipelinetriggers: list the projects with legacy triggers: %w", err)
	}
	defer rows.Close()
	var schemas []string
	for rows.Next() {
		var schema string
		if err := rows.Scan(&schema); err != nil {
			return nil, err
		}
		schemas = append(schemas, schema)
	}
	return schemas, rows.Err()
}

// legacySecretNames reads the names of one project: the column of the row and
// the name its token id derives, which are the same for every row this service
// wrote.
func (h *Handler) legacySecretNames(ctx context.Context, schema string) ([]string, error) {
	rows, err := h.pool.Query(ctx, fmt.Sprintf(
		`SELECT token_id, secret_name FROM %s.pipeline_triggers`, pgx.Identifier{schema}.Sanitize()))
	if err != nil {
		return nil, fmt.Errorf("pipelinetriggers: read the legacy triggers of a project: %w", err)
	}
	defer rows.Close()
	var names []string
	seen := map[string]bool{}
	for rows.Next() {
		var tokenID, stored string
		if err := rows.Scan(&tokenID, &stored); err != nil {
			return nil, err
		}
		// The stored name and the derived one are the same for every row this
		// service wrote: one delete, not two.
		for _, name := range []string{stored, vaultSecretName(tokenID)} {
			if !seen[name] {
				seen[name] = true
				names = append(names, name)
			}
		}
	}
	return names, rows.Err()
}
