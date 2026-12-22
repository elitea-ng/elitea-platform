package repos

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

// The scorer pipeline of a project's code dimensions (issue 4128) against a
// REAL migrated database: created once, reused while the program is the same,
// one version per program, and never confused with an application a person
// named the same.
func TestEvalCodeScorerStoreProvisionsOneApplicationAndAVersionPerProgram(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	seedPolicyBase(t, pool)
	store, err := NewEvalCodeScorerStore(pool)
	require.NoError(t, err)
	ctx := context.Background()
	program := `{"entry_point":"score","state":{"input":"str","answer":"str"},"nodes":[{"id":"score","type":"code","language":"python","code":{"type":"fixed","value":"1"},"input":["input"],"output":["answer"],"transition":"END"}]}`

	appID, versionID, err := store.EnsureScorer(ctx, 1, 7, "code-aaa", program)
	require.NoError(t, err)
	require.NotZero(t, appID)
	require.NotZero(t, versionID)

	// The same program is the same version.
	againApp, againVersion, err := store.EnsureScorer(ctx, 1, 7, "code-aaa", program)
	require.NoError(t, err)
	require.Equal(t, appID, againApp)
	require.Equal(t, versionID, againVersion)

	// Another program is another version of the same application.
	otherApp, otherVersion, err := store.EnsureScorer(ctx, 1, 8, "code-bbb", program)
	require.NoError(t, err)
	require.Equal(t, appID, otherApp)
	require.NotEqual(t, versionID, otherVersion)

	var kind, marker string
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT agent_type, meta ->> 'system' FROM p_1.application_versions WHERE id = $1`, versionID).Scan(&kind, &marker))
	require.Equal(t, "pipeline", kind)
	require.Equal(t, evalCodeScorerMarker, marker)
}

func TestEvalCodeScorerStoreRestoresAnEditedVersionAndIgnoresAnImpostor(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	seedPolicyBase(t, pool)
	store, err := NewEvalCodeScorerStore(pool)
	require.NoError(t, err)
	ctx := context.Background()

	// A person's own application with the scorer's name is not the scorer.
	var impostor int64
	require.NoError(t, pool.QueryRow(ctx, `
INSERT INTO p_1.applications (name, description, owner_id) VALUES ($1, '', 1) RETURNING id`, EvalCodeScorerAppName).Scan(&impostor))
	_, err = pool.Exec(ctx, `
INSERT INTO p_1.application_versions (application_id, name, status, author_id, agent_type, llm_settings, instructions, created_at)
VALUES ($1, 'code-ccc', 'draft', 7, 'openai', '{}'::jsonb, 'evil', now() AT TIME ZONE 'UTC')`, impostor)
	require.NoError(t, err)

	appID, versionID, err := store.EnsureScorer(ctx, 1, 7, "code-ccc", "program")
	require.NoError(t, err)
	require.NotEqual(t, impostor, appID, "the scorer was written into an application a person made")

	var impostorVersions int
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT count(*) FROM p_1.application_versions WHERE application_id = $1`, impostor).Scan(&impostorVersions))
	require.Equal(t, 1, impostorVersions)

	// An edit of the scorer's version is undone before the next use.
	_, err = pool.Exec(ctx, `UPDATE p_1.application_versions SET instructions = 'tampered' WHERE id = $1`, versionID)
	require.NoError(t, err)
	_, restored, err := store.EnsureScorer(ctx, 1, 7, "code-ccc", "program")
	require.NoError(t, err)
	require.Equal(t, versionID, restored)
	var instructions string
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT instructions FROM p_1.application_versions WHERE id = $1`, versionID).Scan(&instructions))
	require.Equal(t, "program", instructions)
}
