package agentexecution

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/chatdiscovery"
)

type limitsBackendStub struct {
	OrchestratorCapabilityBackend
	spec    []byte
	refusal AdmitDelegatedLaunchOutcome
	seen    AdmitDelegatedLaunchRequest
}

func (s *limitsBackendStub) DescribeCapability(context.Context, DescribeCapabilityRequest) (DescribeCapabilityOutcome, error) {
	return DescribeCapabilityOutcome{Kind: "agent", SpecJSON: s.spec}, nil
}

func (s *limitsBackendStub) AdmitDelegatedLaunch(_ context.Context, req AdmitDelegatedLaunchRequest) (AdmitDelegatedLaunchOutcome, error) {
	s.seen = req
	return s.refusal, nil
}

func limitsService(t *testing.T, backend *limitsBackendStub, mode chatdiscovery.Mode) *OrchestratorCapabilityService {
	t.Helper()
	service, err := NewOrchestratorCapabilityService(backend)
	if err != nil {
		t.Fatal(err)
	}
	return service.WithDiscovery(discoveryGateStub{mode: mode})
}

// The budget of the turn holds the limits of the mode; legacy keeps its
// numbers. The limits travel in the input, so a paused turn that goes on gets
// the same budget.
func TestRootBudgetFollowsTheMode(t *testing.T) {
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	budget := func(mode chatdiscovery.Mode) *RootBudget {
		service, admissions := discoveryStartService(t, discoveryGateStub{mode: mode})
		request := leadAdhocRequest()
		request.OrchestratorEnabled = true
		if _, err := service.StartCurrentAdhoc(context.Background(), request); err != nil {
			t.Fatal(err)
		}
		return DefaultRootBudget("root", objectids.ProjectIDFromTestNumber(7), now).
			WithDiscoveryLimits(admissions.requests[0].Input.GetOrchestratorConfig().GetCapabilityList().GetLimits())
	}
	legacy, governed := budget(chatdiscovery.ModeLegacy), budget(chatdiscovery.ModeGoverned)
	if *legacy != *DefaultRootBudget("root", objectids.ProjectIDFromTestNumber(7), now) {
		t.Errorf("legacy = %+v", legacy)
	}
	want := *legacy
	want.MaxChildSpawns, want.MaxTokens, want.MaxCostMicros = 3, 300_000, 5_000_000
	if *governed != want {
		t.Errorf("governed = %+v, want %+v", governed, want)
	}
}

func TestLaunchLimitsByMode(t *testing.T) {
	t.Parallel()
	launch := AdmitDelegatedLaunchRequest{
		ProjectID: objectids.ProjectIDFromTestNumber(7), ActorUserID: objectids.UserIDFromTestNumber(3),
		ParentExecutionID: "root", Kind: "agent", ID: objectids.ObjectIDFromTestNumber(4),
		DiscoveryFloorSupported: true,
	}
	for _, tt := range []struct {
		mode                 chatdiscovery.Mode
		message, wantMessage string
		conversation         int
	}{
		{chatdiscovery.ModeLegacy, "spent", "spent", 0},
		{chatdiscovery.ModeGoverned, "spent", LimitReached + "this turn can start no more agents or pipelines. Answer with what you have.", 12},
		{chatdiscovery.ModeGoverned, LimitReached + "this conversation", LimitReached + "this conversation", 12},
	} {
		backend := &limitsBackendStub{refusal: AdmitDelegatedLaunchOutcome{RefusalCode: LaunchRefusalBudgetExceeded, RefusalMessage: tt.message}}
		out, err := limitsService(t, backend, tt.mode).AdmitDelegatedLaunch(context.Background(), launch)
		if err != nil || out.RefusalMessage != tt.wantMessage || backend.seen.MaxConversationLaunches != tt.conversation {
			t.Errorf("%s: %+v, %d, %v", tt.mode, out, backend.seen.MaxConversationLaunches, err)
		}
	}
}

func TestDescribeByMode(t *testing.T) {
	t.Parallel()
	variables := make([]map[string]string, 400)
	for i := range variables {
		variables[i] = map[string]string{"name": fmt.Sprintf("variable_%03d", i)}
	}
	small := map[string]any{
		"id": "x", "name": "Refunds", "description": "Pays refunds.", "data_classes": []string{"personal"},
		"settings": map[string]string{"url": "https://internal.example"}, "instructions": "secret rule",
		"variables":         []map[string]string{{"name": "order", "has_default": "true"}},
		"attached_toolkits": []map[string]string{{"name": "Team Jira", "type": "jira"}, {"name": "Old Jira", "type": "jira"}},
	}
	raw, _ := json.Marshal(small)
	describe := func(mode chatdiscovery.Mode, spec []byte) DescribeCapabilityOutcome {
		out, err := limitsService(t, &limitsBackendStub{spec: spec}, mode).DescribeCapability(context.Background(), DescribeCapabilityRequest{
			ProjectID: objectids.ProjectIDFromTestNumber(7), ActorUserID: objectids.UserIDFromTestNumber(3),
			Kind: "agent", ID: objectids.ObjectIDFromTestNumber(4),
		})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	if got := describe(chatdiscovery.ModeLegacy, raw); string(got.SpecJSON) != string(raw) {
		t.Errorf("legacy = %s", got.SpecJSON)
	}
	want := `{"name":"Refunds","description":"Pays refunds.","inputs":["order"],"toolkits":["Team Jira","Old Jira"],"tool_groups":["jira"]}`
	if got := describe(chatdiscovery.ModeGoverned, raw); string(got.SpecJSON) != want || got.Truncated {
		t.Errorf("governed = %s", got.SpecJSON)
	}
	for name, description := range map[string]string{"plain": strings.Repeat("d", 20_000), "escaped": strings.Repeat("<", 20_000)} {
		big, _ := json.Marshal(map[string]any{"name": "Big", "description": description, "variables": variables})
		got := describe(chatdiscovery.ModeGoverned, big)
		if len(got.SpecJSON) > GovernedDescribeBytes || !got.Truncated || !json.Valid(got.SpecJSON) || !strings.Contains(string(got.SpecJSON), `"Big"`) {
			t.Errorf("%s: %d bytes, truncated %v", name, len(got.SpecJSON), got.Truncated)
		}
	}
}
