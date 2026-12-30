package guidswitch_test

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/guidswitch"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/marketplace"
	platformmigrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

// The columns outside the Marketplace schema that hold the version of a listing,
// and the state of an older run (review of the first round).
//
// Listing 1 is an agent whose twin is in project 2. Project 1 has agent version 2
// of its own: a version that is not a listing's and must be read in project 1.
const lifecycleRows = `
-- A proposal to hire: the listing and its version, and the version again in the
-- JSON of what was applied and of the payload.
INSERT INTO elitea_lifecycle.agent_workforce_proposals (project_id, application_id, kind, stage, source, proposer_application_id, execution_id, rationale, evidence_digest, listing_id, listing_version_id, applied, payload)
VALUES (1, NULL, 'hire_listing', NULL, 'workforce_manager', 2, 'exec-9', 'hire', repeat('a', 64), 1, 1, '{"version_id": 1, "listing_id": 1}', '{"version_id": 1}');
-- A proposal of the ladder: no listing, so its version is an agent version of the project.
INSERT INTO elitea_lifecycle.agent_workforce_proposals (project_id, application_id, kind, stage, source, proposed_by_user_id, rationale, evidence_digest, applied)
VALUES (1, 1, 'dismiss', 'watch', 'person', 1, 'ladder', repeat('b', 64), '{"version_id": 2}');
-- A request to hire pins the version of the listing and its digest.
INSERT INTO elitea_lifecycle.change_requests (tenant_project_id, application_id, kind, risk_tier, proposed_by, summary, marketplace_listing_id, marketplace_version_id, marketplace_digest)
VALUES (1, 2, 'hire', 'low', 1, 'hire a listed agent', 1, 1, decode(repeat('01', 32), 'hex'));
-- An automatic hire names the listing and the version in its evidence; an
-- automatic dismissal names a version of the project's own agent.
INSERT INTO elitea_lifecycle.agent_automatic_actions (project_id, application_id, kind, rule, stage, status, evidence, evidence_digest)
VALUES (1, 2, 'auto_hire', 'r_hire', NULL, 'applied', '{"listing_id": 1, "version_id": 1}', repeat('c', 64)),
       (1, 1, 'auto_dismiss', 'r_dismiss', 'watch', 'applied', '{"version_id": 2}', repeat('d', 64));
`

// An earlier run of the command made guid_map.guid unique. A listing version has
// the GUID of its twin, so the column must not stay unique.
const oldStateRows = `
CREATE SCHEMA elitea_switch;
CREATE TABLE elitea_switch.guid_map (kind text NOT NULL, project_id bigint NOT NULL, old_id bigint NOT NULL, guid uuid NOT NULL UNIQUE, PRIMARY KEY (kind, project_id, old_id));
`

func TestSwitchOfTheLifecycleColumnsOfTheMarketplace(t *testing.T) {
	pool := realDatabase(t)
	exec(t, pool, realRows)
	exec(t, pool, marketplaceRows)
	// marketplaceRows has an open hire of listing 1 in project 1 (the other test reads its
	// evidence), and only one such hire may be open: this test brings its own.
	exec(t, pool, `DELETE FROM elitea_lifecycle.agent_workforce_proposals WHERE kind = 'hire_listing'`)
	exec(t, pool, lifecycleRows)
	exec(t, pool, oldStateRows)
	guid := func(sql string, args ...any) string { return scalar[string](t, pool, sql, args...) }
	twinAppVersion := guid(`SELECT uuid::text FROM p_2.application_versions WHERE id = 1`)
	ownVersion := guid(`SELECT uuid::text FROM p_1.application_versions WHERE id = 2`)
	require.NotEqual(t, twinAppVersion, ownVersion)

	runCore(t, pool, 0)

	// The listing version in a column of its own.
	require.Equal(t, twinAppVersion, guid(`SELECT listing_version_id::text FROM elitea_lifecycle.agent_workforce_proposals WHERE kind = 'hire_listing'`))
	require.Equal(t, twinAppVersion, guid(`SELECT marketplace_version_id::text FROM elitea_lifecycle.change_requests WHERE summary = 'hire a listed agent'`))
	// The same version in JSON: the row names a listing, so the version is the
	// listing's; a row without a listing holds a version of the project's agent.
	require.Equal(t, twinAppVersion, guid(`SELECT applied ->> 'version_id' FROM elitea_lifecycle.agent_workforce_proposals WHERE kind = 'hire_listing'`))
	require.Equal(t, twinAppVersion, guid(`SELECT payload ->> 'version_id' FROM elitea_lifecycle.agent_workforce_proposals WHERE kind = 'hire_listing'`))
	require.Equal(t, ownVersion, guid(`SELECT applied ->> 'version_id' FROM elitea_lifecycle.agent_workforce_proposals WHERE kind = 'dismiss'`))
	// An automatic hire reads the listing in its evidence; another action does not.
	require.Equal(t, twinAppVersion, guid(`SELECT evidence ->> 'version_id' FROM elitea_lifecycle.agent_automatic_actions WHERE kind = 'auto_hire'`))
	require.Equal(t, ownVersion, guid(`SELECT evidence ->> 'version_id' FROM elitea_lifecycle.agent_automatic_actions WHERE kind = 'auto_dismiss'`))
	// The unique index of an older run is gone, and every version has its entry.
	require.Equal(t, 5, scalar[int](t, pool, `SELECT count(*) FROM elitea_marketplace.listing_versions`))
}

