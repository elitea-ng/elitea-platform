package admin

// The security_signals Configuration section (ADR-0058 decision 8, story
// E0.10a, issue 2337).
//
// Until ADR-0058 E5.1 (issue 2403) seeds security.signals.view and
// security.signals.manage, the section is guarded by platform.config.view
// and platform.config.manage (owner decision 2026-12-03): a holder of
// platform.config.manage can lower a non-floor type's severity. A floor
// type's severity never goes below its registry default, and every save is
// one config.changed security audit event in the save's transaction
// (signalconfig.RecordSecuritySignalsConfigChangeTx).
//
// A key the section has never saved reads as the chart's boot default
// (main.securitySignals, ADR-0058 E0.10b); a saved key wins over it.
//
// Ingest applies the severity overrides, the enabled categories and the
// coalescing window through a per-replica cache
// (signalconfig.SeverityOverrideCache) that a save on this replica drops at
// once and that other replicas read again within 15 seconds. A save that
// records less raises platform.control_disabled (ADR-0058 E0.15a). The
// sign-in security notice (disclosure_text, ADR-0058 E0.13) is read by the
// sign-in pages within 15 seconds (browserauth.DisclosureSource). Each
// other field names the story that applies it.

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/signalconfig"
)

// WithSecuritySignalOverridesCache supplies the cache a security_signals
// save drops.
func WithSecuritySignalOverridesCache(cache SectionInvalidator) Option {
	return func(h *Handler) {
		if cache != nil {
			h.securitySignalOverrides = cache
		}
	}
}

// WithSecurityNoticeCache supplies the blocked notice settings cache
// (platformconfig.SecurityNoticeReader) a security_signals save drops, so
// this replica's notices name the control, or stop naming it, at once.
func WithSecurityNoticeCache(cache SectionInvalidator) Option {
	return func(h *Handler) {
		if cache != nil {
			h.securityNotice = cache
		}
	}
}

func (h *Handler) invalidateSecuritySignalOverrides(section string) {
	if section != signalconfig.SectionSecuritySignals {
		return
	}
	if h.securitySignalOverrides != nil {
		h.securitySignalOverrides.Invalidate()
	}
	if h.securityNotice != nil {
		h.securityNotice.Invalidate()
	}
}

// pendingFieldNote says, on a stored key nothing applies yet, which story
// applies it.
func pendingFieldNote(key string) string {
	story, ok := signalconfig.SecuritySignalPendingKeys()[key]
	if !ok {
		return ""
	}
	return " Stored and validated; nothing applies it yet: story " + story + " does."
}

