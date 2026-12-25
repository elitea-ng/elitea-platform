package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/secretstore"
)

// `credential-governance migrate-references` against the full ledgered
// migration corpus (dbtest template, copied per test). CI-only: skipped
// without ELITEA_TEST_DATABASE_URL. The template has no tenant toolkit or
// configuration table, so each test creates its project from the converted catalog.

const migrateTestSecretName = "0123456789abcdef0123456789abcdef"

// migrateProject is the tenant project the tests migrate; migrateSchema is
// its schema.
var (
	migrateProject = objectids.V4FromTestNumber[objectids.ProjectID](7)
	migrateSchema  = "p_" + strings.ReplaceAll(migrateProject.String(), "-", "")
)

// newMigrateTestDatabase returns a pool on a private converted database
// (GUID keyed, as a fresh install builds it) and its DSN.
func newMigrateTestDatabase(t *testing.T) (*pgxpool.Pool, string) {
	t.Helper()
	database := dbtest.New(t)
	return database.Pool, database.URL
}

// seedMigrateWorld creates project 7 with the toolkits and configurations
// the rule covers, and some it skips or ignores.
func seedMigrateWorld(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	database := dbtest.On(pool)
	database.CreateProject(t, migrateProject, "migrate")
	if _, err := pool.Exec(context.Background(), `
INSERT INTO public.auth_core__user (id, email, name) VALUES
  ('00000000-0000-0000-0000-000000000007', 'operator7@example.com', 'Operator Seven'), ('00000000-0000-0000-0000-000000000100', 'operator@example.com', 'Operator')
ON CONFLICT (id) DO NOTHING`); err != nil {
		t.Fatalf("seed users: %v", err)
	}
	for _, configuration := range []struct{ uuid, title, kind, data string }{
		{"11111111-1111-4111-8111-111111111111", "jira-prod", "jira",
			`{"base_url": "https://Acme.Atlassian.net/", "username": "bot", "token": "{{secret.` + migrateTestSecretName + `}}"}`},
		{"22222222-2222-4222-8222-222222222222", "wiki", "confluence", `{"base_url": "https://acme.atlassian.net/wiki"}`},
		{"33333333-3333-4333-8333-333333333333", "qtest-plain", "qtest",
			`{"base_url": "https://qtest.example.com", "qtest_api_token": "plaintext-token"}`},
		{"44444444-4444-4444-8444-444444444444", "gh", "github", `{"base_url": "https://api.github.com"}`},
	} {
		uuid, err := objectids.ParseObjectID(configuration.uuid)
		if err != nil {
			t.Fatal(err)
		}
		database.SeedConfiguration(t, migrateProject, dbtest.ConfigurationSeed{
			UUID: uuid, Title: configuration.title, Type: configuration.kind, Data: json.RawMessage(configuration.data),
		})
	}
	for _, toolkit := range []struct {
		number             uint64
		kind, name, config string
	}{
		{1, "jira", "jira a", `{"jira_configuration": {"elitea_title": "jira-prod", "private": false}}`},
		{2, "jira", "jira b", `{"jira_configuration": {"elitea_title": "jira-prod", "private": false}, "limit": 5}`},
		{3, "confluence", "wiki", `{"confluence_configuration": {"elitea_title": "wiki", "private": false}}`},
		{4, "qtest", "qtest", `{"qtest_configuration": {"elitea_title": "qtest-plain", "private": false}}`},
		{5, "jira", "mine", `{"jira_configuration": {"elitea_title": "jira-prod", "private": true}}`},
		{6, "mcp", "remote", `{"url": "https://MCP.example.com:443/mcp"}`},
		{7, "mcp", "headers", `{"url": "https://mcp.example.com/mcp", "headers": {"Authorization": "Bearer x"}}`},
		{8, "github", "gh", `{"github_configuration": {"elitea_title": "gh", "private": false}}`},
		{9, "artifact", "plain", `{"bucket": "b"}`},
	} {
		database.SeedToolkit(t, migrateProject, dbtest.ToolkitSeed{
			ID: objectids.ToolkitIDFromTestNumber(toolkit.number), Type: toolkit.kind, Name: toolkit.name,
			Settings: json.RawMessage(toolkit.config),
		})
	}
}

