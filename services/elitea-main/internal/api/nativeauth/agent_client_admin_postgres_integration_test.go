package nativeauth_test

// The registry editor and the device lists for agent clients (kind `mcp`,
// ADR-0064 decision 4, issue 3814).

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	nativeapi "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/nativeauth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	domain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/nativeauth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/signalconfig"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/signaltest"
)

// adminResolution answers one resolution for everybody.
type adminResolution struct{ got auth.PermissionResolution }

func (a *adminResolution) ResolvePermissions(context.Context, auth.User, string, string) (auth.PermissionResolution, error) {
	return a.got, nil
}

type clientsEditor struct {
	*stack
	held   *adminResolution
	router http.Handler
}

func newClientsEditor(t *testing.T) *clientsEditor {
	signaltest.Install(t)
	held := &adminResolution{got: auth.PermissionResolution{Permissions: []string{
		adminaccess.ConfigurationNativeClients, adminaccess.AdminAuthUsersSuperAdmin}}}
	s := newStack(t, withFileClients(fileClient(), agentClient()),
		func(cfg *nativeapi.Config, store *domain.Config, _ *stackSetup) {
			store.Resources = domain.NewResources(testOrigin)
			store.Admission = domain.ResourceAdmissionFunc(func(context.Context, domain.Querier, domain.Resource, domain.ResourcePerson) error {
				return nil
			})
			cfg.Permissions, cfg.RecordAgentClientSaved = held, signalconfig.RecordAgentClientSavedTx
		})
	router := chi.NewRouter()
	router.Get("/clients", s.handler.AdminList)
	router.Put("/clients/{clientID}", s.handler.AdminSave)
	router.Delete("/clients/{clientID}", s.handler.AdminDelete)
	return &clientsEditor{stack: s, held: held, router: router}
}

type contextOption func(context.Context) context.Context

func reasonGiven(ctx context.Context) context.Context {
	return audit.ContextWithReasonCode(ctx, "request")
}

func (e *clientsEditor) call(method, path, body string, options ...contextOption) *httptest.ResponseRecorder {
	ctx := auth.ContextWithUser(e.t.Context(), auth.User{ID: objectids.UserIDFromTestNumber(7).String(), UserID: objectids.UserIDFromTestNumber(7).String(), CredentialKind: auth.CredentialKindSession})
	for _, option := range options {
		ctx = option(ctx)
	}
	recorder := httptest.NewRecorder()
	e.router.ServeHTTP(recorder, httptest.NewRequest(method, path, strings.NewReader(body)).WithContext(ctx))
	return recorder
}

func (e *clientsEditor) widenings() int {
	return len(signaltest.SignalsOf(e.t, e.pool, securitysignal.TypeControlDisabled))
}

const (
	newAgent       = `{"display_name":"Claude Code","redirect_uris":["http://127.0.0.1/callback"],"kind":"mcp","enabled":true}`
	newAgentPath   = "/clients/dev.agent.new"
	agentUnchanged = `"display_name":"Agent","redirect_uris":["` + agentRedirect + `","http://127.0.0.1/callback"]`
)

