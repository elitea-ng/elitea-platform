package main

// CI-only: skipped without ELITEA_TEST_DATABASE_URL.

import (
	"io"
	"log/slog"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
)

// The routine of the Schedules page removes the assistant grants that ended
// more than a day ago, and only those.
func TestTheHousekeepingRoutineRemovesOldAssistantGrants(t *testing.T) {
	pool := dbtest.New(t).Pool
	ctx := t.Context()
	insert := func(age string, digest string) string {
		turn := uuid.NewString()
		_, err := pool.Exec(ctx, `
INSERT INTO elitea_auth.admin_assistant_grants (id, turn_id, person_id, browser_session_ref, digest, created_at, expires_at)
VALUES (gen_random_uuid(), $1::uuid, gen_random_uuid(), 1, $2, now() - $3::interval, now() - $3::interval + interval '10 minutes')`,
			turn, digest, age)
		require.NoError(t, err)
		return turn
	}
	old := insert("3 days", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
	recent := insert("1 hour", "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb")

	outcome, err := agentPlanHousekeepingPass(ctx, pool, slog.New(slog.NewTextHandler(io.Discard, nil)))
	require.NoError(t, err)
	require.Equal(t, "ok", string(outcome))
	var oldRows, recentRows int
	require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM elitea_auth.admin_assistant_grants WHERE turn_id = $1::uuid`, old).Scan(&oldRows))
	require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM elitea_auth.admin_assistant_grants WHERE turn_id = $1::uuid`, recent).Scan(&recentRows))
	require.Zero(t, oldRows, "a grant that ended three days ago stays")
	require.Equal(t, 1, recentRows)
}