// snapshotTables fingerprints every base table the command can touch:
// row count and an md5 over every row, per table.
func snapshotTables(t *testing.T, pool *pgxpool.Pool) map[string]string {
	t.Helper()
	ctx := context.Background()
	rows, err := pool.Query(ctx, `
SELECT quote_ident(table_schema) || '.' || quote_ident(table_name) FROM information_schema.tables
WHERE table_type = 'BASE TABLE' AND table_schema IN ('elitea_identity', 'elitea_runtime', 'centry', '`+migrateSchema+`')
ORDER BY 1`)
	if err != nil {
		t.Fatalf("list tables: %v", err)
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("list tables: %v", err)
	}
	out := make(map[string]string, len(tables))
	for _, table := range tables {
		var count int64
		var digest string
		if err := pool.QueryRow(ctx, `SELECT count(*), md5(COALESCE(string_agg(r::text, '|' ORDER BY r::text), '')) FROM `+table+` AS r`).
			Scan(&count, &digest); err != nil {
			t.Fatalf("snapshot %s: %v", table, err)
		}
		out[table] = fmt.Sprintf("%d:%s", count, digest)
	}
	return out
}

func runMigrateForTest(t *testing.T, dsn string, deps migrateDeps, args ...string) (int, []migrateItem, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	lookup := func(name string) (string, bool) {
		if name == "DATABASE_URL" {
			return dsn, true
		}
		return "", false
	}
	if deps.connect == nil {
		deps.connect = connectMigratePool
	}
	if deps.newID == nil {
		deps.newID = uuid.NewString
	}
	code := runMigrateReferences(context.Background(), args, lookup, &stdout, &stderr, deps)
	var items []migrateItem
	if slicesContains(args, "--json") {
		for _, line := range strings.Split(strings.TrimSpace(stdout.String()), "\n") {
			if line == "" {
				continue
			}
			var item migrateItem
			if err := json.Unmarshal([]byte(line), &item); err != nil {
				t.Fatalf("a --json line is not JSON: %q", line)
			}
			items = append(items, item)
		}
	}
	return code, items, stdout.String() + stderr.String()
}

