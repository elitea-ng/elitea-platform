package agentexecution

import (
	"context"
	"errors"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/unattended"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/agentlifecycle"
	executiondomain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/execution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/guardrails"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

type grantControlsStub struct {
	settings platformconfig.ContentControlsSettings
}

func (s grantControlsStub) Get(context.Context) (platformconfig.ContentControlsSettings, error) {
	return s.settings, nil
}

type webhookGrantsStub struct{ allowed bool }

func (s webhookGrantsStub) Get(context.Context) (platformconfig.WebhookGrantSettings, error) {
	settings := platformconfig.DefaultWebhookGrantSettings()
	settings.Allowed = s.allowed
	return settings, nil
}

// guardrailsStub is the reader of the marks of the administrators.
type guardrailsStub struct {
	policy guardrails.Policy
	err    error
}

func (s guardrailsStub) Get(context.Context) (guardrails.Policy, error) { return s.policy, s.err }

func marked(toolkit string, tools ...string) guardrailsStub {
	return guardrailsStub{policy: guardrails.NewPolicy(guardrails.PolicyInput{
		SensitiveTools: map[string][]string{toolkit: tools},
	})}
}

var webhookGrantVersion = objectids.ApplicationVersionIDFromTestNumber(9)

func webhookGrantService(tier string) *CurrentApplicationStartService {
	service := grantTestService(tier)
	service.unattended.Controls = grantControlsStub{platformconfig.ContentControlsSettings{
		// The rule is on for the low tier here, so a send that the tier does not
		// ask for on its own is a conditional candidate.
		UntrustedReadThenActTiers: []agentlifecycle.Tier{agentlifecycle.TierLow},
	}}
	service.unattended.WebhookGrants = webhookGrantsStub{allowed: true}
	service.unattended.Guardrails = guardrailsStub{}
	return service
}

// webhookGrantTools is the frozen toolkit set of a webhook run: three toolkits
// with ids, and no other agent.
const webhookGrantTools = `[
 {"id": "11111111-1111-4111-8111-111111111111", "type": "jira", "toolkit_name": "jira", "settings": {"selected_tools": ["create_issue", "read_issue"],
  "pinned_tools": [{"name": "create_issue", "category": "write"}]}},
 {"id": "22222222-2222-4222-8222-222222222222", "type": "mcp", "toolkit_name": "bank", "settings": {"pinned_tools": [{"name": "pay", "category": "payment"}]}},
 {"id": "33333333-3333-4333-8333-333333333333", "type": "mcp", "toolkit_name": "mail", "settings": {"pinned_tools": [{"name": "send", "category": "external_send"}]}}
]`

var webhookGrantToolkitIDs = map[string]string{
	"jira": "11111111-1111-4111-8111-111111111111",
	"bank": "22222222-2222-4222-8222-222222222222",
	"mail": "33333333-3333-4333-8333-333333333333",
}

func webhookGrantTarget(tools ...unattended.Tool) unattendedTarget {
	target := grantTestTarget(nil)
	target.input = &runtimev1.AgentExecutionInputV1{Tools: []byte(webhookGrantTools)}
	target.triggerOrigin = executiondomain.TriggerOriginWebhook
	target.applicationVersionID = webhookGrantVersion
	ids := make([]string, 0, len(tools))
	for _, tool := range tools {
		ids = append(ids, webhookGrantToolkitIDs[tool.ToolkitName])
	}
	target.webhookGrant = &unattended.WebhookGrant{
		WebhookID: "5e7a9b1d-2f3a-4b8c-9d0e-4a6b8c0d2e3f", GrantID: "6f8b0c2e-3a4b-4c9d-8e1f-5b7c9d1e3f4a",
		VersionID: webhookGrantVersion, Tools: tools, ToolkitIDs: ids,
	}
	return target
}

func refusalReason(t *testing.T, err error) string {
	t.Helper()
	var refusal *unattended.RefusalError
	if !errors.As(err, &refusal) {
		t.Fatalf("error = %v, want a refusal", err)
	}
	return refusal.Reason
}

// A webhook grant is admitted only when every rule holds, and it is the SAME
// grant of the worker: one chain with no continuation, the ids of the webhook
// and of the grant row on the chain, and the named tools on the grant.
func TestAdmitWebhookGrantHolds(t *testing.T) {
	service := webhookGrantService("low")
	target := webhookGrantTarget(unattended.Tool{ToolkitName: "jira", ToolName: "create_issue"})
	grant, admission, err := service.admitUnattended(t.Context(), target)
	if err != nil {
		t.Fatal(err)
	}
	if len(grant.GetSensitiveTools()) != 1 || grant.GetSensitiveTools()[0].GetToolName() != "create_issue" ||
		grant.GetContinueStepLimit() || grant.GetContinueOutputLimit() {
		t.Fatalf("grant = %+v", grant)
	}
	start := admission.Start
	if start == nil || start.Limits.MaxContinuations != 0 || start.TriggerOrigin != "webhook" ||
		start.Grant.WebhookID != target.webhookGrant.WebhookID || start.Grant.WebhookGrantID != target.webhookGrant.GrantID {
		t.Fatalf("start = %+v", start)
	}
	if !ValidUnattendedGrant(grant) {
		t.Fatal("the admitted grant is not valid")
	}
	// The worker asks Main at every call of this grant, and of its
	// continuations (the chain's stored grant carries the marker).
	if !grant.GetWebhookGrant() {
		t.Fatal("the grant of a webhook does not tell the worker to ask at every call")
	}
	if !grantProto(start.Grant, start.OwnerUserID, "root-1", 1, start.Limits, 0).GetWebhookGrant() {
		t.Fatal("a continuation of a webhook run lost the marker")
	}
	// A retried start has the same grant id.
	again, _, err := service.admitUnattended(t.Context(), target)
	if err != nil || again.GetGrantId() != grant.GetGrantId() {
		t.Fatalf("retry = %v, %v", again.GetGrantId(), err)
	}
}

// Each refusal is typed, and none of them changes what a schedule or a webhook
// without a grant gets (the existing refusals keep their tests).
func TestAdmitWebhookGrantRefusals(t *testing.T) {
	jira := unattended.Tool{ToolkitName: "jira", ToolName: "create_issue"}
	mail := unattended.Tool{ToolkitName: "mail", ToolName: "send"}
	bank := unattended.Tool{ToolkitName: "bank", ToolName: "pay"}
	cases := []struct {
		name   string
		tier   string
		mutate func(*unattendedTarget, *CurrentApplicationStartService)
		tools  []unattended.Tool
		reason string
	}{
		{"a payment tool", "low", nil, []unattended.Tool{bank}, unattended.RefusedWebhookCategory},
		{"a tool outside the frozen set", "low", nil,
			[]unattended.Tool{{ToolkitName: "jira", ToolName: "delete_issue"}}, unattended.RefusedToolNotResolved},
		{"a run that holds another agent", "low", func(target *unattendedTarget, _ *CurrentApplicationStartService) {
			target.input = &runtimev1.AgentExecutionInputV1{Tools: []byte(grantTestTools)}
		}, []unattended.Tool{jira}, unattended.RefusedWebhookNested},
		{"two toolkits with one name", "low", func(target *unattendedTarget, _ *CurrentApplicationStartService) {
			target.input = &runtimev1.AgentExecutionInputV1{Tools: []byte(`[
 {"id": "11111111-1111-4111-8111-111111111111", "type": "jira", "toolkit_name": "jira", "settings": {}},
 {"id": "44444444-4444-4444-8444-444444444444", "type": "jira", "toolkit_name": "jira", "settings": {}}]`)}
		}, []unattended.Tool{jira}, unattended.RefusedWebhookNested},
		{"a toolkit that took the name of the granted one", "low", func(target *unattendedTarget, _ *CurrentApplicationStartService) {
			target.webhookGrant.ToolkitIDs = []string{"99999999-9999-4999-8999-999999999999"}
		}, []unattended.Tool{jira}, unattended.RefusedToolNotResolved},
		{"a frozen toolkit with no id", "low", func(target *unattendedTarget, _ *CurrentApplicationStartService) {
			target.input = &runtimev1.AgentExecutionInputV1{Tools: []byte(`[{"type": "jira", "toolkit_name": "jira", "settings": {}}]`)}
		}, []unattended.Tool{jira}, unattended.RefusedToolNotResolved},
		{"the critical tier", "critical", nil, []unattended.Tool{jira}, unattended.RefusedWebhookTier},
		{"a tier that needs a hitl node", "high", nil, []unattended.Tool{mail}, unattended.RefusedTierRequiresHITL},
		{"a send that asks only after an untrusted read", "low", nil, []unattended.Tool{mail}, unattended.RefusedConditional},
		{"a version that is not the one granted", "low", func(target *unattendedTarget, _ *CurrentApplicationStartService) {
			target.applicationVersionID = objectids.ApplicationVersionIDFromTestNumber(10)
		}, []unattended.Tool{jira}, unattended.RefusedWebhookVersion},
		{"the platform switch off", "low", func(_ *unattendedTarget, service *CurrentApplicationStartService) {
			service.unattended.WebhookGrants = webhookGrantsStub{allowed: false}
		}, []unattended.Tool{jira}, unattended.RefusedWebhookSwitchOff},
		{"no reader of the content controls", "low", func(_ *unattendedTarget, service *CurrentApplicationStartService) {
			service.unattended.Controls = nil
		}, []unattended.Tool{jira}, unattended.RefusedDisabled},
		{"an origin that is not a webhook", "low", func(target *unattendedTarget, _ *CurrentApplicationStartService) {
			target.triggerOrigin = executiondomain.TriggerOriginSchedule
		}, []unattended.Tool{jira}, unattended.RefusedOrigin},
		// A guardrail is not an approval of the approval policy: a grant never
		// lifts it. Each case fails when the start does not read the marks.
		{"a tool the administrators marked as sensitive", "low", func(_ *unattendedTarget, service *CurrentApplicationStartService) {
			service.unattended.Guardrails = marked("jira", "create_issue")
		}, []unattended.Tool{jira}, unattended.RefusedWebhookGuardrail},
		{"a tool marked by a wildcard", "low", func(_ *unattendedTarget, service *CurrentApplicationStartService) {
			service.unattended.Guardrails = marked("*", "create_issue")
		}, []unattended.Tool{jira}, unattended.RefusedWebhookGuardrail},
		{"marks that cannot be read", "low", func(_ *unattendedTarget, service *CurrentApplicationStartService) {
			service.unattended.Guardrails = guardrailsStub{err: errors.New("the settings are down")}
		}, []unattended.Tool{jira}, unattended.RefusedWebhookGuardrail},
		{"no reader of the marks", "low", func(_ *unattendedTarget, service *CurrentApplicationStartService) {
			service.unattended.Guardrails = nil
		}, []unattended.Tool{jira}, unattended.RefusedDisabled},
		{"a withheld category", "low", func(_ *unattendedTarget, service *CurrentApplicationStartService) {
			settings := platformconfig.DefaultUnattendedSettings()
			settings.Withheld = append(settings.Withheld, "write")
			service.unattended.Settings = grantSettingsStub{settings}
		}, []unattended.Tool{jira}, unattended.RefusedCategoryWithheld},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			service := webhookGrantService(tc.tier)
			target := webhookGrantTarget(tc.tools...)
			if tc.mutate != nil {
				tc.mutate(&target, service)
			}
			_, _, err := service.admitUnattended(t.Context(), target)
			if got := refusalReason(t, err); got != tc.reason {
				t.Fatalf("reason = %q, want %q", got, tc.reason)
			}
		})
	}
}

