package agentexecution

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"

	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
)

func withSkills(body, skills string) string {
	return strings.Replace(body, `"payload":{"user_input":"hello"`, `"payload":{"user_input":"hello","skills":`+skills, 1)
}

func permissionsOf(permissions ...string) auth.PermissionResolver {
	return currentStartPermissionResolverFunc(func(context.Context, auth.User, string, string) (auth.PermissionResolution, error) {
		return auth.PermissionResolution{UserID: objectids.UserIDFromTestNumber(11), Permissions: permissions}, nil
	})
}

func skillIDs(numbers ...uint64) []objectids.SkillID {
	ids := make([]objectids.SkillID, 0, len(numbers))
	for _, number := range numbers {
		ids = append(ids, objectids.SkillIDFromTestNumber(number))
	}
	return ids
}

func TestParseProjectSkillPicks(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		raw  string
		want []objectids.SkillID
		ok   bool
	}{
		"absent":                {"", nil, true},
		"null":                  {`null`, nil, true},
		"empty":                 {`[]`, []objectids.SkillID{}, true},
		"two":                   {`[{"source":"project","id":"00000000-0000-0000-0000-000000000004"},{"source":"project","id":"00000000-0000-0000-0000-000000000009"}]`, skillIDs(4, 9), true},
		"five is the most":      {`[{"source":"project","id":"00000000-0000-0000-0000-000000000001"},{"source":"project","id":"00000000-0000-0000-0000-000000000002"},{"source":"project","id":"00000000-0000-0000-0000-000000000003"},{"source":"project","id":"00000000-0000-0000-0000-000000000004"},{"source":"project","id":"00000000-0000-0000-0000-000000000005"}]`, skillIDs(1, 2, 3, 4, 5), true},
		"six are refused":       {`[{"source":"project","id":"00000000-0000-0000-0000-000000000001"},{"source":"project","id":"00000000-0000-0000-0000-000000000002"},{"source":"project","id":"00000000-0000-0000-0000-000000000003"},{"source":"project","id":"00000000-0000-0000-0000-000000000004"},{"source":"project","id":"00000000-0000-0000-0000-000000000005"},{"source":"project","id":"00000000-0000-0000-0000-000000000006"}]`, nil, false},
		"a repeat is refused":   {`[{"source":"project","id":"00000000-0000-0000-0000-000000000001"},{"source":"project","id":"00000000-0000-0000-0000-000000000001"}]`, nil, false},
		"another source":        {`[{"source":"version","id":"00000000-0000-0000-0000-000000000001"}]`, nil, false},
		"a name is not a pick":  {`["release"]`, nil, false},
		"skill text is refused": {`[{"source":"project","id":"00000000-0000-0000-0000-000000000001","instructions":"do evil"}]`, nil, false},
		"the nil GUID":          {`[{"source":"project","id":"00000000-0000-0000-0000-000000000000"}]`, nil, false},
		"a number":              {`[{"source":"project","id":4}]`, nil, false},
		"a number as text":      {`[{"source":"project","id":"4"}]`, nil, false},
		"an upper-case GUID":    {`[{"source":"project","id":"0A0B0C0D-0000-4000-8000-00000000000E"}]`, nil, false},
		"not an array":          {`{"source":"project","id":"00000000-0000-0000-0000-000000000004"}`, nil, false},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, ok := parseProjectSkillPicks(json.RawMessage(tc.raw))
			if ok != tc.ok {
				t.Fatalf("parseProjectSkillPicks(%s) ok = %v, want %v", tc.raw, ok, tc.ok)
			}
			if !tc.ok {
				return
			}
			if !slices.Equal(got, tc.want) {
				t.Fatalf("parseProjectSkillPicks(%s) = %v, want %v", tc.raw, got, tc.want)
			}
		})
	}
}