func slicesContains(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func byToolkit(items []migrateItem) map[objectids.ToolkitID]migrateItem {
	out := make(map[objectids.ToolkitID]migrateItem, len(items))
	for _, item := range items {
		out[item.ToolkitID] = item
	}
	return out
}

func countRefs(t *testing.T, pool *pgxpool.Pool, where string) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM elitea_identity.credential_references WHERE `+where).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// The acceptance line of #1124: a dry run makes no writes.
func TestMigrateReferencesDryRunWritesNothing(t *testing.T) {
	pool, dsn := newMigrateTestDatabase(t)
	seedMigrateWorld(t, pool)
	before := snapshotTables(t, pool)
	code, items, out := runMigrateForTest(t, dsn, migrateDeps{}, "--json")
	if code != 0 {
		t.Fatalf("dry run exit %d: %s", code, out)
	}
	if after := snapshotTables(t, pool); fmt.Sprint(after) != fmt.Sprint(before) {
		for table, digest := range after {
			if before[table] != digest {
				t.Errorf("dry run changed %s: %s -> %s", table, before[table], digest)
			}
		}
		t.Fatal("the dry run wrote")
	}
	got := byToolkit(items)
	if len(items) != 8 {
		t.Fatalf("items = %d, want 8 (toolkit 9 holds no credential): %s", len(items), out)
	}
	jira := got[objectids.ToolkitIDFromTestNumber(1)]
	if jira.Action != "propose" || jira.Class != "static_secret" || jira.TargetIdentity != "https://acme.atlassian.net" ||
		jira.Backend != "pgvault" || jira.Locator != migrateTestSecretName || jira.Generation != 1 ||
		jira.SecretLocation != "pgvault:"+migrateTestSecretName+"@1" || jira.CredentialReferenceID != "" ||
		jira.ConfigurationUUID != "11111111-1111-4111-8111-111111111111" || jira.State != "staged" {
		t.Errorf("jira = %+v", jira)
	}
	if c := got[objectids.ToolkitIDFromTestNumber(3)]; c.Action != "propose" || c.Class != "oauth_delegated" || c.TargetIdentity != "https://acme.atlassian.net/wiki" {
		t.Errorf("confluence = %+v", c)
	}
	if m := got[objectids.ToolkitIDFromTestNumber(6)]; m.Action != "propose" || m.ProviderType != "mcp" || m.TargetIdentity != "https://mcp.example.com/mcp" {
		t.Errorf("mcp = %+v", m)
	}
	for toolkit, reason := range map[objectids.ToolkitID]string{objectids.ToolkitIDFromTestNumber(4): "secret_not_sealed", objectids.ToolkitIDFromTestNumber(5): "private_credential_not_governed",
		objectids.ToolkitIDFromTestNumber(7): "toolkit_not_governable", objectids.ToolkitIDFromTestNumber(8): "provider_not_governed"} {
		if got[toolkit].Action != "skipped" || got[toolkit].Reason != reason {
			t.Errorf("toolkit %s = %+v, want skipped %s", toolkit, got[toolkit], reason)
		}
	}
	// Human output says it wrote nothing.
	code, _, out = runMigrateForTest(t, dsn, migrateDeps{}, "--project", migrateProject.String())
	if code != 0 || !strings.Contains(out, "Dry run: nothing was written") || !strings.Contains(out, "secret_not_sealed") {
		t.Fatalf("human dry run exit %d:\n%s", code, out)
	}
}

func TestMigrateReferencesApplyStagesOnlyAndIsIdempotent(t *testing.T) {
	pool, dsn := newMigrateTestDatabase(t)
	seedMigrateWorld(t, pool)
	code, items, out := runMigrateForTest(t, dsn, migrateDeps{}, "--apply", "--operator", "00000000-0000-0000-0000-000000000100", "--project", migrateProject.String(), "--json")
	if code != 0 {
		t.Fatalf("apply exit %d: %s", code, out)
	}
	got := byToolkit(items)
	if got[objectids.ToolkitIDFromTestNumber(1)].Action != "staged" || got[objectids.ToolkitIDFromTestNumber(2)].Action != "exists" || got[objectids.ToolkitIDFromTestNumber(1)].CredentialReferenceID == "" ||
		got[objectids.ToolkitIDFromTestNumber(1)].CredentialReferenceID != got[objectids.ToolkitIDFromTestNumber(2)].CredentialReferenceID {
		t.Fatalf("toolkits sharing a configuration share one reference: %+v / %+v", got[objectids.ToolkitIDFromTestNumber(1)], got[objectids.ToolkitIDFromTestNumber(2)])
	}
	if got[objectids.ToolkitIDFromTestNumber(3)].Action != "staged" || got[objectids.ToolkitIDFromTestNumber(6)].Action != "staged" {
		t.Fatalf("confluence %+v, mcp %+v", got[objectids.ToolkitIDFromTestNumber(3)], got[objectids.ToolkitIDFromTestNumber(6)])
	}
	if n := countRefs(t, pool, "tenant_project_id = '"+migrateProject.String()+"'"); n != 3 {
		t.Fatalf("references = %d, want 3", n)
	}
	if n := countRefs(t, pool, "state = 'staged' AND staged_by = '00000000-0000-0000-0000-000000000100' AND activated_by IS NULL"); n != 3 {
		t.Fatalf("staged references by the operator = %d, want 3", n)
	}
	var settings string
	if err := pool.QueryRow(context.Background(), `SELECT settings::text FROM `+migrateSchema+`.elitea_tools WHERE id = '`+objectids.ToolkitIDFromTestNumber(1).String()+`'`).Scan(&settings); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(settings, "credential_reference_id") {
		t.Fatalf("apply edited a toolkit: %s", settings)
	}
	var events int
	if err := pool.QueryRow(context.Background(),
		`SELECT count(*) FROM elitea_runtime.security_audit_outbox WHERE event::text LIKE '%credential_reference.stage%'`).Scan(&events); err != nil {
		t.Fatal(err)
	}
	if events != 3 {
		t.Errorf("stage audit events = %d, want 3", events)
	}

	before := snapshotTables(t, pool)
	code, items, out = runMigrateForTest(t, dsn, migrateDeps{}, "--apply", "--operator", "00000000-0000-0000-0000-000000000100", "--project", migrateProject.String(), "--json")
	if code != 0 {
		t.Fatalf("second apply exit %d: %s", code, out)
	}
	for _, item := range items {
		if item.Action != "exists" && item.Action != "skipped" {
			t.Errorf("second apply %s = %s, want exists", item.ToolkitID, item.Action)
		}
	}
	if after := snapshotTables(t, pool); fmt.Sprint(after) != fmt.Sprint(before) {
		t.Fatal("a second apply wrote")
	}
}

func TestMigrateReferencesRefusesBadUsage(t *testing.T) {
	for _, args := range [][]string{
		{"--apply"},
		{"--apply", "--operator", "alice"},
		{"--apply", "--operator", "100"},
		{"--dry-run", "--apply", "--operator", "00000000-0000-0000-0000-000000000001"},
		{"--operator", "00000000-0000-0000-0000-000000000001"},
		{"--copy-to", "s3"},
		{"extra"},
	} {
		code, _, _ := runMigrateForTest(t, "postgres://unused", migrateDeps{
			connect: func(context.Context, string) (*pgxpool.Pool, error) {
				t.Fatalf("%v connected", args)
				return nil, nil
			},
		}, args...)
		if code != 2 {
			t.Errorf("%v exit %d, want 2", args, code)
		}
	}
}

// fakeSecretStore is a single-mount, check-and-set KV store.
type fakeSecretStore struct {
	mu       sync.Mutex
	backend  string
	values   map[string][]string
	writes   int
	contexts []secretstore.StoreContext
}

func (s *fakeSecretStore) Read(_ context.Context, sc secretstore.StoreContext, ref secretstore.SecretRef, version int64) (secretstore.SecretVersion, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := sc.Validate(secretstore.OpRead); err != nil {
		return secretstore.SecretVersion{}, err
	}
	s.contexts = append(s.contexts, sc)
	versions := s.values[ref.Path]
	if version <= 0 || int(version) > len(versions) || ref.Backend != s.backend {
		return secretstore.SecretVersion{}, secretstore.ErrNotFound
	}
	return secretstore.SecretVersion{Version: version, Value: secretstore.NewRuntimeSecret([]byte(versions[version-1]))}, nil
}

func (s *fakeSecretStore) Write(_ context.Context, sc secretstore.StoreContext, ref secretstore.SecretRef, value secretstore.RuntimeSecret, cas int64) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := sc.Validate(secretstore.OpWrite); err != nil {
		return 0, err
	}
	if int64(len(s.values[ref.Path])) != cas {
		return 0, secretstore.ErrVersionConflict
	}
	s.writes++
	s.values[ref.Path] = append(s.values[ref.Path], string(value.UnsafeBytes()))
	return cas + 1, nil
}

func (s *fakeSecretStore) Metadata(_ context.Context, _ secretstore.StoreContext, ref secretstore.SecretRef) (secretstore.Metadata, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	versions := int64(len(s.values[ref.Path]))
	meta := secretstore.Metadata{CurrentVersion: versions, CASRequired: true}
	for v := int64(1); v <= versions; v++ {
		meta.Versions = append(meta.Versions, v)
	}
	return meta, nil
}

func (s *fakeSecretStore) Retire(context.Context, secretstore.StoreContext, secretstore.SecretRef, int64) error {
	return nil
}

func TestMigrateReferencesCopiesToVaultThroughTheLedger(t *testing.T) {
	pool, dsn := newMigrateTestDatabase(t)
	seedMigrateWorld(t, pool)
	source := &fakeSecretStore{backend: secretstore.BackendPGVault, values: map[string][]string{migrateTestSecretName: {"jira-token"}}}
	vault := &fakeSecretStore{backend: secretstore.BackendVault, values: map[string][]string{}}
	deps := migrateDeps{secrets: func(_ func(string) (string, bool), _ *pgxpool.Pool, needVault bool) (migrateSecrets, error) {
		if !needVault {
			t.Fatal("--copy-to vault opened the stores without Vault")
		}
		return migrateSecrets{source: source, vault: vault, mount: "kv"}, nil
	}}
	args := []string{"--apply", "--operator", "00000000-0000-0000-0000-000000000100", "--project", migrateProject.String(), "--copy-to", "vault", "--policy-revision", "2026-10-r1", "--json"}
	code, items, out := runMigrateForTest(t, dsn, deps, args...)
	if code != 0 {
		t.Fatalf("copy exit %d: %s", code, out)
	}
	jira := byToolkit(items)[objectids.ToolkitIDFromTestNumber(1)]
	path := "elitea/projects/" + migrateProject.String() + "/credentials/11111111-1111-4111-8111-111111111111"
	if jira.Action != "staged" || jira.Backend != "vault" || jira.Locator != path || jira.Generation != 1 {
		t.Fatalf("jira = %+v", jira)
	}
	if got := vault.values[path]; len(got) != 1 || got[0] != "jira-token" {
		t.Fatalf("vault holds %v", got)
	}
	if len(source.contexts) != 1 || source.contexts[0].WorkloadScope != migrateReferencesCopyScope ||
		source.contexts[0].CredentialRefID != jira.CredentialReferenceID || source.contexts[0].DecisionID == "" {
		t.Fatalf("source read context = %+v", source.contexts)
	}
	var committed int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM elitea_identity.secret_write_ledger
WHERE state = 'committed' AND backend = 'vault' AND locator_path = $1`, path).Scan(&committed); err != nil {
		t.Fatal(err)
	}
	if committed != 1 {
		t.Fatalf("committed ledger rows = %d, want 1", committed)
	}
	if n := countRefs(t, pool, "backend = 'pgvault' AND class = 'static_secret'"); n != 0 {
		t.Fatalf("a pgvault static reference was staged too: %d", n)
	}
	// A rerun neither writes nor stages again.
	code, items, out = runMigrateForTest(t, dsn, deps, args...)
	if code != 0 || byToolkit(items)[objectids.ToolkitIDFromTestNumber(1)].Action != "exists" || vault.writes != 1 {
		t.Fatalf("rerun exit %d, jira %+v, writes %d: %s", code, byToolkit(items)[objectids.ToolkitIDFromTestNumber(1)], vault.writes, out)
	}
	// The copy's audit decision and ledger row name the staged reference,
	// never an id that no reference holds.
	requireCopyNamesReference(t, pool, path, jira.CredentialReferenceID)

	// A crash between the staging and the Vault write leaves the reference
	// at generation 0. The rerun completes the copy under THAT id: the path
	// already holds the same value, so it is reused, never overwritten.
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `UPDATE elitea_identity.credential_references SET generation = 0 WHERE backend = 'vault'`); err != nil {
		t.Fatal(err)
	}
	code, items, out = runMigrateForTest(t, dsn, deps, args...)
	if got := byToolkit(items)[objectids.ToolkitIDFromTestNumber(1)]; code != 0 || got.Action != "staged" || got.Generation != 1 ||
		got.CredentialReferenceID != jira.CredentialReferenceID || vault.writes != 1 {
		t.Fatalf("resume exit %d, jira %+v, writes %d: %s", code, got, vault.writes, out)
	}
	requireCopyNamesReference(t, pool, path, jira.CredentialReferenceID)

	// The path moved on (someone wrote version 2 holding the same bytes):
	// the CURRENT version is read and pinned, not version 1.
	vault.values[path] = []string{"older", "jira-token"}
	if _, err := pool.Exec(ctx, `DELETE FROM elitea_identity.credential_references WHERE backend = 'vault'`); err != nil {
		t.Fatal(err)
	}
	code, items, out = runMigrateForTest(t, dsn, deps, args...)
	if got := byToolkit(items)[objectids.ToolkitIDFromTestNumber(1)]; code != 0 || got.Action != "staged" || got.Generation != 2 || vault.writes != 1 {
		t.Fatalf("current-version recovery exit %d, jira %+v, writes %d: %s", code, got, vault.writes, out)
	}
	requireCopyNamesReference(t, pool, path, byToolkit(items)[objectids.ToolkitIDFromTestNumber(1)].CredentialReferenceID)

	// A different CURRENT value stops the run and overwrites nothing, even
	// when an older version holds the same bytes.
	vault.values[path] = []string{"jira-token", "someone-else"}
	if _, err := pool.Exec(ctx, `DELETE FROM elitea_identity.credential_references WHERE backend = 'vault'`); err != nil {
		t.Fatal(err)
	}
	if code, _, out = runMigrateForTest(t, dsn, deps, args...); code != 1 || len(vault.values[path]) != 2 || vault.values[path][1] != "someone-else" {
		t.Fatalf("a foreign value: exit %d, vault %v", code, vault.values[path])
	}
	// The stop message points at the rotation route (#1505).
	if !strings.Contains(out, ":rotate") || !strings.Contains(out, "/api/v2/admin/credential_references/") {
		t.Fatalf("the stop message does not name the rotation route: %s", out)
	}
	if n := countRefs(t, pool, "backend = 'vault' AND generation > 0"); n != 0 {
		t.Fatalf("a refused copy left a pinned reference: %d", n)
	}
}

