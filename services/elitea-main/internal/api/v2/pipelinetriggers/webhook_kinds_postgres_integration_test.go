package pipelinetriggers_test

// The two kinds of webhook that do not run the version (ADR-0069; ADR-0045
// Amendment 1, A1.7, and decision 9), against a real PostgreSQL. Requires
// ELITEA_TEST_DATABASE_URL.
//
// What these tests turn on:
//
//   - a re-check webhook is made only with the rules the old trigger had: HMAC
//     from GitHub, the four events of a check, no variables, no choice at an
//     approval step, no limits, and each refusal is its own test;
//   - a signed delivery of it moves the poll once, a repeat does nothing, a
//     delivery with the platform setting off does nothing, and a flood is
//     answered 429 per webhook;
//   - a thread webhook is made with the checks of a thread schedule, and a
//     delivery continues that thread, once per signed delivery;
//   - a grant of run without asking is never made for either kind, and the
//     candidates say so.

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/pipelinetriggers"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/handoffcontinue"
)

// fakeRechecker records the polls a re-check delivery asked for.
type fakeRechecker struct {
	mu    sync.Mutex
	calls []string
}

func (f *fakeRechecker) Recheck(_ context.Context, projectID objectids.ProjectID, repository, sha string) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, projectID.String()+" "+repository+" "+sha)
	return 1, nil
}

func (f *fakeRechecker) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

// newKindsHarness is the harness with the thread seam and the re-check seam.
func newKindsHarness(t *testing.T) (*harness, *fakeThreadRuns, *fakeRechecker, *atomic.Bool) {
	t.Helper()
	h := newHarness(t)
	threads := &fakeThreadRuns{handedOff: true}
	rechecker := &fakeRechecker{}
	enabled := &atomic.Bool{}
	enabled.Store(true)
	h.handler = pipelinetriggers.NewPlatformHandler(
		h.pool, h.start, h.vault,
		fixedPermissions{userID: ownerUserID, projectID: homeProject, permissions: []string{pipelinetriggers.RunPermission}},
		h.recorder, nil, nil, nil,
		pipelinetriggers.WithThreadRuns(threads),
		pipelinetriggers.WithExternalConditionRecheck(rechecker, func(context.Context) (bool, error) { return enabled.Load(), nil }),
	)
	h.router = mountRoutes(h.handler)
	return h, threads, rechecker, enabled
}

const (
	recheckBody = `{"name":"CI","target_kind":"external_condition_recheck","type":"github"}`
	shaOne      = "0123456789abcdef0123456789abcdef01234567"
)

func recheckPayload(sha string) string {
	return fmt.Sprintf(`{"repository":{"full_name":"acme/app"},"check_suite":{"head_sha":"%s"}}`, sha)
}

func (h *harness) deliver(t *testing.T, id, secret, event, body string) *deliveryAnswer {
	t.Helper()
	response := h.do(t, http.MethodPost, hookTarget(id), body, signedGitHubHeaders(secret, body, event))
	return &deliveryAnswer{Code: response.Code, Body: response.Body.String()}
}

type deliveryAnswer struct {
	Code int
	Body string
}

func TestARecheckWebhookIsMadeAsAWebhookOfItsKind(t *testing.T) {
	h, _, _, _ := newKindsHarness(t)
	pipeline := seedPipeline(t, h.pool, homeSchema, "Anchor", ownerUserID)
	created := h.createHook(t, pipeline, recheckBody)
	if created["target_kind"] != "external_condition_recheck" || created["state"] != "active" || created["owner_id"] != ownerUserID.String() {
		t.Fatalf("answer = %v", created)
	}
	if secret, _ := created["secret"].(string); secret == "" {
		t.Fatalf("no secret was shown once: %v", created)
	}
	events, _ := created["events"].([]any)
	if len(events) != 4 {
		t.Fatalf("events = %v, want the four events of a check", events)
	}
	if created["auth_mode"] != "hmac_sha256" || created["provider"] != "github" {
		t.Fatalf("mode = %v / %v", created["auth_mode"], created["provider"])
	}
	// The list shows the kind, the same way every webhook is listed.
	list := decode(t, h.do(t, http.MethodGet, versionHooksPath(pipeline), "", nil))
	items, _ := list["items"].([]any)
	if len(items) != 1 || items[0].(map[string]any)["target_kind"] != "external_condition_recheck" {
		t.Fatalf("list = %v", list)
	}
	// The anchor may be an agent version as well.
	agent := seedAgent(t, h.pool, homeSchema, "Agent anchor", ownerUserID)
	if got := h.createHook(t, agent, recheckBody); got["target_kind"] != "external_condition_recheck" {
		t.Fatalf("on an agent version: %v", got)
	}
}

