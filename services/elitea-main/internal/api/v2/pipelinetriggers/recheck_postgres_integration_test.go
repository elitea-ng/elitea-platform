package pipelinetriggers_test

// The optional webhook re-check (ADR-0045 Amendment 1, A1.7; issue 4123): a
// pipeline trigger of the `external_condition_recheck` target, against real
// rows. Its one effect is the call to the re-check seam with the repository
// and the commit; it never starts a run and never reads a conclusion.

import (
	"context"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/pipelinetriggers"
)

const recheckSHA = "0123456789abcdef0123456789abcdef01234567"

type recordingRechecker struct {
	mu    sync.Mutex
	calls []string
	moved int
	err   error
}

func (r *recordingRechecker) Recheck(_ context.Context, projectID objectids.ProjectID, repository string, sha string) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, fmt.Sprintf("%d %s %s", projectID, repository, sha))
	return r.moved, r.err
}

func (r *recordingRechecker) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.calls)
}

type recheckHarness struct {
	*harness
	rechecker *recordingRechecker
	enabled   bool
	secret    string
	url       string
}

func newRecheckHarness(t *testing.T) *recheckHarness {
	t.Helper()
	h := newHarness(t)
	rc := &recheckHarness{harness: h, rechecker: &recordingRechecker{moved: 1}, enabled: true}
	h.handler = pipelinetriggers.NewPlatformHandler(
		h.pool, h.start, h.vault,
		fixedPermissions{userID: ownerUserID, projectID: homeProject, permissions: []string{pipelinetriggers.RunPermission}},
		h.recorder, nil, nil, nil,
		pipelinetriggers.WithExternalConditionRecheck(rc.rechecker, func(context.Context) (bool, error) { return rc.enabled, nil }),
	)
	h.router = mountRoutes(h.handler)
	_, rc.secret, rc.url = h.mintAgentTrigger(t, "CI re-check", `{"type":"github","target_kind":"external_condition_recheck"}`)
	return rc
}

func checkSuiteBody(conclusion string) string {
	return `{"action":"completed","check_suite":{"head_sha":"` + recheckSHA + `","conclusion":"` + conclusion +
		`"},"repository":{"full_name":"Owner/Name"}}`
}

func (rc *recheckHarness) deliver(t *testing.T, event, body string) int {
	t.Helper()
	return rc.do(t, http.MethodPost, rc.url, body, signedGitHubHeaders(rc.secret, body, event)).Code
}

func TestARecheckTriggerIsGitHubHmacOnlyAndKeepsItsTargetOnRotation(t *testing.T) {
	h := newHarness(t)
	versionID := seedAgent(t, h.pool, homeSchema, "CI re-check", ownerUserID)
	target := fmt.Sprintf("/api/v2/pipeline_triggers/prompt_lib/%s/%d", homeProject, versionID)
	// A bearer-token trigger of this target is refused at creation.
	for name, body := range map[string]string{
		"bearer":         `{"target_kind":"external_condition_recheck"}`,
		"custom hmac":    `{"auth_mode":"hmac_sha256","signature_header":"X-Sig","target_kind":"external_condition_recheck"}`,
		"gitlab":         `{"type":"gitlab","target_kind":"external_condition_recheck"}`,
		"a push filter":  `{"type":"github","target_kind":"external_condition_recheck","events":["push"]}`,
		"thread fields":  `{"type":"github","target_kind":"external_condition_recheck","prompt":"x"}`,
		"unknown target": `{"type":"github","target_kind":"nonsense"}`,
	} {
		if response := h.do(t, http.MethodPost, target, body, nil); response.Code != http.StatusBadRequest {
			t.Fatalf("%s: status = %d, body = %s", name, response.Code, response.Body.String())
		}
	}
	created := h.do(t, http.MethodPost, target, `{"type":"github","target_kind":"external_condition_recheck"}`, nil)
	if created.Code != http.StatusOK {
		t.Fatalf("create: %d %s", created.Code, created.Body.String())
	}
	view := decode(t, created)
	events, _ := view["events"].([]any)
	if view["target_kind"] != "external_condition_recheck" || view["auth_mode"] != "hmac_sha256" || len(events) != 4 {
		t.Fatalf("view = %v", view)
	}
	// The rotate button sends no body: the target, the mode and the filter stay.
	rotated := decode(t, h.do(t, http.MethodPost, target, "", nil))
	if rotated["target_kind"] != "external_condition_recheck" || rotated["auth_mode"] != "hmac_sha256" ||
		rotated["secret"] == view["secret"] {
		t.Fatalf("rotated = %v", rotated)
	}
	// A subset of the four events is allowed.
	subset := decode(t, h.do(t, http.MethodPost, target,
		`{"type":"github","target_kind":"external_condition_recheck","events":["check_suite"]}`, nil))
	if got, _ := subset["events"].([]any); len(got) != 1 || got[0] != "check_suite" {
		t.Fatalf("subset = %v", subset)
	}
}

