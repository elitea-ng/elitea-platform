package adminaccess_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	registry "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	console "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

// The six built-in roles that declare a set, each held alone by one user.
var personas = []string{
	registry.RoleSuperAdmin, registry.RoleAdmin, registry.RoleLLMManager,
	registry.RoleProjectAdministrator, registry.RoleSecurityAuditor, registry.RoleEmergencyAccess,
}

// directory is a fake database: users hold roles, roles hold permissions.
type directory struct {
	users map[objectids.UserID][]string
	roles map[string][]string
	// builtIn marks the seeded roles, with their marker.
	builtIn map[string]string
	err     error
}

func newDirectory() *directory {
	d := &directory{users: map[objectids.UserID][]string{}, roles: map[string][]string{}, builtIn: map[string]string{}}
	for _, role := range registry.BuiltInRoles() {
		d.builtIn[role.Name] = string(role.Marker)
		d.roles[role.Name] = role.Set()
	}
	return d
}

func (d *directory) role(name string) console.Role {
	marker, ok := d.builtIn[name]
	return console.Role{Name: name, BuiltIn: ok, Marker: marker}
}

func (d *directory) HeldRoles(_ context.Context, userID objectids.UserID) ([]console.Role, error) {
	if d.err != nil {
		return nil, d.err
	}
	var roles []console.Role
	for _, name := range d.users[userID] {
		roles = append(roles, d.role(name))
	}
	return roles, nil
}

func (d *directory) GrantingRoles(_ context.Context, names []string) ([]console.GrantingRole, error) {
	if d.err != nil {
		return nil, d.err
	}
	var out []console.GrantingRole
	for name, set := range d.roles {
		var held []string
		for _, permission := range set {
			if slices.Contains(names, permission) {
				held = append(held, permission)
			}
		}
		if len(held) > 0 {
			out = append(out, console.GrantingRole{Role: d.role(name), Permissions: held})
		}
	}
	return out, nil
}

// ResolvePermissions answers the union of the user's role sets.
func (d *directory) ResolvePermissions(_ context.Context, user auth.User, mode, _ string) (auth.PermissionResolution, error) {
	if mode != auth.PermissionModeAdministration {
		return auth.PermissionResolution{}, errors.New("unexpected mode " + mode)
	}
	var id objectids.UserID
	for candidate := range d.users {
		if user.UserID == itoa(candidate) {
			id = candidate
		}
	}
	if id == (objectids.UserID{}) {
		return auth.PermissionResolution{}, auth.ErrPermissionDenied
	}
	if user.CredentialKind == auth.CredentialKindToken {
		// A token whose admin_access is none acts with no role and no name.
		return auth.PermissionResolution{UserID: id}, nil
	}
	var permissions []string
	for _, role := range d.users[id] {
		permissions = append(permissions, d.roles[role]...)
	}
	return auth.PermissionResolution{
		UserID: id, Permissions: permissions, Roles: slices.Clone(d.users[id]),
		ElevationSessionRef: user.Credential().ElevationSessionRef(),
	}, nil
}

func itoa(n objectids.UserID) string { return n.String() }

