package admin

// The console half of administration roles from SCIM groups (ADR-0059 R4.4b,
// issue 2622), against a database built from the bootstrap schema and the
// shipped shared corpus:
//
//   - set_admin_role keeps a role a group gives NEUTRAL when it is only in
//     the set: an unrelated change does not make it a direct grant, and the
//     group still takes it away;
//   - `direct_role_names` grants it directly (a second source): it then
//     survives the group;
//   - GET /admin/access/roles names the binding and the second source;
//   - the bindable role listing answers the seed rule and the caller rule.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/legacyrbac"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/scimdirectory"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
)

type consoleHarness struct {
	t       *testing.T
	handler *Handler
	root    objectids.UserID
}

func (h consoleHarness) call(principalID objectids.UserID, method, target string, body any) (int, map[string]any) {
	h.t.Helper()
	id := fmt.Sprint(principalID)
	principal := auth.User{ID: id, UserID: id, CredentialKind: auth.CredentialKindSession}
	router := chi.NewRouter()
	router.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			next.ServeHTTP(w, r.WithContext(auth.ContextWithUser(r.Context(), principal)))
		})
	})
	router.Post("/admin/auth_users/{mode}", h.handler.AuthUsersAction)
	router.Get("/admin/access/roles", h.handler.AccessRoles)
	router.Get("/admin"+SCIMGroupBindingAdministrationRolesPath, h.handler.SCIMGroupBindingAdministrationRoles)
	var encoded []byte
	if body != nil {
		var err error
		encoded, err = json.Marshal(body)
		require.NoError(h.t, err)
	}
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, httptest.NewRequest(method, target, bytes.NewReader(encoded)))
	var decoded map[string]any
	require.NoError(h.t, json.Unmarshal(recorder.Body.Bytes(), &decoded), recorder.Body.String())
	return recorder.Code, decoded
}

func seedConsoleAccount(t *testing.T, ctx context.Context, h consoleHarness, email string, roles ...string) objectids.UserID {
	t.Helper()
	pool := h.handler.pool
	var id objectids.UserID
	require.NoError(t, pool.QueryRow(ctx, `INSERT INTO public.auth_core__user (email, name)
		VALUES ($1, $1) RETURNING id`, email).Scan(&id))
	for _, role := range roles {
		_, err := pool.Exec(ctx, `INSERT INTO public.auth_core__user_role (user_id, role_id)
			SELECT $1, id FROM public.auth_core__role WHERE mode = 'administration' AND name = $2`, id, role)
		require.NoError(t, err)
	}
	return id
}

