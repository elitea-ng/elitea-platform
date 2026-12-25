package guidswitch_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/guidswitch"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/idforms"
)

// ADR-0068: after the window no vault row is left under a name from a number, and
// every secret is read under its new name. The command renames the row of a
// project vault ("project-<n>" to "project-<GUID>") and does not copy it: the
// wrapped key and the encrypted data are neither opened nor changed, so what
// opened under the old name opens under the new one. The vault of the platform
// keeps its name, and the row of a project that does not exist is removed with
// its data.
func TestAfterTheWindowNoVaultRowHasANumberNameAndEverySecretIsUnderItsNewName(t *testing.T) {
	pool, _ := newEmptyDatabase(t)
	exec(t, pool, `
CREATE SCHEMA centry;
CREATE TABLE centry.project (id bigserial PRIMARY KEY, create_success boolean NOT NULL DEFAULT true, uuid uuid NOT NULL DEFAULT gen_random_uuid() UNIQUE);
CREATE TABLE centry.secrets_key (id text PRIMARY KEY, data bytea NOT NULL);
CREATE TABLE centry.secrets_data (id text PRIMARY KEY, data bytea NOT NULL);
INSERT INTO centry.project DEFAULT VALUES;
INSERT INTO centry.project DEFAULT VALUES;
INSERT INTO centry.secrets_key (id, data) VALUES ('project-1', '\x01'), ('project-2', '\x02'), ('admin', '\x03'), ('project-99', '\x04'), ('project-0', '\x05');
INSERT INTO centry.secrets_data (id, data) VALUES ('project-1', '\x11'), ('project-2', '\x12'), ('admin', '\x13'), ('project-99', '\x14'), ('project-0', '\x15');`)
	project1 := scalar[string](t, pool, `SELECT uuid::text FROM centry.project WHERE id = 1`)
	project2 := scalar[string](t, pool, `SELECT uuid::text FROM centry.project WHERE id = 2`)
	list := `[
 {"scope":"shared","table":"centry.project","column":"id","type":"bigint","object":"project","decision":"moves","on_deleted":"none"},
 {"scope":"shared","table":"centry.secrets_data","column":"id","type":"text","object":"project","decision":"moves","on_deleted":"remove-row"},
 {"scope":"shared","table":"centry.secrets_key","column":"id","type":"text","object":"project","decision":"moves","on_deleted":"remove-row"}
]`
	options := guidswitch.Options{Confirm: true, Parallel: 1, LockWait: 20 * time.Second, NoMappingFile: true, Rules: guidswitch.DefaultRules()}
	require.NoError(t, guidswitch.Run(context.Background(), pool, []byte(list), options))

	for _, table := range []string{"secrets_key", "secrets_data"} {
		require.Zero(t, scalar[int](t, pool, `SELECT count(*) FROM centry.`+table+` WHERE id ~ '^project-[1-9][0-9]*$'`), "%s: no row has a name from a number", table)
		require.ElementsMatch(t, []string{idforms.ProjectVaultRowID(project1), idforms.ProjectVaultRowID(project2), "admin", "project-0"}, column(t, pool, `SELECT id FROM centry.`+table), "%s: a row per project, under the GUID; project-0 keeps its name by design", table)
	}
	// The bytes are the ones that were stored under the number.
	for name, want := range map[string][2]string{idforms.ProjectVaultRowID(project1): {`\x01`, `\x11`}, idforms.ProjectVaultRowID(project2): {`\x02`, `\x12`}, "admin": {`\x03`, `\x13`}} {
		require.Equal(t, 1, scalar[int](t, pool, `SELECT count(*) FROM centry.secrets_key WHERE id = $1 AND data = $2::text::bytea`, name, want[0]), "the wrapped key of %s", name)
		require.Equal(t, 1, scalar[int](t, pool, `SELECT count(*) FROM centry.secrets_data WHERE id = $1 AND data = $2::text::bytea`, name, want[1]), "the data of %s", name)
	}
}
