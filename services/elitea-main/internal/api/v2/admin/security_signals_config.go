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
// (repos.RecordSecuritySignalsConfigChangeTx).
//
// Only the severity overrides take effect in this release: ingest applies
// them through a per-replica cache (platformconfig.SeverityOverrideCache)
// that a save on this replica drops at once and that other replicas read
// again within 15 seconds. Each other field names the story that applies it.

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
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

func (h *Handler) invalidateSecuritySignalOverrides(section string) {
	if h.securitySignalOverrides != nil && section == platformconfig.SectionSecuritySignals {
		h.securitySignalOverrides.Invalidate()
	}
}

// pendingFieldNote says, on a stored key nothing applies yet, which story
// applies it.
func pendingFieldNote(key string) string {
	story, ok := platformconfig.SecuritySignalPendingKeys()[key]
	if !ok {
		return ""
	}
	return " Stored and validated; nothing applies it yet: story " + story + " does."
}

func securitySignalsSection() map[string]any {
	const section = platformconfig.SectionSecuritySignals
	defaults := platformconfig.DefaultSecuritySignalSettings()
	categories := platformconfig.SignalCategories(securitysignal.Builtin())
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
			"is a config.changed security audit event that names the changed keys. A saved override applies " +
			"to new signals within 15 seconds.",
		"order": 11,
		"icon":  "shield",
		"fields": []map[string]any{
			{
				"key":   platformconfig.KeySecuritySignalsEnabledCategories,
				"type":  "array",
				"items": map[string]any{"type": "string", "enum": categories},
				"title": "Enabled Categories",
				"description": "The signal categories that are recorded. platform cannot be removed: it holds the " +
					"floor types." + pendingFieldNote(platformconfig.KeySecuritySignalsEnabledCategories),
				"section":  section,
				"default":  enabled,
				"maxItems": len(categories),
			},
			{
				"key":   platformconfig.KeySecuritySignalsSeverityOverrides,
				"type":  "array",
				"items": map[string]any{"type": "string", "maxLength": 256},
				"title": "Severity Overrides",
				"description": "One entry per override: type=severity changes every row of a type, " +
					"type:disposition=severity or type:disposition:value=severity changes one row. Severities: " +
					"info, low, medium, high, critical. A one-row override wins over a whole-type override. A " +
					"floor type cannot go below its default. A project can only raise a severity. At most " +
					fmt.Sprint(platformconfig.MaxSeverityOverrides) + " entries.",
				"section":  section,
				"default":  []any{},
				"maxItems": platformconfig.MaxSeverityOverrides,
			},
			{
				"key":   platformconfig.KeySecuritySignalsCoalescingWindow,
				"type":  "integer",
				"title": "Coalescing Window (seconds)",
				"description": fmt.Sprintf("Repeats of one signal inside this window become one ledger row, for "+
					"types without a window of their own. From %d to %d.%s",
					platformconfig.MinSecuritySignalWindowSeconds, platformconfig.MaxSecuritySignalWindowSeconds,
					pendingFieldNote(platformconfig.KeySecuritySignalsCoalescingWindow)),
				"section": section,
				"default": platformconfig.DefaultSecuritySignalWindowSeconds,
				"minimum": platformconfig.MinSecuritySignalWindowSeconds,
				"maximum": platformconfig.MaxSecuritySignalWindowSeconds,
			},
			enumField(platformconfig.KeySecuritySignalsContentLevelCeiling, "Content Level Ceiling",
				"The most content a signal export may carry: metadata, a reference, or an excerpt.",
				platformconfig.ContentLevels(), defaults.ContentLevelCeiling),
			enumField(platformconfig.KeySecuritySignalsDefaultIdentityMode, "Default Identity Mode",
				"Whether a new platform sink names people (identified) or uses pseudonyms (pseudonymous).",
				platformconfig.IdentityModes(), defaults.DefaultIdentityMode),
			enumField(platformconfig.KeySecuritySignalsAddressTruncation, "Address Truncation",
				"Exports keep /24 of an IPv4 and /48 of an IPv6 address (truncated) or the full address.",
				platformconfig.AddressTruncations(), defaults.AddressTruncation),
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
		"section":     platformconfig.SectionSecuritySignals,
		"default":     def,
	}
}

// validateSecuritySignalsValues applies the section's rules: categories of
// the registry with platform kept, override entries that address registered
// rows with the floor rule, the window bounds and the enumerations.
func validateSecuritySignalsValues(section string, values map[string]any) string {
	if section != platformconfig.SectionSecuritySignals {
		return ""
	}
	return platformconfig.ValidateSecuritySignalsValues(securitysignal.Builtin(), values)
}

// readSecuritySignalsPriorTx reads the section as stored before a save, for
// the audit event's changed keys.
func readSecuritySignalsPriorTx(ctx context.Context, tx pgx.Tx, section string) (platformconfig.Values, error) {
	if section != platformconfig.SectionSecuritySignals {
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
	if section != platformconfig.SectionSecuritySignals {
		return nil
	}
	return repos.RecordSecuritySignalsConfigChangeTx(ctx, tx, prior, values, auditPrincipalRef(ctx, author))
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