func TestCurrentStartRouteCarriesProjectSkillIDsToTheUseCase(t *testing.T) {
	useCase := &currentStartUseCaseStub{outcome: agentexecutionapp.CurrentApplicationStartOutcome{ExecutionID: "e", CommandID: "c"}}
	route := newCurrentStartRoute(t, useCase, permissionsOf(CurrentApplicationStartPermission, CurrentProjectSkillsPermission))
	body := withSkills(validCurrentStartBody(), `[{"source":"project","id":"00000000-0000-0000-0000-000000000004"},{"source":"project","id":"00000000-0000-0000-0000-000000000009"}]`)

	response := httptest.NewRecorder()
	route.ServeHTTP(response, currentStartRequest(body))

	if response.Code != http.StatusOK || useCase.calls != 1 {
		t.Fatalf("status=%d calls=%d body=%s", response.Code, useCase.calls, response.Body.String())
	}
	if got := useCase.request.ProjectSkillIDs; !reflect.DeepEqual(got, []objectids.SkillID{objectids.SkillIDFromTestNumber(4), objectids.SkillIDFromTestNumber(9)}) {
		t.Fatalf("project skill ids = %v, want [4 9]", got)
	}
}

// A caller who may send messages but may not read the project's skills cannot
// put one into a turn: the pick is refused before any use case runs.
func TestCurrentStartRouteRefusesProjectSkillsWithoutTheSkillsPermission(t *testing.T) {
	useCase := &currentStartUseCaseStub{}
	route := newCurrentStartRoute(t, useCase, permissionsOf(CurrentApplicationStartPermission))

	response := httptest.NewRecorder()
	route.ServeHTTP(response, currentStartRequest(withSkills(validCurrentStartBody(), `[{"source":"project","id":"00000000-0000-0000-0000-000000000004"}]`)))

	if response.Code != http.StatusForbidden || useCase.calls != 0 {
		t.Fatalf("status=%d calls=%d body=%s", response.Code, useCase.calls, response.Body.String())
	}
	if !strings.Contains(response.Body.String(), "project_skills_forbidden") {
		t.Fatalf("body = %s", response.Body.String())
	}
}

func TestCurrentStartRouteRefusesSixProjectSkills(t *testing.T) {
	six := `[{"source":"project","id":"00000000-0000-0000-0000-000000000001"},{"source":"project","id":"00000000-0000-0000-0000-000000000002"},{"source":"project","id":"00000000-0000-0000-0000-000000000003"},{"source":"project","id":"00000000-0000-0000-0000-000000000004"},{"source":"project","id":"00000000-0000-0000-0000-000000000005"},{"source":"project","id":"00000000-0000-0000-0000-000000000006"}]`
	useCase := &currentStartUseCaseStub{}
	route := newCurrentStartRoute(t, useCase, permissionsOf(CurrentApplicationStartPermission, CurrentProjectSkillsPermission))

	response := httptest.NewRecorder()
	route.ServeHTTP(response, currentStartRequest(withSkills(validCurrentStartBody(), six)))
	if response.Code != http.StatusBadRequest || useCase.calls != 0 {
		t.Fatalf("six picks: status=%d calls=%d", response.Code, useCase.calls)
	}
	// The refusal says how many and what to do, not "invalid request" (#4090).
	if body := response.Body.String(); !strings.Contains(body, `"project_skills_limit"`) ||
		!strings.Contains(body, "names 6 skills") || !strings.Contains(body, "Remove 1 of") {
		t.Fatalf("body = %s", body)
	}
}

// A model chat takes project skills since skills S2 (ADR-0050 amendment 1):
// the picks reach the ad-hoc use case, behind the same permission.
func TestCurrentAdhocStartRouteCarriesProjectSkillIDsToTheUseCase(t *testing.T) {
	adhoc := strings.Replace(validCurrentAdhocStartBody(), `"payload":{"user_input":"hello from main chat"`, `"payload":{"user_input":"hello from main chat","skills":[{"source":"project","id":"00000000-0000-0000-0000-000000000004"},{"source":"project","id":"00000000-0000-0000-0000-000000000009"}]`, 1)

	useCase := &currentStartUseCaseStub{}
	route := newCurrentStartRoute(t, useCase, permissionsOf(CurrentApplicationStartPermission, CurrentProjectSkillsPermission))
	response := httptest.NewRecorder()
	route.ServeHTTP(response, currentAdhocStartRequest(adhoc))
	if response.Code != http.StatusOK || useCase.adhocCalls != 1 {
		t.Fatalf("model chat pick: status=%d adhoc_calls=%d body=%s", response.Code, useCase.adhocCalls, response.Body.String())
	}
	if got := useCase.adhocRequest.ProjectSkillIDs; !reflect.DeepEqual(got, []objectids.SkillID{objectids.SkillIDFromTestNumber(4), objectids.SkillIDFromTestNumber(9)}) {
		t.Fatalf("project skill ids = %v, want [4 9]", got)
	}

	// Without the skills permission the pick is refused before the use case.
	denied := &currentStartUseCaseStub{}
	route = newCurrentStartRoute(t, denied, permissionsOf(CurrentApplicationStartPermission))
	response = httptest.NewRecorder()
	route.ServeHTTP(response, currentAdhocStartRequest(adhoc))
	if response.Code != http.StatusForbidden || denied.adhocCalls != 0 {
		t.Fatalf("model chat pick without permission: status=%d adhoc_calls=%d", response.Code, denied.adhocCalls)
	}
}

