package repos

import (
	"context"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/db/sqlcgen"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/tenant"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"
)

func TestPostgresCurrentAgentProjectContextSnapshotAndAdmission(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	seedCurrentAgentContinuationSchema(t, pool)
	_, err := pool.Exec(t.Context(), tq(`INSERT INTO p_00000000000000000000000000000001.configuration (id,project_id,elitea_title,type,section,data,meta,shared,status_ok,source,author_id, created_at) VALUES ('00000000-0000-0000-0000-000000000002','00000000-0000-0000-0000-000000000001','project_context_snapshot','project_context','project','{"content":" Original context ","activation_description":"when relevant"}'::jsonb,'{}'::jsonb,false,true,'user','00000000-0000-0000-0000-000000000011', now() AT TIME ZONE 'UTC')`))
	require.NoError(t, err)
	repo := NewCurrentAgentProjectContextRepository(pool)
	first, err := repo.ResolveCurrentAgentProjectContext(t.Context(), objectids.ProjectIDFromTestNumber(1), objectids.UserIDFromTestNumber(11))
	require.NoError(t, err)
	require.Equal(t, objectids.ConfigurationIDFromTestNumber(2), first.ID)
	require.True(t, first.Enabled)
	require.Equal(t, " Original context ", first.Content)
	require.Equal(t, "when relevant", first.ActivationDescription)
	tx, err := pool.BeginTx(t.Context(), pgx.TxOptions{})
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(context.Background()) }()
	require.NoError(t, tenant.BindProject(t.Context(), tx, tenant.Project{ID: objectids.ProjectIDFromTestNumber(1)}))
	_, err = sqlcgen.New(tx).ResolveCurrentApplicationTurn(t.Context(), sqlcgen.ResolveCurrentApplicationTurnParams{ActorUserID: objectids.PG(objectids.UserIDFromTestNumber(11)), TargetParticipantID: objectids.PG(objectids.ParticipantIDFromTestNumber(21)), ProjectID: objectids.PG(objectids.ProjectIDFromTestNumber(1)), QuestionID: mustCurrentPGUUID(t, "20000000-0000-4000-8000-000000000031"), ConversationID: objectids.ConversationID(mustCurrentPGUUID(t, "10000000-0000-4000-8000-000000000031").Bytes)})
	require.NoError(t, err, "enabled project context must not block application admission")
	require.NoError(t, tx.Rollback(t.Context()))
	_, err = pool.Exec(t.Context(), tq(`UPDATE p_00000000000000000000000000000001.configuration SET data='{"content":"New context","enabled":false}'::jsonb WHERE id='00000000-0000-0000-0000-000000000002'`))
	require.NoError(t, err)
	second, err := repo.ResolveCurrentAgentProjectContext(t.Context(), objectids.ProjectIDFromTestNumber(1), objectids.UserIDFromTestNumber(11))
	require.NoError(t, err)
	require.False(t, second.Enabled)
	require.Equal(t, "New context", second.Content)
	require.Equal(t, " Original context ", first.Content, "previous snapshot must stay unchanged")
	_, err = repo.ResolveCurrentAgentProjectContext(t.Context(), objectids.ProjectIDFromTestNumber(1), objectids.UserID{})
	require.Error(t, err)
}