// A version whose definition holds a project is converted, so its digest is
// computed again, in the three places that hold it; a digest that did not match
// before still does not match.
func TestTheDigestOfAListingVersionIsComputedAgain(t *testing.T) {
	pool := realDatabase(t)
	exec(t, pool, `
INSERT INTO p_2.applications (name, owner_id) VALUES ('twin', 1);
INSERT INTO p_2.application_versions (application_id, name, author_id) VALUES (1, 'v1', 1);`)
	definition := `{"name": "a", "model_project_id": 2}`
	digest, err := marketplace.DigestOf(json.RawMessage(definition), marketplace.Requirements{})
	require.NoError(t, err)
	exec(t, pool, `INSERT INTO p_1.applications (name, owner_id) VALUES ('a1', 1), ('a2', 1)`)
	exec(t, pool, `INSERT INTO elitea_marketplace.listings (kind, source_project_id, source_entity_id, entity_id, name) VALUES ('agent', 1, 1, 1, 'l')`)
	exec(t, pool, `INSERT INTO elitea_marketplace.listing_versions (listing_id, version_id, name, digest, definition) VALUES
  (1, 1, 'valid', $1, $2::jsonb), (1, 2, 'was invalid', decode(repeat('ee', 32), 'hex'), $2::jsonb)`, digest[:], definition)
	exec(t, pool, `INSERT INTO elitea_marketplace.installs (project_id, entity_kind, entity_id, listing_id, version_id, digest, mode, installed_by) VALUES
  (1, 'agent', 2, 1, 1, $1, 'install', 1)`, digest[:])
	exec(t, pool, `INSERT INTO elitea_lifecycle.change_requests (tenant_project_id, application_id, kind, risk_tier, proposed_by, summary, marketplace_listing_id, marketplace_version_id, marketplace_digest)
VALUES (1, 2, 'hire', 'low', 1, 's', 1, 1, $1)`, digest[:])

	options := runCore(t, pool, 2)

	var stored []byte
	var stored2 []byte
	var converted json.RawMessage
	require.NoError(t, pool.QueryRow(context.Background(), `SELECT digest, definition FROM elitea_marketplace.listing_versions WHERE name = 'valid'`).Scan(&stored, &converted))
	require.NoError(t, pool.QueryRow(context.Background(), `SELECT digest FROM elitea_marketplace.listing_versions WHERE name = 'was invalid'`).Scan(&stored2))
	require.NotContains(t, string(converted), `"model_project_id": 2`, "the project in the definition is a GUID now")
	want, err := marketplace.DigestOf(converted, marketplace.Requirements{})
	require.NoError(t, err)
	require.NotEqual(t, digest[:], want[:], "the definition changed, so the digest did")
	require.Equal(t, want[:], stored, "the digest of the version is computed again")
	require.Equal(t, want[:], scalar[[]byte](t, pool, `SELECT digest FROM elitea_marketplace.installs`), "the install pins the new digest")
	require.Equal(t, want[:], scalar[[]byte](t, pool, `SELECT marketplace_digest FROM elitea_lifecycle.change_requests`), "the request pins the new digest")
	require.Equal(t, scalar[[]byte](t, pool, `SELECT decode(repeat('ee', 32), 'hex')`), stored2, "a digest that did not match before still does not")

	// The file of old numbers carries the old and the new digest of the version
	// whose digest moved, and none for the one that was not valid before.
	raw, err := os.ReadFile(options.MappingFile)
	require.NoError(t, err)
	moved := 0
	for _, line := range strings.Split(string(raw), "\n") {
		if strings.HasPrefix(line, "listing_version,") && strings.HasSuffix(line, ","+hex.EncodeToString(digest[:])+","+hex.EncodeToString(want[:])) {
			moved++
		}
	}
	require.Equal(t, 1, moved, "one listing version row holds the old and the new digest")
}