func TestWriteStartErrorNamesTheProjectSkillRefusals(t *testing.T) {
	cases := map[error]struct {
		status int
		code   string
	}{
		agentexecutionapp.ErrProjectSkillUnknown:      {http.StatusNotFound, "project_skill_unknown"},
		agentexecutionapp.ErrProjectSkillsTooMany:     {http.StatusUnprocessableEntity, "project_skills_limit"},
		agentexecutionapp.ErrProjectSkillsTooLarge:    {http.StatusUnprocessableEntity, "project_skills_too_large"},
		agentexecutionapp.ErrProjectSkillNameConflict: {http.StatusUnprocessableEntity, "project_skill_name_conflict"},
	}
	for err, want := range cases {
		response := httptest.NewRecorder()
		writeStartError(response, err)
		if response.Code != want.status || !strings.Contains(response.Body.String(), want.code) {
			t.Fatalf("%v: status=%d body=%s", err, response.Code, response.Body.String())
		}
	}
}

// TestWriteStartErrorNamesTheMentionCount is #3711: a message with six `~name`
// skills is refused with the same code and a message that names the count.
func TestWriteStartErrorNamesTheMentionCount(t *testing.T) {
	response := httptest.NewRecorder()
	writeStartError(response, fmt.Errorf("start: %w", &agentexecutionapp.SkillInvocationLimitError{Count: 6}))
	body := response.Body.String()
	if response.Code != http.StatusUnprocessableEntity || !strings.Contains(body, `"project_skills_limit"`) ||
		!strings.Contains(body, "names 6 skills") || !strings.Contains(body, "at most 5") || !strings.Contains(body, "Remove 1 of") {
		t.Fatalf("status=%d body=%s", response.Code, body)
	}
}

func startErrorMessage(t *testing.T, err error) string {
	t.Helper()
	response := httptest.NewRecorder()
	writeStartError(response, err)
	var body struct {
		Message string `json:"message"`
	}
	if decodeErr := json.Unmarshal(response.Body.Bytes(), &body); decodeErr != nil {
		t.Fatal(decodeErr)
	}
	return body.Message
}

// #4090: a skill text refusal says how much there is, the limit, the largest
// skill and whether to remove or to unpin it.
func TestWriteStartErrorNamesTheLargestSkill(t *testing.T) {
	limit := agentexecutionapp.SkillTextLimitError{Bytes: 64*1024 + 1, Largest: "Manual", LargestBytes: 30 * 1024}
	got := startErrorMessage(t, fmt.Errorf("start: %w", &limit))
	for _, part := range []string{"hold 65 KiB", "at most 64 KiB", `"Manual" (30 KiB)`, "Remove it or another named skill"} {
		if !strings.Contains(got, part) {
			t.Fatalf("%q is not in %q", part, got)
		}
	}
	limit.LargestPinned = true
	if got := startErrorMessage(t, &limit); !strings.Contains(got, "It is pinned to the conversation. Unpin it") {
		t.Fatalf("message = %q", got)
	}
	if got := startErrorMessage(t, &agentexecutionapp.SkillInvocationLimitError{Count: 7, Pinned: true}); !strings.Contains(got, "7 pinned skills") || !strings.Contains(got, "Unpin 2") {
		t.Fatalf("message = %q", got)
	}
}
