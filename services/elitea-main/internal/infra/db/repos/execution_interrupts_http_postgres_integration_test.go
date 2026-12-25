package repos

// The public decision API through the real route, the real RBAC resolver and
// the real ledger (Track M2 task 2). Requires ELITEA_TEST_DATABASE_URL.

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	apimw "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware/authtest"
	agentexecutionapi "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/agentexecution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/legacyrbac"
)

type interruptPrincipalValidator struct{}

func (interruptPrincipalValidator) ValidatePrincipal(_ context.Context, user auth.User) (auth.User, error) {
	return user, nil
}

func TestExecutionInterruptHTTPAgainstPostgres(t *testing.T) {
	h := newInterruptHarnessIn(t, auditedProject)
	response := h.newResponse()
	key := h.raise(response, "fanout-interrupt-card-v1.json")
	route, err := agentexecutionapi.NewCurrentExecutionInterruptRoute(h.repo,
		apimw.AuthConfig{PrincipalValidator: interruptPrincipalValidator{}, FormSessions: authtest.FormSessions{}},
		legacyrbac.NewPostgresResolver(h.pool))
	if err != nil {
		t.Fatal(err)
	}
	call := func(actor objectids.UserID, method string, path string, body []byte) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, bytes.NewReader(body))
		authtest.SignIn(req, actor.String())
		w := httptest.NewRecorder()
		route.ServeHTTP(w, req)
		return w
	}
	base := "/api/v2/elitea_core/task/prompt_lib/00000000-0000-4000-8000-000000000001/" + response + "/interrupts"
	decision := base + "/" + key + "/decision"
	tabA := []byte(`{"action":"approve","expected_revision":1,"request_id":"` + strings.Repeat("a1", 32) + `","value":""}`)
	tabB := []byte(`{"action":"block_with_comment","expected_revision":1,"request_id":"` + strings.Repeat("b2", 32) + `","value":"not now"}`)

	if w := call(interruptOwner, http.MethodGet, base, nil); w.Code != 200 || !strings.Contains(w.Body.String(), `"state":"PENDING"`) {
		t.Fatalf("GET before decision: %d %s", w.Code, w.Body.String())
	}
	// Refused callers change nothing: a member outside the conversation, a
	// member of another project, and the owner through another project.
	for name, attempt := range map[string]func() *httptest.ResponseRecorder{
		"outsider":      func() *httptest.ResponseRecorder { return call(interruptOutsider, http.MethodPost, decision, tabA) },
		"foreign actor": func() *httptest.ResponseRecorder { return call(interruptForeigner, http.MethodPost, decision, tabA) },
		"foreign project": func() *httptest.ResponseRecorder {
			return call(interruptOwner, http.MethodPost, strings.Replace(decision, "/prompt_lib/00000000-0000-4000-8000-000000000001/", "/prompt_lib/00000000-0000-0000-0000-000000000002/", 1), tabA)
		},
		"outsider list": func() *httptest.ResponseRecorder { return call(interruptOutsider, http.MethodGet, base, nil) },
	} {
		if w := attempt(); w.Code != http.StatusForbidden {
			t.Errorf("%s: %d %s", name, w.Code, w.Body.String())
		}
	}

	// Tab A submits twice at once; tab B (the question's author) races it.
	var wg sync.WaitGroup
	results := make([]*httptest.ResponseRecorder, 3)
	wg.Go(func() { results[0] = call(interruptOwner, http.MethodPost, decision, tabA) })
	wg.Go(func() { results[1] = call(interruptOwner, http.MethodPost, decision, tabA) })
	wg.Go(func() { results[2] = call(interruptAsker, http.MethodPost, decision, tabB) })
	wg.Wait()
	applied, replays, conflicts := 0, 0, 0
	for _, w := range results {
		switch {
		case w.Code == 200 && strings.Contains(w.Body.String(), `"replay":false`):
			applied++
		case w.Code == 200 && strings.Contains(w.Body.String(), `"replay":true`):
			replays++
		case w.Code == 409 && strings.Contains(w.Body.String(), `"agent_interrupt_already_resolved"`):
			conflicts++
		default:
			t.Fatalf("unexpected response %d %s", w.Code, w.Body.String())
		}
	}
	// Either tab may win; exactly one decision is applied.
	if applied != 1 || replays+conflicts != 2 {
		t.Fatalf("applied=%d replays=%d conflicts=%d", applied, replays, conflicts)
	}
	var listed struct {
		DecisionRevision int64 `json:"decision_revision"`
		Interrupts       []struct {
			State    string `json:"state"`
			Revision int64  `json:"revision"`
		} `json:"interrupts"`
	}
	w := call(interruptAsker, http.MethodGet, base, nil)
	if err := json.Unmarshal(w.Body.Bytes(), &listed); err != nil || w.Code != 200 {
		t.Fatalf("GET after decision: %d %s", w.Code, w.Body.String())
	}
	if listed.DecisionRevision != 1 || len(listed.Interrupts) != 1 || listed.Interrupts[0].State != "DECIDED" || listed.Interrupts[0].Revision != 2 {
		t.Fatalf("list after decision = %+v", listed)
	}
	if w := call(interruptOwner, http.MethodPost, base+"/"+strings.Repeat("cd", 32)+"/decision", tabA); w.Code != 404 {
		t.Fatalf("unknown key: %d %s", w.Code, w.Body.String())
	}
}