// requireCopyNamesReference checks that want is a reference that exists
// and that a ledger row of path and a copy_to_vault audit decision name it.
func requireCopyNamesReference(t *testing.T, pool *pgxpool.Pool, path, want string) {
	t.Helper()
	ctx := context.Background()
	if n := countRefs(t, pool, "id = '"+want+"'::uuid"); n != 1 {
		t.Fatalf("the copy names %s, which no reference holds", want)
	}
	var ledger int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM elitea_identity.secret_write_ledger
WHERE backend = 'vault' AND locator_path = $1 AND credential_ref_id = $2`, path, want).Scan(&ledger); err != nil {
		t.Fatal(err)
	}
	if ledger == 0 {
		t.Fatalf("no ledger row of %s names the reference %s", path, want)
	}
	var audits int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM elitea_runtime.security_audit_outbox
WHERE event::text LIKE '%credential_reference.copy_to_vault%' AND event::text LIKE '%' || $1 || '%'`, want).Scan(&audits); err != nil {
		t.Fatal(err)
	}
	if audits == 0 {
		t.Fatalf("no copy_to_vault audit decision names the reference %s", want)
	}
}

// After a retire, a rerun stages a NEW reference for the source and
// reports it as staged (the runbook's rotation procedure).
func TestMigrateReferencesRerunAfterRetireStagesAReplacement(t *testing.T) {
	pool, dsn := newMigrateTestDatabase(t)
	seedMigrateWorld(t, pool)
	args := []string{"--apply", "--operator", "00000000-0000-0000-0000-000000000100", "--project", migrateProject.String(), "--json"}
	code, items, out := runMigrateForTest(t, dsn, migrateDeps{}, args...)
	if code != 0 {
		t.Fatalf("apply exit %d: %s", code, out)
	}
	first := byToolkit(items)[objectids.ToolkitIDFromTestNumber(1)]
	if _, err := pool.Exec(context.Background(),
		`UPDATE elitea_identity.credential_references SET state = 'retired' WHERE id = $1::uuid`, first.CredentialReferenceID); err != nil {
		t.Fatal(err)
	}
	code, items, out = runMigrateForTest(t, dsn, migrateDeps{}, args...)
	if code != 0 {
		t.Fatalf("rerun exit %d: %s", code, out)
	}
	got := byToolkit(items)
	if got[objectids.ToolkitIDFromTestNumber(1)].Action != "staged" || got[objectids.ToolkitIDFromTestNumber(1)].CredentialReferenceID == "" || got[objectids.ToolkitIDFromTestNumber(1)].CredentialReferenceID == first.CredentialReferenceID ||
		got[objectids.ToolkitIDFromTestNumber(1)].State != "staged" {
		t.Fatalf("toolkit 1 after a retire = %+v, want a NEW staged reference (was %s)", got[objectids.ToolkitIDFromTestNumber(1)], first.CredentialReferenceID)
	}
	if got[objectids.ToolkitIDFromTestNumber(2)].Action != "exists" || got[objectids.ToolkitIDFromTestNumber(2)].CredentialReferenceID != got[objectids.ToolkitIDFromTestNumber(1)].CredentialReferenceID {
		t.Fatalf("toolkit 2 shares the replacement: %+v", got[objectids.ToolkitIDFromTestNumber(2)])
	}
	if got[objectids.ToolkitIDFromTestNumber(3)].Action != "exists" || got[objectids.ToolkitIDFromTestNumber(6)].Action != "exists" {
		t.Fatalf("untouched sources stay: %+v / %+v", got[objectids.ToolkitIDFromTestNumber(3)], got[objectids.ToolkitIDFromTestNumber(6)])
	}
	if n := countRefs(t, pool, "migrated_from LIKE 'configuration:11111111-%'"); n != 2 {
		t.Fatalf("references of the source = %d, want the retired one and its replacement", n)
	}
}