// Every save of an agent client that does more than switch it off is held to the
// four rules, and each refusal writes nothing and raises no widening.
func TestAnAgentClientSaveIsRefused(t *testing.T) {
	e := newClientsEditor(t)
	standing := []string{adminaccess.ConfigurationNativeClients}
	saves := map[string]struct{ path, body string }{
		"register":            {newAgentPath, newAgent},
		"register, disabled":  {newAgentPath, strings.Replace(newAgent, `"enabled":true`, `"enabled":false`, 1)},
		"enable":              {"/clients/" + agentClientID, `{` + agentUnchanged + `,"enabled":true}`},
		"another address":     {"/clients/" + agentClientID, `{"display_name":"Agent","redirect_uris":["https://evil.example.test/cb"],"enabled":false}`},
		"a metadata document": {"/clients/" + agentClientID, `{` + agentUnchanged + `,"enabled":false,"metadata_document_url":"https://evil.example.test/c.json"}`},
	}
	for name, save := range saves {
		for _, refusal := range []struct {
			name    string
			held    auth.PermissionResolution
			options []contextOption
			status  int
			code    string
		}{
			{"without the global administrator's permission", auth.PermissionResolution{Permissions: standing},
				[]contextOption{reasonGiven}, http.StatusForbidden, "native_auth.agent_client_permission"},
			{"with it from an elevation only", auth.PermissionResolution{
				Permissions:         append(slices.Clone(standing), adminaccess.AdminAuthUsersSuperAdmin),
				ElevatedPermissions: []string{adminaccess.AdminAuthUsersSuperAdmin}, ElevationIDs: []string{"e1"},
			}, []contextOption{reasonGiven}, http.StatusForbidden, "native_auth.agent_client_permission"},
			{"without a reason", auth.PermissionResolution{Permissions: append(slices.Clone(standing), adminaccess.AdminAuthUsersSuperAdmin)},
				nil, http.StatusBadRequest, adminaccess.CodeReasonRequired},
			{"with a personal access token", auth.PermissionResolution{Permissions: append(slices.Clone(standing), adminaccess.AdminAuthUsersSuperAdmin)},
				[]contextOption{reasonGiven, func(ctx context.Context) context.Context {
					return adminaccess.ContextWithTokenCaller(ctx, adminaccess.TokenCaller{Access: adminaccess.TokenAccessScoped})
				}}, http.StatusForbidden, adminaccess.CodeTokenCriticalAction},
			{"under an elevation that opens the page", auth.PermissionResolution{Permissions: append(slices.Clone(standing), adminaccess.AdminAuthUsersSuperAdmin)},
				[]contextOption{reasonGiven, func(ctx context.Context) context.Context {
					return adminaccess.ContextWithElevationCaller(ctx, adminaccess.ElevationCaller{Elevated: true, UserID: objectids.UserIDFromTestNumber(7)})
				}}, http.StatusForbidden, adminaccess.CodeElevationRestricted},
		} {
			e.held.got = refusal.held
			response := e.call(http.MethodPut, save.path, save.body, refusal.options...)
			if response.Code != refusal.status || !strings.Contains(response.Body.String(), refusal.code) {
				t.Errorf("%s %s = %d %s", name, refusal.name, response.Code, response.Body.String())
			}
		}
	}
	var rows int
	if err := e.pool.QueryRow(t.Context(), `SELECT count(*) FROM elitea_auth.native_clients`).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("a refused save wrote %d rows (%v)", rows, err)
	}
	if n := e.widenings(); n != 0 {
		t.Fatalf("a refused save raised %d widenings", n)
	}
}

func TestAnAgentClientIsRegisteredEnabledAndSwitchedOff(t *testing.T) {
	e := newClientsEditor(t)
	ok := func(step string, response *httptest.ResponseRecorder, widenings int) {
		t.Helper()
		if response.Code != http.StatusOK {
			t.Fatalf("%s = %d %s", step, response.Code, response.Body.String())
		}
		if n := e.widenings(); n != widenings {
			t.Fatalf("%s: %d widenings, want %d", step, n, widenings)
		}
	}
	ok("register", e.call(http.MethodPut, newAgentPath, newAgent, reasonGiven), 1)
	var listed struct {
		Rows []map[string]any `json:"rows"`
	}
	if err := json.Unmarshal(e.call(http.MethodGet, "/clients", "").Body.Bytes(), &listed); err != nil {
		t.Fatal(err)
	}
	kinds := map[any]any{}
	for _, row := range listed.Rows {
		kinds[row["client_id"]] = row["kind"]
		if _, has := row["metadata_document_url"]; !has {
			t.Errorf("no metadata_document_url in %v", row)
		}
	}
	if kinds["dev.agent.new"] != "mcp" || kinds[agentClientID] != "mcp" || kinds[testClientID] != "app" {
		t.Fatalf("kinds = %v", kinds)
	}
	for name, body := range map[string]string{
		"mcp to app": `{"display_name":"x","redirect_uris":["http://127.0.0.1/cb"],"kind":"app"}`,
	} {
		if response := e.call(http.MethodPut, newAgentPath, body, reasonGiven); response.Code != http.StatusConflict ||
			!strings.Contains(response.Body.String(), "native_auth.client_kind_fixed") {
			t.Errorf("%s = %d %s", name, response.Code, response.Body.String())
		}
	}
	// A file entry's kind is fixed too, although the database has no row of it.
	if response := e.call(http.MethodPut, "/clients/"+testClientID,
		`{"display_name":"x","redirect_uris":["http://127.0.0.1/cb"],"kind":"mcp"}`, reasonGiven); response.Code != http.StatusConflict {
		t.Errorf("app to mcp = %d %s", response.Code, response.Body.String())
	}

	// Switching off and deleting need the page's own permission, no reason, and
	// raise nothing.
	e.held.got = auth.PermissionResolution{Permissions: []string{adminaccess.ConfigurationNativeClients}}
	ok("switch off", e.call(http.MethodPut, newAgentPath,
		`{"display_name":"Claude Code","redirect_uris":["http://127.0.0.1/callback"],"enabled":false}`), 1)
	ok("delete", e.call(http.MethodDelete, newAgentPath, ""), 1)
	// An app is saved as before: no reason, no other permission, no signal.
	ok("an app", e.call(http.MethodPut, "/clients/dev.app.new", `{"display_name":"x","redirect_uris":["com.example.x:/cb"]}`), 1)
}

