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
// (the column was nullable before tenant 0266) gets one (issue 4470).
func TestARestoredTwinAlwaysHasAGUID(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	ctx := context.Background()
	schema, err := tenantschema.Quote(int64(publicproject.ID()).String())
	require.NoError(t, err)
	// This corpus has no legacy tables: the one a twin goes back to.
	_, err = pool.Exec(ctx, fmt.Sprintf(`CREATE TABLE %s.applications (id integer PRIMARY KEY, name text NOT NULL, owner_id integer NOT NULL, uuid uuid NOT NULL UNIQUE)`, schema))
	require.NoError(t, err)
	const kept = "44444444-4444-4444-8444-444444444444"
	row := func(id int, change string) json.RawMessage {
		_, err := pool.Exec(ctx, fmt.Sprintf(`INSERT INTO %s.applications (id, name, owner_id, uuid) VALUES ($1, 'twin', 1, gen_random_uuid())`, schema), id)
		require.NoError(t, err)
		var data []byte
		require.NoError(t, pool.QueryRow(ctx, fmt.Sprintf(`DELETE FROM %s.applications AS a WHERE id = $1 RETURNING `+change, schema), id).Scan(&data))
		return data
	}
	twins := snapshotTwins{Applications: []json.RawMessage{
		row(9101, `to_jsonb(a) || '{"uuid": "`+kept+`"}'`),
		row(9102, `to_jsonb(a) || '{"uuid": null}'`),
		row(9103, `to_jsonb(a) - 'uuid'`),
	}}
	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(ctx) }()
	require.NoError(t, restorePublicTwins(ctx, tx, twins))
	var guid string
	var restored int
	require.NoError(t, tx.QueryRow(ctx, fmt.Sprintf(`SELECT count(*), max(uuid::text) FILTER (WHERE id = 9101) FROM %s.applications WHERE id BETWEEN 9101 AND 9103 AND uuid IS NOT NULL`, schema)).Scan(&restored, &guid))
	require.Equal(t, 3, restored)
	require.Equal(t, kept, guid)
}