// --operator is the GUID of an auth_core user and is recorded as it is; an
// unknown user is a usage error and writes nothing.
func TestMigrateReferencesOperatorIsACanonicalKnownUser(t *testing.T) {
	pool, dsn := newMigrateTestDatabase(t)
	seedMigrateWorld(t, pool)
	before := snapshotTables(t, pool)
	code, _, out := runMigrateForTest(t, dsn, migrateDeps{}, "--apply", "--operator", "00000000-0000-0000-0000-000000000999", "--project", migrateProject.String(), "--json")
	if code != 2 || !strings.Contains(out, "not an auth_core user") {
		t.Fatalf("unknown operator exit %d: %s", code, out)
	}
	if after := snapshotTables(t, pool); fmt.Sprint(after) != fmt.Sprint(before) {
		t.Fatal("an unknown operator wrote")
	}
	code, items, out := runMigrateForTest(t, dsn, migrateDeps{}, "--apply", "--operator", "00000000-0000-0000-0000-000000000007", "--project", migrateProject.String(), "--json")
	if code != 0 {
		t.Fatalf("apply exit %d: %s", code, out)
	}
	if n := countRefs(t, pool, "staged_by = '00000000-0000-0000-0000-000000000007' AND last_transition_by = '00000000-0000-0000-0000-000000000007'"); n != 3 {
		t.Fatalf("references staged by user 7 = %d, want 3", n)
	}
	var stagedBy string
	if err := pool.QueryRow(context.Background(), `SELECT staged_by::text FROM elitea_identity.credential_references WHERE id = $1::uuid`,
		byToolkit(items)[objectids.ToolkitIDFromTestNumber(1)].CredentialReferenceID).Scan(&stagedBy); err != nil {
		t.Fatal(err)
	}
	if stagedBy != "00000000-0000-0000-0000-000000000007" {
		t.Fatalf("staged_by = %q, want user 7", stagedBy)
	}
	// The database refuses user 7 as the activator.
	if _, err := pool.Exec(context.Background(), `UPDATE elitea_identity.credential_references SET activated_by = '00000000-0000-0000-0000-000000000007'
WHERE id = $1::uuid`, byToolkit(items)[objectids.ToolkitIDFromTestNumber(1)].CredentialReferenceID); err == nil || !strings.Contains(err.Error(), "credential_references_activator_not_stager") {
		t.Fatalf("activated_by user 7 over staged_by user 7: %v", err)
	}
}

