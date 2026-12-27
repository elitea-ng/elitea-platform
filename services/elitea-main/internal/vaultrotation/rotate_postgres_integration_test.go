package vaultrotation_test

// Issue 2957 acceptance against a real PostgreSQL and the shipped migration
// corpus: project keys and every stored HKDF-derived table are seeded under
// key id A (legacy, which every deployment holds today), the rotation moves
// them to B, and every row reads back unchanged with A removed from the ring.
// A second pass changes nothing; an interrupted pass completes on the next
// one; --rekey-projects replaces the project key, so the old one no longer
// opens the vault. Runs when ELITEA_TEST_DATABASE_URL is set; skips otherwise.

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/libs/go/vaultkey"
	v2secrets "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/secrets"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/centrysecrets"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/mcpoauth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/testpg"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/vaultrotation"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/vaultseal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/vaultseal/vaultsealtest"
)

const (
	urlEnv   = "ELITEA_TEST_DATABASE_URL"
	projects = 7
)

var (
	templateOnce sync.Once
	templateName string
	templateErr  error
)

func newDatabase(t *testing.T) *pgxpool.Pool {
	t.Helper()
	databaseURL := testpg.DSN(os.Getenv(urlEnv))
	if databaseURL == "" {
		t.Skipf("set %s to run the vault rotation PostgreSQL test", urlEnv)
	}
	templateOnce.Do(func() {
		ctx, cancel := dbtest.BuildContext(context.Background())
		defer cancel()
		admin, err := pgxpool.New(ctx, databaseURL)
		if err != nil {
			templateErr = err
			return
		}
		defer admin.Close()
		templateName, templateErr = dbtest.EnsureTemplate(ctx, admin, dbtest.ConvertedSpec())
	})
	require.NoError(t, templateErr)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	admin, err := pgxpool.New(ctx, databaseURL)
	require.NoError(t, err)
	defer admin.Close()
	name := fmt.Sprintf("elitea_vaultrot_%d_%d", os.Getpid(), time.Now().UnixNano())
	require.NoError(t, dbtest.CreateFromTemplate(ctx, admin, templateName, name))
	config, err := pgxpool.ParseConfig(databaseURL)
	require.NoError(t, err)
	config.ConnConfig.Database = name
	pool, err := pgxpool.NewWithConfig(ctx, config)
	require.NoError(t, err)
	t.Cleanup(func() {
		pool.Close()
		dropCtx, dropCancel := context.WithTimeout(context.Background(), time.Minute)
		defer dropCancel()
		dropPool, dropErr := pgxpool.New(dropCtx, databaseURL)
		if dropErr != nil {
			return
		}
		defer dropPool.Close()
		_, _ = dropPool.Exec(dropCtx, "DROP DATABASE IF EXISTS "+pgx.Identifier{name}.Sanitize()+" WITH (FORCE)")
	})
	return pool
}

var (
	keyA = vaultsealtest.Raw(0xA1)
	keyB = vaultsealtest.Raw(0xB2)
)

// ringA is the ring every deployment has before a rotation: {legacy: A}.
func ringA() *vaultkey.Ring { return vaultsealtest.Ring(keyA) }

// ringAB is the ring during the rotation: A kept, B added and active.
func ringAB() *vaultkey.Ring {
	return vaultsealtest.Keys("b", map[string][]byte{vaultkey.LegacyKeyID: keyA, "b": keyB})
}

// ringB is the ring after the rotation: A removed.
func ringB() *vaultkey.Ring { return vaultsealtest.Keys("b", map[string][]byte{"b": keyB}) }

// seedProjects mints project vaults through the production writer (the
// secrets handler) under ring {legacy: A}.
func seedProjects(t *testing.T, ctx context.Context, pool *pgxpool.Pool) []string {
	t.Helper()
	writer := v2secrets.NewHandler(pool, v2secrets.WithVaultKeyRing(ringA()))
	var ids []string
	for i := range projects {
		// A project is a GUID: the vault row is named project-<GUID>.
		project := objectids.V4FromTestNumber[objectids.ProjectID](uint64(100 + i)).String()
		require.NoError(t, writer.StoreSecret(ctx, nil, project, "token", "value-"+project))
		ids = append(ids, project)
	}
	return ids
}