func serve(t *testing.T, h *console.Handler, user *auth.User, path string) *httptest.ResponseRecorder {
	t.Helper()
	r := chi.NewRouter()
	h.Register(r)
	req := httptest.NewRequest(http.MethodGet, path, nil)
	if user != nil {
		req = req.WithContext(auth.ContextWithUser(req.Context(), *user))
	}
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

func session(id objectids.UserID) *auth.User {
	return &auth.User{ID: itoa(id), UserID: itoa(id), CredentialKind: auth.CredentialKindSession}
}

func golden(t *testing.T, name string, got []byte) {
	t.Helper()
	goldenIn(t, "console", name, got)
}

// goldenIn compares got with testdata/<dir>/<name>.golden.json.
func goldenIn(t *testing.T, dir, name string, got []byte) {
	t.Helper()
	var indented bytes.Buffer
	if err := json.Indent(&indented, got, "", "  "); err != nil {
		t.Fatalf("indent: %v (%s)", err, got)
	}
	path := filepath.Join("testdata", dir, name+".golden.json")
	if os.Getenv("UPDATE_GOLDEN") != "" {
		if err := os.WriteFile(path, indented.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v (regenerate with UPDATE_GOLDEN=1)", path, err)
	}
	if !bytes.Equal(indented.Bytes(), want) {
		t.Errorf("%s drifted (regenerate with UPDATE_GOLDEN=1 and review):\n%s", path, indented.String())
	}
}

// TestConsoleDocumentPerBuiltInRole: one golden document per built-in role
// held alone.
func TestConsoleDocumentPerBuiltInRole(t *testing.T) {
	t.Parallel()
	for i, persona := range personas {
		t.Run(persona, func(t *testing.T) {
			t.Parallel()
			d := newDirectory()
			id := objectids.UserIDFromTestNumber(uint64(100 + i))
			d.users[id] = []string{persona}
			rec := serve(t, console.NewHandler(d, d, nil), session(id), "/capabilities")
			if rec.Code != http.StatusOK {
				t.Fatalf("status %d: %s", rec.Code, rec.Body)
			}
			if got := rec.Header().Get("Cache-Control"); got != "no-store" {
				t.Errorf("Cache-Control %q, want no-store", got)
			}
			body := rec.Body.Bytes()
			for _, name := range registry.Names() {
				if bytes.Contains(body, []byte(`"`+name+`"`)) {
					t.Errorf("the document names the permission %q", name)
				}
			}
			golden(t, persona, body)
		})
	}
}

// TestConsoleDocumentOfTheIdentitySettingsHalf: a custom role that holds
// only identity.sso.settings.manage opens Identity providers and SCIM at
// write and nothing else, and not the Identity trust item (R3.6): the web
// console reads this golden to lock the trust controls.
func TestConsoleDocumentOfTheIdentitySettingsHalf(t *testing.T) {
	t.Parallel()
	d := newDirectory()
	d.roles["identity_settings"] = []string{registry.IdentitySSOSettingsManage}
	d.users[objectids.UserIDFromTestNumber(300)] = []string{"identity_settings"}
	rec := serve(t, console.NewHandler(d, d, nil), session(objectids.UserIDFromTestNumber(300)), "/capabilities")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	doc := decode(t, rec)
	var opened []string
	for _, area := range doc.Areas {
		for _, item := range area.Items {
			opened = append(opened, area.ID+"/"+item.ID+"="+item.Level)
		}
	}
	want := []string{"people_access/identity-providers=write", "people_access/scim=write"}
	if !slices.Equal(opened, want) {
		t.Errorf("opened %v, want %v", opened, want)
	}
	golden(t, "identity_settings", rec.Body.Bytes())
}

type document struct {
	Areas []struct {
		ID    string `json:"id"`
		Items []struct {
			ID    string `json:"id"`
			Level string `json:"level"`
		} `json:"items"`
	} `json:"areas"`
	Roles []struct {
		Name string `json:"name"`
	} `json:"roles"`
	Elevation *json.RawMessage `json:"elevation"`
}

func decode(t *testing.T, rec *httptest.ResponseRecorder) document {
	t.Helper()
	var doc document
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
		t.Fatalf("decode: %v (%s)", err, rec.Body)
	}
	return doc
}

func items(doc document) map[string]string {
	out := map[string]string{}
	for _, area := range doc.Areas {
		for _, item := range area.Items {
			out[item.ID] = item.Level
		}
	}
	return out
}

func TestConsoleLeavesOutAnItemWhosePermissionsTheCallerLacks(t *testing.T) {
	t.Parallel()
	d := newDirectory()
	d.roles["secrets_reader"] = []string{registry.ConfigurationSecretsSecretView}
	d.users[objectids.UserIDFromTestNumber(7)] = []string{"secrets_reader"}
	doc := decode(t, serve(t, console.NewHandler(d, d, nil), session(objectids.UserIDFromTestNumber(7)), "/capabilities"))
	got := items(doc)
	if len(got) != 1 || got["secrets"] != "read" {
		t.Errorf("items: got %v, want only secrets at read", got)
	}
	if len(doc.Areas) != 1 || doc.Areas[0].ID != string(registry.AreaPlatform) {
		t.Errorf("areas: got %+v, want only platform", doc.Areas)
	}
	if len(doc.Roles) != 1 || doc.Roles[0].Name != "secrets_reader" {
		t.Errorf("roles: got %+v, want the custom role", doc.Roles)
	}
}

func TestConsoleWithNoAdministrationPermissionAnswersNoArea(t *testing.T) {
	t.Parallel()
	d := newDirectory()
	d.users[objectids.UserIDFromTestNumber(8)] = nil // signed in, no administration role
	for name, user := range map[string]*auth.User{
		"no role":         session(objectids.UserIDFromTestNumber(8)),
		"refused":         session(objectids.UserIDFromTestNumber(9)), // the resolver refuses an unknown principal
		"native with one": {ID: objectids.UserIDFromTestNumber(10).String(), UserID: objectids.UserIDFromTestNumber(10).String(), CredentialKind: auth.CredentialKindNative},
	} {
		if name == "native with one" {
			d.users[objectids.UserIDFromTestNumber(10)] = []string{registry.RoleAdmin}
		}
		rec := serve(t, console.NewHandler(d, d, nil), user, "/capabilities")
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status %d, want 200", name, rec.Code)
		}
		doc := decode(t, rec)
		if len(doc.Areas) != 0 || doc.Elevation != nil {
			t.Errorf("%s: got %+v, want no area and no elevation", name, doc)
		}
		if !strings.Contains(rec.Body.String(), `"areas":[]`) {
			t.Errorf("%s: areas must be an empty list, not absent: %s", name, rec.Body)
		}
	}
}

