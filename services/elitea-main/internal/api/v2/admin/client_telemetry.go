package admin

import (
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

// clientTelemetrySection is the client telemetry policy (ADR-0058 §12, story
// E9.1a). It is LIVE: the one nativepolicy cache reads it for the
// `client_policy.client_telemetry` of every native token response and the
// discovery document, and the platform settings response carries the web
// entry. A save invalidates that cache (config_values.go). Nothing is sent
// yet: the receiving route and the reporters are later stories. No narrower
// permission exists, so it takes platform.config.view and .manage, and needs
// no migration.
func clientTelemetrySection() map[string]any {
	const section = platformconfig.SectionClientTelemetry
	defaults := platformconfig.DefaultClientTelemetryPolicy()
	policyField := func(key, title, description, value string) map[string]any {
		return map[string]any{
			"key": key, "type": "string", "title": title, "description": description,
			"section": section, "default": value, "enum": platformconfig.TelemetryPolicyValues(),
		}
	}
	return map[string]any{
		"id":     section,
		"access": platformConfigAccess(adminaccess.AreaPlatform),
		"title":  "Client Telemetry",
		"description": "Whether the web, desktop and mobile apps may report errors to this deployment, and nobody " +
			"else. forbidden: the app sends nothing and hides the control. default_off: off until the person " +
			"turns it on in Settings. default_on: on until the person turns it off. required: on, and the " +
			"person cannot turn it off. A managed device takes its level from device management. Reports never " +
			"carry conversation content or file paths below the home directory.",
		"order":          7,
		"icon":           "bug_report",
		"always_visible": true,
		"fields": []map[string]any{
			policyField(platformconfig.KeyTelemetryWebPolicy, "Web Application",
				"The policy in a browser. Default default_on: the web application runs on this deployment's "+
					"own origin.", defaults.Web),
			policyField(platformconfig.KeyTelemetryDesktopPolicy, "Desktop App",
				"The policy on the desktop app, which also covers the web pages it shows. Default default_off.",
				defaults.Desktop),
			policyField(platformconfig.KeyTelemetryMobilePolicy, "Mobile App",
				"The policy on the mobile app. Default default_off.", defaults.Mobile),
			{
				"key": platformconfig.KeyTelemetryDefaultLevel, "type": "string", "title": "Level",
				"description": "What an app reports when its policy turns reporting on. errors (the default) " +
					"or errors_and_performance; no performance data is defined yet, so the apps send errors only.",
				"section": section, "default": defaults.Level, "enum": platformconfig.TelemetryLevelValues(),
			},
		},
	}
}