func TestEachRuleOfARecheckWebhookIsEnforcedAtCreate(t *testing.T) {
	h, _, _, _ := newKindsHarness(t)
	pipeline := seedPipeline(t, h.pool, homeSchema, "Anchor", ownerUserID)
	cases := []struct{ name, body, message string }{
		{"a custom sender", `{"name":"a","target_kind":"external_condition_recheck"}`, "type: github"},
		{"a token", `{"name":"a","target_kind":"external_condition_recheck","type":"custom","auth_mode":"token"}`, "type: github"},
		{"github with a token", `{"name":"a","target_kind":"external_condition_recheck","type":"github","auth_mode":"token"}`, "not supported"},
		{"gitlab", `{"name":"a","target_kind":"external_condition_recheck","type":"gitlab"}`, "type: github"},
		{"variables", `{"name":"a","target_kind":"external_condition_recheck","type":"github","allow_variable_overrides":true}`, "no variables"},
		{"a choice at an approval step", `{"name":"a","target_kind":"external_condition_recheck","type":"github","on_approval_required":"fail"}`, "no choice at an approval"},
		{"an event outside the four", `{"name":"a","target_kind":"external_condition_recheck","type":"github","events":["push"]}`, "check_suite"},
		{"a thread beside it", `{"name":"a","target_kind":"external_condition_recheck","type":"github","prompt":"x"}`, "belong to `target_kind: workspace_thread`"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			response := h.do(t, http.MethodPost, versionHooksPath(pipeline), tc.body, nil)
			if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), tc.message) {
				t.Fatalf("status = %d, body = %s, want 400 naming %q", response.Code, response.Body.String(), tc.message)
			}
		})
	}
	// Nothing was written by the refusals.
	list := decode(t, h.do(t, http.MethodGet, versionHooksPath(pipeline), "", nil))
	if items, _ := list["items"].([]any); len(items) != 0 {
		t.Fatalf("a refusal wrote a webhook: %v", items)
	}
	// `*` names the four events and never every event.
	star := h.createHook(t, pipeline, `{"name":"star","target_kind":"external_condition_recheck","type":"github","events":["*"]}`)
	if events, _ := star["events"].([]any); len(events) != 4 {
		t.Fatalf("`*` gave %v", events)
	}
	// A change cannot give it what it has not.
	id := star["id"].(string)
	for _, body := range []string{`{"allow_variable_overrides":true}`, `{"on_approval_required":"fail"}`, `{"max_in_flight":2}`, `{"events":["push"]}`} {
		if response := h.do(t, http.MethodPatch, hookPath(id), body, nil); response.Code != http.StatusBadRequest {
			t.Fatalf("PATCH %s: status = %d, body = %s", body, response.Code, response.Body.String())
		}
	}
	if response := h.do(t, http.MethodPatch, hookPath(id), `{"events":["*"],"name":"renamed"}`, nil); response.Code != http.StatusOK {
		t.Fatalf("a rename: status = %d, body = %s", response.Code, response.Body.String())
	}
}

