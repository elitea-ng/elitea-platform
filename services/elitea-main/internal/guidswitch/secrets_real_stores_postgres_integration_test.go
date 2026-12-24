package guidswitch_test

// These tests run the seal step with the real stores of sealed secrets, on a
// database of the real migrations: a secret is sealed with the form the old
// release wrote (the store's own additional data, with the numbers), the switch
// runs, and the secret must open with the form after the switch and with no
// other.

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/guidswitch"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/guidswitchstores"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/identity/entra/delegationstore"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/mcpoauth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/microsoftlogin"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/provideroauth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/vaultrotation"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/vaultseal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/vaultseal/vaultsealtest"
	platformmigrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

const (
	bindingA    = "0b0d9d3e-5a53-4a52-9a43-0e7f6c1d8a01"
	bindingB    = "9c2f3b44-1d52-4f3b-8d0e-6a8f2c5b7e02"
	fingerprint = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
)

type realSeed struct {
	table  vaultseal.Table
	insert string
	// fields are the values of table.Fields as the old release read them: numbers.
	fields []any
	// args are the arguments of insert, given the sealed columns in the order of
	// table.Columns.
	args func(sealed [][]byte) []any
}

func digestOf(b byte) []byte {
	out := make([]byte, 32)
	for i := range out {
		out[i] = b
	}
	return out
}

