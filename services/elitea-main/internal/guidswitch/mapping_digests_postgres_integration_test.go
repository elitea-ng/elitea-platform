package guidswitch_test

import (
	"context"
	"encoding/csv"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/agentidentity"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/guidswitch"
)

// The ADR names the old and the new digest in the file of old numbers. A version
// whose digest the run computed again has both; one whose digest was not valid,
// and every other object, has them empty.
func TestTheMappingFileHoldsTheOldAndTheNewDigest(t *testing.T) {
	pool := digestDatabase(t)
	seedDigests(t, pool)
	ctx := context.Background()
	project1 := uuid.MustParse(scalar[string](t, pool, `SELECT uuid::text FROM centry.project WHERE id = 1`))
	app1p1 := uuid.MustParse(scalar[string](t, pool, `SELECT uuid::text FROM p_1.applications WHERE id = 1`))
	ver1p1 := uuid.MustParse(scalar[string](t, pool, `SELECT uuid::text FROM p_1.application_versions WHERE id = 1`))

	options := digestOptions(digestReadersFor(pool))
	options.NoMappingFile = false
	options.MappingFile = filepath.Join(t.TempDir(), "map.csv")
	require.NoError(t, guidswitch.Run(ctx, pool, []byte(digestList), options))

	raw, err := os.ReadFile(options.MappingFile)
	require.NoError(t, err)
	rows, err := csv.NewReader(strings.NewReader(string(raw))).ReadAll()
	require.NoError(t, err)
	require.Equal(t, guidswitch.MappingHeader, rows[0])
	require.Equal(t, []string{"kind", "project_number", "old_number", "guid", "old_digest", "new_digest"}, rows[0])

	want, err := agentidentity.VersionDefinitionDigestGUID(project1, app1p1, ver1p1, body(1, 1, 1))
	require.NoError(t, err)
	var withDigests, without int
	for _, row := range rows[1:] {
		require.Len(t, row, 6)
		if row[4] == "" && row[5] == "" {
			without++
			continue
		}
		withDigests++
		require.Len(t, row[4], 64)
		require.Len(t, row[5], 64)
		require.NotEqual(t, row[4], row[5])
		if row[0] == "agent_version" && row[1] == "1" && row[2] == "1" {
			require.Equal(t, ver1p1.String(), row[3])
			require.Equal(t, hex.EncodeToString(oldDigest(t, 1, 1, 1)), row[4], "the digest from before the switch")
			require.Equal(t, hex.EncodeToString(want[:]), row[5], "the digest the run computed")
		}
	}
	require.NotZero(t, withDigests, "a valid digest was computed again, so the file shows it")
	require.NotZero(t, without, "an object with no digest has empty columns")
	require.False(t, scalar[bool](t, pool, `SELECT to_regclass('elitea_switch.digest_moves') IS NOT NULL`), "the record of moved digests goes with the helper tables")
}
