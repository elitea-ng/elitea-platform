package repos

// The readers of the retention jobs match a legal hold by the GUID of its
// project and agent, or by the old number next to it (ADR-0068, decision 10).

import (
	"context"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func TestLegalHoldsMatchByNumberByGUIDAndByBoth(t *testing.T) {
	pool, store, service, _ := setUpRunSteps(t)
	ctx := context.Background()
	seedEgressExecution(t, pool, "exec-hold-a", objectids.ProjectIDFromTestNumber(3), objectids.ApplicationIDFromTestNumber(32))
	seedEgressExecution(t, pool, "exec-hold-b", objectids.ProjectIDFromTestNumber(3), objectids.ApplicationIDFromTestNumber(33))
	for _, run := range []string{"exec-hold-a", "exec-hold-b"} {
		_, err := service.Report(ctx, run, 1, twoToolsAndARetrieval())
		require.NoError(t, err)
	}
	held := func(run string) bool {
		got, err := store.RunHeld(ctx, run)
		require.NoError(t, err)
		return got
	}
	require.False(t, held("exec-hold-a"))

	// A hold made before the switch: numbers only. The evidence of a run of the
	// converted catalog names its project and agent by GUID, so the number alone
	// holds nothing of it (it holds the old audit rows, which are numbered). The
	// switch puts the GUIDs beside the numbers, and then the hold finds the run.
	var holdID uuid.UUID
	require.NoError(t, pool.QueryRow(ctx, `
INSERT INTO elitea_runtime.legal_holds (scope, project_id, agent_id, reason, created_by) VALUES ('agent', 3, 32, 'old hold', '00000000-0000-0000-0000-000000000001') RETURNING id`).Scan(&holdID))
	require.False(t, held("exec-hold-a"), "a hold of numbers only names no evidence of the converted catalog")
	project, agent := uuid.MustParse(g7Project(3).String()), uuid.MustParse(g7App(32).String())
	_, err := pool.Exec(ctx, `UPDATE elitea_runtime.legal_holds SET project_guid = $1, agent_guid = $2 WHERE id = $3`, project, agent, holdID)
	require.NoError(t, err)
	require.True(t, held("exec-hold-a"), "the hold holds once the GUIDs came beside the numbers")
	require.False(t, held("exec-hold-b"), "another agent of the project is not held")

	// A hold made after the switch has no number. Evidence that a converted table
	// names by the GUID is held; a run that carries a number is not mistaken for it.
	_, err = pool.Exec(ctx, `UPDATE elitea_runtime.legal_holds SET released_at = now(), released_by = '00000000-0000-0000-0000-000000000001', release_reason = 'x' WHERE id = $1`, holdID)
	require.NoError(t, err)
	require.False(t, held("exec-hold-a"))
	other := uuid.New()
	_, err = pool.Exec(ctx, `INSERT INTO elitea_runtime.legal_holds (scope, project_guid, reason, created_by) VALUES ('project', $1, 'new hold', '00000000-0000-0000-0000-000000000001')`, other)
	require.NoError(t, err)
	require.False(t, held("exec-hold-a"), "a hold of another project's GUID does not hold a run of project 3")
	var byGUID bool
	require.NoError(t, pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM elitea_runtime.legal_holds lh WHERE lh.released_at IS NULL AND lh.scope = 'project' AND `+
		holdOnProject("lh", "$1::uuid::text")+`)`, other).Scan(&byGUID))
	require.True(t, byGUID, "evidence named by the GUID is held by the GUID")
	require.NoError(t, pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM elitea_runtime.legal_holds lh WHERE lh.released_at IS NULL AND `+
		holdOnProject("lh", "$1::uuid::text")+`)`, uuid.New()).Scan(&byGUID))
	require.False(t, byGUID, "another GUID is not held")

	// The workforce readers: the project and its agents by either form.
	projectHeld, agents, err := legalHolds(ctx, pool, g7Project(3))
	require.NoError(t, err)
	require.False(t, projectHeld)
	require.Empty(t, agents)
	agent2 := uuid.New()
	_, err = pool.Exec(ctx, `INSERT INTO elitea_runtime.legal_holds (scope, project_guid, agent_guid, reason, created_by) VALUES ('agent', $1, $2, 'agent by guid', '00000000-0000-0000-0000-000000000001')`, project, agent2)
	require.NoError(t, err)
	_, agents, err = legalHolds(ctx, pool, g7Project(3))
	require.NoError(t, err)
	require.True(t, agents[agent2.String()])
	isHeld, err := legalHold(ctx, pool, g7Project(3), g7App(32))
	require.NoError(t, err)
	require.False(t, isHeld, "a GUID hold does not name agent number 32")
}
