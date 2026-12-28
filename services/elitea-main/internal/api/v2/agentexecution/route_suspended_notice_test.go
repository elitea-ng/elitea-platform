package agentexecution

import (
	"context"
	"encoding/json"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/safety"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

// activeSuspensions is the fake loader of the safety gate.
type activeSuspensions []safety.Suspension

func (a activeSuspensions) LoadActiveSuspensions(context.Context) ([]safety.Suspension, error) {
	return a, nil
}

// gatedStartUseCase refuses every start through a real safety.Gate over the
// fake loader, as the admission store's decorator does.
type gatedStartUseCase struct {
	currentStartUseCaseStub
	gate *safety.Gate
}

func (g *gatedStartUseCase) check(ctx context.Context) error {
	return g.gate.Check(ctx, safety.Subject{ProjectID: objectids.ProjectIDFromTestNumber(7), ApplicationID: objectids.ApplicationIDFromTestNumber(42)})
}

func (g *gatedStartUseCase) StartCurrentApplication(ctx context.Context, request agentexecutionapp.CurrentApplicationStartRequest) (agentexecutionapp.CurrentApplicationStartOutcome, error) {
	if err := g.check(ctx); err != nil {
		return agentexecutionapp.CurrentApplicationStartOutcome{}, err
	}
	return g.currentStartUseCaseStub.StartCurrentApplication(ctx, request)
}

type fixedNoticeSettings platformconfig.SecurityNoticeSettings

func (f fixedNoticeSettings) NoticeSettings(context.Context) platformconfig.SecurityNoticeSettings {
	return platformconfig.SecurityNoticeSettings(f)
}

// AC (E6.9 #2681): a start refused by an active suspension answers with
// `blocked_notice.kind: suspended` and `reported` from the organisation's
// setting; the notice holds no scope, key, source, reason or suspension id
// (a JSON walk), and the rest of the refusal body is unchanged.
func TestAStartRefusedBySuspensionCarriesTheSuspendedNotice(t *testing.T) {
	for _, scope := range []safety.Suspension{
		{ID: objectids.V4FromTestNumber[objectids.ObjectID](901), Target: safety.Target{Scope: safety.ScopePlatform}, Reason: "incident 4711 at acme", Source: safety.SourceManual},
		{ID: objectids.V4FromTestNumber[objectids.ObjectID](902), Target: safety.Target{Scope: safety.ScopeProject, ProjectID: objectids.ProjectIDFromTestNumber(7)}, Reason: "incident 4711 at acme", Source: safety.SourceManual},
		{ID: objectids.V4FromTestNumber[objectids.ObjectID](903), Target: safety.Target{Scope: safety.ScopeAgent, ProjectID: objectids.ProjectIDFromTestNumber(7), ApplicationID: objectids.ApplicationIDFromTestNumber(42)}, Reason: "incident 4711 at acme", Source: safety.SourceBreaker},
	} {
		for _, reported := range []bool{true, false} {
			gate, err := safety.NewGate(activeSuspensions{scope}, safety.GateOptions{})
			if err != nil {
				t.Fatal(err)
			}
			useCase := &gatedStartUseCase{gate: gate}
			route, err := NewCurrentApplicationStartRoute(useCase, currentStartAuthConfig(), allowCurrentStartPermission(),
				WithNoticeSettings(fixedNoticeSettings{Reported: reported}))
			if err != nil {
				t.Fatal(err)
			}
			response := httptest.NewRecorder()
			route.ServeHTTP(response, currentStartRequest(validCurrentStartBody()))
			if response.Code != http.StatusConflict || useCase.calls != 0 {
				t.Fatalf("%s: status %d calls %d body %s", scope.Target.Scope, response.Code, useCase.calls, response.Body)
			}
			var body map[string]json.RawMessage
			if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			var notice map[string]any
			if err := json.Unmarshal(body["blocked_notice"], &notice); err != nil {
				t.Fatalf("%s: no notice: %s", scope.Target.Scope, response.Body)
			}
			if len(notice) != 2 || notice["kind"] != "suspended" || notice["reported"] != reported {
				t.Fatalf("%s reported=%v: notice = %v", scope.Target.Scope, reported, notice)
			}
			encoded := string(body["blocked_notice"])
			for _, leak := range []string{string(scope.Target.Scope), "901", "902", "903", "42", "incident", "breaker", "manual", "scope"} {
				if strings.Contains(encoded, leak) {
					t.Fatalf("%s: the notice names %q: %s", scope.Target.Scope, leak, encoded)
				}
			}
			var code string
			_ = json.Unmarshal(body["code"], &code)
			if code != safety.ErrorCode {
				t.Fatalf("%s: code = %q, the refusal body changed", scope.Target.Scope, code)
			}
		}
	}
}

// Without the notice settings the notice reads the default: the default
// disclosure is shown, so reported is true.
func TestASuspendedStartNoticeDefaultsToReported(t *testing.T) {
	gate, err := safety.NewGate(activeSuspensions{{ID: objectids.V4FromTestNumber[objectids.ObjectID](1), Target: safety.Target{Scope: safety.ScopePlatform}}}, safety.GateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	route, err := NewCurrentApplicationStartRoute(&gatedStartUseCase{gate: gate}, currentStartAuthConfig(), allowCurrentStartPermission())
	if err != nil {
		t.Fatal(err)
	}
	response := httptest.NewRecorder()
	route.ServeHTTP(response, currentStartRequest(validCurrentStartBody()))
	var body struct {
		BlockedNotice struct {
			Kind     string `json:"kind"`
			Reported bool   `json:"reported"`
		} `json:"blocked_notice"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil || body.BlockedNotice.Kind != "suspended" ||
		body.BlockedNotice.Reported != platformconfig.DefaultSecurityNoticeSettings().Reported {
		t.Fatalf("body = %s (%v)", response.Body, err)
	}
}

// The suspended answer keeps the package writer's status and every member
// of its body; it only adds the notice.
func TestASuspendedStartAnswersAsThePackageWriterPlusTheNotice(t *testing.T) {
	gate, err := safety.NewGate(activeSuspensions{{ID: objectids.V4FromTestNumber[objectids.ObjectID](5), Target: safety.Target{Scope: safety.ScopeProject, ProjectID: objectids.ProjectIDFromTestNumber(7)}}}, safety.GateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	refusal := gate.Check(context.Background(), safety.Subject{ProjectID: objectids.ProjectIDFromTestNumber(7), ApplicationID: objectids.ApplicationIDFromTestNumber(42)})
	plain := httptest.NewRecorder()
	writeStartError(plain, refusal)
	route, err := NewCurrentApplicationStartRoute(&gatedStartUseCase{gate: gate}, currentStartAuthConfig(), allowCurrentStartPermission())
	if err != nil {
		t.Fatal(err)
	}
	noticed := httptest.NewRecorder()
	route.ServeHTTP(noticed, currentStartRequest(validCurrentStartBody()))
	if plain.Code != noticed.Code {
		t.Fatalf("status %d, the package writer answers %d", noticed.Code, plain.Code)
	}
	var before, after map[string]json.RawMessage
	if json.Unmarshal(plain.Body.Bytes(), &before) != nil || json.Unmarshal(noticed.Body.Bytes(), &after) != nil {
		t.Fatalf("bodies %s / %s", plain.Body, noticed.Body)
	}
	if _, ok := after["blocked_notice"]; !ok || len(after) != len(before)+1 {
		t.Fatalf("members %v, want %v plus blocked_notice", after, before)
	}
	for key, value := range before {
		if string(after[key]) != string(value) {
			t.Fatalf("%s: %s, want %s", key, after[key], value)
		}
	}
}
