package credentialgrpc

// The provider credential service against a real PostgreSQL (issue #2973):
// the production row reader, the production vault loader over a project key
// wrapped under the vault key ring, and the production grant. It writes the
// vaults through the secrets handler (the one minter of key rows) and the
// rows over the bootstrap schema and the shared corpus.
//
// Runs when ELITEA_TEST_DATABASE_URL is set; skips otherwise.

import (
	"context"
	"fmt"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/libs/go/vaultkey"
	gatewayv1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/gateway/v1"
	v2secrets "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/secrets"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/gatewaygrant"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/migrate"
	bootstrapschema "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/migrations"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/tenantschema"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/testpg"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/transport/grpcauth"
	platformmigrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

var credentialDatabaseSeq atomic.Uint64

func newCredentialDatabase(t *testing.T) *pgxpool.Pool {
	t.Helper()
	databaseURL := testpg.DSN(os.Getenv("ELITEA_TEST_DATABASE_URL"))
	if databaseURL == "" {
		t.Skip("set ELITEA_TEST_DATABASE_URL to run the provider credential PostgreSQL test")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	admin, err := pgxpool.New(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	name := fmt.Sprintf("elitea_credential_%d_%d_%d", os.Getpid(), time.Now().UnixNano(), credentialDatabaseSeq.Add(1))
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+pgx.Identifier{name}.Sanitize()); err != nil {
		t.Fatal(err)
	}
	config, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	config.ConnConfig.Database = name
	config.MaxConns = 4
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		pool.Close()
		dropCtx, dropCancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer dropCancel()
		dropPool, dropErr := pgxpool.New(dropCtx, databaseURL)
		if dropErr != nil {
			return
		}
		defer dropPool.Close()
		_, _ = dropPool.Exec(dropCtx, "DROP DATABASE IF EXISTS "+pgx.Identifier{name}.Sanitize()+" WITH (FORCE)")
	})
	if _, err := migrate.Bootstrap(ctx, pool, bootstrapschema.Initial); err != nil {
		t.Fatalf("apply the bootstrap schema: %v", err)
	}
	if err := migrate.New(pool, platformmigrations.Files).ApplyShared(ctx); err != nil {
		t.Fatalf("apply the shared corpus: %v", err)
	}
	return pool
}

