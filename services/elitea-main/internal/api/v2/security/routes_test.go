package security

// The notification routes API (ADR-0058 E5.6d, issue 2673) over an
// in-memory service that refuses what notify.RouteManager refuses (the
// route's own validation, and the floor check notify.CheckFloorRoute): the
// reads need security.signals.view, the writes security.signals.manage
// (view alone is 403); CRUD works; deleting the default route, or
// narrowing it for floor types, is refused with 409; widening it is
// accepted; the admin audit row names the route and never a recipient.
// The transaction, the config.changed event and platform.control_disabled
// are notify/manage_postgres_integration_test.go.

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/notify"
)

// fakeRoutes is an in-memory route store with the manager's refusals.
type fakeRoutes struct {
	routes  []notify.Route
	next    uint64
	authors []objectids.UserID
}

func newFakeRoutes() *fakeRoutes {
	hour := notify.DefaultDigestHourUTC
	return &fakeRoutes{next: 2, routes: []notify.Route{{
		ID: objectids.V4FromTestNumber[objectids.ObjectID](1), Name: "Default security route", Enabled: true, IsDefault: true,
		MinSeverity: securitysignal.SeverityHigh, MinConfidence: securitysignal.ConfidenceMedium,
		Categories: []string{}, ProjectIDs: []objectids.ProjectID{}, IncludeFloorTypes: true, IncludeDerived: true,
		Recipients: notify.Recipients{Kind: notify.RecipientPermission, Permission: "security.signals.view"},
		Channels:   []notify.Channel{notify.ChannelBell, notify.ChannelEmail}, RateCapPerHour: 20, DigestHourUTC: &hour,
	}}}
}

func (f *fakeRoutes) find(id objectids.ObjectID) (int, bool) {
	for i, r := range f.routes {
		if r.ID == id {
			return i, true
		}
	}
	return 0, false
}

func (f *fakeRoutes) List(context.Context) ([]notify.Route, error) { return f.routes, nil }

func (f *fakeRoutes) Get(_ context.Context, id objectids.ObjectID) (notify.Route, error) {
	i, ok := f.find(id)
	if !ok {
		return notify.Route{}, notify.ErrRouteNotFound
	}
	return f.routes[i], nil
}

func (f *fakeRoutes) Create(_ context.Context, r notify.Route, author objectids.UserID) (notify.Route, error) {
	if err := notify.CheckFloorRoute(nil, &r); err != nil {
		return notify.Route{}, err
	}
	if err := r.Validate(); err != nil {
		return notify.Route{}, err
	}
	r.ID, f.next = objectids.V4FromTestNumber[objectids.ObjectID](f.next), f.next+1
	f.routes, f.authors = append(f.routes, r), append(f.authors, author)
	return r, nil
}

func (f *fakeRoutes) Update(_ context.Context, r notify.Route, author objectids.UserID) (notify.Route, error) {
	i, ok := f.find(r.ID)
	if !ok {
		return notify.Route{}, notify.ErrRouteNotFound
	}
	r.IsDefault = f.routes[i].IsDefault
	if err := notify.CheckFloorRoute(&f.routes[i], &r); err != nil {
		return notify.Route{}, err
	}
	if err := r.Validate(); err != nil {
		return notify.Route{}, err
	}
	f.routes[i], f.authors = r, append(f.authors, author)
	return r, nil
}

func (f *fakeRoutes) Delete(_ context.Context, id objectids.ObjectID, author objectids.UserID) error {
	i, ok := f.find(id)
	if !ok {
		return notify.ErrRouteNotFound
	}
	if err := notify.CheckFloorRoute(&f.routes[i], nil); err != nil {
		return err
	}
	f.routes, f.authors = append(f.routes[:i], f.routes[i+1:]...), append(f.authors, author)
	return nil
}

func routesRouter(service RouteService) http.Handler {
	r := chi.NewRouter()
	NewRoutesHandler(service, holdsTestPermission(PermissionManage)).MountAdmin(r, gate(PermissionView), gate(PermissionManage))
	return r
}

const teamRoute = `{"name":"Security team","enabled":true,"min_severity":"medium","min_confidence":"high",` +
	`"categories":["access"],"project_ids":["00000000-0000-0000-0000-000000000012"],"include_platform":true,"include_floor_types":false,"include_derived":true,` +
	`"recipients":{"kind":"users","permission":null,"roles":[],"user_ids":["00000000-0000-0000-0000-000000000031","00000000-0000-0000-0000-000000000032"]},` +
	`"channels":["bell","email_digest"],"rate_cap_per_hour":5,"digest_hour_utc":6}`