// seeds is one live row for each real store, with every moving id set to a number
// of an object that exists (project 1, toolkit 1 of project 1).
func seeds(expires time.Time) []realSeed {
	// The tables as the OLD release read them (numbers in the additional data).
	// vaultrotation.Tables() is the list of the converted database (decision 7 of
	// ADR-0068), so it cannot seal the old form.
	tables := map[string]vaultseal.Table{}
	for _, table := range []vaultseal.Table{
		mcpoauth.ClientsTable(), mcpoauth.TokensTable(), provideroauth.GrantsTable(), provideroauth.ConsentStatesTable(),
		microsoftlogin.StatesTable(), microsoftlogin.HandoffsTable(), delegationstore.DelegationsTable(),
	} {
		tables[table.Name] = table
	}
	ref := strings.Repeat("r", 43)
	tokenRef := strings.Repeat("t", 43)
	msBinding := []any{int64(1), int64(1), bindingA, "outlook", "custom", "web", "", fingerprint, "https://login.example.test", "Mail.Read"}
	return []realSeed{
		{table: tables["mcp_oauth_clients"],
			insert: `INSERT INTO elitea_auth.mcp_oauth_clients (id, project_id, actor_id, client_id, token_endpoint, resource, encrypted_credentials) VALUES ($1, 1, 1, 'client', 'https://example.test/token', 'https://example.test/mcp', $2)`,
			fields: []any{ref, int64(1), int64(1), "client", "https://example.test/token", "https://example.test/mcp"},
			args:   func(e [][]byte) []any { return []any{ref, e[0]} }},
		{table: tables["mcp_oauth_tokens"],
			insert: `INSERT INTO elitea_auth.mcp_oauth_tokens (id, project_id, actor_id, toolkit_id, resource, revision, encrypted_token, expires_at) VALUES ($1, 1, 1, 1, 'https://example.test/mcp', 1, $2, $3)`,
			fields: []any{tokenRef, int64(1), int64(1), int64(1), "https://example.test/mcp", expires},
			args:   func(e [][]byte) []any { return []any{tokenRef, e[0], expires} }},
		{table: tables["provider_oauth_grants"],
			insert: `INSERT INTO elitea_identity.provider_oauth_grants (id, tenant_project_id, provider_type, target_binding_id, subject_user_id, agent_binding_id, state, consented_at, consent_redirect_uri, key_label, access_token_ciphertext, refresh_token_ciphertext)
 VALUES ($1::uuid, 1, 'atlassian', $2::uuid, 1, $3::uuid, 'active', now(), 'https://example.test/cb', 'k', $4, $5)`,
			fields: []any{"aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee", int64(1), "atlassian", bindingA, int64(1), bindingB},
			args: func(e [][]byte) []any {
				return []any{"aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee", bindingA, bindingB, e[0], e[1]}
			}},
		{table: tables["provider_oauth_consent_states"],
			insert: `INSERT INTO elitea_identity.provider_oauth_consent_states (state_digest, provider_type, tenant_project_id, user_id, agent_binding_id, target_binding_id, redirect_uri, verifier_ciphertext, key_label, expires_at)
 VALUES ($1, 'atlassian', 1, 1, $2::uuid, $3::uuid, 'https://example.test/cb', $4, 'k', $5)`,
			fields: []any{digestOf(1), "atlassian", int64(1), int64(1), bindingA, bindingB, "https://example.test/cb", expires},
			args:   func(e [][]byte) []any { return []any{digestOf(1), bindingA, bindingB, e[0], expires} }},
		{table: tables["microsoft_login_states"],
			insert: `INSERT INTO elitea_identity.microsoft_login_states (state_digest, user_id, tenant_project_id, credential_id, credential_type, app_ref, client_kind, client_id_fingerprint, redirect_uri, authority, scope, verifier_ciphertext, key_label, expires_at)
 VALUES ($1, 1, 1, $2::uuid, 'outlook', 'custom', 'web', $3, 'https://example.test/cb', 'https://login.example.test', 'Mail.Read', $4, 'k', $5)`,
			fields: append([]any{digestOf(2), "https://example.test/cb", expires}, msBinding...),
			args:   func(e [][]byte) []any { return []any{digestOf(2), bindingA, fingerprint, e[0], expires} }},
		{table: tables["microsoft_login_handoffs"],
			insert: `INSERT INTO elitea_identity.microsoft_login_handoffs (handoff_digest, state_digest, user_id, tenant_project_id, credential_id, credential_type, app_ref, client_kind, client_id_fingerprint, authority, scope, entra_tid, entra_oid, access_token_ciphertext, key_label, access_expires_at, expires_at)
 VALUES ($1, $2, 1, 1, $3::uuid, 'outlook', 'custom', 'web', $4, 'https://login.example.test', 'Mail.Read', 'tid', 'oid', $5, 'k', $6, $6)`,
			fields: append([]any{digestOf(3), digestOf(4), "tid", "oid", expires}, msBinding...),
			args:   func(e [][]byte) []any { return []any{digestOf(3), digestOf(4), bindingA, fingerprint, e[0], expires} }},
		{table: tables["entra_delegations"],
			insert: `INSERT INTO elitea_identity.delegations (id, tenant_project_id, issuer, tenant_id, subject_object_id, agent_binding_id, consent_recorded_at, expires_at, assertion_ciphertext, assertion_expires_at, assertion_audience, key_label)
 VALUES ($1::uuid, 1, 'issuer', 'tenant', 'object', $2::uuid, now(), $3, $4, $3, 'api://audience', 'k')`,
			fields: []any{int64(1), "cccccccc-bbbb-4ccc-8ddd-eeeeeeeeeeee", "tenant", "object", bindingA, "api://audience", expires},
			args:   func(e [][]byte) []any { return []any{"cccccccc-bbbb-4ccc-8ddd-eeeeeeeeeeee", bindingA, expires, e[0]} }},
	}
}

