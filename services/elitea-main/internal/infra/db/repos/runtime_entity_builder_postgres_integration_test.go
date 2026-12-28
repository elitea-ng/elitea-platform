package repos

import (
	"context"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestRuntimeEntityBuilderPostgresSkillCreateAndUpdateKeepOwnerAndAuthorSeparate(t *testing.T) {
	pool := newSkillsTestPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	repo, err := NewCurrentRuntimeEntityBuilderRepository(pool)
	require.NoError(t, err)

	created, err := repo.UpsertRuntimeSkillByName(ctx, objectids.ProjectIDFromTestNumber(1), objectids.UserIDFromTestNumber(11), "Runtime Skill", "Initial description", "Initial instructions")
	require.NoError(t, err)
	require.True(t, created.Created)
	require.NotEmpty(t, created.SkillID)
	assertRuntimeSkillAuthor(t, ctx, repo, created.SkillID, objectids.UserIDFromTestNumber(11), "Initial instructions")

	// An update keeps the original authors and existing version tags.
	_, err = pool.Exec(ctx, `
		WITH tag AS (INSERT INTO p_00000000000000000000000000000001.tags (name) VALUES ('retained') RETURNING id)
		INSERT INTO p_00000000000000000000000000000001.skill_version_tag_association (version_id, tag_id)
		SELECT sv.id, tag.id FROM p_00000000000000000000000000000001.skill_versions sv, tag
		WHERE sv.skill_id = $1 AND sv.name = 'base'`, created.SkillID)
	require.NoError(t, err)
	updated, err := repo.UpsertRuntimeSkillByName(ctx, objectids.ProjectIDFromTestNumber(1), objectids.UserIDFromTestNumber(17), "Runtime Skill", "Updated description", "Updated instructions")
	require.NoError(t, err)
	require.False(t, updated.Created)
	require.Equal(t, created.SkillID, updated.SkillID)
	assertRuntimeSkillAuthor(t, ctx, repo, updated.SkillID, objectids.UserIDFromTestNumber(11), "Updated instructions")
	var count int
	require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM p_00000000000000000000000000000001.skills WHERE name = 'Runtime Skill'`).Scan(&count))
	require.Equal(t, 1, count)
	var tagName string
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT t.name FROM p_00000000000000000000000000000001.tags t
		JOIN p_00000000000000000000000000000001.skill_version_tag_association a ON a.tag_id = t.id
		JOIN p_00000000000000000000000000000001.skill_versions sv ON sv.id = a.version_id
		WHERE sv.skill_id = $1 AND sv.name = 'base'`, updated.SkillID).Scan(&tagName))
	require.Equal(t, "retained", tagName)
}

func assertRuntimeSkillAuthor(
	t *testing.T,
	ctx context.Context,
	repo *CurrentRuntimeEntityBuilderRepository,
	skillID string,
	authorID objectids.UserID,
	instructions string,
) {
	t.Helper()
	var owner objectids.ProjectID
	var skillAuthor, versionAuthor objectids.UserID
	var storedInstructions string
	require.NoError(t, repo.pool.QueryRow(ctx, `
		SELECT sk.owner_id, sk.author_id, sv.author_id, sv.instructions
		FROM p_00000000000000000000000000000001.skills sk JOIN p_00000000000000000000000000000001.skill_versions sv ON sv.skill_id = sk.id
		WHERE sk.id = $1 AND sv.name = 'base'`, skillID).
		Scan(&owner, &skillAuthor, &versionAuthor, &storedInstructions))
	require.Equal(t, objectids.ProjectIDFromTestNumber(1), owner)
	require.Equal(t, authorID, skillAuthor)
	require.Equal(t, authorID, versionAuthor)
	require.Equal(t, instructions, storedInstructions)
}

func TestRuntimeEntityBuilderRejectsInvalidSkillAuthorBeforeOpeningStorage(t *testing.T) {
	t.Parallel()
	for _, actorID := range []objectids.UserID{{}} {
		t.Run(actorID.String(), func(t *testing.T) {
			t.Parallel()
			repo := &CurrentRuntimeEntityBuilderRepository{}
			_, err := repo.UpsertRuntimeSkillByName(t.Context(), objectids.ProjectIDFromTestNumber(1), actorID, "Name", "Description", "Instructions")
			require.Error(t, err)
		})
	}
}

// TestRuntimeProjectContextFirstWriteStampsUpdatedAt pins UI-PD-4 on the
// runtime path (content_server -> WriteRuntimeProjectContext). The INSERT
// named created_at only, and the column has no default, so a context first
// written from chat stored updated_at NULL.
func TestRuntimeProjectContextFirstWriteStampsUpdatedAt(t *testing.T) {
	pool := newSkillsTestPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	repo, err := NewCurrentRuntimeEntityBuilderRepository(pool)
	require.NoError(t, err)

	_, err = pool.Exec(ctx, `DELETE FROM p_00000000000000000000000000000001.configuration WHERE type = 'project_context'`)
	require.NoError(t, err)
	require.NoError(t, repo.WriteRuntimeProjectContext(ctx, objectids.ProjectIDFromTestNumber(1), "first save from chat", true))

	var nullUpdatedAt, rows int
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT count(*) FILTER (WHERE updated_at IS NULL), count(*)
		FROM p_00000000000000000000000000000001.configuration WHERE type = 'project_context'`).Scan(&nullUpdatedAt, &rows))
	require.Equal(t, 1, rows)
	require.Zero(t, nullUpdatedAt, "the first runtime save stored updated_at NULL")
}