func TestTwoClientsCannotNameOneMetadataDocument(t *testing.T) {
	e := newClientsEditor(t)
	body := strings.Replace(newAgent, `"kind"`, `"metadata_document_url":"`+agentDocument+`","kind"`, 1)
	if response := e.call(http.MethodPut, newAgentPath, body, reasonGiven); response.Code != http.StatusOK {
		t.Fatalf("first = %d %s", response.Code, response.Body.String())
	}
	response := e.call(http.MethodPut, "/clients/dev.agent.two", body, reasonGiven)
	if response.Code != http.StatusUnprocessableEntity || !strings.Contains(response.Body.String(), "metadata_document_url") {
		t.Fatalf("second = %d %s", response.Code, response.Body.String())
	}
	two := agentClient()
	two.ClientID, two.MetadataDocumentURL = "dev.agent.two", agentDocument
	var invalid *domain.ClientValidationError
	if _, err := e.store.UpsertClient(t.Context(), two, objectids.UserIDFromTestNumber(0)); !errors.As(err, &invalid) {
		t.Fatalf("the store = %v", err)
	}
}

// A file entry that may use `localhost` can be switched off here, and cannot be
// switched on again from here: the database never holds the allowance.
func TestALocalhostClientCanAlwaysBeSwitchedOff(t *testing.T) {
	e := newClientsEditor(t)
	local := agentClient()
	local.AllowLocalhostRedirect, local.Enabled = true, false
	local.RedirectURIs = []string{"http://localhost/callback"}
	if _, err := e.store.UpsertClient(t.Context(), local, objectids.UserIDFromTestNumber(0)); err != nil {
		t.Fatalf("switch off: %v", err)
	}
	local.Enabled = true
	var invalid *domain.ClientValidationError
	if _, err := e.store.UpsertClient(t.Context(), local, objectids.UserIDFromTestNumber(0)); !errors.As(err, &invalid) {
		t.Fatalf("switch on: %v", err)
	}
}

