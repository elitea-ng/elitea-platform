package api

// Where the two halves of the pipeline-trigger surface are MOUNTED.
//
// The package's own tests prove what each handler decides. This file proves the
// one thing only the router can be asked: the inbound call reaches its handler
// WITHOUT a session, and every settings route does not.
//
// It is worth its own file because the mistake it catches is invisible in both
// directions. An inbound route accidentally moved under the Auth group answers
// 401 to every webhook a customer configured, and the handler's own tests keep
// passing. A settings route accidentally moved ABOVE it serves a project's
// trigger credentials to anybody, and the handler's own tests keep passing
// then too.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	v2pipelinetriggers "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/pipelinetriggers"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

// pipelineTriggerRouter builds the production router with the trigger handler
// mounted and a validator that accepts NOTHING.
//
// The handler carries no pool, so any route that reaches it answers its own
// "not available on this deployment" 503. That 503 is the discriminator: the
// Auth middleware answers 401, so the two are told apart by status alone and no
// database is needed to tell them apart.
func pipelineTriggerRouter() http.Handler {
	return NewRouter(RouterConfig{
		AuthValidator:      testTokenValidator{user: auth.User{ID: "00000000-0000-0000-0000-000000000001"}},
		PrincipalValidator: testPrincipalValidator{},
		PipelineTriggers:   v2pipelinetriggers.NewHandler(nil),
	})
}

// oldAddressRefusal is the body of the one refusal of an old trigger address:
// the one an unknown webhook gets on the hooks route. The Auth middleware's 401
// has another body, so the body is what tells the two apart.
const oldAddressRefusal = `{"error":"this webhook cannot be used"}`

// TestAnOldTriggerAddressAnswersTheOneRefusalWithoutASession (ADR-0069, issue
// 4561). Every shape of an old address, with any method, answers the single
// refusal. It does no lookup (the handler here has no pool, and the answer is
// not the 503 of a handler that wanted one), it asks for no session, and it
// never falls through to the web app.
func TestAnOldTriggerAddressAnswersTheOneRefusalWithoutASession(t *testing.T) {
	router := pipelineTriggerRouter()
	for _, test := range []struct{ method, path string }{
		{http.MethodPost, "/api/v2/pipeline_trigger/7/abcdef"},
		{http.MethodPost, "/api/v2/pipeline_trigger/00000000-0000-0000-0000-000000000007/abcdef"},
		{http.MethodPost, "/api/v2/pipeline_trigger/7/abcdef/github"},
		{http.MethodPost, "/api/v2/pipeline_trigger/7/abcdef/github/more/segments"},
		{http.MethodPost, "/api/v2/pipeline_trigger/"},
		{http.MethodPost, "/api/v2/pipeline_trigger"},
		{http.MethodGet, "/api/v2/pipeline_trigger/7/abcdef"},
		{http.MethodPut, "/api/v2/pipeline_trigger/7/abcdef"},
		{http.MethodDelete, "/api/v2/pipeline_trigger/7/abcdef"},
		{http.MethodHead, "/api/v2/pipeline_trigger/7/abcdef"},
		{http.MethodOptions, "/api/v2/pipeline_trigger/7/abcdef"},
	} {
		t.Run(test.method+" "+test.path, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			router.ServeHTTP(recorder, httptest.NewRequest(test.method, test.path, strings.NewReader("{}")))
			if recorder.Code != http.StatusUnauthorized {
				t.Fatalf("status = %d, want the refusal 401; body = %s", recorder.Code, recorder.Body.String())
			}
			if test.method != http.MethodHead && strings.TrimSpace(recorder.Body.String()) != oldAddressRefusal {
				t.Fatalf("body = %s, want the refusal %s (not the answer of the Auth middleware, and not the web app)",
					recorder.Body.String(), oldAddressRefusal)
			}
		})
	}
}

