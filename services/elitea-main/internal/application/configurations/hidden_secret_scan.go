package configurations

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// The scan that decides which hidden vault secrets nothing references any
// more. It is shared by every write that can orphan one: a configuration
// update or delete (api/v2/configurations, #1204) and a toolkit update or
// delete (api/v2/toolkits, #4102), so the two never disagree about what
// counts as a reference.

// HiddenSecretPurger removes hidden secrets from a project vault inside the
// transaction the caller owns. The vault repository the router composes
// implements it next to the seal.
type HiddenSecretPurger interface {
	PurgeProjectHiddenSecrets(ctx context.Context, tx pgx.Tx, projectID objectids.ProjectID, names []string) error
}

// PurgeUnreferencedHiddenSecrets deletes, from the project vault, the names in
// candidates that no json or jsonb column of the tenant schema references any
// more, in the caller's transaction and AFTER the row write: the row lock is
// taken before the vault lock, and the scan reads the caller's own uncommitted
// write. A name that anything still references is kept; so is every name when
// the scan cannot tell (UnreferencedHiddenSecrets).
func PurgeUnreferencedHiddenSecrets(
	ctx context.Context,
	tx pgx.Tx,
	purger HiddenSecretPurger,
	schema string,
	projectID objectids.ProjectID,
	candidates []string,
) error {
	if len(candidates) == 0 {
		return nil
	}
	orphaned, err := UnreferencedHiddenSecrets(ctx, tx, schema, candidates)
	if err != nil {
		return err
	}
	if len(orphaned) == 0 {
		return nil
	}
	return purger.PurgeProjectHiddenSecrets(ctx, tx, projectID, orphaned)
}

// UnreferencedHiddenSecrets returns the names in `candidates` that no
// settings-bearing json/jsonb column of `schema` mentions.
//
// WHICH COLUMNS. A sealed reference is copied well beyond the configuration
// and toolkit rows: agent version snapshots, a conversation's participant
// settings (and a fork's copy of them), evaluation run snapshots, legacy-era
// tables this service does not know the shape of. That set is open-ended, so
// the scan is too: every json and jsonb column of every table of the tenant
// schema, read from pg_catalog at purge time, so a table added later is
// covered without touching this code. Only the transcript tables are left
// out (settingsFreeTables): they record what a turn did and are never read
// back as settings, and they are the tenant's largest tables by far.
//
// The match is a substring of the column's JSON text, which over-counts on
// purpose: a reference embedded in a longer string ("Bearer {{secret.X}}")
// keeps the secret. Names are 32-hex, so they carry no LIKE or JSON escape.
//
// A catalog read that does not even list configuration.data is not a scan
// this function can trust, so it purges nothing.
func UnreferencedHiddenSecrets(
	ctx context.Context,
	tx pgx.Tx,
	schema string,
	candidates []string,
) ([]string, error) {
	// schema is the quoted identifier (tenantSchema); to_regnamespace reads
	// it as such. A partition is scanned through its parent, never twice.
	rows, err := tx.Query(ctx, `
		SELECT c.relname::text, a.attname::text
		FROM pg_catalog.pg_class c
		JOIN pg_catalog.pg_attribute a ON a.attrelid = c.oid
		WHERE c.relnamespace = to_regnamespace($1)
		  AND c.relkind IN ('r', 'p') AND NOT c.relispartition
		  AND a.attnum > 0 AND NOT a.attisdropped
		  AND a.atttypid IN ('json'::regtype, 'jsonb'::regtype)
		  AND NOT (c.relname = ANY($2::text[]))
		  AND c.relname NOT LIKE 'chat\_message\_%'
		  AND c.relname NOT LIKE 'chat\_messages\_%'
		ORDER BY 1, 2`, schema, settingsFreeTables)
	if err != nil {
		return nil, err
	}
	type column struct{ table, name string }
	columns, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (column, error) {
		var c column
		err := row.Scan(&c.table, &c.name)
		return c, err
	})
	if err != nil {
		return nil, err
	}

	var (
		clauses       strings.Builder
		matches       []string
		table         string
		sawConfigData bool
	)
	flush := func() {
		if table == "" {
			return
		}
		fmt.Fprintf(&clauses, `
			AND NOT EXISTS (SELECT 1 FROM %s x WHERE %s)`,
			schema+"."+pgx.Identifier{table}.Sanitize(), strings.Join(matches, " OR "))
		matches = matches[:0]
	}
	for _, c := range columns {
		if c.table != table {
			flush()
			table = c.table
		}
		if c.table == "configuration" && c.name == "data" {
			sawConfigData = true
		}
		matches = append(matches, fmt.Sprintf(
			`strpos(x.%s::text, '{{secret.' || n || '}}') > 0`, pgx.Identifier{c.name}.Sanitize()))
	}
	flush()
	if !sawConfigData {
		return nil, nil
	}

	query := `SELECT n FROM unnest($1::text[]) AS n WHERE true` + clauses.String() + `
		ORDER BY n`
	found, err := tx.Query(ctx, query, candidates)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(found, pgx.RowTo[string])
}

// settingsFreeTables are the tenant tables, besides the chat_message_* and
// chat_messages_* transcript families, whose json columns hold run records
// rather than settings (UnreferencedHiddenSecrets).
var settingsFreeTables = []string{
	"chat_canvas_versions",
	"configuration_validation_projection",
	"eval_results",
	"pipeline_trigger_deliveries",
}