func TestADeliveryOfARecheckWebhookMovesThePollOnceAndOnlyWhileTheSettingIsOn(t *testing.T) {
	h, threads, rechecker, enabled := newKindsHarness(t)
	pipeline := seedPipeline(t, h.pool, homeSchema, "Anchor", ownerUserID)
	created := h.createHook(t, pipeline, recheckBody)
	id, secret := created["id"].(string), created["secret"].(string)

	body := recheckPayload(shaOne)
	first := h.deliver(t, id, secret, "check_suite", body)
	if first.Code != http.StatusAccepted || rechecker.count() != 1 {
		t.Fatalf("first: status = %d (%s), polls = %d", first.Code, first.Body, rechecker.count())
	}
	if want := homeProjectID.String() + " acme/app " + shaOne; rechecker.calls[0] != want {
		t.Fatalf("poll = %q, want %q", rechecker.calls[0], want)
	}
	// The same signed delivery again does nothing, and says it is a repeat.
	again := h.deliver(t, id, secret, "check_suite", body)
	if again.Code != http.StatusAccepted || !strings.Contains(again.Body, `"replay":true`) || rechecker.count() != 1 {
		t.Fatalf("repeat: status = %d (%s), polls = %d", again.Code, again.Body, rechecker.count())
	}
	// It starts no run and no thread turn.
	if _, started := h.start.last(); started || threads.count() != 0 {
		t.Fatal("a re-check started a run")
	}
	// An event outside the filter is accepted and ignored.
	if got := h.deliver(t, id, secret, "push", body+" "); got.Code != http.StatusNoContent || rechecker.count() != 1 {
		t.Fatalf("a push: status = %d, polls = %d", got.Code, rechecker.count())
	}
	// A wrong signature is the single refusal.
	bad := h.do(t, http.MethodPost, hookTarget(id), recheckPayload(shaOne[:39]+"1"), signedGitHubHeaders("not-the-secret", "x", "check_suite"))
	if bad.Code != http.StatusUnauthorized || rechecker.count() != 1 {
		t.Fatalf("a wrong signature: status = %d, polls = %d", bad.Code, rechecker.count())
	}
	// A delivery that names no repository and commit is ignored.
	if got := h.deliver(t, id, secret, "check_suite", `{"zen":"x"}`); got.Code != http.StatusNoContent || rechecker.count() != 1 {
		t.Fatalf("no commit: status = %d, polls = %d", got.Code, rechecker.count())
	}
	// With the platform setting off the delivery is accepted and does nothing.
	enabled.Store(false)
	off := h.deliver(t, id, secret, "check_suite", recheckPayload(shaOne[:39]+"2"))
	if off.Code != http.StatusNoContent || rechecker.count() != 1 {
		t.Fatalf("setting off: status = %d, polls = %d", off.Code, rechecker.count())
	}
	enabled.Store(true)
	// A paused webhook answers like an unknown address.
	if response := h.do(t, http.MethodPost, hookPath(id)+":pause", "", nil); response.Code != http.StatusOK {
		t.Fatalf("pause: %d", response.Code)
	}
	if got := h.deliver(t, id, secret, "check_suite", recheckPayload(shaOne[:39]+"3")); got.Code != http.StatusUnauthorized || rechecker.count() != 1 {
		t.Fatalf("paused: status = %d, polls = %d", got.Code, rechecker.count())
	}
}

func TestARecheckWebhookHasItsOwnRateLimit(t *testing.T) {
	h, _, rechecker, _ := newKindsHarness(t)
	pipeline := seedPipeline(t, h.pool, homeSchema, "Anchor", ownerUserID)
	flooded := h.createHook(t, pipeline, recheckBody)
	other := h.createHook(t, pipeline, `{"name":"CI two","target_kind":"external_condition_recheck","type":"github"}`)
	var limited int
	for i := 0; i < 130; i++ {
		got := h.deliver(t, flooded["id"].(string), flooded["secret"].(string), "check_suite", recheckPayload(fmt.Sprintf("%040x", i+1)))
		if got.Code == http.StatusTooManyRequests {
			limited++
		}
	}
	if limited != 10 || rechecker.count() != 120 {
		t.Fatalf("limited = %d, polls = %d, want 10 and 120", limited, rechecker.count())
	}
	// The limit is of the webhook, not of the project.
	if got := h.deliver(t, other["id"].(string), other["secret"].(string), "check_suite", recheckPayload(shaOne)); got.Code != http.StatusAccepted {
		t.Fatalf("the other webhook: status = %d (%s)", got.Code, got.Body)
	}
}

