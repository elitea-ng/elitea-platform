package repos

// The erasure of a person from the answers they gave in chats (ADR-0080, issue
// 5040). The rows are in the schema of each project, without a foreign key to the
// accounts, so the account delete calls EraseDiscoveryClearances.

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// discoveryErasureChunk bounds the schemas that one statement reads, and with
// them the locks it takes.
const discoveryErasureChunk = 100

// discoveryErasureTables are the tables that name a person.
var discoveryErasureTables = []string{"conversation_discovery_clearances", "conversation_discovery_asks"}

// DiscoveryErasureReader reads outside the transaction of the delete, so that
// the locks of the read end with each statement (an installation can have
// thousands of projects).
type DiscoveryErasureReader interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// EraseDiscoveryClearances deletes the answers and the questions of the people in
// every project, and reports how many rows went. It first looks for the tables
// that name one of them, and writes only to those.
func EraseDiscoveryClearances(
	ctx context.Context, reader DiscoveryErasureReader, tx NotificationEraseExecer, userIDs []objectids.UserID,
) (int64, error) {
	if len(userIDs) == 0 {
		return 0, nil
	}
	rows, err := reader.Query(ctx, `
SELECT format('%I.%I', namespace.nspname, class.relname)
FROM pg_class AS class JOIN pg_namespace AS namespace ON namespace.oid = class.relnamespace
WHERE class.relkind = 'r' AND class.relname = ANY($1::text[])
ORDER BY 1`, discoveryErasureTables)
	if err != nil {
		return 0, fmt.Errorf("find the answers of chats: %w", err)
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return 0, fmt.Errorf("find the answers of chats: %w", err)
	}
	people := objectids.PGs(userIDs)
	var total int64
	for start := 0; start < len(tables); start += discoveryErasureChunk {
		chunk := tables[start:min(start+discoveryErasureChunk, len(tables))]
		arms := make([]string, len(chunk))
		for i, table := range chunk {
			arms[i] = fmt.Sprintf(`SELECT %d WHERE EXISTS (SELECT 1 FROM %s WHERE person_id = ANY($1::uuid[]))`, i, table)
		}
		rows, err := reader.Query(ctx, strings.Join(arms, " UNION ALL "), people)
		if err != nil {
			return total, fmt.Errorf("find the answers of a person: %w", err)
		}
		held, err := pgx.CollectRows(rows, pgx.RowTo[int])
		if err != nil {
			return total, fmt.Errorf("find the answers of a person: %w", err)
		}
		for _, i := range held {
			tag, err := tx.Exec(ctx, fmt.Sprintf(`DELETE FROM %s WHERE person_id = ANY($1::uuid[])`, chunk[i]), people)
			if err != nil {
				return total, fmt.Errorf("erase the answers of a person: %w", err)
			}
			total += tag.RowsAffected()
		}
	}
	return total, nil
}