func TestAKeptGroupRoleStaysManagedAndADirectGrantSurvivesTheGroup(t *testing.T) {
	pool := newRebindCorpusPool(t)
	ctx := context.Background()
	h := consoleHarness{t: t, handler: NewHandler(pool, WithPermissionResolver(legacyrbac.NewPostgresResolver(pool)))}
	h.root = seedConsoleAccount(t, ctx, h, "r44b-root@corp.example", "super_admin")
	neutral := seedConsoleAccount(t, ctx, h, "r44b-neutral@corp.example", "project_administrator")
	direct := seedConsoleAccount(t, ctx, h, "r44b-direct@corp.example", "project_administrator")

	store := scimdirectory.NewStore(pool)
	binding, err := store.CreateBindingChecked(ctx, scimdirectory.BindingSpec{
		DisplayName: "LLM Managers", Mode: scimdirectory.BindingModeAdministration, RoleName: "llm_manager",
	}, nil)
	require.NoError(t, err)
	_, err = store.ReplaceGroupMembers(ctx, binding.ID, []objectids.UserID{neutral, direct})
	require.NoError(t, err)

	// An unrelated change of the neutral member's set: project_administrator
	// goes, the group role is only kept.
	status, body := h.call(h.root, http.MethodPost, "/admin/auth_users/administration", map[string]any{
		"action": "set_admin_role", "user_id": neutral, "role_names": []string{"llm_manager"},
	})
	require.Equal(t, http.StatusOK, status, "%v", body)
	// The direct member: the same set, and llm_manager granted directly.
	status, body = h.call(h.root, http.MethodPost, "/admin/auth_users/administration", map[string]any{
		"action": "set_admin_role", "user_id": direct, "role_names": []string{"llm_manager", "project_administrator"},
		"direct_role_names": []string{"llm_manager"},
	})
	require.Equal(t, http.StatusOK, status, "%v", body)
	var sources []string
	rows, err := pool.Query(ctx, `SELECT source FROM elitea_auth.admin_role_grants
		WHERE user_id = $1 AND role_name = 'llm_manager' AND action = 'granted' ORDER BY seq`, direct)
	require.NoError(t, err)
	for rows.Next() {
		var source string
		require.NoError(t, rows.Scan(&source))
		sources = append(sources, source)
	}
	require.NoError(t, rows.Err())
	require.Equal(t, "console", sources[len(sources)-1], "the direct grant is recorded with the console source")
	// The set did not change, and the direct grant is still a security audit
	// event of its own.
	var directEvents []consoleAccessEvent
	for _, event := range consoleAccessEvents(t, pool) {
		if event.Subject == fmt.Sprintf("user/%s", direct) && slices.Contains(event.Access.Fields, "direct_grant:llm_manager") {
			directEvents = append(directEvents, event)
		}
	}
	require.Len(t, directEvents, 1)
	require.Equal(t, "role_assignment", directEvents[0].Access.Kind)
	require.Equal(t, directEvents[0].Access.Before, directEvents[0].Access.After)
	require.Equal(t, "console", directEvents[0].Access.Source)
	// The unrelated change of the neutral member writes no direct grant.
	for _, event := range consoleAccessEvents(t, pool) {
		if event.Subject == fmt.Sprintf("user/%s", neutral) {
			require.Empty(t, event.Access.Fields, "an unrelated change records no direct grant")
		}
	}

	// The Access listing names the binding, and the second source of the
	// direct member only.
	status, body = h.call(h.root, http.MethodGet, "/admin/access/roles", nil)
	require.Equal(t, http.StatusOK, status, "%v", body)
	roleOf := func(user objectids.UserID, name string) map[string]any {
		for _, row := range body["rows"].([]any) {
			holder := row.(map[string]any)
			if holder["user_id"] != user.String() {
				continue
			}
			for _, role := range holder["roles"].([]any) {
				if role.(map[string]any)["name"] == name {
					return role.(map[string]any)
				}
			}
		}
		t.Fatalf("user %s holds no %s", user, name)
		return nil
	}
	neutralRole := roleOf(neutral, "llm_manager")
	require.Len(t, neutralRole["managed_by"], 1)
	require.Equal(t, "LLM Managers", neutralRole["managed_by"].([]any)[0].(map[string]any)["display_name"])
	require.Equal(t, false, neutralRole["also_direct"])
	require.Equal(t, true, roleOf(direct, "llm_manager")["also_direct"])
	require.Empty(t, roleOf(direct, "project_administrator")["managed_by"])

	// Removing both from the group: the neutral member loses the role, the
	// direct member keeps it.
	_, err = store.ReplaceGroupMembers(ctx, binding.ID, nil)
	require.NoError(t, err)
	held, err := adminaccess.UserCentralRoles(ctx, pool, neutral, adminaccess.ModeAdministration)
	require.NoError(t, err)
	require.NotContains(t, held, "llm_manager")
	held, err = adminaccess.UserCentralRoles(ctx, pool, direct, adminaccess.ModeAdministration)
	require.NoError(t, err)
	require.Contains(t, held, "llm_manager")
}

func TestDirectRoleNamesMustBeInTheSet(t *testing.T) {
	pool := newRebindCorpusPool(t)
	ctx := context.Background()
	h := consoleHarness{t: t, handler: NewHandler(pool, WithPermissionResolver(legacyrbac.NewPostgresResolver(pool)))}
	h.root = seedConsoleAccount(t, ctx, h, "r44b-root2@corp.example", "super_admin")
	person := seedConsoleAccount(t, ctx, h, "r44b-person@corp.example", "llm_manager")
	status, body := h.call(h.root, http.MethodPost, "/admin/auth_users/administration", map[string]any{
		"action": "set_admin_role", "user_id": person, "role_names": []string{"llm_manager"},
		"direct_role_names": []string{"security_auditor"},
	})
	require.Equal(t, http.StatusBadRequest, status, "%v", body)
}

