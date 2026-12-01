package main

import "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"

// breakGlassPostureSources gathers the deployment facts the break-glass
// posture checks read beside the database: whether the client-address and
// sealed-page source lists are set, and whether the notice webhook is on.
// The sign-in planes come from adminaccess.CurrentSignInPlanes, which
// main records at boot (signInPlanesAtBoot). The sealed range is read from
// the same environment variable the sealed page enforces, so the check and
// the page can never disagree.
func breakGlassPostureSources(getenv func(string) string, trustedProxiesConfigured bool) adminaccess.BreakGlassPostureSources {
	return adminaccess.BreakGlassPostureSources{
		TrustedProxyCIDRsConfigured: trustedProxiesConfigured,
		SealedSourceRangeConfigured: sealedSourceRangeConfigured(getenv),
		NoticeWebhookConfigured:     adminaccess.NoticeWebhookEnabled(),
	}
}