// Every project counts its agents and versions from 1, so a busy project has the
// same agent and version numbers as listings whose twin is gone. Only an agent that
// was published from the source of the listing is a twin: the public project stays
// the one that holds those, in the check and in the run.
func TestABusyProjectWithTheSameNumbersIsNotThePublicProject(t *testing.T) {
	pool := realDatabase(t)
	ctx := context.Background()
	exec(t, pool, `
INSERT INTO p_1.applications (name, owner_id, shared_owner_id, shared_id) VALUES ('listed', 1, 2, 1);
INSERT INTO p_2.applications (id, name, owner_id) VALUES (1, 'source', 1), (7, 'busy', 1);
INSERT INTO p_1.application_versions (application_id, name, author_id) VALUES (1, 'v1', 1);
INSERT INTO p_2.application_versions (application_id, name, author_id) SELECT 7, 'v' || n, 1 FROM generate_series(1, 9) AS n;
INSERT INTO elitea_marketplace.listings (kind, source_project_id, source_entity_id, entity_id, name) VALUES ('agent', 2, 1, 1, 'live'), ('agent', 2, 2, 7, 'unpublished');
INSERT INTO elitea_marketplace.listing_versions (listing_id, version_id, name, digest, definition) VALUES
  (1, 1, 'v1', decode(repeat('01', 32), 'hex'), '{}'), (2, 5, 'twin is gone', decode(repeat('02', 32), 'hex'), '{}'), (2, 6, 'twin is gone too', decode(repeat('03', 32), 'hex'), '{}');`)

	for _, given := range []int64{0, 1} {
		fit, err := guidswitch.CheckPublicProject(ctx, pool, given)
		require.NoError(t, err)
		require.Equal(t, guidswitch.PublicProjectFit{Project: 1, Listed: 3, WithoutTwin: 2}, fit)
	}
	twin := scalar[string](t, pool, `SELECT uuid::text FROM p_1.application_versions WHERE id = 1`)
	runCore(t, pool, 1)
	require.EqualValues(t, 1, scalar[int](t, pool, `SELECT (detail ->> 'public project')::int FROM elitea_switch.progress WHERE step = 'map' AND unit = 'marketplace'`))
	require.Equal(t, twin, scalar[string](t, pool, `SELECT version_id::text FROM elitea_marketplace.listing_versions WHERE name = 'v1'`), "the listing keeps its link to the agent")
}