// defaultRouteBody is the default route as the editor sends it, with
// changes.
func defaultRouteBody(change func(map[string]any)) string {
	body := map[string]any{
		"name": "Default security route", "enabled": true, "min_severity": "high", "min_confidence": "medium",
		"categories": []string{}, "project_ids": []string{}, "include_floor_types": true, "include_derived": true,
		"recipients": map[string]any{"kind": "permission", "permission": "security.signals.view", "roles": []string{}, "user_ids": []string{}},
		"channels":   []string{"bell", "email"}, "rate_cap_per_hour": 20, "digest_hour_utc": 8,
	}
	change(body)
	raw, _ := json.Marshal(body)
	return string(raw)
}

func TestRoutesAPIGates(t *testing.T) {
	h := routesRouter(newFakeRoutes())
	view, manage := []string{PermissionView}, []string{PermissionManage}
	for _, tc := range []struct {
		call ruleCall
		want int
	}{
		{ruleCall{method: http.MethodGet, path: AdminRoutesPath}, http.StatusForbidden},
		{ruleCall{method: http.MethodGet, path: AdminRoutesPath, permissions: view}, http.StatusOK},
		{ruleCall{method: http.MethodGet, path: AdminRoutesPath + "/" + objectids.V4FromTestNumber[objectids.ObjectID](1).String(), permissions: view}, http.StatusOK},
		{ruleCall{method: http.MethodPost, path: AdminRoutesPath, body: teamRoute, permissions: view, user: "00000000-0000-0000-0000-000000000007"}, http.StatusForbidden},
		{ruleCall{method: http.MethodPut, path: AdminRoutesPath + "/" + objectids.V4FromTestNumber[objectids.ObjectID](1).String(), body: defaultRouteBody(func(map[string]any) {}), permissions: view, user: "00000000-0000-0000-0000-000000000007"}, http.StatusForbidden},
		{ruleCall{method: http.MethodDelete, path: AdminRoutesPath + "/" + objectids.V4FromTestNumber[objectids.ObjectID](1).String(), permissions: view, user: "00000000-0000-0000-0000-000000000007"}, http.StatusForbidden},
		{ruleCall{method: http.MethodPost, path: AdminRoutesPath, body: teamRoute, permissions: manage, user: "00000000-0000-0000-0000-000000000007"}, http.StatusCreated},
	} {
		rec, _ := serveRule(t, h, tc.call)
		if rec.Code != tc.want {
			t.Errorf("%s %s with %v = %d, want %d (%s)", tc.call.method, tc.call.path, tc.call.permissions, rec.Code, tc.want, rec.Body)
		}
	}
}