// requireProjectReads reads every vault through the production reader with
// ring and finds the value it was seeded with.
func requireProjectReads(t *testing.T, ctx context.Context, pool *pgxpool.Pool, ring *vaultkey.Ring, ids []string) {
	t.Helper()
	reader := v2secrets.NewHandler(pool, v2secrets.WithVaultKeyRing(ring))
	for _, project := range ids {
		value, err := reader.LookupProjectSecret(ctx, project, "token")
		require.NoError(t, err, project)
		require.Equal(t, "value-"+project, value, project)
	}
}

// placeholder satisfies every ciphertext length check until the real legacy
// envelope replaces it.
var placeholder = bytes.Repeat([]byte{0x01}, 64)

// seedRows inserts one live row per stored table with a placeholder
// ciphertext. sealAllLegacy then seals every row the way the stores did
// before #2957, from the row's own fields.
func seedRows(t *testing.T, ctx context.Context, pool *pgxpool.Pool) {
	t.Helper()
	exec := func(sql string, args ...any) {
		t.Helper()
		_, err := pool.Exec(ctx, sql, args...)
		require.NoError(t, err, sql)
	}
	future := time.Now().Add(6 * time.Hour)
	digest := func(b byte) []byte { return bytes.Repeat([]byte{b}, 32) }
	fingerprint := strings.Repeat("f", 64)
	binding := uuid.NewString()
	target := uuid.NewString()

	exec(`INSERT INTO elitea_identity.credential_policy_revisions (id, digest, canonical, document, created_by)
VALUES ('rev-2957', $1, '{}', '{"schema":"elitea.credential-policy.v1"}'::jsonb, 'test')`, digest(9))
	exec(`INSERT INTO elitea_identity.agent_identity_bindings (id, tenant_project_id, application_id,
 application_version_id, definition_digest, mode, state, policy_revision_id, proposed_by, approved_by, last_transition_by)
VALUES ($1, '00000000-0000-4000-8000-000000000001', '00000000-0000-4000-8000-000000000011', '00000000-0000-4000-8000-000000000021', $2, 'elitea_native', 'active', 'rev-2957', 'a', 'b', 'b')`, binding, digest(1))

	exec(`INSERT INTO elitea_auth.mcp_oauth_clients (id, project_id, actor_id, client_id, token_endpoint, resource, encrypted_credentials)
VALUES ($1, '00000000-0000-4000-8000-000000000001', '00000000-0000-0000-0000-000000000002', 'cid', 'https://as.example/token', '', $2)`, strings.Repeat("c", 43), placeholder)
	exec(`INSERT INTO elitea_auth.mcp_oauth_tokens (id, project_id, actor_id, toolkit_id, resource, revision, encrypted_token, expires_at)
VALUES ($1, '00000000-0000-4000-8000-000000000001', '00000000-0000-0000-0000-000000000002', '00000000-0000-4000-8000-000000000003', 'https://r.example/mcp', 1, $2, $3)`, strings.Repeat("t", 43), placeholder, future)
	exec(`INSERT INTO elitea_identity.provider_oauth_grants (id, tenant_project_id, provider_type, target_binding_id,
 subject_user_id, agent_binding_id, refresh_token_ciphertext, access_token_ciphertext, consented_at, consent_redirect_uri, key_label)
VALUES ($1, '00000000-0000-4000-8000-000000000001', 'github', $2, '00000000-0000-0000-0000-000000000002', $3, $4, $4, now(), 'https://app.example/cb', 'test')`, uuid.NewString(), target, binding, placeholder)
	exec(`INSERT INTO elitea_identity.provider_oauth_consent_states (state_digest, provider_type, tenant_project_id, user_id,
 agent_binding_id, target_binding_id, redirect_uri, verifier_ciphertext, key_label, expires_at)
VALUES ($1, 'github', '00000000-0000-4000-8000-000000000001', '00000000-0000-0000-0000-000000000002', $2, $3, 'https://app.example/cb', $4, 'test', $5)`, digest(2), binding, target, placeholder, future)
	exec(`INSERT INTO elitea_identity.microsoft_oauth_apps (name, client_id, client_secret_ciphertext, key_label, key_version,
 authority, credential_types, state)
VALUES ('App', $1, $2, 'test', 1, 'https://login.microsoftonline.com/common', ARRAY['outlook'], 'active')`,
		"00000000-0000-4000-8000-000000000001", placeholder)
	exec(`INSERT INTO elitea_identity.microsoft_login_states (state_digest, user_id, tenant_project_id, credential_id,
 credential_type, app_ref, client_kind, client_id_fingerprint, redirect_uri, authority, scope, verifier_ciphertext, key_label, expires_at)
VALUES ($1, '00000000-0000-0000-0000-000000000002', '00000000-0000-4000-8000-000000000001', $2, 'outlook', 'custom', 'web', $3, 'https://app.example/cb', 'https://login.microsoftonline.com/common',
 'openid', $4, 'test', $5)`, digest(3), uuid.NewString(), fingerprint, placeholder, future)
	exec(`INSERT INTO elitea_identity.microsoft_login_handoffs (handoff_digest, state_digest, user_id, tenant_project_id,
 credential_id, credential_type, app_ref, client_kind, client_id_fingerprint, authority, scope, entra_tid, entra_oid,
 access_token_ciphertext, key_label, access_expires_at, expires_at)
VALUES ($1, $2, '00000000-0000-0000-0000-000000000002', '00000000-0000-4000-8000-000000000001', $3, 'outlook', 'custom', 'web', $4, 'https://login.microsoftonline.com/common', 'openid', 'tid', 'oid',
 $5, 'test', $6, $6)`, digest(4), digest(3), uuid.NewString(), fingerprint, placeholder, future)
	exec(`INSERT INTO elitea_identity.delegations (id, tenant_project_id, issuer, tenant_id, subject_object_id, agent_binding_id,
 consent_recorded_at, expires_at, assertion_ciphertext, assertion_expires_at, assertion_audience, key_label)
VALUES ($1, '00000000-0000-4000-8000-000000000001', 'https://login.microsoftonline.com/tid/v2.0', 'tid', 'oid', $2, now(), $3, $4, $3, 'api://aud', 'test')`,
		uuid.NewString(), binding, future, placeholder)
	exec(`INSERT INTO elitea_identity.signin_assertions (id, browser_session_digest, user_id, issuer, tenant_id,
 subject_object_id, audience, assertion_ciphertext, assertion_expires_at, key_label)
VALUES ($1, $2, '00000000-0000-0000-0000-000000000002', 'https://login.microsoftonline.com/tid/v2.0', 'tid', 'oid', 'api://aud', $3, $4, 'test')`,
		uuid.NewString(), digest(5), placeholder, future)
	// An administrator export sink's sealed secret (ADR-0058 E4.3a).
	var sinkID string
	require.NoError(t, pool.QueryRow(ctx, `INSERT INTO elitea_runtime.audit_export_sinks (name, type, origin, target)
VALUES ('rotation_siem', 'webhook', 'administrator', 'https://siem.example/in') RETURNING id::text`).Scan(&sinkID))
	exec(`INSERT INTO elitea_runtime.audit_export_sink_secrets (sink_id, name, ciphertext) VALUES ($1::uuid, 'hmac_keys', $2)`,
		sinkID, placeholder)
	// The secret that waits for the step of an agent's plan (ADR-0064, issue 3824).
	planID := "pl_" + strings.Repeat("a", 32)
	exec(`INSERT INTO elitea_auth.admin_plans (id, person_id, client_id, token_id, credential_kind, tool, fingerprint, state, level,
 steps, standing_hash, grant_hash, expires_at)
VALUES ($1, '00000000-0000-0000-0000-000000000002', 'client', '00000000-0000-0000-0000-000000000001', 'mcp', 'plan_test', $2, 'ready', 'critical', '[{}]'::jsonb, $2, $2, now() + interval '1 hour')`,
		planID, fingerprint)
	exec(`INSERT INTO elitea_auth.admin_plan_payloads (plan_id, steps) VALUES ($1, '[{}]'::jsonb)`, planID)
	exec(`INSERT INTO elitea_auth.admin_plan_slots (plan_id, step_index, person_id, sealer, sealed, fingerprint)
VALUES ($1, 0, '00000000-0000-0000-0000-000000000002', 'email', $2, 'fp_0123456789abcdef')`, planID, placeholder)
	// The project key of the encryption of private files (ADR-0063, issue 4515).
	fileProject := dbtest.On(pool).CreateProject(t, objectids.V4FromTestNumber[objectids.ProjectID](4515), "files")
	exec(`INSERT INTO elitea_storage.project_keys (project_guid, version, state, provider, root_key_id, wrapped_kek)
VALUES ($1, 1, 'active', 'ring', 'legacy', $2)`, fileProject, placeholder)
}