// TestExecutionInterruptPublicRouteAuthorizationMatrix: the gate §3a matrix
// for the list and decision routes, which are now always registered with the
// agent runtime (decision D3). Every refused caller leaves the card
// unchanged; a token and a session of the same owner are treated alike.
func TestExecutionInterruptPublicRouteAuthorizationMatrix(t *testing.T) {
	h := newInterruptHarnessIn(t, auditedProject)
	response := h.newResponse()
	key := h.raise(response, "fanout-interrupt-card-v1.json")
	route, err := agentexecutionapi.NewCurrentExecutionInterruptRoute(h.repo,
		apimw.AuthConfig{PrincipalValidator: interruptPrincipalValidator{}, FormSessions: authtest.FormSessions{}, Validator: authtest.Tokens{}},
		legacyrbac.NewPostgresResolver(h.pool))
	if err != nil {
		t.Fatal(err)
	}
	// Personal access tokens of the owner and of the outsider (the legacy
	// RBAC resolver maps a token to its owning user).
	h.exec(`CREATE TABLE IF NOT EXISTS public.auth_core__token (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(), uuid VARCHAR(36) UNIQUE, expires TIMESTAMP,
    user_id UUID REFERENCES auth_core__user(id) ON DELETE CASCADE, name TEXT)`)
	if err := dbtest.ApplyPATSecretHash(t.Context(), h.pool); err != nil {
		t.Fatal(err)
	}
	h.exec(`INSERT INTO public.auth_core__token (id, uuid, user_id, name) VALUES
 ('00000000-0000-0000-0000-000000009007', '00000000-0000-0000-0000-000000009007', '00000000-0000-0000-0000-000000000007', 'owner pat'), ('00000000-0000-0000-0000-000000009009', '00000000-0000-0000-0000-000000009009', '00000000-0000-0000-0000-000000000009', 'outsider pat')`)
	base := "/api/v2/elitea_core/task/prompt_lib/00000000-0000-4000-8000-000000000001/" + response + "/interrupts"
	decision := base + "/" + key + "/decision"
	call := func(authType string, actor objectids.UserID, method, path string, body []byte) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, bytes.NewReader(body))
		switch authType {
		case "user":
			authtest.SignIn(req, actor.String())
		case "token":
			// A personal access token: the token id differs from its owner.
			authtest.BearerToken(req, strings.Replace(actor.String(), "-000000000", "-000000009", 1), actor.String()) // the seeded token ids
		case "forged":
			// The retired forward-auth identity headers, no credential.
			authtest.ForgeXAuth(req, actor.String())
		}
		w := httptest.NewRecorder()
		route.ServeHTTP(w, req)
		return w
	}
	body := func(seed string) []byte {
		return []byte(`{"action":"approve","expected_revision":1,"request_id":"` + strings.Repeat(seed, 32) + `","value":""}`)
	}
	type matrixCase struct {
		name, authType string
		actor          objectids.UserID
		path           string
		list, decide   int
	}
	foreignProject := strings.Replace(base, "/prompt_lib/00000000-0000-4000-8000-000000000001/", "/prompt_lib/00000000-0000-0000-0000-000000000002/", 1)
	refused := []matrixCase{
		{"unauthenticated", "", objectids.UserID{}, base, http.StatusUnauthorized, http.StatusUnauthorized},
		{"forged identity headers of the owner", "forged", interruptOwner, base, http.StatusUnauthorized, http.StatusUnauthorized},
		{"project member outside the conversation", "user", interruptOutsider, base, http.StatusForbidden, http.StatusForbidden},
		{"member of another project only", "user", interruptForeigner, base, http.StatusForbidden, http.StatusForbidden},
		{"owner through another project", "user", interruptOwner, foreignProject, http.StatusForbidden, http.StatusForbidden},
		{"other user, no membership", "user", objectids.UserIDFromTestNumber(4242), base, http.StatusForbidden, http.StatusForbidden},
		{"suspended participant", "user", interruptSuspended, base, http.StatusForbidden, http.StatusForbidden},
		{"outsider token", "token", interruptOutsider, base, http.StatusForbidden, http.StatusForbidden},
	}
	for _, c := range refused {
		if w := call(c.authType, c.actor, http.MethodGet, c.path, nil); w.Code != c.list || strings.Contains(w.Body.String(), key) {
			t.Errorf("%s list: %d %s", c.name, w.Code, w.Body.String())
		}
		path := c.path + "/" + key + "/decision"
		if w := call(c.authType, c.actor, http.MethodPost, path, body("e5")); w.Code != c.decide {
			t.Errorf("%s decide: %d %s", c.name, w.Code, w.Body.String())
		}
	}
	if got := h.row(response, key); got.state != "PENDING" || got.revision != 1 {
		t.Fatalf("a refused caller changed the card: %+v", got)
	}
	// Allowed: the conversation owner (session and token) and the question's
	// author (a conversation member).
	for name, authType := range map[string]string{"owner session": "user", "owner token": "token"} {
		if w := call(authType, interruptOwner, http.MethodGet, base, nil); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), key) {
			t.Errorf("%s list: %d %s", name, w.Code, w.Body.String())
		}
	}
	if w := call("user", interruptAsker, http.MethodGet, base, nil); w.Code != http.StatusOK {
		t.Errorf("asker list: %d", w.Code)
	}
	if w := call("token", interruptOwner, http.MethodPost, decision, body("f6")); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"replay":false`) {
		t.Fatalf("owner token decide: %d %s", w.Code, w.Body.String())
	}
	if w := call("user", interruptOwner, http.MethodPost, decision, body("f6")); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"replay":true`) {
		t.Fatalf("owner session replay of the token's decision: %d %s", w.Code, w.Body.String())
	}
	if w := call("user", interruptAsker, http.MethodPost, decision, body("a7")); w.Code != http.StatusConflict {
		t.Fatalf("asker after the decision: %d", w.Code)
	}
}
