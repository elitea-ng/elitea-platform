package admin

// SCIM group bindings to administration roles (ADR-0059 R4.4a, issue 2550):
// who may write one, and which roles a group may give. The store's own check
// of the seed row runs against a database in
// internal/scimdirectory/groups_postgres_integration_test.go and
// scim_admin_role_binding_postgres_integration_test.go.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/scimdirectory"
)

const llmManagerBinding = `{"display_name":"LLM Managers","mode":"administration","role_name":"llm_manager"}`

// standingWithElevation is a caller who holds `standing` by a role and has
// one active elevation that adds the admin level's set.
type standingWithElevation struct{ standing []string }

func (s standingWithElevation) ResolvePermissions(context.Context, auth.User, string, string) (auth.PermissionResolution, error) {
	role, _ := adminaccess.LookupBuiltInRole(adminaccess.ElevationLevelAdmin)
	elevated := role.Set()
	const id = "0b7c2d4e-0000-4000-8000-0000000e2550"
	return auth.PermissionResolution{
		UserID: objectids.UserIDFromTestNumber(5), Permissions: append(append([]string{}, s.standing...), elevated...),
		ElevatedPermissions: elevated, ElevationSessionRef: 9,
		ElevationID: id, ElevationIDs: []string{id},
		Elevations: []auth.ElevationGrant{{ID: id, Level: adminaccess.ElevationLevelAdmin, Path: adminaccess.ElevationPathApproved}},
	}, nil
}

func adminBindingAs(
	t *testing.T, resolver auth.PermissionResolver, store *stubBindingStore, method, target, body string,
) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	handler := NewHandler(nil, WithSCIMGroupBindings(store), WithPermissionResolver(resolver))
	router := chi.NewRouter()
	router.Post("/bindings", handler.SCIMGroupBindingCreate)
	router.Put("/bindings/{id}", handler.SCIMGroupBindingSave)
	router.Delete("/bindings/{id}", handler.SCIMGroupBindingDelete)
	request := httptest.NewRequest(method, target, strings.NewReader(body))
	principal := auth.User{ID: objectids.UserIDFromTestNumber(5).String(), UserID: objectids.UserIDFromTestNumber(5).String(), CredentialKind: auth.CredentialKindSession, BrowserSessionRef: 9}
	request = request.WithContext(auth.ContextWithUser(request.Context(), principal))
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, request)
	var decoded map[string]any
	if recorder.Body.Len() > 0 {
		require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &decoded))
	}
	return recorder, decoded
}

func TestABindingToSuperAdminOrAdminIsRefused(t *testing.T) {
	for _, role := range []string{adminaccess.RoleSuperAdmin, adminaccess.RoleAdmin} {
		store := &stubBindingStore{}
		body := `{"display_name":"Root","mode":"administration","role_name":"` + role + `"}`
		recorder, decoded := adminBindingAs(t, fixedResolver{adminaccess.SuperAdminPermission}, store,
			http.MethodPost, "/bindings", body)
		require.Equal(t, http.StatusForbidden, recorder.Code, role)
		require.Equal(t, CodeRoleNotBindable, decoded["code"], role)
		require.Empty(t, store.created, role)
	}
}

func TestOnlyAGlobalAdministratorBindsAGroupToLLMManager(t *testing.T) {
	adminRole, _ := adminaccess.LookupBuiltInRole(adminaccess.RoleAdmin)
	for name, standing := range map[string][]string{
		"admin":                 adminRole.Set(),
		"settings manager only": {adminaccess.IdentitySSOSettingsManage},
	} {
		store := &stubBindingStore{}
		recorder, decoded := adminBindingAs(t, fixedResolver(standing), store,
			http.MethodPost, "/bindings", llmManagerBinding)
		require.Equal(t, http.StatusForbidden, recorder.Code, name)
		require.Equal(t, CodeSCIMAdminBindingTrustRequired, decoded["code"], name)
		require.Empty(t, store.created, name)
	}

	store := &stubBindingStore{}
	recorder, decoded := adminBindingAs(t, fixedResolver{adminaccess.SuperAdminPermission}, store,
		http.MethodPost, "/bindings", llmManagerBinding)
	require.Equal(t, http.StatusCreated, recorder.Code, "%v", decoded)
	require.Len(t, store.specs, 1)
	require.Equal(t, scimdirectory.BindingModeAdministration, store.specs[0].Mode)
	require.Equal(t, "llm_manager", store.specs[0].RoleName)
	require.Zero(t, store.specs[0].ProjectID)
	require.Equal(t, objectids.UserIDFromTestNumber(5), store.specs[0].ActorUserID)
	require.Equal(t, scimdirectory.BindingModeAdministration, decoded["binding"].(map[string]any)["mode"])
}