// TestConsoleListsTheRolesTheResolutionActedWith: the roles half and the
// areas half come from one resolution. A token that acts with no role must
// not list its owner's, and a native session is answered before any
// resolution (a failing resolver would otherwise turn it into a 500).
func TestConsoleListsTheRolesTheResolutionActedWith(t *testing.T) {
	t.Parallel()
	d := newDirectory()
	d.users[objectids.UserIDFromTestNumber(13)] = []string{registry.RoleSuperAdmin}

	token := &auth.User{ID: objectids.UserIDFromTestNumber(13).String(), UserID: objectids.UserIDFromTestNumber(13).String(), CredentialKind: auth.CredentialKindToken}
	doc := decode(t, serve(t, console.NewHandler(d, d, nil), token, "/capabilities"))
	if len(doc.Areas) != 0 || len(doc.Roles) != 0 {
		t.Errorf("a token acting with no role: got %+v, want no area and no role", doc)
	}

	native := &auth.User{ID: objectids.UserIDFromTestNumber(13).String(), UserID: objectids.UserIDFromTestNumber(13).String(), CredentialKind: auth.CredentialKindNative}
	rec := serve(t, console.NewHandler(failingResolver{}, d, nil), native, "/capabilities")
	if rec.Code != http.StatusOK {
		t.Fatalf("native session: status %d, want 200 without resolving", rec.Code)
	}
	if doc := decode(t, rec); len(doc.Areas) != 0 || len(doc.Roles) != 0 || doc.Elevation != nil {
		t.Errorf("native session: got %+v, want an empty document", doc)
	}

	if doc := decode(t, serve(t, console.NewHandler(d, d, nil), session(objectids.UserIDFromTestNumber(13)), "/capabilities")); len(doc.Roles) != 1 {
		t.Errorf("the session of the same owner: got roles %+v, want its one role", doc.Roles)
	}
}

