package toolkits

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/tenantschema"
)

// p_<id>.elitea_tools.owner_id is INTEGER NOT NULL with no default
// (internal/infra/db/migrations/001_initial.sql). CreateToolkit's INSERT named
// six columns and owner_id was not one of them, so every
// POST /api/v2/elitea_core/tools/prompt_lib/{projectId} died with
//
//	null value in column "owner_id" of relation "elitea_tools"
//	violates not-null constraint (SQLSTATE 23502)
//
// — no toolkit and no MCP could be created through the API at all (#129 D1).
//
// The value is the OWNING PROJECT id, not the creating user; the reasoning and
// its evidence are recorded on createToolkitInsertSQL. This test pins the
// distinction rather than just "not null": the author is deliberately a
// different number from the project, so an INSERT that copies author_id into
// owner_id fails here even though it satisfies the constraint.
func TestCreateToolkitStoresTheProjectAsOwnerAndThePrincipalAsAuthor(t *testing.T) {
	pool := newToolkitsIntegrationPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	repo := &pgRepo{pool: pool}
	created, err := repo.CreateToolkit(ctx, testProject, map[string]any{
		"name":        "owner-id-fixture",
		"type":        "github",
		"description": "created by the D1 regression test",
		"_author_id":  "00000000-0000-0000-0000-000000000007",
	})
	if err != nil {
		t.Fatalf("CreateToolkit: %v", err)
	}
	id, _ := created["id"].(string)
	if id == "" {
		t.Fatalf("CreateToolkit returned no id: %#v", created)
	}

	var ownerID objectids.ProjectID
	var authorID objectids.UserID
	if err := pool.QueryRow(ctx,
		`SELECT owner_id, author_id FROM p_00000000000000000000000000000001.elitea_tools WHERE id = $1::uuid`, id,
	).Scan(&ownerID, &authorID); err != nil {
		t.Fatalf("read back the created row: %v", err)
	}
	if ownerID != dbtest.DefaultProject {
		t.Errorf("owner_id = %s, want %s — the project whose schema the row lives in", ownerID, dbtest.DefaultProject)
	}
	if authorID != objectids.UserIDFromTestNumber(7) {
		t.Errorf("author_id = %s, want 7 — the authenticated principal", authorID)
	}

	// What each route sends is the GUID as a text: a uuid that is read into an
	// untyped value is sent as a list of 16 numbers.
	read, err := repo.GetToolkit(ctx, testProject, id)
	if err != nil {
		t.Fatalf("GetToolkit: %v", err)
	}
	updated, err := repo.UpdateToolkit(ctx, testProject, id, map[string]any{"description": "changed"})
	if err != nil {
		t.Fatalf("UpdateToolkit: %v", err)
	}
	for name, body := range map[string]map[string]any{"create": created, "read": read, "update": updated} {
		sent, err := json.Marshal(body["author_id"])
		if err != nil {
			t.Fatal(err)
		}
		if string(sent) != `"00000000-0000-0000-0000-000000000007"` {
			t.Errorf("%s sends author_id %s, want the GUID of the author", name, sent)
		}
	}
}

// A tenant schema name is p_<project GUID without dashes>, so a project id that
// is not a lower-case GUID (a number, an upper-case GUID, the nil GUID) cannot
// address a schema either. Rejecting it here turns what would
// otherwise be a raw PostgreSQL error into a statement about the input.
func TestTenantOwnerIDRejectsNonProjectIdentifiers(t *testing.T) {
	t.Parallel()

	for _, projectID := range []string{"", "prompt_lib", "0", "-3", "42", "1; DROP SCHEMA p_1", "00000000-0000-0000-0000-000000000000", "0000000A-0000-4000-8000-000000000001"} {
		if _, err := tenantOwnerID(projectID); err == nil {
			t.Errorf("tenantOwnerID(%q) succeeded, want an error", projectID)
		}
	}
	want := objectids.ProjectIDFromTestNumber(42)
	ownerID, err := tenantOwnerID(want.String())
	if err != nil {
		t.Fatalf("tenantOwnerID(%q): %v", want, err)
	}
	if ownerID != want {
		t.Errorf("tenantOwnerID(%q) = %s, want %s", want, ownerID, want)
	}
}

// The integration test above only runs where a PostgreSQL service is
// provisioned. This one runs everywhere and catches the same regression at the
// statement level: owner_id must be in the column list, and it must be bound to
// a placeholder rather than defaulted or hardcoded.
func TestCreateToolkitInsertSQLBindsOwnerID(t *testing.T) {
	t.Parallel()

	// createToolkitInsertSQL takes an ALREADY-QUOTED identifier, so the test
	// builds it the way the repository does rather than restating the quoting.
	schema, err := tenantschema.Quote(testProject)
	if err != nil {
		t.Fatalf("Quote(%s) failed: %v", testProject, err)
	}
	statement := createToolkitInsertSQL(schema)

	columns := regexp.MustCompile(`INSERT INTO "p_00000000000000000000000000000001"\.elitea_tools \(([^)]*)\)`).FindStringSubmatch(statement)
	if columns == nil {
		t.Fatalf("createToolkitInsertSQL produced an unrecognisable INSERT:\n%s", statement)
	}
	named := strings.Split(strings.ReplaceAll(columns[1], " ", ""), ",")
	if !contains(named, "owner_id") {
		t.Errorf("owner_id is not among the inserted columns %v — every create will fail the NOT NULL constraint", named)
	}
	if !contains(named, "author_id") {
		t.Errorf("author_id is not among the inserted columns %v", named)
	}

	// One placeholder per caller-supplied column, so owner_id is supplied by
	// the caller. created_at is the last column and the server stamps it: the
	// naive column holds the UTC wall clock, which DEFAULT now() would write in
	// the session time zone instead.
	const serverStamp = "now() AT TIME ZONE 'UTC'"
	if named[len(named)-1] != "created_at" {
		t.Fatalf("created_at is not the last inserted column: %v", named)
	}
	placeholders := regexp.MustCompile(`VALUES \(((?:\$\d+, )*\$\d+), ` + regexp.QuoteMeta(serverStamp) + `\)`).FindStringSubmatch(statement)
	if placeholders == nil {
		t.Fatalf("createToolkitInsertSQL has no VALUES list ending in %s:\n%s", serverStamp, statement)
	}
	bound := strings.Split(strings.ReplaceAll(placeholders[1], " ", ""), ",")
	if len(bound) != len(named)-1 {
		t.Errorf("%d caller columns but %d bound values: %v vs %v", len(named)-1, len(bound), named, bound)
	}
	for position := range bound {
		if want := fmt.Sprintf("$%d", position+1); bound[position] != want {
			t.Errorf("value %d is %q, want %q", position+1, bound[position], want)
		}
	}
}

func contains(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

// newToolkitsIntegrationPool is a private database cloned from the converted
// (GUID) catalog: project dbtest.DefaultProject, schema p_0000...0001.
func newToolkitsIntegrationPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	return dbtest.New(t).Pool
}
