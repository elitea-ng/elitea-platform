package repos

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

// applySkillTrustMigration adds tenant 0250 (skill_trust) to the baseline-migrated
// p_00000000000000000000000000000001, which is where this pool's skills tables come from.
func applySkillTrustMigration(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	// The converted catalog has the table already (tenant 0250 ran before the
	// conversion, which moved its ids to GUIDs): there is nothing to apply, and the
	// old file would write numbers into the GUID columns.
	var exists bool
	if err := pool.QueryRow(context.Background(), `SELECT to_regclass('p_00000000000000000000000000000001.skill_trust') IS NOT NULL`).Scan(&exists); err != nil || !exists {
		t.Fatalf("the skill trust table of the default project: exists=%v err=%v", exists, err)
	}
}