// plaintextOf is the value sealed into column of table: distinct per table
// and column, so a read-back proves the very bytes survived.
func plaintextOf(table vaultseal.Table, column string) []byte {
	return []byte(table.Name + "/" + column + "/secret")
}

// mcpTokenPlaintext is the delegated grant the real reader accepts.
const mcpTokenPlaintext = `{"access_token":"delegated","token_type":"Bearer"}`

func plaintextFor(table vaultseal.Table, column string) []byte {
	if table.Name == mcpoauth.TokensTable().Name {
		return []byte(mcpTokenPlaintext)
	}
	return plaintextOf(table, column)
}

// tableRow is one row's key, AAD fields and envelopes, as the rotation reads
// them.
type tableRow struct {
	key       any
	fields    []any
	envelopes [][]byte
}

func readRows(t *testing.T, ctx context.Context, pool *pgxpool.Pool, table vaultseal.Table) []tableRow {
	t.Helper()
	key := table.Key
	if table.KeyType == vaultseal.KeyUUID {
		key += "::text"
	}
	query := fmt.Sprintf(`SELECT %s, %s, %s FROM %s ORDER BY 1`,
		key, strings.Join(table.Fields, ", "), strings.Join(table.Columns, ", "), table.Relation)
	rows, err := pool.Query(ctx, query)
	require.NoError(t, err, table.Name)
	defer rows.Close()
	var out []tableRow
	for rows.Next() {
		values, err := rows.Values()
		require.NoError(t, err)
		r := tableRow{key: values[0], fields: values[1 : 1+len(table.Fields)]}
		for _, v := range values[1+len(table.Fields):] {
			b, _ := v.([]byte)
			r.envelopes = append(r.envelopes, b)
		}
		out = append(out, r)
	}
	require.NoError(t, rows.Err())
	return out
}

