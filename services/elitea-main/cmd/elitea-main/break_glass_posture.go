package main

import "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"

// breakGlassPostureSources gathers the deployment facts the break-glass
// posture checks read: which sign-in planes serve, whether the client-address
// and sealed-page source lists are set, and whether the notice webhook is on.
// The sealed range is read from the same environment variable the sealed page
// enforces, so the check and the page can never disagree.
func breakGlassPostureSources(getenv func(string) string, singleSignOnFromEnvironment, formSignInEnabled, trustedProxiesConfigured bool) adminaccess.BreakGlassPostureSources {
	return adminaccess.BreakGlassPostureSources{
		SingleSignOnFromEnvironment: singleSignOnFromEnvironment,
		FormSignInEnabled:           formSignInEnabled,
		TrustedProxyCIDRsConfigured: trustedProxiesConfigured,
		SealedSourceRangeConfigured: sealedSourceRangeConfigured(getenv),
		NoticeWebhookConfigured:     adminaccess.NoticeWebhookEnabled(),
	}
}