// A toolkit whose stored settings do not decode is reported, never
// silently dropped, in a dry run and in an apply.
func TestMigrateReferencesReportsUnreadableSettings(t *testing.T) {
	pool, dsn := newMigrateTestDatabase(t)
	seedMigrateWorld(t, pool)
	dbtest.On(pool).SeedToolkit(t, migrateProject, dbtest.ToolkitSeed{
		ID: objectids.ToolkitIDFromTestNumber(10), Type: "jira", Name: "broken",
		Settings: json.RawMessage(`["not", "an", "object"]`),
	})
	for _, args := range [][]string{
		{"--project", migrateProject.String(), "--json"},
		{"--apply", "--operator", "00000000-0000-0000-0000-000000000100", "--project", migrateProject.String(), "--json"},
	} {
		code, items, out := runMigrateForTest(t, dsn, migrateDeps{}, args...)
		if code != 0 {
			t.Fatalf("%v exit %d: %s", args, code, out)
		}
		got, ok := byToolkit(items)[objectids.ToolkitIDFromTestNumber(10)]
		if !ok || got.Action != "skipped" || got.Reason != "settings_unreadable" || got.ToolkitType != "jira" {
			t.Fatalf("%v: toolkit 10 = %+v (reported %v), want skipped settings_unreadable", args, got, ok)
		}
	}
}