// sealAllLegacy replaces each placeholder with what the store wrote before
// #2957: a bare envelope under the label's key derived from A.
func sealAllLegacy(t *testing.T, ctx context.Context, pool *pgxpool.Pool) int {
	t.Helper()
	envelopes := 0
	for _, table := range vaultrotation.Tables() {
		rows := readRows(t, ctx, pool, table)
		require.NotEmpty(t, rows, "seed a row of %s", table.Name)
		where := table.Key
		if table.KeyType == vaultseal.KeyUUID {
			where += "::text"
		}
		for _, r := range rows {
			for i, column := range table.Columns {
				aad, err := table.AAD(column, r.fields)
				require.NoError(t, err, table.Name)
				legacy := vaultsealtest.LegacyEnvelope(keyA, table.Label, plaintextFor(table, column), aad)
				_, err = pool.Exec(ctx, fmt.Sprintf(`UPDATE %s SET %s = $2 WHERE %s = $1`, table.Relation, column, where), r.key, legacy)
				require.NoError(t, err, table.Name)
				_ = i
				envelopes++
			}
		}
	}
	return envelopes
}

// requireStoresRead opens every envelope with ring and its row's AAD and
// finds the bytes it was seeded with; every envelope names wantKeyID.
func requireStoresRead(t *testing.T, ctx context.Context, pool *pgxpool.Pool, ring *vaultkey.Ring, wantKeyID string) {
	t.Helper()
	for _, table := range vaultrotation.Tables() {
		sealer, err := vaultseal.New(ring, table.Label)
		require.NoError(t, err)
		for _, r := range readRows(t, ctx, pool, table) {
			for i, column := range table.Columns {
				envelope := r.envelopes[i]
				require.Equal(t, wantKeyID, vaultseal.KeyID(envelope), "%s.%s", table.Name, column)
				if table.KeyIDColumn != "" {
					var stored string
					require.NoError(t, pool.QueryRow(ctx, fmt.Sprintf(`SELECT %s FROM %s WHERE %s::text = $1`,
						table.KeyIDColumn, table.Relation, table.Key), r.key).Scan(&stored))
					require.Equal(t, wantKeyID, stored, "%s.%s repeats the key id", table.Name, table.KeyIDColumn)
				}
				aad, err := table.AAD(column, r.fields)
				require.NoError(t, err)
				plain, err := sealer.Open(envelope, aad)
				require.NoError(t, err, "%s.%s", table.Name, column)
				require.Equal(t, string(plaintextFor(table, column)), string(plain), "%s.%s", table.Name, column)
			}
		}
	}
}