func TestEveryRealStoreOpensWithItsFormAfterTheSwitchAndWithNoOther(t *testing.T) {
	pool := realDatabase(t)
	ctx := context.Background()
	expires := time.Now().Add(time.Hour).UTC().Truncate(time.Microsecond)
	exec(t, pool, `INSERT INTO p_1.elitea_tools (name, type, owner_id, author_id) VALUES ('t1', 'x', 1, 1)`)
	// The delegation's binding is not seeded: the foreign key is dropped in this
	// throwaway database.
	exec(t, pool, `ALTER TABLE elitea_identity.delegations DROP CONSTRAINT delegations_binding_same_tenant`)

	seeded := seeds(expires)
	for _, s := range seeded {
		require.NotEmpty(t, s.table.Name)
		// The old form: what the old release sealed, under the legacy key.
		var sealed [][]byte
		for _, column := range s.table.Columns {
			aad, err := s.table.AAD(column, s.fields)
			require.NoError(t, err, s.table.Name)
			sealed = append(sealed, vaultsealtest.LegacyEnvelope(legacyRaw, s.table.Label, []byte(plainOf(s.table, column)), aad))
		}
		exec(t, pool, s.insert, s.args(sealed)...)
	}

	entries, err := guidswitch.LoadList(platformmigrations.IDColumns)
	require.NoError(t, err)
	targets := guidswitchstores.Targets(entries)
	require.Len(t, targets, len(seeded), "every store that names a moving id has a target")
	require.Empty(t, guidswitch.AwaitingTables(entries, vaultrotation.Tables(), targets, "x"))

	report, err := guidswitch.Check(ctx, pool, platformmigrations.IDColumns, guidswitch.DefaultRules())
	require.NoError(t, err)
	var keys []string
	for _, d := range report.Deferred {
		keys = append(keys, d.Column)
	}
	step := guidswitch.SecretsStep{Sealers: sealersFor(activeRing()), Targets: targets}
	options := guidswitch.Options{Confirm: true, Parallel: 2, AllowDeferred: true, Rules: guidswitch.DefaultRules(), Replacements: guidswitch.DefaultReplacements(),
		NoMappingFile: true, After: []guidswitch.Step{claimStep{keys: keys}, step}}
	require.NoError(t, guidswitch.Run(ctx, pool, platformmigrations.IDColumns, options))

	moving := map[string]map[int]string{}
	for _, target := range targets {
		moving[target.Table.Name] = target.Moving
	}
	for _, s := range seeded {
		sealer, err := vaultseal.New(activeRing(), s.table.Label)
		require.NoError(t, err)
		now := readFields(t, pool, s.table, moving[s.table.Name])
		require.Len(t, now, 1, s.table.Name)
		for i, column := range s.table.Columns {
			envelope := now[0].columns[i]
			after := afterOf(t, targets, s.table.Name)
			aad, err := after(column, now[0].fields)
			require.NoError(t, err, s.table.Name)
			plain, err := sealer.Open(envelope, aad)
			require.NoError(t, err, "%s.%s opens with the form after the switch", s.table.Name, column)
			require.Equal(t, plainOf(s.table, column), string(plain))
			require.Equal(t, "k2", vaultseal.KeyID(envelope), "sealed under the active key id")
			// Not with the old form.
			oldAAD, err := s.table.AAD(column, s.fields)
			require.NoError(t, err)
			_, err = sealer.Open(envelope, oldAAD)
			require.Error(t, err, "%s.%s: the old form no longer opens", s.table.Name, column)
		}
	}
}

func plainOf(table vaultseal.Table, column string) string {
	return "plain-" + table.Name + "-" + column
}

func afterOf(t *testing.T, targets []guidswitch.SealTarget, name string) func(string, []any) ([]byte, error) {
	t.Helper()
	for _, target := range targets {
		if target.Table.Name == name {
			return target.New
		}
	}
	t.Fatalf("no target for %s", name)
	return nil
}

type readRow struct {
	fields  []any
	columns [][]byte
}

// readFields reads the rows of a table the way the step does: a moving field as text.
func readFields(t *testing.T, pool *pgxpool.Pool, table vaultseal.Table, moving map[int]string) []readRow {
	t.Helper()
	var selected []string
	for i, field := range table.Fields {
		if _, ok := moving[i]; ok {
			field = "(" + field + ")::text"
		}
		selected = append(selected, field)
	}
	selected = append(selected, table.Columns...)
	rows, err := pool.Query(context.Background(), fmt.Sprintf(`SELECT %s FROM %s`, strings.Join(selected, ", "), table.Relation))
	require.NoError(t, err)
	defer rows.Close()
	var out []readRow
	for rows.Next() {
		values, err := rows.Values()
		require.NoError(t, err)
		row := readRow{fields: values[:len(table.Fields)]}
		for _, v := range values[len(table.Fields):] {
			b, _ := v.([]byte)
			row.columns = append(row.columns, b)
		}
		out = append(out, row)
	}
	require.NoError(t, rows.Err())
	return out
}