// The grant of a webhook never works with the switch of a person's grants, and
// a person's grant never works for a webhook: with approvals.unattended_grants
// off a webhook grant is still admitted, and a request body that names tools on
// the webhook origin is still refused.
func TestWebhookGrantUsesItsOwnSwitchOnly(t *testing.T) {
	service := webhookGrantService("low")
	disabled := platformconfig.DefaultUnattendedSettings()
	disabled.Enabled = false
	service.unattended.Settings = grantSettingsStub{disabled}
	if _, _, err := service.admitUnattended(t.Context(), webhookGrantTarget(unattended.Tool{ToolkitName: "jira", ToolName: "create_issue"})); err != nil {
		t.Fatalf("a webhook grant with the switch of people's grants off = %v", err)
	}
	named := grantTestTarget(&unattended.Request{SensitiveTools: []unattended.Tool{{ToolkitName: "jira", ToolName: "create_issue"}}})
	named.triggerOrigin = executiondomain.TriggerOriginWebhook
	if _, _, err := webhookGrantService("low").admitUnattended(t.Context(), named); refusalReason(t, err) != unattended.RefusedOrigin {
		t.Fatalf("a request that names tools on a webhook = %v", err)
	}
}

// The grant and a request body never meet: a start that has both is invalid.
func TestWebhookGrantWithARequestIsInvalid(t *testing.T) {
	target := webhookGrantTarget(unattended.Tool{ToolkitName: "jira", ToolName: "create_issue"})
	target.request = &unattended.Request{ContinueStepLimit: true}
	if _, _, err := webhookGrantService("low").admitUnattended(t.Context(), target); !errors.Is(err, ErrInvalidCurrentAgentStart) {
		t.Fatalf("err = %v", err)
	}
}

// A grant that a person gave is applied by the worker as before: no marker.
func TestAGrantOfAPersonHasNoWebhookMarker(t *testing.T) {
	stored := unattended.Grant{GrantID: "g", SensitiveTools: []unattended.Tool{{ToolkitName: "jira", ToolName: "create_issue"}}}
	if grantProto(stored, objectids.UserIDFromTestNumber(1), "", 0, unattended.Limits{}, 0).GetWebhookGrant() {
		t.Fatal("a grant without a webhook carries the webhook marker")
	}
}