func TestASignedCheckSuiteMovesThePollAndStartsNoRun(t *testing.T) {
	rc := newRecheckHarness(t)
	// The payload CLAIMS success. Only the repository and the commit are read.
	if code := rc.deliver(t, "check_suite", checkSuiteBody("success")); code != http.StatusAccepted {
		t.Fatalf("status = %d", code)
	}
	if rc.rechecker.count() != 1 || rc.rechecker.calls[0] != fmt.Sprintf("%s Owner/Name %s", homeProject, recheckSHA) {
		t.Fatalf("re-checks = %v", rc.rechecker.calls)
	}
	if _, started := rc.start.last(); started {
		t.Fatal("a re-check trigger started a run")
	}
	// The same delivery again (GitHub's redeliver, or a replay): answered, and
	// nothing is done twice.
	if code := rc.deliver(t, "check_suite", checkSuiteBody("success")); code != http.StatusAccepted || rc.rechecker.count() != 1 {
		t.Fatalf("replay: status %d, re-checks %d", code, rc.rechecker.count())
	}
	// Each of the four events names the commit its own way.
	bodies := map[string]string{
		"check_run":    `{"check_run":{"head_sha":"` + recheckSHA + `"},"repository":{"full_name":"owner/name"}}`,
		"workflow_run": `{"workflow_run":{"head_sha":"` + recheckSHA + `"},"repository":{"full_name":"owner/name"}}`,
		"status":       `{"sha":"` + recheckSHA + `","state":"success","repository":{"full_name":"owner/name"}}`,
	}
	for event, body := range bodies {
		if code := rc.deliver(t, event, body); code != http.StatusAccepted {
			t.Fatalf("%s: status = %d", event, code)
		}
	}
	if rc.rechecker.count() != 4 {
		t.Fatalf("re-checks = %v", rc.rechecker.calls)
	}
}

func TestARecheckDeliveryThatIsNotUsableIsAcceptedAndIgnored(t *testing.T) {
	rc := newRecheckHarness(t)
	cases := map[string]struct {
		event, body string
		status      int
	}{
		"ping":                  {"ping", `{"zen":"x"}`, http.StatusNoContent},
		"an event off the list": {"push", `{"ref":"x","repository":{"full_name":"owner/name"}}`, http.StatusNoContent},
		"no commit":             {"check_suite", `{"repository":{"full_name":"owner/name"}}`, http.StatusNoContent},
		"a short commit":        {"status", `{"sha":"abc","repository":{"full_name":"owner/name"}}`, http.StatusNoContent},
		"a hostile repository":  {"status", `{"sha":"` + recheckSHA + `","repository":{"full_name":"../../etc"}}`, http.StatusNoContent},
		"not json":              {"check_suite", `nope`, http.StatusNoContent},
	}
	for name, tc := range cases {
		if code := rc.deliver(t, tc.event, tc.body); code != tc.status {
			t.Fatalf("%s: status = %d, want %d", name, code, tc.status)
		}
	}
	if rc.rechecker.count() != 0 {
		t.Fatalf("an unusable delivery re-checked: %v", rc.rechecker.calls)
	}
	// A wrong signature is the one refusal, and nothing is done.
	body := checkSuiteBody("success")
	headers := signedGitHubHeaders("not-the-secret", body, "check_suite")
	if response := rc.do(t, http.MethodPost, rc.url, body, headers); response.Code != http.StatusUnauthorized || rc.rechecker.count() != 0 {
		t.Fatalf("wrong signature: %d, re-checks %d", response.Code, rc.rechecker.count())
	}
}

func TestWithTheSettingOffEventsAreAcceptedAndIgnored(t *testing.T) {
	rc := newRecheckHarness(t)
	rc.enabled = false
	if code := rc.deliver(t, "check_suite", checkSuiteBody("success")); code != http.StatusNoContent || rc.rechecker.count() != 0 {
		t.Fatalf("off: status %d, re-checks %d", code, rc.rechecker.count())
	}
	rc.enabled = true
	if code := rc.deliver(t, "check_suite", checkSuiteBody("success")); code != http.StatusAccepted || rc.rechecker.count() != 1 {
		t.Fatalf("on again: status %d, re-checks %d", code, rc.rechecker.count())
	}
}

func TestARecheckTriggerHasADeliveryRateLimit(t *testing.T) {
	rc := newRecheckHarness(t)
	limited := 0
	for index := range 130 {
		body := strings.Replace(checkSuiteBody("success"), `"action":"completed"`, fmt.Sprintf(`"action":"completed","n":%d`, index), 1)
		if rc.deliver(t, "check_suite", body) == http.StatusTooManyRequests {
			limited++
		}
	}
	if limited != 10 || rc.rechecker.count() != 120 {
		t.Fatalf("limited %d, re-checks %d", limited, rc.rechecker.count())
	}
}

func TestARecheckFailureReleasesTheDeliveryForARetry(t *testing.T) {
	rc := newRecheckHarness(t)
	rc.rechecker.err = fmt.Errorf("database unavailable")
	body := checkSuiteBody("success")
	if code := rc.deliver(t, "check_suite", body); code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d", code)
	}
	rc.rechecker.err = nil
	if code := rc.deliver(t, "check_suite", body); code != http.StatusAccepted || rc.rechecker.count() != 2 {
		t.Fatalf("retry: status %d, re-checks %d", code, rc.rechecker.count())
	}
}

func TestACreateThatWouldReplaceATriggerOfAnotherKindIsRefused(t *testing.T) {
	h := newHarness(t)
	versionID := seedAgent(t, h.pool, homeSchema, "Has a trigger", ownerUserID)
	target := fmt.Sprintf("/api/v2/pipeline_triggers/prompt_lib/%s/%d", homeProject, versionID)
	if response := h.do(t, http.MethodPost, target, `{"type":"github"}`, nil); response.Code != http.StatusOK {
		t.Fatalf("push trigger: %d", response.Code)
	}
	if response := h.do(t, http.MethodPost, target, `{"type":"github","target_kind":"external_condition_recheck"}`, nil); response.Code != http.StatusConflict {
		t.Fatalf("re-check over a push trigger: %d", response.Code)
	}
	// Rotating the same kind is fine.
	if response := h.do(t, http.MethodPost, target, "", nil); response.Code != http.StatusOK {
		t.Fatalf("rotate: %d", response.Code)
	}
}
