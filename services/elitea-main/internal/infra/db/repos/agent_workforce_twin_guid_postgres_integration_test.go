package repos

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/tenantschema"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/publicproject"
)

// A restored catalogue twin keeps its GUID; one from a snapshot that has none
// gets one (issue 4470). The id of the row is the GUID.
func TestARestoredTwinAlwaysHasAGUID(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	ctx := context.Background()
	// The public project of this installation is the default project of the
	// catalogue, whose tenant schema holds the table a twin goes back to.
	t.Setenv("ELITEA_AI_PROJECT_ID", dbtest.DefaultProject.String())
	schema, err := tenantschema.Quote(publicproject.ID().String())
	require.NoError(t, err)
	const kept = "44444444-4444-4444-8444-444444444444"
	row := func(change string) json.RawMessage {
		var data []byte
		require.NoError(t, pool.QueryRow(ctx, `SELECT `+change).Scan(&data))
		return data
	}
	twins := snapshotTwins{Applications: []json.RawMessage{
		row(`'{"id": "` + kept + `", "name": "twin", "owner_id": "` + dbtest.DefaultProject.String() + `", "created_at": "2026-01-01T00:00:00", "updated_at": "2026-01-01T00:00:00"}'::jsonb`),
		row(`'{"id": null, "name": "twin", "owner_id": "` + dbtest.DefaultProject.String() + `", "created_at": "2026-01-01T00:00:00", "updated_at": "2026-01-01T00:00:00"}'::jsonb`),
		row(`'{"name": "twin", "owner_id": "` + dbtest.DefaultProject.String() + `", "created_at": "2026-01-01T00:00:00", "updated_at": "2026-01-01T00:00:00"}'::jsonb`),
	}}
	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(ctx) }()
	require.NoError(t, restorePublicTwins(ctx, tx, twins))
	var restored int
	var keptRows int
	require.NoError(t, tx.QueryRow(ctx, fmt.Sprintf(`SELECT count(*), count(*) FILTER (WHERE id = $1) FROM %s.applications WHERE id IS NOT NULL`, schema), kept).Scan(&restored, &keptRows))
	require.Equal(t, 3, restored)
	require.Equal(t, 1, keptRows)
}
