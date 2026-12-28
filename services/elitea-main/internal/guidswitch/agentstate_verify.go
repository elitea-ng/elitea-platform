package guidswitch

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

// verifyClaimedColumns checks the columns that the agent-state step claims
// (claimedColumns: 31 columns, none of them a line of id_columns.json) of each
// table that exists: the project columns must be uuid, tenant_id of a sandbox
// table must be text. A column that is missing, or has another type (a bigint
// that the conversion did not look for), fails the unit instead of passing.
func verifyClaimedColumns(ctx context.Context, tx pgx.Tx, tables []string) error {
	prefix := "agentstate " + agentStateSchema + "."
	var wrong []string
	for _, key := range (agentSessionsStep{}).claimedColumns() {
		rest, ok := strings.CutPrefix(key, prefix)
		if !ok {
			continue
		}
		table, column, ok := strings.Cut(rest, ".")
		if !ok || !slices.Contains(tables, table) {
			continue
		}
		var have *string
		if err := tx.QueryRow(ctx, `
SELECT format_type(a.atttypid, NULL)
  FROM pg_attribute a JOIN pg_class c ON c.oid = a.attrelid
 WHERE c.relnamespace = $1::regnamespace AND c.relname = $2 AND a.attname = $3 AND NOT a.attisdropped`,
			agentStateSchema, table, column).Scan(&have); err != nil && err != pgx.ErrNoRows {
			return err
		}
		want := "uuid"
		if column == "tenant_id" {
			// The sessions keep tenant_id as text; so do the sandbox tables.
			want = "text"
		}
		switch {
		case have == nil:
			wrong = append(wrong, table+"."+column+" is missing")
		case *have != want:
			wrong = append(wrong, fmt.Sprintf("%s.%s is %s, not %s", table, column, *have, want))
		}
	}
	if len(wrong) > 0 {
		return fmt.Errorf("guidswitch: columns of the agent-state database that the step claims are not converted: %s", strings.Join(wrong, "; "))
	}
	return nil
}
