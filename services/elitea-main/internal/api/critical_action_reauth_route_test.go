package api_test

// Recent authentication for critical actions, through the router (ADR-0059
// R4.1, issue 2547). A browser session (here a Form session, whose password
// entry is a proven authentication time) of a person whose standing roles
// open every administration action reaches every entry of the action table:
//
//   - a critical entry from a sign-in older than the limit answers 401
//     `reauthentication_required`, with the limit and the sign-in that renews
//     the session in the headers;
//   - the same request from a fresh sign-in passes the check (the handler
//     answers what it answers without a database);
//   - an entry that is not critical is never asked;
//   - a sealed session is exempt on the entries a sealed elevation exists to
//     do (`sealed`), and asked, with no sign-in to offer, on its other
//     critical actions that an elevation may do (a `deny` entry is the
//     elevation rule's 403 first).

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	apimw "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth/browsersession"
)

type reauthAnswer struct {
	status int
	code   string
	maxAge string
	method string
}

func (a reauthAnswer) asked() bool {
	return a.status == http.StatusUnauthorized && a.code == apimw.CodeReauthenticationRequired
}

func sendSignedIn(t *testing.T, e elevationRouter, scenario elevationScenario, signedIn time.Time,
	method, path, body string,
) reauthAnswer {
	t.Helper()
	if body == "" {
		body = "{}"
	}
	ctx := context.WithValue(context.WithValue(context.Background(), scenarioKey{}, scenario), signedInKey{}, signedIn)
	request := httptest.NewRequestWithContext(ctx, method, path, strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Sec-Fetch-Site", "same-origin")
	if scenario.sealed {
		request.AddCookie(&http.Cookie{Name: browsersession.SealedCookieName, Value: "s1.sealed-elevation-test-0123456789abcdefghij"})
	} else {
		request.AddCookie(&http.Cookie{Name: elevationTestFormCookie, Value: "1"})
	}
	w := httptest.NewRecorder()
	e.handler.ServeHTTP(w, request)
	var decoded struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &decoded)
	return reauthAnswer{
		status: w.Code,
		code:   decoded.Error.Code,
		maxAge: w.Header().Get(apimw.HeaderReauthenticationMaxAge),
		method: w.Header().Get(apimw.HeaderReauthenticationMethod),
	}
}

// standingSuperAdmin opens every administration action by a standing role:
// no elevation takes part, so only the recent-authentication check decides.
func standingSuperAdmin(t *testing.T) elevationScenario {
	t.Helper()
	role, ok := adminaccess.LookupBuiltInRole(adminaccess.ElevationLevelSuperAdmin)
	if !ok {
		t.Fatal("no super_admin role")
	}
	return elevationScenario{standing: role.Set()}
}

func TestACriticalActionFromAnOldSignInAsksForARecentOne(t *testing.T) {
	router := newElevationRouter(t)
	scenario := standingSuperAdmin(t)
	old := time.Now().Add(-browsersession.DefaultReauthenticationMaxAge - time.Minute)
	fresh := time.Now().Add(-time.Minute)
	critical := 0
	for _, entry := range adminaccess.ActionTable().Entries() {
		path, body := entryRequest(entry)
		stale := sendSignedIn(t, router, scenario, old, entry.Method, path, body)
		if entry.Danger != adminaccess.DangerCritical {
			// A route that also carries a critical outcome the request alone
			// cannot tell apart asks too (the closed failure).
			if stale.asked() && !routeHasCriticalOutcome(entry) {
				t.Errorf("%s is not critical and asked for a recent sign-in", entry.Key())
			}
			continue
		}
		critical++
		if !stale.asked() {
			t.Errorf("%s from an old sign-in = %d %q, want 401 %s", entry.Key(), stale.status, stale.code,
				apimw.CodeReauthenticationRequired)
			continue
		}
		if want := "900"; stale.maxAge != want {
			t.Errorf("%s: max-age header %q, want %q", entry.Key(), stale.maxAge, want)
		}
		if stale.method != browsersession.ProviderForm {
			t.Errorf("%s: method header %q, want %q", entry.Key(), stale.method, browsersession.ProviderForm)
		}
		if again := sendSignedIn(t, router, scenario, fresh, entry.Method, path, body); again.asked() {
			t.Errorf("%s from a fresh sign-in still asked for one", entry.Key())
		}
	}
	if critical == 0 {
		t.Fatal("no critical entry was driven")
	}
}

// routeHasCriticalOutcome reports a non-critical entry whose route carries a
// critical entry of the same classifier: the request alone may not tell them
// apart, and then it asks.
func routeHasCriticalOutcome(entry adminaccess.Action) bool {
	if entry.Classifier == "" {
		return false
	}
	for _, other := range adminaccess.ActionTable().Entries() {
		if other.Method == entry.Method && other.Pattern == entry.Pattern && other.Danger == adminaccess.DangerCritical {
			return true
		}
	}
	return false
}

// The same route with a harmless and a critical action: only the critical one
// asks (POST /admin/auth_users/{mode}, delete against set_admin_role).
func TestOnlyTheCriticalActionOfARouteAsks(t *testing.T) {
	router := newElevationRouter(t)
	old := time.Now().Add(-time.Hour)
	const path = "/api/v2/admin/auth_users/administration"
	if answer := sendSignedIn(t, router, standingSuperAdmin(t), old, http.MethodPost, path,
		`{"action":"delete","users":[{"id":2}]}`); answer.asked() {
		t.Error("a user delete asked for a recent sign-in")
	}
	if answer := sendSignedIn(t, router, standingSuperAdmin(t), old, http.MethodPost, path,
		`{"action":"set_admin_role","user_id":"00000000-0000-0000-0000-000000000002","role_names":["admin"]}`); !answer.asked() {
		t.Errorf("set_admin_role = %d %q, want the recent sign-in asked", answer.status, answer.code)
	}
}

// A sealed session is the elevation itself: the trust repair entries
// (`sealed`) do not ask it, and its other critical actions ask with no
// sign-in to offer (no method header), because it has none.
func TestASealedSessionIsExemptOnSealedEntriesOnly(t *testing.T) {
	router := newElevationRouter(t)
	sealedEntries, other := 0, 0
	for _, entry := range adminaccess.ActionTable().Entries() {
		if entry.Danger != adminaccess.DangerCritical {
			continue
		}
		path, body := entryRequest(entry)
		answer := sendSignedIn(t, router, sealedSuperAdmin, time.Time{}, entry.Method, path, body)
		if entry.Elevation == adminaccess.ElevationSealed {
			sealedEntries++
			if answer.asked() {
				t.Errorf("sealed %s asked a sealed session for a recent sign-in", entry.Key())
			}
			continue
		}
		if entry.Classifier != "" || entry.Elevation == adminaccess.ElevationDeny {
			// A classified route may mix a sealed outcome with another
			// critical one (the request alone does not say which), and a
			// `deny` entry is refused by the elevation rule first (403).
			continue
		}
		other++
		if !answer.asked() {
			t.Errorf("%s under a sealed session = %d %q, want 401 %s", entry.Key(), answer.status, answer.code,
				apimw.CodeReauthenticationRequired)
			continue
		}
		if answer.method != "" {
			t.Errorf("%s under a sealed session named the sign-in %q, want none", entry.Key(), answer.method)
		}
	}
	if sealedEntries == 0 || other == 0 {
		t.Fatalf("drove %d sealed and %d other critical entries: the test proves nothing", sealedEntries, other)
	}
}