// An elevated session is refused, a standing global administrator's
// included: no elevation writes a binding to an administration role.
func TestAnElevatedSessionCannotBindAGroupToAnAdministrationRole(t *testing.T) {
	store := &stubBindingStore{}
	recorder, decoded := adminBindingAs(t,
		standingWithElevation{standing: []string{adminaccess.SuperAdminPermission}}, store,
		http.MethodPost, "/bindings", llmManagerBinding)
	require.Equal(t, http.StatusForbidden, recorder.Code, "%v", decoded)
	require.Equal(t, adminaccess.CodeElevationRestricted, decoded["code"])
	require.Empty(t, store.created)
}

// Moving or deleting an existing administration binding takes the role from
// its members: the same rule as writing it.
func TestChangingOrDeletingAnAdministrationBindingNeedsTheTrustPermission(t *testing.T) {
	current := &scimdirectory.Group{ID: objectids.ScimGroupIDFromTestNumber(7), DisplayName: "LLM Managers",
		Mode: scimdirectory.BindingModeAdministration, RoleName: "llm_manager"}
	projectBody := `{"display_name":"LLM Managers","project_id":"00000000-0000-0000-0000-000000000001","role_name":"viewer"}`
	adminRole, _ := adminaccess.LookupBuiltInRole(adminaccess.RoleAdmin)

	// The admin role passes the subset rule of a viewer pair only through the
	// database, which this seam does not have; super_admin's check is the one
	// under test, so the admin caller is refused before it.
	recorder, decoded := adminBindingAs(t, fixedResolver(adminRole.Set()),
		&stubBindingStore{current: current}, http.MethodDelete, "/bindings/00000000-0000-0000-0000-000000000007", "")
	require.Equal(t, http.StatusForbidden, recorder.Code, "%v", decoded)

	elevated := standingWithElevation{standing: []string{adminaccess.SuperAdminPermission}}
	for _, call := range []struct{ method, body string }{
		{http.MethodPut, projectBody},
		{http.MethodDelete, ""},
	} {
		store := &stubBindingStore{current: current}
		recorder, decoded := adminBindingAs(t, elevated, store, call.method, "/bindings/00000000-0000-0000-0000-000000000007", call.body)
		require.Equal(t, http.StatusForbidden, recorder.Code, "%s: %v", call.method, decoded)
		require.Equal(t, adminaccess.CodeElevationRestricted, decoded["code"], call.method)
		require.Empty(t, store.deleted)
		require.Empty(t, store.specs)
	}

	store := &stubBindingStore{current: current}
	recorder, _ = adminBindingAs(t, fixedResolver{adminaccess.SuperAdminPermission}, store,
		http.MethodDelete, "/bindings/00000000-0000-0000-0000-000000000007", "")
	require.Equal(t, http.StatusNoContent, recorder.Code)
	require.Equal(t, []objectids.ScimGroupID{objectids.ScimGroupIDFromTestNumber(7)}, store.deleted)
}