func TestRoutesAPICreatesReadsUpdatesAndDeletesARoute(t *testing.T) {
	service := newFakeRoutes()
	h := routesRouter(service)
	manage, view := []string{PermissionManage}, []string{PermissionView}

	rec, annotation := serveRule(t, h, ruleCall{method: http.MethodPost, path: AdminRoutesPath, body: teamRoute, permissions: manage, user: "00000000-0000-0000-0000-000000000007"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create = %d (%s)", rec.Code, rec.Body)
	}
	var created RouteView
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if created.ID != objectids.V4FromTestNumber[objectids.ObjectID](2) || created.IsDefault || created.MinSeverity != "medium" || created.MinConfidence != "high" ||
		created.Recipients.Kind != "users" || len(created.Recipients.UserIDs) != 2 || created.RateCapPerHour != 5 ||
		created.DigestHourUTC != 6 || strings.Join(created.Channels, ",") != "bell,email_digest" ||
		strings.Join(created.Categories, ",") != "access" || len(created.ProjectIDs) != 1 || !created.IncludePlatform || created.IncludeFloorTypes {
		t.Fatalf("created %+v", created)
	}
	if annotation.Action != "security_signal_route.created" || annotation.EntityGUID == nil || annotation.EntityGUID.String() != created.ID.String() ||
		strings.Contains(annotation.EntityName, "31") || service.authors[0] != objectids.UserIDFromTestNumber(7) {
		t.Fatalf("annotation %+v authors %v", annotation, service.authors)
	}

	path := AdminRoutesPath + "/" + created.ID.String()
	rec, _ = serveRule(t, h, ruleCall{method: http.MethodGet, path: path, permissions: view})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"name":"Security team"`) {
		t.Fatalf("get = %d (%s)", rec.Code, rec.Body)
	}

	updated := strings.Replace(teamRoute, `"rate_cap_per_hour":5`, `"rate_cap_per_hour":50`, 1)
	rec, annotation = serveRule(t, h, ruleCall{method: http.MethodPut, path: path, body: updated, permissions: manage, user: "00000000-0000-0000-0000-000000000007"})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"rate_cap_per_hour":50`) ||
		annotation.Action != "security_signal_route.updated" {
		t.Fatalf("update = %d (%s) %+v", rec.Code, rec.Body, annotation)
	}

	rec, _ = serveRule(t, h, ruleCall{method: http.MethodGet, path: AdminRoutesPath, permissions: view})
	var list RouteList
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Routes) != 2 || !list.Routes[0].IsDefault || len(list.FloorTypes) == 0 {
		t.Fatalf("list %+v", list)
	}

	rec, annotation = serveRule(t, h, ruleCall{method: http.MethodDelete, path: path, permissions: manage, user: "00000000-0000-0000-0000-000000000007"})
	if rec.Code != http.StatusNoContent || annotation.Action != "security_signal_route.deleted" {
		t.Fatalf("delete = %d (%s) %+v", rec.Code, rec.Body, annotation)
	}
	rec, _ = serveRule(t, h, ruleCall{method: http.MethodGet, path: path, permissions: view})
	if rec.Code != http.StatusNotFound {
		t.Fatalf("get after delete = %d", rec.Code)
	}
}

