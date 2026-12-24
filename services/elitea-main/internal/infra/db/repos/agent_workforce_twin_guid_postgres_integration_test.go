package repos

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/tenantschema"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/publicproject"
)

// A restored catalogue twin keeps its GUID; one from a snapshot that has none
// gets one (issue 4470). The id of the row is the GUID.
func TestARestoredTwinAlwaysHasAGUID(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	ctx := context.Background()
	schema, err := tenantschema.Quote(publicproject.ID().String())
	require.NoError(t, err)
	// This corpus has no legacy tables: the one a twin goes back to.
	_, err = pool.Exec(ctx, fmt.Sprintf(`CREATE TABLE %s.applications (id uuid PRIMARY KEY DEFAULT gen_random_uuid(), name text NOT NULL, owner_id integer NOT NULL)`, schema))
	require.NoError(t, err)
	const kept = "44444444-4444-4444-8444-444444444444"
	row := func(change string) json.RawMessage {
		var data []byte
		require.NoError(t, pool.QueryRow(ctx, `SELECT `+change).Scan(&data))
		return data
	}
	twins := snapshotTwins{Applications: []json.RawMessage{
		row(`'{"id": "` + kept + `", "name": "twin", "owner_id": 1}'::jsonb`),
		row(`'{"id": null, "name": "twin", "owner_id": 1}'::jsonb`),
		row(`'{"name": "twin", "owner_id": 1}'::jsonb`),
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
