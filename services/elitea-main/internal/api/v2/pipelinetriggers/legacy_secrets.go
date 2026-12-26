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

// RetireLegacyTriggerSecrets deletes the vault entry of every legacy trigger,
// in every project that still has the table. It returns how many names it
// asked the vault to delete.
func (h *Handler) RetireLegacyTriggerSecrets(ctx context.Context) (int, error) {
	if h == nil || h.pool == nil || h.vault == nil {
		return 0, nil
	}
	schemas, err := h.legacyTriggerSchemas(ctx)
	if err != nil {
		return 0, err
	}
	deleted := 0
	for _, schema := range schemas {
		names, err := h.legacySecretNames(ctx, schema)
		if err != nil {
			return deleted, err
		}
		for _, name := range names {
			if ctx.Err() != nil {
				return deleted, ctx.Err()
			}
			if !strings.HasPrefix(name, legacySecretPrefix) {
				continue
			}
			if err := h.vault.DeleteAdminHiddenSecret(ctx, name); err != nil {
				return deleted, fmt.Errorf("pipelinetriggers: delete a legacy trigger secret: %w", err)
			}
			deleted++
		}
	}
	return deleted, nil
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
	for rows.Next() {
		var tokenID, stored string
		if err := rows.Scan(&tokenID, &stored); err != nil {
			return nil, err
		}
		names = append(names, stored, vaultSecretName(tokenID))
	}
	return names, rows.Err()
}