func TestRoutesAPIRefusesUnroutingAFloorTypeAndAcceptsWidening(t *testing.T) {
	service := newFakeRoutes()
	h := routesRouter(service)
	manage := []string{PermissionManage}
	rec, _ := serveRule(t, h, ruleCall{method: http.MethodDelete, path: AdminRoutesPath + "/" + objectids.V4FromTestNumber[objectids.ObjectID](1).String(), permissions: manage, user: "00000000-0000-0000-0000-000000000007"})
	if rec.Code != http.StatusConflict {
		t.Fatalf("deleting the default route = %d, want 409 (%s)", rec.Code, rec.Body)
	}
	for name, change := range map[string]func(map[string]any){
		"floor types off": func(b map[string]any) { b["include_floor_types"] = false },
		"disabled":        func(b map[string]any) { b["enabled"] = false },
		"one project":     func(b map[string]any) { b["project_ids"] = []string{"00000000-0000-0000-0000-000000000012"} },
		"one category":    func(b map[string]any) { b["categories"] = []string{"access"} },
		"other holders": func(b map[string]any) {
			b["recipients"] = map[string]any{"kind": "users", "permission": nil, "roles": []string{}, "user_ids": []string{"00000000-0000-0000-0000-000000000031"}}
		},
	} {
		rec, _ := serveRule(t, h, ruleCall{method: http.MethodPut, path: AdminRoutesPath + "/" + objectids.V4FromTestNumber[objectids.ObjectID](1).String(), body: defaultRouteBody(change),
			permissions: manage, user: "00000000-0000-0000-0000-000000000007"})
		if rec.Code != http.StatusConflict {
			t.Errorf("%s: = %d, want 409 (%s)", name, rec.Code, rec.Body)
		}
	}
	if len(service.authors) != 0 {
		t.Fatalf("a refused change reached the store: %v", service.authors)
	}
	// Widening: a lower threshold, another channel, a higher cap.
	rec, _ = serveRule(t, h, ruleCall{method: http.MethodPut, path: AdminRoutesPath + "/" + objectids.V4FromTestNumber[objectids.ObjectID](1).String(), permissions: manage, user: "00000000-0000-0000-0000-000000000007",
		body: defaultRouteBody(func(b map[string]any) {
			b["min_severity"] = "medium"
			b["channels"] = []string{"bell", "email", "web_push"}
			b["rate_cap_per_hour"] = 40
		})})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"is_default":true`) {
		t.Fatalf("widening the default route = %d (%s)", rec.Code, rec.Body)
	}
}

func TestRoutesAPIRefusesABadBody(t *testing.T) {
	service := newFakeRoutes()
	h := routesRouter(service)
	manage := []string{PermissionManage}
	for _, body := range []string{
		`not json`, `{}`, `{"name":"x","enabled":true}`,
		strings.Replace(teamRoute, `"min_severity":"medium"`, `"min_severity":"urgent"`, 1),
		strings.Replace(teamRoute, `"channels":["bell","email_digest"]`, `"channels":["mobile_push"]`, 1),
		strings.Replace(teamRoute, `"rate_cap_per_hour":5`, `"rate_cap_per_hour":0`, 1),
		strings.Replace(teamRoute, `"name":"Security team"`, `"name":"Security team","is_default":true`, 1),
	} {
		rec, _ := serveRule(t, h, ruleCall{method: http.MethodPost, path: AdminRoutesPath, body: body, permissions: manage, user: "00000000-0000-0000-0000-000000000007"})
		if rec.Code != http.StatusBadRequest {
			t.Errorf("create %s = %d, want 400 (%s)", body, rec.Code, rec.Body)
		}
	}
	rec, _ := serveRule(t, h, ruleCall{method: http.MethodPost, path: AdminRoutesPath, body: teamRoute, permissions: manage})
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("a change with no user = %d, want 401", rec.Code)
	}
	rec, _ = serveRule(t, h, ruleCall{method: http.MethodPut, path: AdminRoutesPath + "/" + objectids.V4FromTestNumber[objectids.ObjectID](99).String(), body: teamRoute, permissions: manage, user: "00000000-0000-0000-0000-000000000007"})
	if rec.Code != http.StatusNotFound {
		t.Fatalf("an unknown route = %d, want 404", rec.Code)
	}
	if len(service.routes) != 1 {
		t.Fatalf("a refused body was stored: %+v", service.routes)
	}
}

func TestANilRouteServiceAnswers503(t *testing.T) {
	rec, _ := serveRule(t, routesRouter(nil), ruleCall{method: http.MethodGet, path: AdminRoutesPath,
		permissions: []string{PermissionView}})
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("nil service = %d, want 503", rec.Code)
	}
	var m *notify.RouteManager
	if NewRoutesHandler(m, nil).service != nil {
		t.Fatal("a typed nil manager is not treated as no service")
	}
}

// holdsTestPermission is the handler's permission check over the test's
// X-Test-Permissions header.
func holdsTestPermission(permission string) HoldsCentral {
	return func(r *http.Request, _ string) (bool, error) {
		return slices.Contains(strings.Split(r.Header.Get("X-Test-Permissions"), ","), permission), nil
	}
}

func TestARouteReaderSeesHowManyNamedRecipientsButNotWho(t *testing.T) {
	h := routesRouter(newFakeRoutes())
	rec, _ := serveRule(t, h, ruleCall{method: http.MethodPost, path: AdminRoutesPath, body: teamRoute,
		permissions: []string{PermissionManage}, user: "00000000-0000-0000-0000-000000000007"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create = %d (%s)", rec.Code, rec.Body)
	}
	for _, tc := range []struct {
		permissions []string
		wantIDs     int
	}{
		{[]string{PermissionView}, 0},
		{[]string{PermissionView, PermissionManage}, 2},
	} {
		for _, path := range []string{AdminRoutesPath, AdminRoutesPath + "/" + objectids.V4FromTestNumber[objectids.ObjectID](2).String()} {
			rec, _ := serveRule(t, h, ruleCall{method: http.MethodGet, path: path, permissions: tc.permissions})
			if rec.Code != http.StatusOK {
				t.Fatalf("GET %s with %v = %d", path, tc.permissions, rec.Code)
			}
			var team RouteView
			if path == AdminRoutesPath {
				var list RouteList
				if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
					t.Fatal(err)
				}
				team = list.Routes[1]
			} else if err := json.Unmarshal(rec.Body.Bytes(), &team); err != nil {
				t.Fatal(err)
			}
			if len(team.Recipients.UserIDs) != tc.wantIDs || team.Recipients.UserCount == nil || *team.Recipients.UserCount != 2 {
				t.Errorf("GET %s with %v: user_ids %v, user_count %v", path, tc.permissions, team.Recipients.UserIDs, team.Recipients.UserCount)
			}
		}
	}
}
