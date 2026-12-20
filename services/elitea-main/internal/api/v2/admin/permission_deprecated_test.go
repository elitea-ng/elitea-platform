package admin_test

// The legacy names get no new grant (ADR-0059 decision 2, story R0.14a).
//
// runtime.plugins and configuration.governance ended with the sunset removal. The
// Roles matrix refuses to add either to a role that does not hold it
// (400 permission_deprecated), for a global administrator too, and leaves
// every existing grant alone: a save that keeps one answers 200.
//
// Callers are resolved by the real legacyrbac resolver
// (newEscalationEnvironment), so it runs on PostgreSQL.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
)

// saveRetiredCell saves the matrix with one cell of a retired name set. The
// matrix offers no row for a retired name no role holds (the catalogue does not
// declare it), so the row is added the way a stale client would still send it.
func saveRetiredCell(t *testing.T, router chi.Router, path, permission, role string, value bool) *httptest.ResponseRecorder {
	t.Helper()
	matrix := matrixAt(t, router, path)
	rows := make([]permissionRow, 0, len(matrix.Rows)+1)
	found := false
	for _, row := range matrix.Rows {
		copied := permissionRow{}
		for key, cell := range row {
			copied[key] = cell
		}
		if copied["name"] == permission {
			copied[role] = value
			found = true
		}
		rows = append(rows, copied)
	}
	if !found {
		added := permissionRow{"name": permission}
		for _, column := range matrix.roles(t) {
			added[column] = false
		}
		added[role] = value
		rows = append(rows, added)
	}
	return adminDo(t, router, http.MethodPut, path, rows)
}

// expectDeprecated asserts the 400 and the names it carries.
func expectDeprecated(t *testing.T, recorder *httptest.ResponseRecorder, permission, role string) {
	t.Helper()
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 %s (body %s)", recorder.Code,
			adminaccess.CodePermissionDeprecated, recorder.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode %q: %v", recorder.Body.String(), err)
	}
	permissions, _ := body["permissions"].([]any)
	if body["code"] != adminaccess.CodePermissionDeprecated || body["role"] != role ||
		len(permissions) != 1 || permissions[0] != permission {
		t.Fatalf("body = %s, want code %s on %s for %s", recorder.Body.String(),
			adminaccess.CodePermissionDeprecated, role, permission)
	}
	if message, _ := body["error"].(string); message == "" {
		t.Fatalf("the refusal carries no message: %s", recorder.Body.String())
	}
}

func TestAddingALegacyNameToACustomRoleIsRefused(t *testing.T) {
	env := newEscalationEnvironment(t)
	for _, legacy := range []string{"runtime.plugins", "configuration.governance"} {
		t.Run(legacy, func(t *testing.T) {
			// No role holds the retired name, so the catalogue does not
			// declare it and the save is refused as an unknown permission,
			// for a global administrator and a narrow editor alike.
			for _, caller := range []string{escalationSuper, escalationMatrix} {
				recorder := saveRetiredCell(t, env.as(caller), centralMatrix, legacy, "empty_role", true)
				if recorder.Code != http.StatusBadRequest || !strings.Contains(recorder.Body.String(), legacy) {
					t.Fatalf("%s: status = %d, want 400 naming %s (body %s)", caller, recorder.Code, legacy, recorder.Body.String())
				}
			}
			if contains(grantsSQL(t, env.pool, "administration", "empty_role"), legacy) {
				t.Fatalf("empty_role holds %s after the refusal", legacy)
			}

			// A restored backup brought the grant back on another role: the
			// name is declared again, and adding it to a second role is the
			// 400 permission_deprecated that names the replacement path.
			if _, err := env.pool.Exec(context.Background(), `INSERT INTO public.auth_core__role_permission (role_id, permission)
				SELECT id, $1 FROM public.auth_core__role
				WHERE mode = 'administration' AND name = 'editor'`, legacy); err != nil {
				t.Fatalf("restore the retired grant: %v", err)
			}
			t.Cleanup(func() {
				_, _ = env.pool.Exec(context.Background(),
					`DELETE FROM public.auth_core__role_permission WHERE permission = $1`, legacy)
			})
			// A global administrator, who passes every other rule.
			expectDeprecated(t, saveRetiredCell(t, env.as(escalationSuper), centralMatrix, legacy, "empty_role", true),
				legacy, "empty_role")
			// A narrow matrix editor gets the 400 too, not the 403 of the
			// subset rule: the refusal is decided first.
			expectDeprecated(t, saveRetiredCell(t, env.as(escalationMatrix), centralMatrix, legacy, "empty_role", true),
				legacy, "empty_role")
			if contains(grantsSQL(t, env.pool, "administration", "empty_role"), legacy) {
				t.Fatalf("empty_role holds %s after the refusal", legacy)
			}
		})
	}
}

func TestSavingARoleThatAlreadyHoldsALegacyNameAnswers200(t *testing.T) {
	env := newEscalationEnvironment(t)
	if _, err := env.pool.Exec(context.Background(), `INSERT INTO public.auth_core__role_permission (role_id, permission)
		SELECT id, 'runtime.plugins' FROM public.auth_core__role
		WHERE mode = 'administration' AND name = 'empty_role'`); err != nil {
		t.Fatalf("grant the existing legacy name: %v", err)
	}
	router := env.as(escalationSuper)

	// Unchanged: the whole matrix as the page shows it.
	matrix := matrixAt(t, router, centralMatrix)
	if !matrix.granted(t, "runtime.plugins", "empty_role") {
		t.Fatal("premise: the matrix does not show the existing grant")
	}
	expectStatus(t, adminDo(t, router, http.MethodPut, centralMatrix, matrix.Rows), http.StatusOK)

	// Another cell of the same role changes; the legacy grant is kept.
	expectStatus(t, saveCell(t, router, centralMatrix, adminaccess.LLMUsageView, "empty_role", true), http.StatusOK)
	held := grantsSQL(t, env.pool, "administration", "empty_role")
	if !contains(held, "runtime.plugins") || !contains(held, adminaccess.LLMUsageView) {
		t.Fatalf("empty_role holds %v, want runtime.plugins kept and llm.usage.view added", held)
	}

	// Taking the existing grant away is allowed; giving it back is not.
	expectStatus(t, saveRetiredCell(t, router, centralMatrix, "runtime.plugins", "empty_role", false), http.StatusOK)
	// No role holds it now, so giving it back is refused as an unknown name.
	if recorder := saveRetiredCell(t, router, centralMatrix, "runtime.plugins", "empty_role", true); recorder.Code != http.StatusBadRequest {
		t.Fatalf("giving the retired name back = %d %s, want 400", recorder.Code, recorder.Body.String())
	}
}
