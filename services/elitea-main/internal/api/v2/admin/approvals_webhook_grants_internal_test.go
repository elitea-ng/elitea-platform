package admin

import (
	"context"
	"net/http"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

func TestWebhookGrantsAreAFieldOfTheApprovalsSectionThatDefaultsToForbidden(t *testing.T) {
	found := map[string]map[string]any{}
	for _, field := range webhookGrantFields(platformconfig.SectionApprovals) {
		found[field["key"].(string)] = field
	}
	switchField := found[platformconfig.KeyApprovalsWebhookGrants]
	if switchField == nil || switchField["default"] != platformconfig.WebhookGrantsForbidden {
		t.Fatalf("the switch field = %v; it must exist and default to forbidden", switchField)
	}
	for _, key := range []string{
		platformconfig.KeyWebhookGrantMaxRunsPerHour, platformconfig.KeyWebhookGrantMaxUsesPerDay,
		platformconfig.KeyWebhookGrantSpendMultiplier, platformconfig.KeyWebhookGrantDefaultDays,
		platformconfig.KeyWebhookGrantMaxDays,
	} {
		if found[key] == nil {
			t.Errorf("the field %s is missing", key)
		}
	}
	// It is its own field: the person's grant switch is a different key.
	if platformconfig.KeyApprovalsWebhookGrants == platformconfig.KeyApprovalsUnattendedGrants {
		t.Fatal("the webhook switch must not be the switch of the grants a person gives")
	}
}

func TestAWebhookGrantSaveIsChecked(t *testing.T) {
	good := map[string]any{
		platformconfig.KeyApprovalsWebhookGrants: "allowed", platformconfig.KeyWebhookGrantMaxRunsPerHour: float64(20),
	}
	if reason := validateApprovalsValues(platformconfig.SectionApprovals, good); reason != "" {
		t.Fatalf("a good save was refused: %s", reason)
	}
	for name, values := range map[string]map[string]any{
		"a switch that is a boolean":  {platformconfig.KeyApprovalsWebhookGrants: true},
		"a switch with a wrong word":  {platformconfig.KeyApprovalsWebhookGrants: "yes"},
		"runs per hour of zero":       {platformconfig.KeyWebhookGrantMaxRunsPerHour: float64(0)},
		"uses per day too many":       {platformconfig.KeyWebhookGrantMaxUsesPerDay: float64(10001)},
		"days that are not whole":     {platformconfig.KeyWebhookGrantMaxDays: 1.5},
		"a multiplier of text":        {platformconfig.KeyWebhookGrantSpendMultiplier: "ten"},
		"a default of days too large": {platformconfig.KeyWebhookGrantDefaultDays: float64(366)},
	} {
		if validateApprovalsValues(platformconfig.SectionApprovals, values) == "" {
			t.Errorf("%s: the save was accepted", name)
		}
	}
}

type countingLapser struct{ calls int }

func (c *countingLapser) SweepWebhookGrants(context.Context) (int, error) { c.calls++; return 0, nil }

func TestTheLapserOptionIgnoresNil(t *testing.T) {
	h := &Handler{}
	WithWebhookGrantLapser(nil)(h)
	if h.webhookGrants != nil {
		t.Fatal("a nil lapser was kept")
	}
	lapser := &countingLapser{}
	WithWebhookGrantLapser(lapser)(h)
	if h.webhookGrants == nil {
		t.Fatal("a lapser was not kept")
	}
	// Another section never reaches the lapser; the request is not read.
	h.lapseWebhookGrantsAfterSave(&http.Request{}, platformconfig.SectionBranding)
	if lapser.calls != 0 {
		t.Fatalf("calls = %d, want 0 for another section", lapser.calls)
	}
}