func TestTheBindableRoleListingFollowsTheSeedAndTheCallerRules(t *testing.T) {
	pool := newRebindCorpusPool(t)
	ctx := context.Background()
	h := consoleHarness{t: t, handler: NewHandler(pool, WithPermissionResolver(legacyrbac.NewPostgresResolver(pool)))}
	root := seedConsoleAccount(t, ctx, h, "r44b-root3@corp.example", "super_admin")
	platform := seedConsoleAccount(t, ctx, h, "r44b-admin@corp.example", "admin")
	// A custom role that uses no built-in name.
	_, err := pool.Exec(ctx, `INSERT INTO public.auth_core__role (name, mode) VALUES ('r44b_custom', 'administration')`)
	require.NoError(t, err)

	status, body := h.call(root, http.MethodGet, "/admin"+SCIMGroupBindingAdministrationRolesPath, nil)
	require.Equal(t, http.StatusOK, status, "%v", body)
	require.Equal(t, true, body["caller_may_bind"])
	byName := map[string]map[string]any{}
	for _, role := range body["roles"].([]any) {
		byName[role.(map[string]any)["name"].(string)] = role.(map[string]any)
	}
	require.Equal(t, true, byName["llm_manager"]["bindable"])
	require.Equal(t, "LLM manager", byName["llm_manager"]["display_name"])
	for _, top := range []string{"super_admin", "admin"} {
		require.Equal(t, false, byName[top]["bindable"], top)
		require.Equal(t, scimdirectory.NotBindableTopRole, byName[top]["code"], top)
		require.NotEmpty(t, byName[top]["reason"], top)
	}
	require.Equal(t, scimdirectory.NotBindableCustom, byName["r44b_custom"]["code"])

	// A platform administrator does not hold identity.sso.trust.manage.
	status, body = h.call(platform, http.MethodGet, "/admin"+SCIMGroupBindingAdministrationRolesPath, nil)
	require.Equal(t, http.StatusOK, status, "%v", body)
	require.Equal(t, false, body["caller_may_bind"])
	require.Equal(t, CodeSCIMAdminBindingTrustRequired, body["caller_refusal_code"])

	// A caller whose own permissions cannot be read gets that refusal, not a
	// listing that reads as "you may not bind".
	unresolved := consoleHarness{t: t, handler: NewHandler(pool)}
	status, body = unresolved.call(root, http.MethodGet, "/admin"+SCIMGroupBindingAdministrationRolesPath, nil)
	require.NotEqual(t, http.StatusOK, status, "%v", body)
	require.Contains(t, fmt.Sprint(body), adminaccess.CodeCallerUnresolved)
}

// elevatedAs answers the elevated resolution for one seeded account.
type elevatedAs struct {
	elevatedResolver
	userID objectids.UserID
}

func (e elevatedAs) ResolvePermissions(context.Context, auth.User, string, string) (auth.PermissionResolution, error) {
	resolution := e.resolution()
	resolution.UserID = e.userID
	return resolution, nil
}