func TestConsoleFailureIsNotAnEmptyDocument(t *testing.T) {
	t.Parallel()
	d := newDirectory()
	d.users[objectids.UserIDFromTestNumber(11)] = []string{registry.RoleAdmin}
	d.err = errors.New("pool exhausted")
	if rec := serve(t, console.NewHandler(d, d, nil), session(objectids.UserIDFromTestNumber(11)), "/capabilities"); rec.Code != http.StatusInternalServerError {
		t.Errorf("a failed role read: status %d, want 500", rec.Code)
	}
	failing := failingResolver{}
	if rec := serve(t, console.NewHandler(failing, d, nil), session(objectids.UserIDFromTestNumber(11)), "/capabilities"); rec.Code != http.StatusInternalServerError {
		t.Errorf("a failed resolution: status %d, want 500", rec.Code)
	}
	if rec := serve(t, console.NewHandler(d, d, nil), nil, "/capabilities"); rec.Code != http.StatusUnauthorized {
		t.Errorf("no principal: status %d, want 401", rec.Code)
	}
	if rec := serve(t, console.NewHandler(nil, nil, nil), session(objectids.UserIDFromTestNumber(11)), "/capabilities"); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("not configured: status %d, want 503", rec.Code)
	}
}

type failingResolver struct{}

func (failingResolver) ResolvePermissions(context.Context, auth.User, string, string) (auth.PermissionResolution, error) {
	return auth.PermissionResolution{}, errors.New("query timeout")
}

func TestConsoleElevationComesFromTheReader(t *testing.T) {
	t.Parallel()
	d := newDirectory()
	d.users[objectids.UserIDFromTestNumber(12)] = []string{registry.RoleEmergencyAccess}
	doc := decode(t, serve(t, console.NewHandler(d, d, nil), session(objectids.UserIDFromTestNumber(12)), "/capabilities"))
	if doc.Elevation != nil {
		t.Errorf("elevation: got %s, want null until the ledger ships", *doc.Elevation)
	}
}

// TestConsoleItemNamesTheGrantingRolesAndNoPerson: an item the caller cannot
// open answers the roles that grant it, by role name only.
func TestConsoleItemNamesTheGrantingRolesAndNoPerson(t *testing.T) {
	t.Parallel()
	d := newDirectory()
	d.roles["budget_reader"] = []string{registry.ModelsAdminProjectBudgetsView}
	d.users[objectids.UserIDFromTestNumber(13)] = []string{registry.RoleEmergencyAccess}
	d.users[objectids.UserIDFromTestNumber(14)] = []string{"budget_reader"}
	rec := serve(t, console.NewHandler(d, d, nil), session(objectids.UserIDFromTestNumber(13)), "/capabilities/items/budgets-alerts")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	if strings.Contains(rec.Body.String(), "@") {
		t.Errorf("the item names an e-mail address: %s", rec.Body)
	}
	golden(t, "item-budgets-alerts", rec.Body.Bytes())

	var item struct {
		GrantingRoles []struct {
			Name  string `json:"name"`
			Level string `json:"level"`
		} `json:"granting_roles"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &item); err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, role := range item.GrantingRoles {
		names = append(names, role.Name+":"+role.Level)
	}
	want := []string{"super_admin:write", "admin:write", "llm_manager:write", "project_administrator:read", "budget_reader:read"}
	if !slices.Equal(names, want) {
		t.Errorf("granting roles: got %q, want %q", names, want)
	}
}

// TestConsoleItemAccessGolden: the roles that open the Access item, which ships
// in R3.6. The web console's temporary Roles link (R3.4a, issue 2534) shows for
// a caller holding one of them, and its tests read this golden, so a change in
// which built-in roles open the item reaches them.
func TestConsoleItemAccessGolden(t *testing.T) {
	t.Parallel()
	d := newDirectory()
	d.users[objectids.UserIDFromTestNumber(16)] = nil
	rec := serve(t, console.NewHandler(d, d, nil), session(objectids.UserIDFromTestNumber(16)), "/capabilities/items/access")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	golden(t, "item-access", rec.Body.Bytes())
}

func TestConsoleItemUnknownAndUnavailable(t *testing.T) {
	t.Parallel()
	d := newDirectory()
	d.users[objectids.UserIDFromTestNumber(15)] = nil
	if rec := serve(t, console.NewHandler(d, d, nil), session(objectids.UserIDFromTestNumber(15)), "/capabilities/items/no-such-item"); rec.Code != http.StatusNotFound {
		t.Errorf("unknown item: status %d, want 404", rec.Code)
	}
	rec := serve(t, console.NewHandler(d, d, nil), session(objectids.UserIDFromTestNumber(15)), "/capabilities/items/project-settings")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"available":false`) {
		t.Errorf("an item that ships later: status %d, body %s; want 200 with available false", rec.Code, rec.Body)
	}
	// The legacy `system` role is never assigned, so it is never named.
	d.roles[registry.RoleSystem] = []string{registry.RetentionManage}
	rec = serve(t, console.NewHandler(d, d, nil), session(objectids.UserIDFromTestNumber(15)), "/capabilities/items/data-retention")
	if strings.Contains(rec.Body.String(), `"system"`) {
		t.Errorf("the unassignable role is named: %s", rec.Body)
	}
	if rec := serve(t, console.NewHandler(d, d, nil), nil, "/capabilities/items/users"); rec.Code != http.StatusUnauthorized {
		t.Errorf("no principal: status %d, want 401", rec.Code)
	}
}

