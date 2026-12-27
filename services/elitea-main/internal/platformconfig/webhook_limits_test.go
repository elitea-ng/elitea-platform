package platformconfig

import "testing"

func TestWebhookLimitsDefaultsAndClamping(t *testing.T) {
	if got := WebhookLimitsFromValues(Values{}); got != DefaultWebhookLimits() ||
		got.InFlight != 4 || got.PerWindow != 30 || got.InFlightPerProject != 10 || got.WaitingApproval != 10 {
		t.Fatalf("defaults = %+v", got)
	}
	got := WebhookLimitsFromValues(Values{
		KeyWebhookMaxInFlight: float64(50), KeyWebhookMaxInFlightCeiling: float64(8),
		KeyWebhookMaxPerWindow: float64(0), KeyWebhookMaxInFlightPerProject: "many",
	})
	if got.InFlightCeiling != 8 || got.InFlight != 8 {
		t.Fatalf("a default above its ceiling must be lowered: %+v", got)
	}
	if got.PerWindow != MinWebhookLimit || got.InFlightPerProject != DefaultWebhookMaxPerProject {
		t.Fatalf("clamp or fallback wrong: %+v", got)
	}
}

func TestWebhookLimitsOfOneWebhookStayInsideTheCeiling(t *testing.T) {
	platform := WebhookLimitsFromValues(Values{})
	low, high := 2, 5000
	got := platform.Effective(WebhookOverrides{InFlight: &low, PerWindow: &high})
	if got.InFlight != 2 || got.PerWindow != platform.PerWindowCeiling || got.WaitingApproval != platform.WaitingApproval {
		t.Fatalf("effective = %+v", got)
	}
	if other := platform.Effective(WebhookOverrides{}); other.InFlight != 4 {
		t.Fatalf("no override must take the default: %+v", other)
	}
}