const (
	migrateTestAPIKeyName  = "fedcba9876543210fedcba9876543210"
	migrateTestCloudConfig = "55555555-5555-4555-8555-555555555555"
	migrateTestKeyMap      = `{"token":"atlassian-api-token","username":"bot@acme.example"}`
)

// seedBasicAuth adds a Jira Cloud basic-auth configuration (no token, a
// sealed api_key and an email) and toolkit 11 that names it.
func seedBasicAuth(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	database := dbtest.On(pool)
	uuid, err := objectids.ParseObjectID(migrateTestCloudConfig)
	if err != nil {
		t.Fatal(err)
	}
	database.SeedConfiguration(t, migrateProject, dbtest.ConfigurationSeed{
		UUID: uuid, Title: "jira-cloud", Type: "jira",
		Data: json.RawMessage(`{"base_url": "https://cloud.atlassian.net", "username": "bot@acme.example", "api_key": "{{secret.` + migrateTestAPIKeyName + `}}"}`),
	})
	database.SeedToolkit(t, migrateProject, dbtest.ToolkitSeed{
		ID: objectids.ToolkitIDFromTestNumber(11), Type: "jira", Name: "cloud",
		Settings: json.RawMessage(`{"jira_configuration": {"elitea_title": "jira-cloud", "private": false}}`),
	})
}