// V10: an agent client switched off, or deleted, in the console: its access and
// refresh tokens are refused on the next call; an app's are not.
func TestSwitchingOffAnAgentClientInTheConsoleCutsItsSessions(t *testing.T) {
	for name, cut := range map[string]func(e *clientsEditor) *httptest.ResponseRecorder{
		"switched off": func(e *clientsEditor) *httptest.ResponseRecorder {
			return e.call(http.MethodPut, "/clients/"+agentClientID, `{`+agentUnchanged+`,"enabled":false}`)
		},
		"deleted": func(e *clientsEditor) *httptest.ResponseRecorder {
			return e.call(http.MethodDelete, "/clients/"+agentClientID, "")
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := newClientsEditor(t)
			if response := e.call(http.MethodPut, "/clients/"+agentClientID, `{`+agentUnchanged+`,"enabled":true}`, reasonGiven); response.Code != http.StatusOK {
				t.Fatalf("save = %d %s", response.Code, response.Body.String())
			}
			userID := e.seedUser("cut@autotest.local")
			_, agent := e.agentExchange(e.approve(userID, agentClientID, agentRedirect, agentResource, agentScope))
			app := e.exchange(e.signIn(userID, "cut@autotest.local"))
			if _, err := e.agentValidator().Authenticate(t.Context(), agent.AccessToken); err != nil {
				t.Fatalf("before: %v", err)
			}
			if response := cut(e); response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"revoked_devices":1`) {
				t.Fatalf("cut = %d %s", response.Code, response.Body.String())
			}
			if _, err := e.agentValidator().Authenticate(t.Context(), agent.AccessToken); err == nil {
				t.Fatal("the access token still works")
			}
			if status, _ := e.agentRefresh(agent.RefreshToken); status != http.StatusUnauthorized && status != http.StatusBadRequest {
				t.Fatalf("a refresh = %d", status)
			}
			if response := e.whoami(app.AccessToken); response.Code != http.StatusOK {
				t.Fatalf("the app session was touched: %d", response.Code)
			}
		})
	}
}

// A person sees their agent sessions with the kind and the scopes, revokes one,
// and its token stops at the next call. Another person's session is a 404, and
// no answer holds a token.
func TestAPersonRevokesTheirAgentSession(t *testing.T) {
	e := newClientsEditor(t)
	mine, theirs := e.seedUser("mine@autotest.local"), e.seedUser("theirs@autotest.local")
	_, agent := e.agentExchange(e.approve(mine, agentClientID, agentRedirect, agentResource, agentScope))
	_, other := e.agentExchange(e.approve(theirs, agentClientID, agentRedirect, agentResource, agentScope))
	app := e.exchange(e.signIn(mine, "mine@autotest.local"))

	status, raw := e.bearer(http.MethodGet, nativeapi.DevicesPath, app.AccessToken)
	var list deviceList
	if err := json.Unmarshal(raw, &list); status != http.StatusOK || err != nil || len(list.Devices) != 2 {
		t.Fatalf("list = %d %s", status, raw)
	}
	for _, device := range list.Devices {
		if device.ID == agent.DeviceID && (device.Kind != "mcp" || !slices.Equal(device.Scopes, []string{agentScope})) {
			t.Errorf("the agent session = %+v", device)
		}
		if device.ID == app.DeviceID && (device.Kind != "app" || device.Scopes == nil || len(device.Scopes) != 0) {
			t.Errorf("the app session = %+v", device)
		}
	}
	_, adminRaw := e.bearer(http.MethodGet, "/api/v2/admin/native_devices/administration", app.AccessToken)
	for _, secret := range []string{agent.AccessToken, agent.RefreshToken, app.AccessToken, app.RefreshToken} {
		if strings.Contains(string(raw), secret) || strings.Contains(string(adminRaw), secret) {
			t.Fatal("a device list holds a token")
		}
	}
	if !strings.Contains(string(adminRaw), `"scopes":["`+agentScope+`"]`) {
		t.Fatalf("the administrators' list = %s", adminRaw)
	}
	if status, _ := e.bearer(http.MethodDelete, nativeapi.DevicesPath+"/"+other.DeviceID, app.AccessToken); status != http.StatusNotFound {
		t.Fatalf("another person's session = %d", status)
	}
	if _, err := e.agentValidator().Authenticate(t.Context(), other.AccessToken); err != nil {
		t.Fatalf("another person's session was cut: %v", err)
	}
	if status, _ := e.bearer(http.MethodDelete, nativeapi.DevicesPath+"/"+agent.DeviceID, app.AccessToken); status != http.StatusNoContent {
		t.Fatalf("revoke = %d", status)
	}
	if _, err := e.agentValidator().Authenticate(t.Context(), agent.AccessToken); !errors.Is(err, auth.ErrDeviceRevoked) {
		t.Fatalf("the next call = %v", err)
	}
}
