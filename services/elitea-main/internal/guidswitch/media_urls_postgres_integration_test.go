package guidswitch_test

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/libs/go/tenantschema"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/agentmedia"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/guidswitch"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/marketplace"
	platformmigrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

// A stored URL that names a project by its number leads nowhere after the
// switch: the server asks for the GUID. The step media-urls writes the GUID into
// every place a URL is kept, by the project that the URL itself names (a
// published agent carries the files of another project), leaves the URL of a
// project that is gone, and computes the digests again over what stays.
func TestSwitchRewritesTheStoredMediaURLs(t *testing.T) {
	pool := realDatabase(t)
	ctx := context.Background()
	exec(t, pool, realRows)
	sha := strings.Repeat("ab", 32)
	media := func(project string) string { return "/api/v2/agent_media/" + project + "/" + sha + ".png" }
	const bucketIcon = "/api/v2/artifacts/objects/1/bucket/icon.png"
	urls := strings.NewReplacer("$1", media("1"), "$2", media("2"), "$3", media("99"), "$4", bucketIcon)
	exec(t, pool, urls.Replace(`
UPDATE p_1.application_versions SET avatar_pack = jsonb_build_object('url', '$1', 'files', jsonb_build_array('$2')),
       meta = jsonb_build_object('icon_meta', jsonb_build_object('url', '$3')) WHERE id = 1;
UPDATE p_1.chat_participants SET meta = jsonb_build_object('icon', '$2') WHERE entity_name = 'user';
UPDATE p_1.configuration SET data = jsonb_build_object('icon_meta', jsonb_build_object('url', '$4')) WHERE id = 5;
UPDATE p_1.skills SET meta = '{"icon_meta": {"url": "/api/v2/artifacts/buckets/2"}}';
INSERT INTO centry.platform_config (section, key, value) VALUES ('branding', 'logo', jsonb_build_object('url', '$1'));
INSERT INTO elitea_marketplace.listings (kind, source_project_id, source_entity_id, entity_id, name) VALUES ('agent', 1, 1, 1, 'listed');
INSERT INTO elitea_marketplace.listing_versions (listing_id, version_id, name, digest, definition)
  VALUES (1, 1, 'v1', decode(repeat('00', 32), 'hex'), jsonb_build_object('avatar_pack', jsonb_build_object('url', '$1')));
INSERT INTO elitea_marketplace.installs (project_id, entity_kind, entity_id, listing_id, version_id, digest, mode, installed_by)
  VALUES (1, 'agent', 2, 1, 1, decode(repeat('00', 32), 'hex'), 'install', 1)`))
	// The listing version's digest is valid before the switch: it covers its
	// definition as stored.
	definition := scalar[string](t, pool, `SELECT definition::text FROM elitea_marketplace.listing_versions`)
	before, err := marketplace.DigestOf(json.RawMessage(definition), marketplace.Requirements{})
	require.NoError(t, err)
	exec(t, pool, `UPDATE elitea_marketplace.listing_versions SET digest = decode('`+hex.EncodeToString(before[:])+`', 'hex'); UPDATE elitea_marketplace.installs SET digest = decode('`+hex.EncodeToString(before[:])+`', 'hex')`)

	guid := func(sql string, args ...any) string { return scalar[string](t, pool, sql, args...) }
	project1, project2 := guid(`SELECT uuid::text FROM centry.project WHERE id = 1`), guid(`SELECT uuid::text FROM centry.project WHERE id = 2`)
	report, err := guidswitch.Check(ctx, pool, platformmigrations.IDColumns, guidswitch.DefaultRules())
	require.NoError(t, err)
	var keys []string
	for _, d := range report.Deferred {
		keys = append(keys, d.Column)
	}
	options := guidswitch.Options{Confirm: true, Parallel: 4, AllowDeferred: true, Rules: guidswitch.DefaultRules(), Replacements: guidswitch.DefaultReplacements(),
		MappingFile: filepath.Join(t.TempDir(), "guid-mapping.csv"), After: []guidswitch.Step{claimStep{keys: keys}}}
	require.NoError(t, guidswitch.Run(ctx, pool, platformmigrations.IDColumns, options))

	// The tables stay in the schema of the first project, now named by its GUID.
	name, err := tenantschema.GUIDName(project1)
	require.NoError(t, err)
	s := pgx.Identifier{name}.Sanitize()
	text := func(sql string) string { return guid(strings.ReplaceAll(sql, "$S", s)) }

	require.JSONEq(t, `{"url": "`+media(project1)+`", "files": ["`+media(project2)+`"]}`, text(`SELECT avatar_pack::text FROM $S.application_versions WHERE avatar_pack IS NOT NULL ORDER BY id LIMIT 1`))
	require.JSONEq(t, `{"icon_meta": {"url": "`+media("99")+`"}}`, text(`SELECT meta::text FROM $S.application_versions WHERE meta ? 'icon_meta'`),
		"the URL of a project that is gone stays as it is")
	require.JSONEq(t, `{"icon": "`+media(project2)+`"}`, text(`SELECT meta::text FROM $S.chat_participants WHERE entity_name = 'user'`))
	require.JSONEq(t, `{"icon_meta": {"url": "/api/v2/artifacts/objects/`+project1+`/bucket/icon.png"}}`, text(`SELECT data::text FROM $S.configuration WHERE data ? 'icon_meta'`))
	require.JSONEq(t, `{"icon_meta": {"url": "/api/v2/artifacts/buckets/`+project2+`"}}`, text(`SELECT meta::text FROM $S.skills`))
	require.JSONEq(t, `{"url": "`+media(project1)+`"}`, guid(`SELECT value::text FROM centry.platform_config WHERE key = 'logo'`))

	// The listing keeps its digest valid: it covers the definition that stays.
	stored := guid(`SELECT definition::text FROM elitea_marketplace.listing_versions`)
	require.Contains(t, stored, media(project1))
	fresh, err := marketplace.DigestOf(json.RawMessage(stored), marketplace.Requirements{})
	require.NoError(t, err)
	require.NotEqual(t, before, fresh)
	require.Equal(t, fresh[:], scalar[[]byte](t, pool, `SELECT digest FROM elitea_marketplace.listing_versions`))
	require.Equal(t, fresh[:], scalar[[]byte](t, pool, `SELECT digest FROM elitea_marketplace.installs`), "an install pins the digest that stays")

	// The URL names an object that lies where the stored URL says: the file of
	// project 1 was copied under the name of its GUID, and the new URL asks for
	// that very name.
	url := text(`SELECT avatar_pack ->> 'url' FROM $S.application_versions WHERE avatar_pack IS NOT NULL ORDER BY id LIMIT 1`)
	newProject, file, _, ok := agentmedia.ParseURL(url)
	require.True(t, ok)
	require.Equal(t, project1, newProject)
	oldRef, err := storage.NewPreSwitchObjectRef("1", agentmediaBucket, file)
	require.NoError(t, err)
	newRef, err := storage.NewObjectRef(newProject, agentmediaBucket, file)
	require.NoError(t, err)
	copyName := oldRef.WithProjectGUID(uuid.MustParse(project1))
	require.Equal(t, copyName.StorageKey("p"), newRef.StorageKey("p"))
}

const agentmediaBucket = "agent-media"