// TestConsoleCarriesNoNavigationSwitch (R4.9, issue 2623): the six areas
// are the only navigation, so the document carries no switch between two.
func TestConsoleCarriesNoNavigationSwitch(t *testing.T) {
	t.Parallel()
	d := newDirectory()
	d.users[objectids.UserIDFromTestNumber(21)] = []string{registry.RoleAdmin}
	d.users[objectids.UserIDFromTestNumber(22)] = nil
	for _, user := range []objectids.UserID{objectids.UserIDFromTestNumber(21), objectids.UserIDFromTestNumber(22)} {
		rec := serve(t, console.NewHandler(d, d, nil), session(user), "/capabilities")
		if rec.Code != http.StatusOK {
			t.Fatalf("user %s: status %d", user, rec.Code)
		}
		var raw map[string]json.RawMessage
		if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
			t.Fatalf("user %s: decode: %v", user, err)
		}
		if _, ok := raw["admin_console_areas"]; ok {
			t.Errorf("user %s: the document still carries admin_console_areas: %s", user, rec.Body)
		}
	}
}

// The spec's enum of AdminConsoleDocument.actions is the action table: the
// console types its controls from the enum, so an action the table adds or
// drops without the spec would be a control keyed on nothing.
func TestConsoleActionsEnumMatchesTheTable(t *testing.T) {
	t.Parallel()
	spec, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "api", "openapi", "v2.yaml"))
	if err != nil {
		t.Fatalf("read the spec: %v", err)
	}
	source := string(spec)
	start := strings.Index(source, "internal/adminaccess/console_actions.go")
	if start < 0 {
		t.Fatal("the spec no longer describes AdminConsoleDocument.actions")
	}
	rest := source[start:]
	open := strings.Index(rest, "enum: [")
	end := strings.Index(rest[open:], "]")
	if open < 0 || end < 0 {
		t.Fatal("AdminConsoleDocument.actions has no enum")
	}
	var enum []string
	for _, id := range strings.Split(rest[open+len("enum: ["):open+end], ",") {
		enum = append(enum, strings.TrimSpace(id))
	}
	var table []string
	for _, action := range registry.ConsoleActions() {
		table = append(table, action.ID)
	}
	if !slices.Equal(enum, table) {
		t.Errorf("the spec's action enum %v differs from the table %v", enum, table)
	}
}

// ledger is a fake elevation ledger: one active elevation per (person,
// session), as elitea_auth.admin_elevations binds it.
type ledgerKey struct {
	person  objectids.UserID
	session int64
}

type ledger map[ledgerKey]console.Elevation

func (l ledger) ActiveElevation(_ context.Context, userID objectids.UserID, sessionRef int64, now time.Time) (*console.Elevation, error) {
	elevation, ok := l[ledgerKey{userID, sessionRef}]
	if !ok || !now.Before(elevation.ExpiresAt) {
		return nil, nil
	}
	return &elevation, nil
}

