package authcomposition

// ADR-0058 E10.3b (issue 3290), the Form persona's counterpart of the web
// journey J29f: a real Form sign-in and sign-out through the routes the
// graph composes, against the migrated database, each give exactly one
// session audit event with the person once the lifecycle relay runs; a
// refused sign-in gives none. The E2E stack signs its personas in through
// OIDC only, so this is where the Form plane's events are driven end to end.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	browserapi "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/browserauth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth/browsersession"
)

// formSignIn runs begin and the credential POST through the graph's routes
// and answers the session cookie the browser holds afterwards.
func formSignIn(t *testing.T, graph *FormGraph, config Config, password string) *http.Cookie {
	t.Helper()
	beginResponse := httptest.NewRecorder()
	graph.Routes().ServeHTTP(beginResponse, formExchangeRequest(http.MethodGet, browserapi.LoginPath, nil))
	location, err := url.Parse(beginResponse.Header().Get("Location"))
	if beginResponse.Code != http.StatusFound || err != nil {
		t.Fatalf("begin = %d location=%q", beginResponse.Code, beginResponse.Header().Get("Location"))
	}
	target := location.Query().Get("target_to")
	preLogin := sessionCookie(beginResponse, config)
	if target == "" || preLogin == nil {
		t.Fatalf("begin set no transaction or session: location=%q", location)
	}
	form := url.Values{"target": {target}, "login": {"admin"}, "password": {password}}
	submit := formExchangeRequest(http.MethodPost, browserapi.FormAuthorizePath, strings.NewReader(form.Encode()))
	submit.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	submit.AddCookie(&http.Cookie{Name: preLogin.Name, Value: preLogin.Value})
	submitResponse := httptest.NewRecorder()
	graph.Routes().ServeHTTP(submitResponse, submit)
	if submitResponse.Code != http.StatusFound {
		t.Fatalf("credential POST = %d", submitResponse.Code)
	}
	if rotated := sessionCookie(submitResponse, config); rotated != nil {
		return rotated
	}
	return preLogin
}

func sessionCookie(response *httptest.ResponseRecorder, config Config) *http.Cookie {
	for _, cookie := range response.Result().Cookies() {
		if cookie.Name == config.Cookie.Name && cookie.Value != "" {
			return cookie
		}
	}
	return nil
}

func TestAFormSignInAndSignOutAreEachOneSessionEvent(t *testing.T) {
	pool := newFormSessionGraphPool(t)
	ctx := context.Background()
	config := writeMaterialFixture(t)
	graph, err := newFormGraph(ctx, config, FormGraphDependencies{PostgreSQL: pool, FormSignInEnabled: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	lifecycle, err := browsersession.NewLifecycle(pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	type event struct{ action, name string }
	read := func() []event {
		t.Helper()
		rows, err := pool.Query(ctx, `
			SELECT e.action, e.entity_name
			FROM centry.audit_events AS e
			JOIN auth_core__user AS u ON u.id = e.user_guid
			WHERE e.event_type = 'session' AND u.email = 'admin@example.test'
			ORDER BY e.id`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var got []event
		for rows.Next() {
			var e event
			if err := rows.Scan(&e.action, &e.name); err != nil {
				t.Fatal(err)
			}
			got = append(got, e)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return got
	}
	countAll := func() int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM centry.audit_events WHERE event_type = 'session'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	// A refused sign-in (a wrong password) authenticates no session, so the
	// relay has nothing to record.
	formSignIn(t, graph, config, "wrong password")
	if _, err := lifecycle.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if n := countAll(); n != 0 {
		t.Fatalf("session events after a refused sign-in = %d, want 0", n)
	}

	cookie := formSignIn(t, graph, config, "correct horse battery staple")
	if result, err := lifecycle.Pass(ctx); err != nil || result.Events != 1 {
		t.Fatalf("pass after the sign-in = %+v, %v; want 1 event", result, err)
	}
	if got := read(); len(got) != 1 || got[0] != (event{browsersession.AuditStart, "provider=form"}) {
		t.Fatalf("events after the sign-in = %+v, want one session.start provider=form", got)
	}

	logout := formExchangeRequest(http.MethodGet, browserapi.FormLogoutPath, nil)
	logout.AddCookie(&http.Cookie{Name: cookie.Name, Value: cookie.Value})
	logoutResponse := httptest.NewRecorder()
	graph.Routes().ServeHTTP(logoutResponse, logout)
	if logoutResponse.Code != http.StatusFound {
		t.Fatalf("logout = %d", logoutResponse.Code)
	}
	if result, err := lifecycle.Pass(ctx); err != nil || result.Events != 1 {
		t.Fatalf("pass after the sign-out = %+v, %v; want 1 event", result, err)
	}
	want := []event{{browsersession.AuditStart, "provider=form"}, {browsersession.AuditLogout, "provider=form"}}
	got := read()
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("events after the sign-out = %+v, want %+v", got, want)
	}
	if again, err := lifecycle.Pass(ctx); err != nil || again != (browsersession.LifecycleResult{}) {
		t.Fatalf("a further pass = %+v, %v; want nothing", again, err)
	}
	if n := countAll(); n != 2 {
		t.Fatalf("session events = %d, want 2", n)
	}

	// The cookie value never reaches the trail.
	var leaked int
	if err := pool.QueryRow(ctx, `
		SELECT count(*) FROM centry.audit_events AS e
		WHERE strpos(row_to_json(e)::text, $1) > 0`,
		strings.TrimPrefix(cookie.Value, browserapi.CookieValuePrefix)).Scan(&leaked); err != nil {
		t.Fatal(err)
	}
	if leaked != 0 {
		t.Fatal("an audit event holds the session cookie value")
	}
}
