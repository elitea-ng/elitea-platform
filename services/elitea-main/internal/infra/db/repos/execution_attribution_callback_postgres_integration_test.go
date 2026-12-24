package repos

import (
	"context"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
)

// A provider invocation's execution id is `callback-<token uuid>`
// (providerhost/material.CallbackSettings): the edge keeps it only for the
// token that authenticated the call, owned by the caller, bound to the
// project, and not long expired.
func TestExecutionAttributionVerifierAcceptsOnlyTheCallersOwnCallbackToken(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	verifier := NewExecutionAttributionVerifier(pool)
	ctx := context.Background()

	// auth_core__* are legacy-owned: created in their 001_initial shape, as
	// every fixture in this package does (seedAuthCoreTables). The binding
	// table is shared/0071's and carries no foreign key to centry.project.
	seedAuthCoreTables(t, pool)
	_, err := pool.Exec(ctx, `
CREATE TABLE IF NOT EXISTS public.auth_core__token (
    id SERIAL PRIMARY KEY,
    uuid VARCHAR(36) UNIQUE,
    expires TIMESTAMP,
    user_id INTEGER REFERENCES auth_core__user(id) ON DELETE CASCADE,
    name TEXT
)`)
	require.NoError(t, err)
	require.NoError(t, dbtest.ApplyPATSecretHash(ctx, pool))
	var owner, stranger int64
	require.NoError(t, pool.QueryRow(ctx, `
INSERT INTO auth_core__user (email, name) VALUES ('callback-owner@autotest.local', 'Owner') RETURNING id`).Scan(&owner))
	require.NoError(t, pool.QueryRow(ctx, `
INSERT INTO auth_core__user (email, name) VALUES ('callback-stranger@autotest.local', 'Stranger') RETURNING id`).Scan(&stranger))
	project, otherProject := objectids.ProjectIDFromTestNumber(10), objectids.ProjectIDFromTestNumber(11)

	token := func(uuid string, user int64, expires *time.Time, bound *objectids.ProjectID) string {
		var id int64
		require.NoError(t, pool.QueryRow(ctx, `
INSERT INTO auth_core__token (uuid, expires, user_id, name) VALUES ($1, $2, $3, 'deepwiki callback') RETURNING id`,
			uuid, expires, user).Scan(&id))
		if bound != nil {
			_, err := pool.Exec(ctx, `
INSERT INTO elitea_identity.token_project_binding (token_id, project_id) VALUES ($1, $2)`, id, *bound)
			require.NoError(t, err)
		}
		return strconv.FormatInt(id, 10)
	}
	now := time.Now().UTC()
	later, lately, longAgo := now.Add(10*time.Minute), now.Add(-time.Minute), now.Add(-time.Hour)
	live := token("11111111-1111-4111-8111-111111111111", owner, &later, &project)
	justExpired := token("22222222-2222-4222-8222-222222222222", owner, &lately, &project)
	expired := token("33333333-3333-4333-8333-333333333333", owner, &longAgo, &project)
	unbound := token("44444444-4444-4444-8444-444444444444", owner, &later, nil)
	other := token("55555555-5555-4555-8555-555555555555", owner, &later, &project)

	p, u := project.String(), strconv.FormatInt(owner, 10)
	cases := []struct {
		name, project, user, tokenID, uuid string
		want                               bool
	}{
		{"the token that authenticated the call", p, u, live, "11111111-1111-4111-8111-111111111111", true},
		{"a token that expired moments ago", p, u, justExpired, "22222222-2222-4222-8222-222222222222", true},
		{"a token that expired long ago", p, u, expired, "33333333-3333-4333-8333-333333333333", false},
		{"an unbound token", p, u, unbound, "44444444-4444-4444-8444-444444444444", false},
		{"another token of the same caller names this one", p, u, other, "11111111-1111-4111-8111-111111111111", false},
		{"another person", p, strconv.FormatInt(stranger, 10), live, "11111111-1111-4111-8111-111111111111", false},
		{"another project", otherProject.String(), u, live, "11111111-1111-4111-8111-111111111111", false},
		{"a uuid nobody minted", p, u, live, "66666666-6666-4666-8666-666666666666", false},
		{"an unparseable token id", p, u, "x", "11111111-1111-4111-8111-111111111111", false},
	}
	for _, tc := range cases {
		got, err := verifier.VerifyCallbackExecution(ctx, tc.project, tc.user, tc.tokenID, tc.uuid)
		require.NoError(t, err, tc.name)
		require.Equal(t, tc.want, got, tc.name)
	}

	// CallbackEngine (ADR-0058 E1.19) applies the same liveness rule as the
	// verification above: a token that expired moments ago still names its
	// engine, so an execution that verifies keeps its assembler.
	grant := func(tokenID string, provider string, grantProject objectids.ProjectID) {
		_, err := pool.Exec(ctx, `
INSERT INTO elitea_identity.callback_token_grant
    (token_id, provider, tool, project_id, owner_toolkit_id, source_toolkit_ids)
VALUES ($1::integer, $2, 'wiki', $3, '00000000-0000-0000-0000-000000000000', '{}'::integer[])`, tokenID, provider, grantProject)
		require.NoError(t, err)
	}
	grant(live, "deepwiki", project)
	grant(justExpired, "inventory", project)
	grant(expired, "deepwiki", project)
	grant(other, "deepwiki", otherProject)
	engines := []struct {
		name, project, user, tokenID, want string
	}{
		{"a live token", p, u, live, "deepwiki"},
		{"a token that expired moments ago", p, u, justExpired, "inventory"},
		{"a token that expired long ago", p, u, expired, ""},
		{"a token without a grant", p, u, unbound, ""},
		{"a grant for another project", p, u, other, ""},
		{"another person", p, strconv.FormatInt(stranger, 10), live, ""},
		{"an unparseable token id", p, u, "x", ""},
	}
	for _, tc := range engines {
		got, err := verifier.CallbackEngine(ctx, tc.project, tc.user, tc.tokenID)
		require.NoError(t, err, tc.name)
		require.Equal(t, tc.want, got, tc.name)
	}
}