func TestAThreadWebhookIsMadeWithTheChecksOfAThreadSchedule(t *testing.T) {
	h, threads, _, _ := newKindsHarness(t)
	anchor := seedPipeline(t, h.pool, homeSchema, "Thread anchor", ownerUserID)
	thread := seedThread(t, h, ownerUserID)
	stranger := seedThread(t, h, objectids.UserIDFromTestNumber(43))
	body := func(extra string) string {
		return fmt.Sprintf(`{"name":"Continue","target_kind":"workspace_thread","conversation_uuid":%q,"prompt":"Carry on."%s}`, thread, extra)
	}
	created := h.createHook(t, anchor, body(""))
	if created["target_kind"] != "workspace_thread" || created["conversation_uuid"] != thread || created["prompt"] != "Carry on." {
		t.Fatalf("answer = %v", created)
	}
	if grant, _ := created["thread_grant"].(map[string]any); grant["goal_check"] != true || grant["continue_step_limit"] != true {
		t.Fatalf("the default grant of the turn is missing: %v", created["thread_grant"])
	}
	cases := []struct {
		name, body string
		status     int
		code       string
	}{
		{"no prompt", fmt.Sprintf(`{"name":"b","target_kind":"workspace_thread","conversation_uuid":%q}`, thread), http.StatusBadRequest, ""},
		{"a bad uuid", `{"name":"b","target_kind":"workspace_thread","conversation_uuid":"x","prompt":"p"}`, http.StatusBadRequest, ""},
		{"fields without the kind", fmt.Sprintf(`{"name":"b","conversation_uuid":%q,"prompt":"p"}`, thread), http.StatusBadRequest, ""},
		{"another member's thread", fmt.Sprintf(`{"name":"b","target_kind":"workspace_thread","conversation_uuid":%q,"prompt":"p"}`, stranger), http.StatusNotFound, "thread_not_found"},
		{"sensitive tools", body(`,"grant":{"sensitive_tools":[{"toolkit_name":"github","tool_name":"merge"}]}`), http.StatusUnprocessableEntity, "unattended_grant_refused"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tc.body = strings.Replace(tc.body, `"Continue"`, `"b`+tc.name+`"`, 1)
			response := h.do(t, http.MethodPost, versionHooksPath(anchor), tc.body, nil)
			if response.Code != tc.status {
				t.Fatalf("status = %d, want %d, body = %s", response.Code, tc.status, response.Body.String())
			}
			if got := decode(t, response); tc.code != "" && got["error"] != tc.code && got["code"] != tc.code {
				t.Fatalf("body = %s, want %s", response.Body.String(), tc.code)
			}
		})
	}
	threads.handedOff = false
	if response := h.do(t, http.MethodPost, versionHooksPath(anchor), strings.Replace(body(""), `"Continue"`, `"late"`, 1), nil); response.Code != http.StatusUnprocessableEntity {
		t.Fatalf("a thread that was never handed off: status = %d, body = %s", response.Code, response.Body.String())
	}
}

