package admin_test

// The central listing of tokens with administration access (ADR-0059 R1.3a,
// issue 2507): GET /admin/access/tokens, behind access.roles.view like the
// other Access reads, with no secret in the answer.

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

type listedAccessToken struct {
	ID            int64    `json:"id"`
	Name          *string  `json:"name"`
	AdminAccess   string   `json:"admin_access"`
	AdminScopes   []string `json:"admin_scopes"`
	InheritEndsOn *string  `json:"inherit_ends_on"`
	OwnerID       int      `json:"owner_id"`
	OwnerEmail    string   `json:"owner_email"`
	LastUsedAt    *string  `json:"last_used_at"`
}

// applyCredentialLastUse creates the credential inventory's last-use table
// as shared 0208 declares it, without the rest of that migration (its
// permission grants would change the role fixture).
func applyCredentialLastUse(t *testing.T, env escalationEnvironment) {
	t.Helper()
	file, err := migrations.Files.ReadFile("shared/0208_credential_inventory.sql")
	if err != nil {
		t.Fatal(err)
	}
	source := string(file)
	start := strings.Index(source, "CREATE TABLE IF NOT EXISTS elitea_identity.credential_last_use")
	if start < 0 {
		t.Fatal("shared 0208 no longer declares elitea_identity.credential_last_use")
	}
	end := strings.Index(source[start:], ");")
	if end < 0 {
		t.Fatal("shared 0208's credential_last_use statement has no end")
	}
	for _, statement := range []string{"CREATE SCHEMA IF NOT EXISTS elitea_identity", source[start : start+end+2]} {
		if _, err := env.pool.Exec(t.Context(), statement); err != nil {
			t.Fatalf("apply %q: %v", statement, err)
		}
	}
	// The end date of an inherit token reads the notice delivery (R3.15b):
	// the token lifecycle table and its delivery column.
	for _, name := range []string{"shared/0125_token_lifecycle.sql", "shared/0278_token_lifecycle_inherit_notice.sql"} {
		file, err := migrations.Files.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := env.pool.Exec(t.Context(), string(file)); err != nil {
			t.Fatalf("apply %s: %v", name, err)
		}
	}
}

// Acceptance: a holder of only access.roles.view reads the listing; a caller
// without it gets 403; the answer carries no secret, and lists only the
// tokens whose access is not none.
func TestTheTokenListingIsForTheAccessReaderAndCarriesNoSecret(t *testing.T) {
	// The auth_core baseline projection carries admin_access and admin_scopes
	// (shared 0265).
	env := newAccessEnvironment(t)
	applyCredentialLastUse(t, env)
	owner := env.ids[escalationSuper]
	for _, statement := range []string{
		`INSERT INTO public.auth_core__token (uuid, user_id, name, admin_access, admin_scopes) VALUES
			('11111111-1111-4111-8111-111111111111', $1, 'ci-scoped', 'scoped', ARRAY['admin.auth.users']),
			('22222222-2222-4222-8222-222222222222', $1, 'ci-inherit', 'inherit', '{}'),
			('33333333-3333-4333-8333-333333333333', $1, 'ci-none', 'none', '{}')`,
		// A native device session anchor (uuid NULL) is never listed.
		`INSERT INTO public.auth_core__token (uuid, user_id, name, admin_access) VALUES (NULL, $1, 'device', 'inherit')`,
		// The scoped token was seen authenticating; the inherit one never was.
		`INSERT INTO elitea_identity.credential_last_use (kind, credential_id, last_used_at)
			SELECT 'pat', id::text, '2026-11-30T10:00:00Z' FROM public.auth_core__token
			WHERE name = 'ci-scoped' AND user_id = $1`,
	} {
		if _, err := env.pool.Exec(t.Context(), statement, owner); err != nil {
			t.Fatalf("seed %q: %v", statement, err)
		}
	}

	recorder := adminDo(t, env.gatedAccessRouter(accessReader), http.MethodGet, accessTokens, nil)
	expectStatus(t, recorder, http.StatusOK)
	raw := recorder.Body.String()
	for _, forbidden := range []string{`"token"`, `"uuid"`, "digest", "11111111-1111", "22222222-2222"} {
		if strings.Contains(raw, forbidden) {
			t.Fatalf("the listing carries %s: %s", forbidden, raw)
		}
	}
	total, rows := decodeRows[listedAccessToken](t, recorder.Body.Bytes())
	if total != 2 || len(rows) != 2 {
		t.Fatalf("listing = %d %s, want the scoped and the inherit token", total, raw)
	}
	byName := map[string]listedAccessToken{}
	for _, row := range rows {
		if row.Name == nil {
			t.Fatalf("row without a name: %+v", row)
		}
		byName[*row.Name] = row
	}
	scoped, inherit := byName["ci-scoped"], byName["ci-inherit"]
	if scoped.AdminAccess != "scoped" || strings.Join(scoped.AdminScopes, ",") != adminaccess.AdminAuthUsers ||
		scoped.OwnerID != owner || scoped.OwnerEmail != escalationSuper || scoped.InheritEndsOn != nil ||
		scoped.LastUsedAt == nil || *scoped.LastUsedAt != "2026-11-30T10:00:00Z" {
		t.Fatalf("scoped row = %+v", scoped)
	}
	// The sunset date is set (#2579) and no notice was delivered, so an
	// inherit token ends on the sunset date.
	if inherit.AdminAccess != "inherit" || len(inherit.AdminScopes) != 0 || inherit.InheritEndsOn == nil ||
		*inherit.InheritEndsOn != adminaccess.InheritEndsOn() || inherit.LastUsedAt != nil {
		t.Fatalf("inherit row = %+v", inherit)
	}
	var shape []map[string]json.RawMessage
	var page struct {
		Rows *[]map[string]json.RawMessage `json:"rows"`
	}
	page.Rows = &shape
	if err := json.Unmarshal(recorder.Body.Bytes(), &page); err != nil {
		t.Fatal(err)
	}
	for _, row := range shape {
		for key := range row {
			switch key {
			case "id", "name", "expires", "admin_access", "admin_scopes", "inherit_ends_on",
				"owner_id", "owner_name", "owner_email", "owner_suspended", "last_used_at":
			default:
				t.Fatalf("the listing has the unexpected field %q", key)
			}
		}
	}

	// Paged like the role history: total counts every row.
	paged := adminDo(t, env.gatedAccessRouter(accessReader), http.MethodGet, accessTokens+"?limit=1&offset=1", nil)
	expectStatus(t, paged, http.StatusOK)
	if total, rows := decodeRows[listedAccessToken](t, paged.Body.Bytes()); total != 2 || len(rows) != 1 ||
		rows[0].ID != inherit.ID && rows[0].ID != scoped.ID {
		t.Fatalf("page = %d %+v, want total 2 and one row", total, rows)
	}
	for _, bad := range []string{"?limit=0", "?limit=201", "?offset=-1", "?limit=x"} {
		expectStatus(t, adminDo(t, env.gatedAccessRouter(accessReader), http.MethodGet, accessTokens+bad, nil),
			http.StatusBadRequest)
	}

	expectStatus(t, adminDo(t, env.gatedAccessRouter(accessNobody), http.MethodGet, accessTokens, nil),
		http.StatusForbidden)
}