func securitySignalsSection() map[string]any {
	const section = signalconfig.SectionSecuritySignals
	defaults := signalconfig.DefaultSecuritySignalSettings()
	categories := signalconfig.SignalCategories(securitysignal.Builtin())
	enabled := make([]any, 0, len(defaults.EnabledCategories))
	for _, c := range defaults.EnabledCategories {
		enabled = append(enabled, c)
	}
	return map[string]any{
		"id":     section,
		"access": platformConfigAccess(adminaccess.AreaSecurity),
		"title":  "Security Signals",
		"description": "Severity overrides and the privacy settings of security signals. Until the security " +
			"signal permissions exist, platform.config.manage saves this section, so its holder can lower the " +
			"severity of a type that is not a floor type. A floor type never goes below its default. Each save " +
			"is a config.changed security audit event that names the changed keys. A save that switches a " +
			"category off, lowers a severity or widens the coalescing window also raises a " +
			"platform.control_disabled signal. A saved value applies to new signals within 15 seconds.",
		"order": 11,
		"icon":  "shield",
		"fields": []map[string]any{
			{
				"key":   signalconfig.KeySecuritySignalsEnabledCategories,
				"type":  "array",
				"items": map[string]any{"type": "string", "enum": categories},
				"title": "Enabled Categories",
				"description": "The signal categories that are recorded. platform cannot be removed: it holds the " +
					"floor types. A floor type of another category is still recorded when its category is off." +
					pendingFieldNote(signalconfig.KeySecuritySignalsEnabledCategories),
				"section":  section,
				"default":  enabled,
				"maxItems": len(categories),
			},
			{
				"key":   signalconfig.KeySecuritySignalsSeverityOverrides,
				"type":  "array",
				"items": map[string]any{"type": "string", "maxLength": 256},
				"title": "Severity Overrides",
				"description": "One entry per override: type=severity changes every row of a type, " +
					"type:disposition=severity or type:disposition:value=severity changes one row. Severities: " +
					"info, low, medium, high, critical. A one-row override wins over a whole-type override. A " +
					"floor type cannot go below its default. A project can only raise a severity. At most " +
					fmt.Sprint(signalconfig.MaxSeverityOverrides) + " entries.",
				"section":  section,
				"default":  []any{},
				"maxItems": signalconfig.MaxSeverityOverrides,
			},
			{
				"key":   signalconfig.KeySecuritySignalsCoalescingWindow,
				"type":  "integer",
				"title": "Coalescing Window (seconds)",
				"description": fmt.Sprintf("Repeats of one signal inside this window become one ledger row, for "+
					"types without a window of their own. From %d to %d.%s",
					signalconfig.MinSecuritySignalWindowSeconds, signalconfig.MaxSecuritySignalWindowSeconds,
					pendingFieldNote(signalconfig.KeySecuritySignalsCoalescingWindow)),
				"section": section,
				"default": int64(defaults.CoalescingWindow / time.Second),
				"minimum": signalconfig.MinSecuritySignalWindowSeconds,
				"maximum": signalconfig.MaxSecuritySignalWindowSeconds,
			},
			enumField(signalconfig.KeySecuritySignalsContentLevelCeiling, "Content Level Ceiling",
				"The most content a signal export may carry: metadata, a reference, or an excerpt. A sink above "+
					"the ceiling exports at the ceiling. A reference is a signed token that expires after 7 days; it "+
					"names a stored step, never its content. An excerpt also needs the project's excerpt switch.",
				signalconfig.ContentLevels(), defaults.ContentLevelCeiling),
			enumField(signalconfig.KeySecuritySignalsDefaultIdentityMode, "Default Identity Mode",
				"Whether a new operator or administrator sink names people (identified) or uses pseudonyms (pseudonymous). "+
					"The two environment sinks stay identified. Under pseudonymous, switching a sink to identified needs "+
					"the re-identify permission and a stated reason, and raises platform.sink_changed. "+
					"Not in force before the sink administration release (#2390): nothing creates a sink or changes its mode yet.",
				signalconfig.IdentityModes(), defaults.DefaultIdentityMode),
			enumField(signalconfig.KeySecuritySignalsAddressTruncation, "Address Truncation",
				"Exports keep /24 of an IPv4 and /48 of an IPv6 address (truncated) or the full address. "+
					"Switching to full raises platform.sink_changed. A truncated address is still personal data. "+
					"The ledger keeps the clear address only until the address sweeper truncates it.",
				signalconfig.AddressTruncations(), defaults.AddressTruncation),
			{
				"key":   signalconfig.KeySecuritySignalsDisclosureText,
				"type":  "string",
				"title": "Sign-in Security Notice",
				"description": fmt.Sprintf("The sentence both sign-in pages show under the form, telling people that "+
					"security events are recorded. Plain text, at most %d characters, no markup. Empty shows no "+
					"notice. Your organisation's legal function owns the wording. If the stored value cannot be "+
					"read, the pages show the default sentence.", platformconfig.MaxSecurityDisclosureTextRunes),
				"section":   section,
				"default":   defaults.DisclosureText,
				"maxLength": platformconfig.MaxSecurityDisclosureTextRunes,
			},
			{
				"key":   signalconfig.KeySecuritySignalsNoticeShowControlName,
				"type":  "boolean",
				"title": "Name the Control in Chat Notices",
				"description": "When a control stops a request, the chat says which kind of control it was. Turn " +
					"this on to also show the name an administrator gave the control. The notice never shows " +
					"what the control matched. Chat notices read a change within 15 seconds.",
				"section": section,
				"default": defaults.NoticeShowControlName,
			},
			{
				"key":   signalconfig.KeySecuritySignalsProjectSinksEnabled,
				"type":  "boolean",
				"title": "Allow Project Export Sinks",
				"description": "Lets a project administrator add webhook export sinks that receive only that " +
					"project's events. Off by default. While it is off no project sink can be created or changed, " +
					"and the export sends nothing to the project sinks that exist; their events wait and are sent " +
					"when it is turned on again. Turning it on raises platform.sink_changed; turning it off raises " +
					"platform.control_disabled.",
				"section": section,
				"default": defaults.ProjectSinksEnabled,
			},
			enumField(signalconfig.KeySecuritySignalsProjectSinkIdentityCeiling, "Project Sink Identity Ceiling",
				"The most identified mode a project sink may have. Pseudonymous by default: a project sink then never "+
					"names people. Raising it to identified raises platform.sink_changed; a project sink set to "+
					"identified still needs the re-identify permission and a stated reason under a pseudonymous "+
					"default identity mode.",
				signalconfig.IdentityModes(), defaults.ProjectSinkIdentityCeiling),
			enumField(signalconfig.KeySecuritySignalsProjectSinkContentCeiling, "Project Sink Content Ceiling",
				"The most content a project sink may carry: metadata, a reference, or an excerpt. A project sink above "+
					"this ceiling, or above the content level ceiling, exports at the lower ceiling. Raising it raises "+
					"platform.sink_changed.",
				signalconfig.ContentLevels(), defaults.ProjectSinkContentCeiling),
		},
	}
}