func TestADeliveryOfAThreadWebhookContinuesTheThreadOncePerSignedDelivery(t *testing.T) {
	h, threads, _, _ := newKindsHarness(t)
	anchor := seedPipeline(t, h.pool, homeSchema, "Thread anchor", ownerUserID)
	thread := seedThread(t, h, ownerUserID)
	created := h.createHook(t, anchor, fmt.Sprintf(
		`{"name":"Continue","target_kind":"workspace_thread","conversation_uuid":%q,"prompt":"Carry on.","type":"github","events":["*"]}`, thread))
	id, secret := created["id"].(string), created["secret"].(string)

	body := `{"input":"the build failed"}`
	first := h.deliver(t, id, secret, "push", body)
	if first.Code != http.StatusAccepted || threads.count() != 1 {
		t.Fatalf("first: status = %d (%s), turns = %d", first.Code, first.Body, threads.count())
	}
	turn := threads.turns[0]
	if turn.ConversationUUID != thread || turn.ActorUserID != ownerUserID || !strings.Contains(turn.Prompt, "Carry on.") || !strings.Contains(turn.Prompt, "the build failed") {
		t.Fatalf("turn = %+v", turn)
	}
	// A repeat of the signed delivery is answered with the first answer and starts no second turn.
	again := h.deliver(t, id, secret, "push", body)
	if again.Code != http.StatusAccepted || threads.count() != 1 {
		t.Fatalf("repeat: status = %d (%s), turns = %d", again.Code, again.Body, threads.count())
	}
	// A busy thread starts nothing and says so.
	threads.set(handoffcontinue.ErrThreadBusy, false)
	if got := h.deliver(t, id, secret, "push", `{"input":"again"}`); got.Code != http.StatusConflict || threads.count() != 1 {
		t.Fatalf("busy: status = %d (%s), turns = %d", got.Code, got.Body, threads.count())
	}
	threads.set(nil, false)
	// The owner of the webhook is the person the turn runs as: a paused webhook runs nothing.
	if response := h.do(t, http.MethodPost, hookPath(id)+":pause", "", nil); response.Code != http.StatusOK {
		t.Fatalf("pause: %d", response.Code)
	}
	if got := h.deliver(t, id, secret, "push", `{"input":"paused"}`); got.Code != http.StatusUnauthorized || threads.count() != 1 {
		t.Fatalf("paused: status = %d, turns = %d", got.Code, threads.count())
	}
	// No run of the version started.
	if _, started := h.start.last(); started {
		t.Fatal("a thread webhook ran the version")
	}
}

func TestAGrantIsNeverMadeForARecheckOrAThreadWebhook(t *testing.T) {
	h, _, _, _ := newKindsHarness(t)
	h.allowGrants(t)
	anchor := seedAgent(t, h.pool, homeSchema, "Agent anchor", ownerUserID)
	thread := seedThread(t, h, ownerUserID)
	hooks := map[string]map[string]any{
		"recheck": h.createHook(t, anchor, recheckBody),
		"thread": h.createHook(t, anchor, fmt.Sprintf(
			`{"name":"Continue","target_kind":"workspace_thread","conversation_uuid":%q,"prompt":"Carry on.","type":"github"}`, thread)),
	}
	for name, hook := range hooks {
		t.Run(name, func(t *testing.T) {
			id := hook["id"].(string)
			if body, _ := readCandidates(t, h, id); body["can_grant"] != false || body["blocked_by"] != "not_an_agent" {
				t.Fatalf("candidates = %v", body)
			}
			response := h.do(t, http.MethodPost, grantPath(id), goodGrantBody, nil)
			if response.Code != http.StatusUnprocessableEntity || decode(t, response)["reason"] != "not_an_agent" {
				t.Fatalf("a grant: status = %d, body = %s", response.Code, response.Body.String())
			}
		})
	}
}

func TestARecheckAndAThreadWebhookMoveToAVersionOfEitherKind(t *testing.T) {
	h, _, _, _ := newKindsHarness(t)
	pipeline := seedPipeline(t, h.pool, homeSchema, "Anchor", ownerUserID)
	created := h.createHook(t, pipeline, recheckBody)
	second := h.seedSecondVersion(t, pipeline)
	response := h.do(t, http.MethodPost, hookPath(created["id"].(string))+":move_to_version", fmt.Sprintf(`{"version_id":%q}`, second), nil)
	if response.Code != http.StatusOK || decode(t, response)["version_id"] != second.String() {
		t.Fatalf("move: status = %d, body = %s", response.Code, response.Body.String())
	}
}
