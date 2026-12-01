package admin

// A role that a SCIM group binding gives is managed by the identity provider
// (ADR-0059 R4.4a, issue 2550): set_admin_role and DELETE
// /admin/modes/administration refuse to remove it with 409
// role_managed_by_group, and the answer names the binding. Against a database
// built from the bootstrap schema and the shipped shared corpus.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/legacyrbac"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/scimdirectory"
)

func TestAManagedAssignmentIsNotRemovedThroughTheAssignmentRoutes(t *testing.T) {
	pool := newRebindCorpusPool(t)
	ctx := context.Background()
	var root, member int
	require.NoError(t, pool.QueryRow(ctx, `INSERT INTO public.auth_core__user (email, name)
		VALUES ('r44-root@corp.example', 'Root') RETURNING id`).Scan(&root))
	require.NoError(t, pool.QueryRow(ctx, `INSERT INTO public.auth_core__user (email, name)
		VALUES ('r44-member@corp.example', 'Member') RETURNING id`).Scan(&member))
	for _, pair := range []struct {
		user int
		role string
	}{{root, "super_admin"}, {member, "project_administrator"}} {
		_, err := pool.Exec(ctx, `INSERT INTO public.auth_core__user_role (user_id, role_id)
			SELECT $1, id FROM public.auth_core__role WHERE mode = 'administration' AND name = $2`,
			pair.user, pair.role)
		require.NoError(t, err)
	}

	store := scimdirectory.NewStore(pool)
	binding, err := store.CreateBindingChecked(ctx, scimdirectory.BindingSpec{
		DisplayName: "LLM Managers", Mode: scimdirectory.BindingModeAdministration, RoleName: "llm_manager",
	}, nil)
	require.NoError(t, err)
	_, err = store.ReplaceGroupMembers(ctx, binding.ID, []int{member})
	require.NoError(t, err)

	id := fmt.Sprint(root)
	principal := auth.User{ID: id, UserID: id, CredentialKind: auth.CredentialKindSession}
	handler := NewHandler(pool, WithPermissionResolver(legacyrbac.NewPostgresResolver(pool)))
	router := chi.NewRouter()
	router.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			next.ServeHTTP(w, r.WithContext(auth.ContextWithUser(r.Context(), principal)))
		})
	})
	router.Post("/admin/auth_users/{mode}", handler.AuthUsersAction)
	router.Delete("/admin/modes/administration", handler.ModesRemove)
	call := func(method, target string, body any) (int, map[string]any) {
		var encoded []byte
		if body != nil {
			encoded, err = json.Marshal(body)
			require.NoError(t, err)
		}
		request := httptest.NewRequest(method, target, bytes.NewReader(encoded))
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, request)
		var decoded map[string]any
		require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &decoded), recorder.Body.String())
		return recorder.Code, decoded
	}
	requireManaged := func(status int, body map[string]any) {
		t.Helper()
		require.Equal(t, http.StatusConflict, status, "%v", body)
		require.Equal(t, adminaccess.CodeRoleManagedByGroup, body["code"])
		require.Equal(t, "llm_manager", body["role"])
		bindings := body["bindings"].([]any)
		require.Len(t, bindings, 1)
		require.Equal(t, fmt.Sprint(binding.ID), bindings[0].(map[string]any)["id"])
		require.Equal(t, "LLM Managers", bindings[0].(map[string]any)["display_name"])
		require.Contains(t, body["error"], "LLM Managers")
	}

	// A global administrator, through both routes.
	requireManaged(call(http.MethodPost, "/admin/auth_users/administration", map[string]any{
		"action": "set_admin_role", "user_id": member, "role_names": []string{"project_administrator"},
	}))
	requireManaged(call(http.MethodDelete,
		fmt.Sprintf("/admin/modes/administration?id=%d:administration:llm_manager", member), nil))

	held, err := adminaccess.UserCentralRoles(ctx, pool, member, adminaccess.ModeAdministration)
	require.NoError(t, err)
	require.Equal(t, []string{"llm_manager", "project_administrator"}, held)

	// A role the binding does not give is removed as before.
	status, body := call(http.MethodDelete,
		fmt.Sprintf("/admin/modes/administration?id=%d:administration:project_administrator", member), nil)
	require.Equal(t, http.StatusOK, status, "%v", body)
	// And a set that keeps the managed role is accepted.
	status, body = call(http.MethodPost, "/admin/auth_users/administration", map[string]any{
		"action": "set_admin_role", "user_id": member, "role_names": []string{"llm_manager", "project_administrator"},
	})
	require.Equal(t, http.StatusOK, status, "%v", body)
}