// The store refuses a role without a built-in seed row (a custom role named
// llm_manager); the answer is the rule's 403 with the role named.
func TestABindingToACustomRoleNamedLLMManagerIsRefused(t *testing.T) {
	store := &stubBindingStore{err: scimdirectory.RoleNotBindableError{
		RoleName: "llm_manager", Reason: "only a built-in role can be bound",
	}}
	recorder, decoded := adminBindingAs(t, fixedResolver{adminaccess.SuperAdminPermission}, store,
		http.MethodPost, "/bindings", llmManagerBinding)
	require.Equal(t, http.StatusForbidden, recorder.Code, "%v", decoded)
	require.Equal(t, CodeRoleNotBindable, decoded["code"])
	require.Equal(t, "llm_manager", decoded["role"])
}

func TestAnAdministrationBindingNamesNoProject(t *testing.T) {
	for _, body := range []string{
		`{"display_name":"LLM","mode":"administration","project_id":"00000000-0000-0000-0000-000000000003","role_name":"llm_manager"}`,
		`{"display_name":"LLM","mode":"tenant","role_name":"llm_manager"}`,
	} {
		store := &stubBindingStore{}
		recorder, _ := adminBindingAs(t, fixedResolver{adminaccess.SuperAdminPermission}, store,
			http.MethodPost, "/bindings", body)
		require.Equal(t, http.StatusBadRequest, recorder.Code, body)
		require.Empty(t, store.created, body)
	}
}

// The last-administrator rule refuses a move or a delete inside the store;
// the answer is its 409.
func TestALastAdministratorRefusalFromTheStoreIsA409(t *testing.T) {
	store := &stubBindingStore{err: adminaccess.LastAdministrator()}
	recorder, decoded := adminBindingAs(t, fixedResolver{adminaccess.SuperAdminPermission}, store,
		http.MethodDelete, "/bindings/00000000-0000-0000-0000-000000000007", "")
	require.Equal(t, http.StatusConflict, recorder.Code)
	require.Equal(t, adminaccess.CodeLastAdministrator, decoded["code"])
}

// A change of an administration binding that does not name the mode is
// refused: a client that does not know the mode would move the binding to a
// project and take the role from every member (review finding 2).
func TestAChangeOfAnAdministrationBindingNamesItsMode(t *testing.T) {
	current := &scimdirectory.Group{ID: objectids.ScimGroupIDFromTestNumber(7), DisplayName: "LLM Managers",
		Mode: scimdirectory.BindingModeAdministration, RoleName: "llm_manager"}
	store := &stubBindingStore{current: current}
	recorder, decoded := adminBindingAs(t, fixedResolver{adminaccess.SuperAdminPermission}, store,
		http.MethodPut, "/bindings/00000000-0000-0000-0000-000000000007", `{"display_name":"LLM Managers","project_id":"00000000-0000-0000-0000-000000000001","role_name":"viewer"}`)
	require.Equal(t, http.StatusBadRequest, recorder.Code, "%v", decoded)
	require.Contains(t, decoded["error"], `"mode": "administration"`)

	store = &stubBindingStore{current: current}
	recorder, decoded = adminBindingAs(t, fixedResolver{adminaccess.SuperAdminPermission}, store,
		http.MethodPut, "/bindings/00000000-0000-0000-0000-000000000007",
		`{"display_name":"LLM Managers","mode":"project","project_id":"00000000-0000-0000-0000-000000000001","role_name":"viewer"}`)
	require.Equal(t, http.StatusOK, recorder.Code, "%v", decoded)
}

// A move that meets a member without an account, or a protected account, is
// a 409 that says why, not a 503 (review finding 6).
func TestAMoveRefusedByAMemberSaysWhy(t *testing.T) {
	for _, err := range []error{
		scimdirectory.UnknownMemberError{Value: "41"},
		&scimdirectory.ProtectedError{Reason: "the member 41 is the reserved break-glass account"},
	} {
		store := &stubBindingStore{err: err}
		recorder, decoded := adminBindingAs(t, fixedResolver{adminaccess.SuperAdminPermission}, store,
			http.MethodPut, "/bindings/00000000-0000-0000-0000-000000000007",
			`{"display_name":"LLM","mode":"administration","role_name":"llm_manager"}`)
		require.Equal(t, http.StatusConflict, recorder.Code, "%v", decoded)
		require.Contains(t, decoded["error"], "41")
	}
}
