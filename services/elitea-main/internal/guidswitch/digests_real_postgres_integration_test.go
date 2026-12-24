package guidswitch_test

// The digest step on a database of the real migrations. Before the switch the
// audit decides with the server's own reader of a version
// (repos.CurrentNestedApplicationVersionRepository, the one admission uses) and
// the server's own digest (agentidentity.VersionDefinitionDigest). After it, a
// valid row carries the digest of the GUID form over the version read under its
// GUIDs.

import (
	"context"
	"fmt"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/libs/go/tenantschema"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/agentidentity"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/guidswitch"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
	platformmigrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

func TestDigestsOfTheRealServerCodeStayValidOrInvalidAcrossTheSwitch(t *testing.T) {
	pool := realDatabase(t)
	ctx := context.Background()
	exec(t, pool, `
INSERT INTO p_1.applications (name, owner_id) VALUES ('a1', 1);
INSERT INTO p_1.application_versions (application_id, name, author_id) VALUES (1, 'v1', 1), (1, 'v2', 1);
INSERT INTO elitea_identity.credential_policy_revisions (id, digest, canonical, document, created_by)
VALUES ('policy-1', decode(repeat('11', 32), 'hex'), '\x7b7d', '{"schema": "elitea.credential-policy.v1"}', 'operator');`)

	// The digest as admission computes it today, from the real reader.
	versions, err := repos.NewCurrentNestedApplicationVersionRepository(pool)
	require.NoError(t, err)
	digestOfVersion := func(version int64) []byte {
		record, err := versions.ReadCurrentApplicationVersion(ctx, 1, 1, version)
		require.NoError(t, err)
		digest, err := agentidentity.LegacyVersionDefinitionDigest(1, 1, version, record.VersionDetails)
		require.NoError(t, err)
		return digest[:]
	}
	valid, other := digestOfVersion(1), digestOfVersion(2)
	require.NotEqual(t, valid, other)

	binding := func(version int64, digest []byte) string {
		id := uuid.NewString()
		exec(t, pool, `INSERT INTO elitea_identity.agent_identity_bindings (id, tenant_project_id, application_id, application_version_id, definition_digest, mode, policy_revision_id, proposed_by, last_transition_by)
VALUES ($1, 1, 1, $2, $3, 'elitea_native', 'policy-1', 'alice', 'alice')`, id, version, digest)
		return id
	}
	validBinding := binding(1, valid)
	staleBinding := binding(2, valid) // the digest of version 1 on version 2: it never matched
	exec(t, pool, `INSERT INTO elitea_lifecycle.application_releases (tenant_project_id, application_id, application_version_id, name, definition_digest, definition)
VALUES (1, 1, 1, 'release-1', $1, '{"application_id": 1, "instructions": "x"}')`, valid)

	readers := guidswitch.DigestReaders{
		Old: func(ctx context.Context, project, application, version int64) ([]byte, bool, error) {
			record, err := versions.ReadCurrentApplicationVersion(ctx, project, application, version)
			if err == storage.ErrContentNotFound {
				return nil, false, nil
			}
			return record.VersionDetails, err == nil, err
		},
	}
	// The converted database has no reader of the server yet: this one projects the
	// version as the stored row says.
	readers.New = func(ctx context.Context, tx pgx.Tx, project, application, version uuid.UUID) ([]byte, bool, error) {
		schema, err := tenantschema.GUIDName(project.String())
		if err != nil {
			return nil, false, err
		}
		var raw []byte
		err = tx.QueryRow(ctx, fmt.Sprintf(`SELECT jsonb_build_object('id', id, 'application_id', application_id, 'name', name)::text::bytea /* converted */ FROM %s.application_versions WHERE id = $1 AND application_id = $2`, pgx.Identifier{schema}.Sanitize()), version, application).Scan(&raw)
		if err == pgx.ErrNoRows {
			return nil, false, nil
		}
		return raw, err == nil, err
	}
	require.ErrorIs(t, guidswitch.CheckDigests(ctx, pool, guidswitch.DigestReaders{Old: readers.Old}), guidswitch.ErrDigestsNotSettled)
	require.NoError(t, guidswitch.CheckDigests(ctx, pool, readers))

	project1 := scalar[string](t, pool, `SELECT uuid::text FROM centry.project WHERE id = 1`)
	app1 := scalar[string](t, pool, `SELECT uuid::text FROM p_1.applications WHERE id = 1`)
	version1, version2 := scalar[string](t, pool, `SELECT uuid::text FROM p_1.application_versions WHERE id = 1`), scalar[string](t, pool, `SELECT uuid::text FROM p_1.application_versions WHERE id = 2`)

	report, err := guidswitch.Check(ctx, pool, platformmigrations.IDColumns, guidswitch.DefaultRules())
	require.NoError(t, err)
	var keys []string
	for _, d := range report.Deferred {
		keys = append(keys, d.Column)
	}
	before, after := guidswitch.DigestSteps(readers)
	options := guidswitch.Options{Confirm: true, Parallel: 4, AllowDeferred: false, Rules: guidswitch.DefaultRules(), Replacements: guidswitch.DefaultReplacements(), NoMappingFile: true,
		Before: []guidswitch.Step{before}, After: []guidswitch.Step{after, guidswitch.ServiceAccountsStep{}, claimStep{keys: keys}}}
	require.NoError(t, guidswitch.Run(ctx, pool, platformmigrations.IDColumns, options))

	schema, err := tenantschema.GUIDName(project1)
	require.NoError(t, err)
	projection := scalar[[]byte](t, pool, fmt.Sprintf(`SELECT jsonb_build_object('id', id, 'application_id', application_id, 'name', name)::text::bytea FROM %s.application_versions WHERE id = $1`, pgx.Identifier{schema}.Sanitize()), version1)
	want, err := agentidentity.VersionDefinitionDigestGUID(uuid.MustParse(project1), uuid.MustParse(app1), uuid.MustParse(version1), projection)
	require.NoError(t, err)
	require.Equal(t, want[:], scalar[[]byte](t, pool, `SELECT definition_digest FROM elitea_identity.agent_identity_bindings WHERE id = $1`, validBinding), "the binding that matched still matches")
	require.Equal(t, valid, scalar[[]byte](t, pool, `SELECT definition_digest FROM elitea_identity.agent_identity_bindings WHERE id = $1`, staleBinding), "the binding that did not match still does not")
	require.Equal(t, want[:], scalar[[]byte](t, pool, `SELECT definition_digest FROM elitea_lifecycle.application_releases`))
	require.JSONEq(t, fmt.Sprintf(`{"application_id": %q, "instructions": "x"}`, app1), scalar[string](t, pool, `SELECT definition::text FROM elitea_lifecycle.application_releases`))
	require.Equal(t, version2, scalar[string](t, pool, `SELECT application_version_id::text FROM elitea_identity.agent_identity_bindings WHERE id = $1`, staleBinding))
	require.Equal(t, "O", scalar[string](t, pool, `SELECT tgenabled::text FROM pg_trigger WHERE tgname = 'application_releases_immutable'`))
	finished, err := guidswitch.Finished(ctx, pool)
	require.NoError(t, err)
	require.True(t, finished, "no column is left to a step that is not there")
}