// A direct grant is a standing decision: under an elevation it is refused,
// and nothing is recorded.
func TestAnElevationCannotGrantAGroupRoleDirectly(t *testing.T) {
	pool := newRebindCorpusPool(t)
	ctx := context.Background()
	seed := consoleHarness{t: t, handler: NewHandler(pool)}
	caller := seedConsoleAccount(t, ctx, seed, "r44b-elevated@corp.example")
	person := seedConsoleAccount(t, ctx, seed, "r44b-member@corp.example")
	store := scimdirectory.NewStore(pool)
	binding, err := store.CreateBindingChecked(ctx, scimdirectory.BindingSpec{
		DisplayName: "LLM Managers E", Mode: scimdirectory.BindingModeAdministration, RoleName: "llm_manager",
	}, nil)
	require.NoError(t, err)
	_, err = store.ReplaceGroupMembers(ctx, binding.ID, []objectids.UserID{person})
	require.NoError(t, err)

	elevation := elevatedAs{
		elevatedResolver: elevatedResolver{level: adminaccess.ElevationLevelSuperAdmin, path: adminaccess.ElevationPathSealed},
		userID:           caller,
	}
	handler := NewHandler(pool, WithPermissionResolver(elevation))
	router := chi.NewRouter()
	id := fmt.Sprint(caller)
	principal := auth.User{ID: id, UserID: id, CredentialKind: auth.CredentialKindSession, BrowserSessionRef: 9}
	router.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			next.ServeHTTP(w, r.WithContext(auth.ContextWithUser(r.Context(), principal)))
		})
	})
	router.Post("/admin/auth_users/{mode}", handler.AuthUsersAction)
	encoded, err := json.Marshal(map[string]any{
		"action": "set_admin_role", "user_id": person, "role_names": []string{"llm_manager"},
		"direct_role_names": []string{"llm_manager"},
	})
	require.NoError(t, err)
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/admin/auth_users/administration", bytes.NewReader(encoded)))
	require.Equal(t, http.StatusForbidden, recorder.Code, recorder.Body.String())
	require.Contains(t, recorder.Body.String(), adminaccess.CodeElevationRestricted)

	var grants int
	require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM elitea_auth.admin_role_grants
		WHERE user_id = $1 AND role_name = 'llm_manager' AND source <> 'scim'`, person).Scan(&grants))
	require.Zero(t, grants, "no direct grant is recorded")
}

// consoleAccessEvent is the access part of one admin.access.changed event of
// the outbox, with its subject.
type consoleAccessEvent struct {
	Subject string
	Access  struct {
		Kind   string   `json:"kind"`
		Source string   `json:"source"`
		Before []string `json:"before"`
		After  []string `json:"after"`
		Fields []string `json:"fields"`
	}
}

func consoleAccessEvents(t *testing.T, pool *pgxpool.Pool) []consoleAccessEvent {
	t.Helper()
	rows, err := pool.Query(context.Background(), `SELECT event FROM elitea_runtime.security_audit_outbox
		WHERE event_type = $1 ORDER BY seq`, string(securityaudit.TypeAdminAccessChanged))
	require.NoError(t, err)
	defer rows.Close()
	var events []consoleAccessEvent
	for rows.Next() {
		var raw []byte
		require.NoError(t, rows.Scan(&raw))
		var envelope struct {
			Subject string `json:"subject"`
			Data    struct {
				Access json.RawMessage `json:"access"`
			} `json:"data"`
		}
		require.NoError(t, json.Unmarshal(raw, &envelope))
		event := consoleAccessEvent{Subject: envelope.Subject}
		require.NoError(t, json.Unmarshal(envelope.Data.Access, &event.Access))
		events = append(events, event)
	}
	require.NoError(t, rows.Err())
	return events
}

// A role held before the grant history existed has no history row: the group
// does not take it away, so the listing says it is also direct.
func TestARoleWithNoHistoryReadsAsDirect(t *testing.T) {
	pool := newRebindCorpusPool(t)
	ctx := context.Background()
	h := consoleHarness{t: t, handler: NewHandler(pool, WithPermissionResolver(legacyrbac.NewPostgresResolver(pool)))}
	h.root = seedConsoleAccount(t, ctx, h, "r44b-root4@corp.example", "super_admin")
	older := seedConsoleAccount(t, ctx, h, "r44b-older@corp.example", "llm_manager")
	var rows int
	require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM elitea_auth.admin_role_grants
		WHERE user_id = $1 AND role_name = 'llm_manager' AND action = 'granted'`, older).Scan(&rows))
	require.Zero(t, rows, "the seed writes no history row")

	store := scimdirectory.NewStore(pool)
	binding, err := store.CreateBindingChecked(ctx, scimdirectory.BindingSpec{
		DisplayName: "LLM Managers H", Mode: scimdirectory.BindingModeAdministration, RoleName: "llm_manager",
	}, nil)
	require.NoError(t, err)
	_, err = store.ReplaceGroupMembers(ctx, binding.ID, []objectids.UserID{older})
	require.NoError(t, err)

	var scimRows int
	require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM elitea_auth.admin_role_grants
		WHERE user_id = $1 AND role_name = 'llm_manager' AND action = 'granted'`, older).Scan(&scimRows))
	status, body := h.call(h.root, http.MethodGet, "/admin/access/roles", nil)
	require.Equal(t, http.StatusOK, status, "%v", body)
	var alsoDirect any
	for _, row := range body["rows"].([]any) {
		holder := row.(map[string]any)
		if holder["user_id"] != older.String() {
			continue
		}
		for _, role := range holder["roles"].([]any) {
			if role.(map[string]any)["name"] == "llm_manager" {
				alsoDirect = role.(map[string]any)["also_direct"]
			}
		}
	}
	// The listing agrees with what the group's removal does.
	_, err = store.ReplaceGroupMembers(ctx, binding.ID, nil)
	require.NoError(t, err)
	held, err := adminaccess.UserCentralRoles(ctx, pool, older, adminaccess.ModeAdministration)
	require.NoError(t, err)
	require.Equal(t, slices.Contains(held, "llm_manager"), alsoDirect, "history rows after the push: %d", scimRows)
	require.Equal(t, true, alsoDirect)
}