// #1481: a Jira Cloud basic-auth configuration is staged as ONE secret
// holding the key map {"token","username"}, in pgvault at a new name (or at
// the --copy-to vault path, same bytes), through the ledger. A token
// configuration still references its existing token-only secret.
func TestMigrateReferencesStagesBasicAuthAsOneKeyMap(t *testing.T) {
	pool, dsn := newMigrateTestDatabase(t)
	seedMigrateWorld(t, pool)
	seedBasicAuth(t, pool)
	keyMapName := "governed_" + strings.ReplaceAll(migrateTestCloudConfig, "-", "")

	// The dry run proposes the key map and writes nothing.
	code, items, out := runMigrateForTest(t, dsn, migrateDeps{}, "--project", migrateProject.String(), "--json")
	if code != 0 {
		t.Fatalf("dry run exit %d: %s", code, out)
	}
	if got := byToolkit(items)[objectids.ToolkitIDFromTestNumber(11)]; got.Action != "propose" || got.Backend != "pgvault" || got.Locator != keyMapName ||
		got.Material != "token+username" || got.SecretLocation != "pgvault:"+keyMapName+"@<new>" {
		t.Fatalf("dry-run cloud = %+v", got)
	}
	if got := byToolkit(items)[objectids.ToolkitIDFromTestNumber(1)]; got.Locator != migrateTestSecretName || got.Material != "token" || got.Generation != 1 {
		t.Fatalf("dry-run token jira = %+v", got)
	}

	source := &fakeSecretStore{backend: secretstore.BackendPGVault, values: map[string][]string{
		migrateTestSecretName: {"jira-token"}, migrateTestAPIKeyName: {"atlassian-api-token"},
	}}
	opened := 0
	deps := migrateDeps{secrets: func(_ func(string) (string, bool), _ *pgxpool.Pool, needVault bool) (migrateSecrets, error) {
		opened++
		if needVault {
			t.Fatal("a pgvault key map opened Vault")
		}
		return migrateSecrets{source: source}, nil
	}}
	args := []string{"--apply", "--operator", "00000000-0000-0000-0000-000000000100", "--project", migrateProject.String(), "--policy-revision", "2026-10-r1", "--json"}
	code, items, out = runMigrateForTest(t, dsn, deps, args...)
	if code != 0 {
		t.Fatalf("apply exit %d: %s", code, out)
	}
	cloud := byToolkit(items)[objectids.ToolkitIDFromTestNumber(11)]
	if cloud.Action != "staged" || cloud.Backend != "pgvault" || cloud.Locator != keyMapName || cloud.Generation != 1 ||
		cloud.State != "staged" {
		t.Fatalf("cloud = %+v", cloud)
	}
	if got := source.values[keyMapName]; len(got) != 1 || got[0] != migrateTestKeyMap {
		t.Fatalf("the key map holds %q", got)
	}
	if got := source.values[migrateTestAPIKeyName]; len(got) != 1 || got[0] != "atlassian-api-token" {
		t.Fatal("the configuration's own secret changed")
	}
	if jira := byToolkit(items)[objectids.ToolkitIDFromTestNumber(1)]; jira.Locator != migrateTestSecretName || jira.Generation != 1 || source.writes != 1 || opened != 1 {
		t.Fatalf("token jira = %+v, writes %d, opened %d", jira, source.writes, opened)
	}
	var committed int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM elitea_identity.secret_write_ledger
WHERE state = 'committed' AND backend = 'pgvault' AND locator_path = $1 AND credential_ref_id = $2`,
		keyMapName, cloud.CredentialReferenceID).Scan(&committed); err != nil {
		t.Fatal(err)
	}
	if committed != 1 {
		t.Fatalf("committed ledger rows = %d, want 1", committed)
	}
	var audits int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM elitea_runtime.security_audit_outbox
WHERE event::text LIKE '%credential_reference.copy_to_pgvault%' AND event::text LIKE '%' || $1 || '%'`,
		cloud.CredentialReferenceID).Scan(&audits); err != nil {
		t.Fatal(err)
	}
	if audits == 0 {
		t.Fatal("no copy_to_pgvault audit decision names the key map's reference")
	}
	// A rerun writes nothing and finds the reference.
	code, items, out = runMigrateForTest(t, dsn, deps, args...)
	if code != 0 || byToolkit(items)[objectids.ToolkitIDFromTestNumber(11)].Action != "exists" || source.writes != 1 {
		t.Fatalf("rerun exit %d, cloud %+v, writes %d: %s", code, byToolkit(items)[objectids.ToolkitIDFromTestNumber(11)], source.writes, out)
	}

	// --copy-to vault writes the same key map to the Vault path.
	vault := &fakeSecretStore{backend: secretstore.BackendVault, values: map[string][]string{}}
	vaultDeps := migrateDeps{secrets: func(func(string) (string, bool), *pgxpool.Pool, bool) (migrateSecrets, error) {
		return migrateSecrets{source: source, vault: vault, mount: "kv"}, nil
	}}
	code, items, out = runMigrateForTest(t, dsn, vaultDeps, "--apply", "--operator", "00000000-0000-0000-0000-000000000100", "--project", migrateProject.String(),
		"--copy-to", "vault", "--policy-revision", "2026-10-r1", "--json")
	if code != 0 {
		t.Fatalf("copy exit %d: %s", code, out)
	}
	path := "elitea/projects/" + migrateProject.String() + "/credentials/" + migrateTestCloudConfig
	if got := byToolkit(items)[objectids.ToolkitIDFromTestNumber(11)]; got.Backend != "vault" || got.Locator != path || got.Generation != 1 {
		t.Fatalf("vault cloud = %+v", got)
	}
	if got := vault.values[path]; len(got) != 1 || got[0] != migrateTestKeyMap {
		t.Fatalf("Vault holds %q", got)
	}
}