// TestPipelineTriggerSettingsRoutesRequireASession is the other direction: the schedule routes sit under the Auth group.
func TestPipelineTriggerSettingsRoutesRequireASession(t *testing.T) {
	router := pipelineTriggerRouter()

	for _, test := range []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/api/v2/pipeline_triggers/prompt_lib/00000000-0000-0000-0000-000000000007/1"},
		{http.MethodGet, "/api/v2/pipeline_triggers/secret/prompt_lib/00000000-0000-0000-0000-000000000007/1"},
		{http.MethodPost, "/api/v2/pipeline_triggers/prompt_lib/00000000-0000-0000-0000-000000000007/1"},
		{http.MethodDelete, "/api/v2/pipeline_triggers/prompt_lib/00000000-0000-0000-0000-000000000007/1"},
		{http.MethodGet, "/api/v2/pipeline_schedules/prompt_lib/00000000-0000-0000-0000-000000000007/1"},
		{http.MethodPut, "/api/v2/pipeline_schedules/prompt_lib/00000000-0000-0000-0000-000000000007/1"},
		{http.MethodDelete, "/api/v2/pipeline_schedules/prompt_lib/00000000-0000-0000-0000-000000000007/1"},
	} {
		t.Run(test.method+" "+test.path, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			router.ServeHTTP(recorder, httptest.NewRequest(test.method, test.path, strings.NewReader("{}")))
			if recorder.Code != http.StatusUnauthorized {
				t.Fatalf("status = %d, want 401 — this route reads or writes a project's trigger "+
					"credentials and must sit under the Auth group; body = %s",
					recorder.Code, recorder.Body.String())
			}
		})
	}
}

// TestPipelineTriggerRoutesAreAbsentWhenTheHandlerIsNot.
//
// An unregistered route answers the group's own 404. A route registered with no
// runtime behind it answering 200 is the "the endpoint exists, nothing is
// wired" defect this repository keeps rediscovering (issues 128, 134, 136, 149),
// so the absence is asserted rather than assumed.
func TestPipelineTriggerRoutesAreAbsentWhenTheHandlerIsNot(t *testing.T) {
	router := NewRouter(RouterConfig{
		AuthValidator:      testTokenValidator{user: auth.User{ID: "00000000-0000-0000-0000-000000000001"}},
		PrincipalValidator: testPrincipalValidator{},
	})

	// WITH a credential. The /api/v2 group's documented ordering is that an
	// unknown path answers 404 to a caller who has one and 401 to a caller who
	// does not, so an anonymous probe here would report the Auth middleware
	// rather than the absence this test is about.
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, testAuthHeader(
		httptest.NewRequest(http.MethodPost, "/api/v2/pipeline_trigger/7/abcdef", strings.NewReader(""))))
	if recorder.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404 when no handler is composed; body = %s",
			recorder.Code, recorder.Body.String())
	}
}

// The inbound webhook route (ADR-0069) has the same two properties: it is
// reachable with no session, in both of its forms, and it is absent when no
// handler is composed.
func TestInboundWebhookIsReachableWithoutASession(t *testing.T) {
	router := pipelineTriggerRouter()
	for _, path := range []string{
		"/api/v2/hooks/6ba7b810-9dad-41d1-80b4-00c04fd430c8",
		"/api/v2/hooks/6ba7b810-9dad-41d1-80b4-00c04fd430c8/github",
	} {
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, path, strings.NewReader("")))
		if recorder.Code == http.StatusUnauthorized {
			t.Fatalf("%s answered 401 to a request with no session: the route is under the Auth group, "+
				"and its only credential is the secret of the webhook", path)
		}
		if recorder.Code != http.StatusServiceUnavailable {
			t.Fatalf("%s: status = %d, want 503 from the handler itself (no pool in this composition); body = %s",
				path, recorder.Code, recorder.Body.String())
		}
	}
}

func TestInboundWebhookRouteIsAbsentWhenTheHandlerIsNot(t *testing.T) {
	router := NewRouter(RouterConfig{
		AuthValidator:      testTokenValidator{user: auth.User{ID: "00000000-0000-0000-0000-000000000001"}},
		PrincipalValidator: testPrincipalValidator{},
	})
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, testAuthHeader(
		httptest.NewRequest(http.MethodPost, "/api/v2/hooks/6ba7b810-9dad-41d1-80b4-00c04fd430c8", strings.NewReader(""))))
	if recorder.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404 when no handler is composed; body = %s", recorder.Code, recorder.Body.String())
	}
}