func newRotator(t *testing.T, pool *pgxpool.Pool, ring *vaultkey.Ring) *vaultrotation.Rotator {
	t.Helper()
	audit, err := securityaudit.NewPostgresAppender("elitea-main/vault-rotation-test")
	require.NoError(t, err)
	r, err := vaultrotation.New(pool, ring, audit, nil)
	require.NoError(t, err)
	return r
}

func census(t *testing.T, ctx context.Context, pool *pgxpool.Pool) map[string]int64 {
	t.Helper()
	counts, err := vaultrotation.Census(ctx, pool)
	require.NoError(t, err)
	return vaultrotation.ByKeyID(counts)
}

func TestRotationMovesEveryStoreToTheNewKeyID(t *testing.T) {
	pool := newDatabase(t)
	ctx := context.Background()
	ids := seedProjects(t, ctx, pool)
	seedRows(t, ctx, pool)
	envelopes := sealAllLegacy(t, ctx, pool)
	total := int64(projects + envelopes)
	before := census(t, ctx, pool)
	require.Equal(t, total, before[vaultkey.LegacyKeyID], "every row starts on A")
	requireStoresRead(t, ctx, pool, ringA(), vaultkey.LegacyKeyID)

	// Interrupted after two rows per store: the committed rows are on B, the
	// rest still on A, and every reader still opens both while A is in the ring.
	partial, err := newRotator(t, pool, ringAB()).Run(ctx, vaultrotation.Options{BatchSize: 1, MaxRows: 2})
	require.NoError(t, err)
	require.Zero(t, partial.Failed())
	require.Equal(t, 2, partial.Stores[0].Changed, "two project keys moved")
	mid := census(t, ctx, pool)
	require.Equal(t, int64(partial.Changed()), mid["b"])
	require.Equal(t, total-int64(partial.Changed()), mid[vaultkey.LegacyKeyID])
	require.Positive(t, mid[vaultkey.LegacyKeyID], "the interruption left work for the next pass")
	requireProjectReads(t, ctx, pool, ringAB(), ids)

	// The next pass completes.
	full, err := newRotator(t, pool, ringAB()).Run(ctx, vaultrotation.Options{BatchSize: 3})
	require.NoError(t, err)
	require.Zero(t, full.Failed())
	require.Equal(t, total, int64(partial.Changed()+full.Changed()))
	after := census(t, ctx, pool)
	require.Zero(t, after[vaultkey.LegacyKeyID], "no row is left on A")
	require.Equal(t, total, after["b"])

	// Idempotent: a further pass selects nothing and writes nothing.
	again, err := newRotator(t, pool, ringAB()).Run(ctx, vaultrotation.Options{})
	require.NoError(t, err)
	require.Zero(t, again.Changed())
	require.Zero(t, again.Failed())

	// A removed from the ring: every row reads back unchanged.
	requireProjectReads(t, ctx, pool, ringB(), ids)
	requireStoresRead(t, ctx, pool, ringB(), "b")
	tokens, err := mcpoauth.NewTokens(pool, ringB())
	require.NoError(t, err)
	token, err := tokens.Load(ctx, strings.Repeat("t", 43),
		mcpoauth.TokenBinding{ProjectID: objectids.V4FromTestNumber[objectids.ProjectID](1), ActorID: objectids.UserIDFromTestNumber(2), ToolkitID: objectids.V4FromTestNumber[objectids.ToolkitID](3), Resource: "https://r.example/mcp"})
	require.NoError(t, err, "the production reader opens the re-sealed grant without A")
	require.Equal(t, "delegated", token.AccessToken)

	// Each batch that changed rows left one security audit event naming no
	// key material: one per project key batch and per table batch here.
	var events int
	require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM elitea_runtime.security_audit_outbox
WHERE event->'data'->>'action' LIKE 'vault.key_rotation.%'`).Scan(&events))
	require.Positive(t, events)
	// The broad match of every store, with only the name of the sink secret
	// store taken out first: its batch event names the store
	// (store:audit_export_sink_secrets), which holds the word.
	var leaked bool
	require.NoError(t, pool.QueryRow(ctx, `SELECT coalesce(bool_or(e LIKE '%secret%' OR e LIKE '%value-1%'), false)
FROM (SELECT replace(event::text, 'audit_export_sink_secrets', '') AS e FROM elitea_runtime.security_audit_outbox) AS events`).Scan(&leaked))
	require.False(t, leaked, "an audit event carries no plaintext")
}

func TestRekeyProjectsReplacesTheProjectKey(t *testing.T) {
	pool := newDatabase(t)
	ctx := context.Background()
	ids := seedProjects(t, ctx, pool)
	vaultID := "project-" + ids[0]
	var oldKey []byte
	require.NoError(t, pool.QueryRow(ctx, `SELECT data FROM centry.secrets_key WHERE id = $1`, vaultID).Scan(&oldKey))

	result, err := newRotator(t, pool, ringAB()).Run(ctx, vaultrotation.Options{RekeyProjects: true, BatchSize: 2})
	require.NoError(t, err)
	require.Zero(t, result.Failed())
	require.Equal(t, projects, result.Stores[0].Changed)
	requireProjectReads(t, ctx, pool, ringB(), ids)

	var newKey, data []byte
	require.NoError(t, pool.QueryRow(ctx, `SELECT k.data, d.data FROM centry.secrets_key k JOIN centry.secrets_data d USING (id)
WHERE k.id = $1`, vaultID).Scan(&newKey, &data))
	require.NotEqual(t, oldKey, newKey)
	// The old project key, unwrapped with A (which the attacker of a leaked
	// key would hold), no longer opens the vault.
	_, err = centrysecrets.OpenWithRing(ringA(), nil, oldKey, data)
	require.ErrorIs(t, err, centrysecrets.ErrInvalidVault)

	var action string
	require.NoError(t, pool.QueryRow(ctx, `SELECT event->'data'->>'action' FROM elitea_runtime.security_audit_outbox
WHERE event->'data'->>'action' LIKE 'vault.key_rotation.%' LIMIT 1`).Scan(&action))
	require.Equal(t, vaultrotation.ActionRekeyed, action)

	again, err := newRotator(t, pool, ringAB()).Run(ctx, vaultrotation.Options{RekeyProjects: true})
	require.NoError(t, err)
	require.Zero(t, again.Changed(), "a second re-key under the same key id changes nothing")
}

// A row that does not open is counted, left as it was, and writes no audit
// event: the scheduled pass meets it every ten minutes, and an event per pass
// would bury the trail.
func TestARowThatDoesNotOpenIsCountedNotAudited(t *testing.T) {
	pool := newDatabase(t)
	ctx := context.Background()
	table := mcpoauth.TokensTable()
	foreign := vaultsealtest.ForeignRing(vaultsealtest.Raw(0x33), "elsewhere")
	sealer, err := vaultseal.New(foreign, table.Label)
	require.NoError(t, err)
	envelope := sealer.Seal([]byte(mcpTokenPlaintext), []byte("any"))
	_, err = pool.Exec(ctx, `INSERT INTO elitea_auth.mcp_oauth_tokens (id, project_id, actor_id, toolkit_id, resource, revision, encrypted_token, expires_at)
VALUES ($1, '00000000-0000-4000-8000-000000000001', '00000000-0000-0000-0000-000000000002', '00000000-0000-4000-8000-000000000003', 'https://r.example/mcp', 1, $2, now() + interval '1 hour')`, strings.Repeat("u", 43), envelope)
	require.NoError(t, err)

	for range 2 {
		result, err := newRotator(t, pool, ringAB()).Run(ctx, vaultrotation.Options{})
		require.NoError(t, err)
		require.Equal(t, 1, result.Failed())
		require.Zero(t, result.Changed())
	}
	var events int
	require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM elitea_runtime.security_audit_outbox
WHERE event->'data'->>'action' LIKE 'vault.key_rotation.%'`).Scan(&events))
	require.Zero(t, events, "a row that only failed writes no audit event")
	var stored []byte
	require.NoError(t, pool.QueryRow(ctx, `SELECT encrypted_token FROM elitea_auth.mcp_oauth_tokens WHERE id = $1`,
		strings.Repeat("u", 43)).Scan(&stored))
	require.Equal(t, envelope, stored, "a row that does not open is left as it was")
}
