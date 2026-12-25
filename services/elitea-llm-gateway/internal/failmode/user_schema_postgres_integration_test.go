package failmode

import (
	"context"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// The member scope id is "{project GUID}:{user GUID}", 73 characters, and the
// gateway's user columns hold GUIDs. The schema the product ships has to take
// both; this runs against it (it needs ELITEA_TEST_DATABASE_URL, like the other
// Postgres tests of this package, and is skipped without one).
func TestPostgres_TheSchemaTakesAMemberScopeAndGUIDUsers(t *testing.T) {
	pool := openTestPool(t)
	ctx := context.Background()

	var width int
	if err := pool.QueryRow(ctx, `SELECT COALESCE(character_maximum_length, 1000000)
		FROM information_schema.columns
		WHERE table_schema = 'gateway' AND table_name = 'llm_budget_accumulators' AND column_name = 'scope_id'`).Scan(&width); err != nil {
		t.Fatal(err)
	}
	scopeID := UserScopeID(objectids.ProjectIDFromTestNumber(42), objectids.UserIDFromTestNumber(7))
	if width < len(scopeID) {
		t.Fatalf("gateway.llm_budget_accumulators.scope_id holds %d characters, a member scope id is %d", width, len(scopeID))
	}

	rows, err := pool.Query(ctx, `SELECT table_name, column_name, data_type FROM information_schema.columns
		WHERE table_schema = 'gateway' AND column_name IN ('user_id', 'actor_user_id') AND data_type <> 'uuid'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var table, column, kind string
		if err := rows.Scan(&table, &column, &kind); err != nil {
			t.Fatal(err)
		}
		t.Errorf("gateway.%s.%s is %s, want uuid", table, column, kind)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
}