// A public project that is given and does not fit is refused before the first
// change, in the check and in the run, and the number of versions without a twin
// is told.
func TestAPublicProjectThatHoldsNoTwinIsRefused(t *testing.T) {
	pool := realDatabase(t)
	ctx := context.Background()
	exec(t, pool, `
INSERT INTO p_1.applications (name, owner_id) VALUES ('a1', 1);
INSERT INTO p_2.applications (name, owner_id, shared_owner_id, shared_id) VALUES ('b1', 1, 2, 1), ('b2', 1, 2, 2);
INSERT INTO p_1.application_versions (application_id, name, author_id) VALUES (1, 'v1', 1);
INSERT INTO p_2.application_versions (application_id, name, author_id) VALUES (1, 'v1', 1), (2, 'v2', 1);
INSERT INTO elitea_marketplace.listings (kind, source_project_id, source_entity_id, entity_id, name) VALUES ('agent', 2, 1, 1, 'l1'), ('agent', 2, 2, 2, 'l2'), ('agent', 2, 3, 3, 'l3');
INSERT INTO elitea_marketplace.listing_versions (listing_id, version_id, name, digest, definition) VALUES
  (1, 1, 'v1', decode(repeat('01', 32), 'hex'), '{}'), (2, 2, 'v2', decode(repeat('02', 32), 'hex'), '{}'), (3, 7, 'no twin', decode(repeat('03', 32), 'hex'), '{}');`)

	fit, err := guidswitch.CheckPublicProject(ctx, pool, 0)
	require.NoError(t, err)
	require.Equal(t, guidswitch.PublicProjectFit{Project: 2, Listed: 3, WithoutTwin: 1}, fit)
	_, err = guidswitch.CheckPublicProject(ctx, pool, 2)
	require.NoError(t, err)
	for _, wrong := range []int64{1, 99} {
		_, err = guidswitch.CheckPublicProject(ctx, pool, wrong)
		require.ErrorIs(t, err, guidswitch.ErrBlocked)
		require.ErrorContains(t, err, "-public-project")
	}

	report, err := guidswitch.Check(ctx, pool, platformmigrations.IDColumns, guidswitch.DefaultRules())
	require.NoError(t, err)
	var keys []string
	for _, d := range report.Deferred {
		keys = append(keys, d.Column)
	}
	options := guidswitch.Options{Confirm: true, AllowDeferred: true, Rules: guidswitch.DefaultRules(), Replacements: guidswitch.DefaultReplacements(),
		PublicProject: 99, MappingFile: filepath.Join(t.TempDir(), "map.csv"), After: []guidswitch.Step{claimStep{keys: keys}}}
	// The map step stops the run too, if the check was not asked.
	_, err = guidswitch.RunWithSummary(ctx, pool, platformmigrations.IDColumns, options)
	require.ErrorContains(t, err, "-public-project")
	require.Zero(t, scalar[int](t, pool, `SELECT count(*) FROM information_schema.columns WHERE table_schema = 'elitea_marketplace' AND table_name = 'listing_versions' AND column_name = 'version_id' AND data_type = 'uuid'`), "nothing was converted")

	options.PublicProject = 2
	summary, err := guidswitch.RunWithSummary(ctx, pool, platformmigrations.IDColumns, options)
	require.NoError(t, err)
	require.Len(t, summary.Notes, 1, "the version without a twin is told")
	require.Contains(t, summary.Notes[0], "1 versions")
}

// A run that is not given the steps of the other stories keeps the helper
// tables, lists the columns, and does not call itself finished; the command
// ends with exit code 5 on it.
func TestTheHelperTablesStayWhenAColumnIsStillANumber(t *testing.T) {
	pool := realDatabase(t)
	exec(t, pool, realRows)
	options := guidswitch.Options{Confirm: true, Parallel: 4, AllowDeferred: true, Rules: guidswitch.DefaultRules(), Replacements: guidswitch.DefaultReplacements(),
		PublicProject: 2, MappingFile: filepath.Join(t.TempDir(), "map.csv")}
	summary, err := guidswitch.RunWithSummary(context.Background(), pool, platformmigrations.IDColumns, options)
	require.NoError(t, err)
	require.False(t, summary.Finished)
	require.True(t, summary.HelpersKept)
	require.NotEmpty(t, summary.Columns)
	for _, c := range summary.Columns {
		require.NotEmpty(t, c.Column)
		require.NotEmpty(t, c.Problem)
	}
	require.True(t, scalar[bool](t, pool, `SELECT to_regclass('elitea_switch.guid_map') IS NOT NULL`), "the only map of numbers to GUIDs is kept")
}

// A parameter that is called p_1, and a schema in a comment, are not a function
// that expects digits; a qualified name and a literal are.
func TestAFunctionWithAParameterNamedLikeASchemaIsNotAFinding(t *testing.T) {
	pool := realDatabase(t)
	ctx := context.Background()
	exec(t, pool, realRows)
	runCore(t, pool, 1)
	exec(t, pool, `CREATE FUNCTION public.zz_param(p_1 integer) RETURNS integer LANGUAGE sql AS $$ SELECT p_1 + 1 /* p_7.chats */ -- p_8.chats
$$`)
	report, err := guidswitch.Check(ctx, pool, platformmigrations.IDColumns, guidswitch.DefaultRules())
	require.NoError(t, err)
	require.Empty(t, report.Problems)

	exec(t, pool, `CREATE FUNCTION public.zz_name() RETURNS void LANGUAGE plpgsql AS $$ BEGIN EXECUTE 'DELETE FROM p_7.chats'; END $$`)
	exec(t, pool, `CREATE FUNCTION public.zz_literal() RETURNS text LANGUAGE sql AS $$ SELECT 'p_7'::text $$`)
	report, err = guidswitch.Check(ctx, pool, platformmigrations.IDColumns, guidswitch.DefaultRules())
	require.NoError(t, err)
	var named []string
	for _, p := range report.Problems {
		named = append(named, p.Column)
	}
	require.ElementsMatch(t, []string{"function public.zz_name()", "function public.zz_literal()"}, named)
}