// TestConsoleDocumentCarriesTheActiveElevationOfTheSession (R3.10a, issue
// 2541): with an active elevation in the ledger the document carries its
// level, its expiry and the server's time; another session of the same
// person, a token of the person and an elevation past its expiry carry none.
func TestConsoleDocumentCarriesTheActiveElevationOfTheSession(t *testing.T) {
	t.Parallel()
	d := newDirectory()
	d.users[objectids.UserIDFromTestNumber(21)] = []string{registry.RoleEmergencyAccess}
	now := time.Date(2026, 11, 25, 10, 8, 0, 0, time.UTC)
	elevations := ledger{
		{objectids.UserIDFromTestNumber(21), 4001}: {ID: "0193a1c4-7a5e-7cc1-9a51-2f0e8c1d4b6a", Level: registry.ElevationLevelAdmin, ExpiresAt: now.Add(time.Hour)},
		{objectids.UserIDFromTestNumber(21), 4002}: {ID: "0193a1c4-7a5e-7cc1-9a51-2f0e8c1d4b6b", Level: registry.ElevationLevelAdmin, ExpiresAt: now},
	}
	h := console.NewHandler(d, d, elevations).WithClock(func() time.Time { return now })
	inSession := func(ref int64) *auth.User {
		user := session(objectids.UserIDFromTestNumber(21))
		user.BrowserSessionRef = ref
		return user
	}

	rec := serve(t, h, inSession(4001), "/capabilities")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	golden(t, "elevated", rec.Body.Bytes())

	for name, user := range map[string]*auth.User{
		"another session of the same person": inSession(4003),
		"an elevation past its expiry":       inSession(4002),
		"a token of the same person": {
			ID: objectids.UserIDFromTestNumber(21).String(), UserID: objectids.UserIDFromTestNumber(21).String(), CredentialKind: auth.CredentialKindToken, BrowserSessionRef: 4001,
		},
	} {
		if doc := decode(t, serve(t, h, user, "/capabilities")); doc.Elevation != nil {
			t.Errorf("%s: elevation %s, want null", name, *doc.Elevation)
		}
	}
}

// A sealed session cannot call the elevation routes, so its document does not
// offer the four break-glass actions whose controls call them, and nothing
// else changes: every other action is the same as for a browser session of
// the same roles.
func TestConsoleDoesNotOfferASealedSessionTheActionsOfTheElevationRoutes(t *testing.T) {
	t.Parallel()
	d := newDirectory()
	id := objectids.UserIDFromTestNumber(150)
	d.users[id] = []string{registry.RoleSuperAdmin}
	actionsOf := func(user *auth.User) []string {
		rec := serve(t, console.NewHandler(d, d, nil), user, "/capabilities")
		if rec.Code != http.StatusOK {
			t.Fatalf("status %d: %s", rec.Code, rec.Body)
		}
		var body struct {
			Actions []string `json:"actions"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		return body.Actions
	}
	breakGlass := []string{"break_glass_approve", "break_glass_manage", "break_glass_request", "break_glass_review"}
	ordinary := actionsOf(session(id))
	for _, action := range breakGlass {
		if !slices.Contains(ordinary, action) {
			t.Fatalf("premise: a browser session of the super administrator lacks %s: %v", action, ordinary)
		}
	}
	sealed := actionsOf(&auth.User{ID: itoa(id), UserID: itoa(id), CredentialKind: auth.CredentialKindSealed, BrowserSessionRef: 5})
	for _, action := range breakGlass {
		if slices.Contains(sealed, action) {
			t.Errorf("a sealed session is offered %s", action)
		}
	}
	want := slices.DeleteFunc(slices.Clone(ordinary), func(a string) bool { return slices.Contains(breakGlass, a) })
	if !slices.Equal(sealed, want) {
		t.Errorf("sealed actions %v, want the browser session's without the break-glass ones: %v", sealed, want)
	}
}
