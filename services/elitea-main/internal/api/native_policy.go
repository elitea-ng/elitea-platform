package api

import (
	"context"

	v2discovery "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/discovery"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/clienttelemetry"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/nativepolicy"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

// The discovery consumer of the native client policy (ADR-0025 WP4), adapted
// from the ONE nativepolicy.Service the router holds — the token response
// (Service.Decorate) and the 426 gate (Service.MinimumFor) read the same
// instance, so the three cannot disagree about the policy.

// nativePolicyDiscovery is the discovery document's ClientPolicySource.
type nativePolicyDiscovery struct{ policy *nativepolicy.Service }

// PublicPolicy implements v2discovery.ClientPolicySource: the public subset
// (decision 5 names no subset; this one is what a client may act on BEFORE
// sign-in — whether it may run without a device lock, may store anything
// offline, and how old it may be) and the per-client effective minimums.
func (d nativePolicyDiscovery) PublicPolicy(ctx context.Context) (v2discovery.PublicPolicy, map[string]string, error) {
	policy, minimums, err := d.policy.Minimums(ctx)
	if err != nil {
		return v2discovery.PublicPolicy{}, nil, err
	}
	return v2discovery.PublicPolicy{
		RequireDeviceLock: policy.RequireDeviceLock,
		OfflineEnabled:    policy.OfflineEnabled(),
		MinClientVersion:  policy.MinClientVersion,

		AllowShareOut:            policy.AllowShareOut,
		AllowShareIn:             policy.AllowShareIn,
		AllowCloudSTT:            policy.AllowCloudSTT,
		NotificationPreview:      policy.NotificationPreview,
		AllowNotificationActions: policy.AllowNotificationActions,
		AllowSystemSurfaces:      policy.AllowSystemSurfaces,

		LocalWorkAllowed: policy.LocalWork.Allowed,
		SupportContact:   policy.SupportContact,

		// The two native kinds' enums only (ADR-0058 §12): the document is
		// anonymous, so it cannot carry the caller's own kind.
		ClientTelemetry: v2discovery.PublicClientTelemetry{
			Desktop: telemetrySetting(clienttelemetry.EntryFor(policy.Telemetry, clienttelemetry.KindDesktop)),
			Mobile:  telemetrySetting(clienttelemetry.EntryFor(policy.Telemetry, clienttelemetry.KindMobile)),
		},
	}, minimums, nil
}

// telemetrySetting copies the two enums of one kind's entry.
func telemetrySetting(entry platformconfig.ClientTelemetry) v2discovery.TelemetrySetting {
	return v2discovery.TelemetrySetting{Policy: entry.Policy, Level: entry.Level}
}