func TestProviderCredentialsResolveAgainstPostgres(t *testing.T) {
	pool := newCredentialDatabase(t)
	ctx := context.Background()
	caller, public := objectids.ProjectIDFromTestNumber(7), objectids.ProjectIDFromTestNumber(1)
	callerSchema, publicSchema := schemaOf(t, caller), schemaOf(t, public)
	ring, err := vaultkey.New("k1", map[string][]byte{"k1": []byte("ZmDfcTF7_60GrrY167zsiPd67pEvs0aGOv2oasOM1Pg=")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(ring.Destroy)

	for _, project := range []objectids.ProjectID{caller, public} {
		if _, err := pool.Exec(ctx, `SELECT create_tenant_schema($1)`, schemaOf(t, project)); err != nil {
			t.Fatalf("create project schema %s: %v", project, err)
		}
	}
	// The vaults, wrapped under the ring's active key.
	writer := v2secrets.NewHandler(pool, v2secrets.WithVaultKeyRing(ring))
	for project, secrets := range map[objectids.ProjectID]map[string]string{
		caller: {"own_key": "sk-own", "own_aws": "aws-own", "own_vertex": `{"type":"service_account"}`},
		public: {"platform_key": "sk-platform", "guard_token": "guard-plain"},
	} {
		for name, value := range secrets {
			if err := writer.StoreSecret(ctx, nil, project.String(), name, value); err != nil {
				t.Fatalf("store %s in project %s: %v", name, project, err)
			}
		}
	}
	insert := func(project objectids.ProjectID, title string, shared bool, data string) string {
		t.Helper()
		var id string
		if err := pool.QueryRow(ctx, fmt.Sprintf(`INSERT INTO %s.configuration
			(project_id, elitea_title, type, section, data, meta, shared, status_ok, source)
			VALUES ($1::uuid, $2, 'open_ai', 'ai_credentials', $3::jsonb, '{}'::jsonb, $4, true, 'user')
			RETURNING uuid::text`, schemaOf(t, project)), project.String(), title, data, shared).Scan(&id); err != nil {
			t.Fatalf("insert %s: %v", title, err)
		}
		return id
	}
	own := insert(caller, "own", false, `{"api_key":"{{secret.own_key}}","aws_secret_access_key":"{{secret.own_aws}}","vertex_credentials":"{{secret.own_vertex}}"}`)
	shared := insert(public, "platform", true, `{"api_key":"{{secret.platform_key}}"}`)
	unshared := insert(public, "private-platform", false, `{"api_key":"{{secret.platform_key}}"}`)
	var guardrail string
	if err := pool.QueryRow(ctx, `INSERT INTO gateway.governance_config (type, section, name, data, enabled)
		VALUES ('guardrail', 'governance', 'moderator-it', $1::jsonb, true) RETURNING id::text`,
		`{"guardrail":{"stage":"input","detectors":[{"type":"http","name":"moderator","url":"https://guard.example","auth_secret":"{{secret.guard_token}}"}]}}`).
		Scan(&guardrail); err != nil {
		t.Fatal(err)
	}

	rows, err := NewPostgresRows(pool)
	if err != nil {
		t.Fatal(err)
	}
	vaults, err := storage.NewPostgresSecretVaultLoader(pool, ring)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(vaults.Destroy)
	minter, err := gatewaygrant.NewMinter(ring)
	if err != nil {
		t.Fatal(err)
	}
	verifier, err := gatewaygrant.NewVerifier(ring)
	if err != nil {
		t.Fatal(err)
	}
	clients, err := grpcauth.NewAllowlist([]string{"dns:" + gatewayPeer})
	if err != nil {
		t.Fatal(err)
	}
	server, err := NewServer(Config{Rows: rows, Vaults: vaults, Grants: verifier, Clients: clients, PublicProjectID: public})
	if err != nil {
		t.Fatal(err)
	}
	grant, _, err := minter.Mint(caller, 3, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	// The gateway sends the scope token with every grant (issue #3558
	// refuses a grant without it); these calls are not bound to a model.
	grantScope, err := minter.MintScope(grant, gatewaygrant.BindProject)
	if err != nil {
		t.Fatal(err)
	}

	response, err := server.ResolveProviderCredentials(gatewayContext(t), &gatewayv1.ResolveProviderCredentialsRequest{
		Grant: grant, GrantScope: grantScope,
		Credentials: []*gatewayv1.ProviderCredentialRef{
			ref(caller, own), ref(public, shared), ref(public, unshared),
			ref(caller, "99999999-9999-4999-8999-999999999999"),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	got := response.GetCredentials()
	if response.GetGrantStatus() != gatewayv1.CredentialGrantStatus_CREDENTIAL_GRANT_STATUS_ACCEPTED || len(got) != 4 {
		t.Fatalf("response = %v", response)
	}
	material := got[0].GetMaterial()
	if material[FieldAPIKey] != "sk-own" || material[FieldAWSSecretAccessKey] != "aws-own" ||
		material[FieldVertexCredentials] != `{"type":"service_account"}` {
		t.Fatalf("own row = %v", got[0])
	}
	if got[1].GetMaterial()[FieldAPIKey] != "sk-platform" {
		t.Fatalf("shared public row = %v", got[1])
	}
	if got[2].GetRefusal() != gatewayv1.CredentialRefusal_CREDENTIAL_REFUSAL_NOT_PERMITTED || len(got[2].GetMaterial()) != 0 {
		t.Fatalf("unshared public row = %v", got[2])
	}
	if got[3].GetRefusal() != gatewayv1.CredentialRefusal_CREDENTIAL_REFUSAL_NOT_FOUND {
		t.Fatalf("absent row = %v", got[3])
	}

	// Main re-reads the shared flag on every call: once the row is unshared,
	// the same reference is refused.
	if _, err := pool.Exec(ctx, `UPDATE `+publicSchema+`.configuration SET shared = false WHERE uuid = $1::uuid`, shared); err != nil {
		t.Fatal(err)
	}
	again, err := server.ResolveProviderCredentials(gatewayContext(t), &gatewayv1.ResolveProviderCredentialsRequest{
		Grant: grant, GrantScope: grantScope, Credentials: []*gatewayv1.ProviderCredentialRef{ref(public, shared)},
	})
	if err != nil || again.GetCredentials()[0].GetRefusal() != gatewayv1.CredentialRefusal_CREDENTIAL_REFUSAL_NOT_PERMITTED {
		t.Fatalf("after unsharing = %v, %v", again, err)
	}

	// The model-owner exception: an unshared public row resolves for a
	// caller when a published model of the public project, granted to that
	// caller, links it. A model granted to another project does not count.
	resolveUnshared := func() gatewayv1.CredentialRefusal {
		t.Helper()
		response, err := server.ResolveProviderCredentials(gatewayContext(t), &gatewayv1.ResolveProviderCredentialsRequest{
			Grant: grant, GrantScope: grantScope, Credentials: []*gatewayv1.ProviderCredentialRef{ref(public, unshared)},
		})
		if err != nil {
			t.Fatal(err)
		}
		return response.GetCredentials()[0].GetRefusal()
	}
	if _, err := pool.Exec(ctx, `INSERT INTO `+publicSchema+`.configuration
		(project_id, elitea_title, type, section, data, meta, shared, status_ok, source)
		VALUES ($2::uuid, 'model-elsewhere', 'llm_model', 'llm', $1::jsonb, '{}'::jsonb, true, true, 'user')`,
		`{"share_scope":"projects","shared_with":["`+objectids.ProjectIDFromTestNumber(8).String()+`"],"ai_credentials":{"elitea_title":"private-platform","private":false}}`, public.String()); err != nil {
		t.Fatal(err)
	}
	if got := resolveUnshared(); got != gatewayv1.CredentialRefusal_CREDENTIAL_REFUSAL_NOT_PERMITTED {
		t.Fatalf("linked by a model granted elsewhere = %v", got)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO `+publicSchema+`.configuration
		(project_id, elitea_title, type, section, data, meta, shared, status_ok, source)
		VALUES ($2::uuid, 'model-for-caller', 'llm_model', 'llm', $1::jsonb, '{}'::jsonb, true, true, 'user')`,
		fmt.Sprintf(`{"share_scope":"projects","shared_with":["%s"],"ai_credentials":{"elitea_title":"private-platform","private":false}}`, caller), public.String()); err != nil {
		t.Fatal(err)
	}
	if got := resolveUnshared(); got != gatewayv1.CredentialRefusal_CREDENTIAL_REFUSAL_UNSPECIFIED {
		t.Fatalf("linked by a model granted to the caller = %v", got)
	}

	secret, err := server.ResolveGuardrailSecret(gatewayContext(t), &gatewayv1.ResolveGuardrailSecretRequest{
		Grant: grant, GrantScope: grantScope, GuardrailId: guardrail, Detector: "moderator", Field: "auth_secret",
	})
	if err != nil || secret.GetSecret() != "guard-plain" {
		t.Fatalf("guardrail auth_secret = %v, %v", secret, err)
	}

	// Issue #3501: a grant bound to one model resolves the rows that model
	// uses, read with the real SQL, and no other row of the project.
	// The scope travels as its own token beside the version 1 grant.
	type scopedGrant struct{ grant, scope string }
	modelGrant := func(model string) scopedGrant {
		t.Helper()
		g, _, err := minter.Mint(caller, 3, time.Time{})
		if err != nil {
			t.Fatal(err)
		}
		token, err := minter.MintScope(g, gatewaygrant.BindingFor(model))
		if err != nil {
			t.Fatal(err)
		}
		return scopedGrant{grant: g, scope: token}
	}
	resolveAs := func(grant scopedGrant, refs ...*gatewayv1.ProviderCredentialRef) []gatewayv1.CredentialRefusal {
		t.Helper()
		response, err := server.ResolveProviderCredentials(gatewayContext(t), &gatewayv1.ResolveProviderCredentialsRequest{
			Grant: grant.grant, GrantScope: grant.scope, Credentials: refs,
		})
		if err != nil {
			t.Fatal(err)
		}
		out := make([]gatewayv1.CredentialRefusal, 0, len(refs))
		for _, entry := range response.GetCredentials() {
			out = append(out, entry.GetRefusal())
		}
		return out
	}
	if _, err := pool.Exec(ctx, fmt.Sprintf(`INSERT INTO %s.configuration
		(project_id, elitea_title, type, section, data, meta, shared, status_ok, source)
		VALUES ($1::uuid, 'own-model', 'llm_model', 'llm', $2::jsonb, '{}'::jsonb, false, true, 'user')`, callerSchema),
		caller.String(), `{"name":"gpt-own","ai_credentials":{"elitea_title":"own","private":false}}`); err != nil {
		t.Fatal(err)
	}
	none := gatewayv1.CredentialRefusal_CREDENTIAL_REFUSAL_UNSPECIFIED
	refused := gatewayv1.CredentialRefusal_CREDENTIAL_REFUSAL_NOT_PERMITTED
	if got := resolveAs(modelGrant("own-model"), ref(caller, own), ref(public, unshared)); got[0] != none || got[1] != refused {
		t.Fatalf("own-model grant = %v, want its own row only", got)
	}
	// The data.name spelling names the same row.
	if got := resolveAs(modelGrant("gpt-own"), ref(caller, own)); got[0] != none {
		t.Fatalf("gpt-own grant = %v", got)
	}
	// The published model granted to the caller lends its linked row, and
	// only that one.
	if got := resolveAs(modelGrant("model-for-caller"), ref(public, unshared), ref(caller, own)); got[0] != none || got[1] != refused {
		t.Fatalf("model-for-caller grant = %v", got)
	}
	// A published model granted elsewhere is not the caller's model.
	if got := resolveAs(modelGrant("model-elsewhere"), ref(public, unshared)); got[0] != refused {
		t.Fatalf("model-elsewhere grant = %v", got)
	}
	// A model the project does not have resolves nothing.
	if got := resolveAs(modelGrant("no-such-model"), ref(caller, own)); got[0] != refused {
		t.Fatalf("unknown model grant = %v", got)
	}
	// A routing rule for the caller that targets openai lends every openai
	// row of the project to a matched model.
	if _, err := pool.Exec(ctx, fmt.Sprintf(`INSERT INTO %s.configuration
		(project_id, elitea_title, type, section, data, meta, shared, status_ok, source)
		VALUES ($1::uuid, 'bare-model', 'llm_model', 'llm', '{"name":"bare"}'::jsonb, '{}'::jsonb, false, true, 'user')`, callerSchema),
		caller.String()); err != nil {
		t.Fatal(err)
	}
	if got := resolveAs(modelGrant("bare-model"), ref(caller, own)); got[0] != refused {
		t.Fatalf("bare-model grant without a routing rule = %v", got)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO gateway.governance_config (type, section, name, data, enabled)
		VALUES ('routing_rule', 'governance', 'to-openai-it', $1::jsonb, true)`,
		fmt.Sprintf(`{"scope":{"project_ids":["%s"]},"cel":"true","targets":[{"provider":"openai","model":"gpt-4o","weight":1}]}`, caller)); err != nil {
		t.Fatal(err)
	}
	if got := resolveAs(modelGrant("bare-model"), ref(caller, own)); got[0] != none {
		t.Fatalf("bare-model grant with a routing rule to openai = %v", got)
	}
}

// schemaOf is the schema name of a project, as the tenant migrations name it.
func schemaOf(t *testing.T, project objectids.ProjectID) string {
	t.Helper()
	name, err := tenantschema.Name(project.String())
	if err != nil {
		t.Fatal(err)
	}
	return name
}