func enumField(key, title, description string, allowed []string, def string) map[string]any {
	return map[string]any{
		"key":         key,
		"type":        "string",
		"enum":        allowed,
		"title":       title,
		"description": description + pendingFieldNote(key),
		"section":     signalconfig.SectionSecuritySignals,
		"default":     def,
	}
}

// validateSecuritySignalsValues applies the section's rules: categories of
// the registry with platform kept, override entries that address registered
// rows with the floor rule, the window bounds and the enumerations.
func validateSecuritySignalsValues(section string, values map[string]any) string {
	if section != signalconfig.SectionSecuritySignals {
		return ""
	}
	return signalconfig.ValidateSecuritySignalsValues(securitysignal.Builtin(), values)
}

// readSecuritySignalsPriorTx reads the section as stored before a save, for
// the audit event's changed keys.
func readSecuritySignalsPriorTx(ctx context.Context, tx pgx.Tx, section string) (platformconfig.Values, error) {
	if section != signalconfig.SectionSecuritySignals {
		return nil, nil
	}
	// Saves of the section run one at a time, so each event's changed keys
	// are measured against the values the save actually replaces.
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('centry.platform_config:security_signals'))`); err != nil {
		return nil, err
	}
	return platformconfig.LoadVia(ctx, func(ctx context.Context, sql string, args ...any) (platformconfig.Rows, error) {
		return tx.Query(ctx, sql, args...)
	}, section)
}

// recordSecuritySignalsTx appends the save's config.changed event.
func recordSecuritySignalsTx(ctx context.Context, tx pgx.Tx, section string, prior platformconfig.Values, values map[string]any, author string) error {
	if section != signalconfig.SectionSecuritySignals {
		return nil
	}
	return signalconfig.RecordSecuritySignalsConfigChangeTx(ctx, tx, prior, values, auditPrincipalRef(ctx, author))
}

// auditPrincipalRef is the author's user id, the form the project override
// events carry, so one operator correlates across both; the author string
// when the principal has none.
func auditPrincipalRef(ctx context.Context, author string) string {
	if principal, ok := auth.UserFromContext(ctx); ok {
		for _, id := range []string{principal.UserID, principal.ID} {
			if n, err := strconv.ParseInt(strings.TrimSpace(id), 10, 64); err == nil && n > 0 {
				return strconv.FormatInt(n, 10)
			}
		}
	}
	return strings.TrimSpace(author)
}
