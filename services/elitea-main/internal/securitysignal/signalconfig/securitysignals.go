package signalconfig

// The `security_signals` section (ADR-0058 decision 8, story E0.10a, issue
// 2337): the enabled categories, the severity overrides, the coalescing
// window, the content level ceiling, the default identity mode and the
// address truncation.
//
// Only the severity overrides take effect in this release: ingest applies
// them (severityoverrides.go, SeverityOverrideCache). The other keys are
// stored, validated and read by SecuritySignalSettingsFromValues; the story
// that applies each one is named on its field (the admin section) and in
// securitySignalPendingKeys below. Applying the category switch or a wider
// window before E0.15 (#2561, #2641) adds platform.control_disabled would let
// a save see less without a signal.
//
// The platform section is the live value; the chart value of E0.10b (#2635)
// is the boot default (SetBootDefaults): a key never saved reads as the
// chart value.

import (
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

// SectionSecuritySignals is the security signal configuration section.
const SectionSecuritySignals = "security_signals"

// Keys of SectionSecuritySignals.
const (
	KeySecuritySignalsEnabledCategories   = "enabled_categories"
	KeySecuritySignalsSeverityOverrides   = "severity_overrides"
	KeySecuritySignalsCoalescingWindow    = "coalescing_window_seconds"
	KeySecuritySignalsContentLevelCeiling = "content_level_ceiling"
	KeySecuritySignalsDefaultIdentityMode = "default_identity_mode"
	KeySecuritySignalsAddressTruncation   = "address_truncation"
)

// SecuritySignalKeys are the section's keys, in form order.
func SecuritySignalKeys() []string {
	return []string{
		KeySecuritySignalsEnabledCategories, KeySecuritySignalsSeverityOverrides,
		KeySecuritySignalsCoalescingWindow, KeySecuritySignalsContentLevelCeiling,
		KeySecuritySignalsDefaultIdentityMode, KeySecuritySignalsAddressTruncation,
	}
}

// SecuritySignalPendingKeys names, for each stored key that nothing applies
// yet, the story that applies it. The section's field descriptions say it.
func SecuritySignalPendingKeys() map[string]string {
	return map[string]string{
		KeySecuritySignalsEnabledCategories:   "E0.15a (#2561)",
		KeySecuritySignalsCoalescingWindow:    "E0.15a (#2561)",
		KeySecuritySignalsContentLevelCeiling: "E7.1a (#2429)",
		KeySecuritySignalsDefaultIdentityMode: "E0.9b (#2634)",
		// The export of signals (E0.8a, #2335) reads it through
		// securitysignal.ExportClientAddress (E7.4, #2432).
		KeySecuritySignalsAddressTruncation: "E0.8a (#2335)",
	}
}

// Bounds and enumerations of the section.
const (
	// The coalescing window applies to types without a window of their own
	// (the registry's DefaultWindow is the default).
	MinSecuritySignalWindowSeconds     = securitysignal.MinCoalescingWindowSeconds
	MaxSecuritySignalWindowSeconds     = securitysignal.MaxCoalescingWindowSeconds
	DefaultSecuritySignalWindowSeconds = int64(securitysignal.DefaultWindow / time.Second)

	// MaxSeverityOverrides caps the platform list and each project's rows.
	MaxSeverityOverrides = 256
	// maxSeverityOverrideEntryBytes bounds one entry of the list.
	maxSeverityOverrideEntryBytes = 256

	ContentLevelMetadata  = securitysignal.ContentLevelMetadata
	ContentLevelReference = securitysignal.ContentLevelReference
	ContentLevelExcerpt   = securitysignal.ContentLevelExcerpt

	IdentityModeIdentified   = securitysignal.IdentityModeIdentified
	IdentityModePseudonymous = securitysignal.IdentityModePseudonymous

	// AddressTruncated keeps /24 for IPv4 and /48 for IPv6 in exports.
	AddressTruncated = securitysignal.AddressTruncated
	AddressFull      = securitysignal.AddressFull
)

// ContentLevels, IdentityModes and AddressTruncations are the enumerations.
func ContentLevels() []string { return securitysignal.ContentLevels() }

// IdentityModes is the closed set of default_identity_mode.
func IdentityModes() []string { return securitysignal.IdentityModes() }

// AddressTruncations is the closed set of address_truncation.
func AddressTruncations() []string { return securitysignal.AddressForms() }

// SignalCategories are the categories of the registry, sorted. The
// platform category holds the floor types and cannot be switched off.
func SignalCategories(reg *securitysignal.Registry) []string { return securitysignal.Categories(reg) }

// requiredSignalCategory is the category that stays enabled.
const requiredSignalCategory = securitysignal.RequiredCategory

// SecuritySignalSettings is the section, read.
type SecuritySignalSettings struct {
	EnabledCategories   []string
	SeverityOverrides   []SeverityOverride
	CoalescingWindow    time.Duration
	ContentLevelCeiling string
	DefaultIdentityMode string
	AddressTruncation   string
}

// bootDefaults holds the chart's boot defaults (SetBootDefaults), or nil
// for the code defaults.
var bootDefaults atomic.Pointer[securitysignal.Config]

// SetBootDefaults makes the chart's values (securitysignal.ConfigFromEnv,
// ADR-0058 E0.10b) the section's defaults: a key the section has never
// saved reads as the chart value, and a saved key wins over it. cmd/elitea-main
// calls it once at start-up, before anything reads the section. A nil cfg
// restores the code defaults (tests).
func SetBootDefaults(cfg *securitysignal.Config) {
	if cfg == nil {
		bootDefaults.Store(nil)
		return
	}
	c := *cfg
	c.EnabledCategories = slices.Clone(cfg.EnabledCategories)
	bootDefaults.Store(&c)
}

// DefaultSecuritySignalSettings is the section before any save: the chart's
// boot defaults when SetBootDefaults ran, else the code defaults.
func DefaultSecuritySignalSettings() SecuritySignalSettings {
	cfg := securitysignal.DefaultConfig()
	if boot := bootDefaults.Load(); boot != nil {
		cfg = *boot
	}
	return SecuritySignalSettings{
		EnabledCategories:   slices.Clone(cfg.EnabledCategories),
		SeverityOverrides:   nil,
		CoalescingWindow:    cfg.CoalescingWindow,
		ContentLevelCeiling: cfg.ContentLevelCeiling,
		DefaultIdentityMode: cfg.DefaultIdentityMode,
		AddressTruncation:   cfg.AddressTruncation,
	}
}

// SecuritySignalSettingsFromValues reads the stored section. A value the
// save path would refuse (only a hand-written row can hold one) reads as
// the default; a malformed override entry is skipped.
func SecuritySignalSettingsFromValues(v platformconfig.Values) SecuritySignalSettings {
	s := DefaultSecuritySignalSettings()
	if _, ok := v[KeySecuritySignalsEnabledCategories].([]any); ok {
		known := SignalCategories(securitysignal.Builtin())
		s.EnabledCategories = nil
		for _, c := range v.Strings(KeySecuritySignalsEnabledCategories) {
			if slices.Contains(known, c) && !slices.Contains(s.EnabledCategories, c) {
				s.EnabledCategories = append(s.EnabledCategories, c)
			}
		}
		if !slices.Contains(s.EnabledCategories, requiredSignalCategory) {
			s.EnabledCategories = append(s.EnabledCategories, requiredSignalCategory)
		}
		sort.Strings(s.EnabledCategories)
	}
	for _, entry := range v.Strings(KeySecuritySignalsSeverityOverrides) {
		if o, err := ParseSeverityOverride(entry); err == nil {
			s.SeverityOverrides = append(s.SeverityOverrides, o)
		}
	}
	if n, ok := v.Int(KeySecuritySignalsCoalescingWindow); ok &&
		n >= MinSecuritySignalWindowSeconds && n <= MaxSecuritySignalWindowSeconds {
		s.CoalescingWindow = time.Duration(n) * time.Second
	}
	s.ContentLevelCeiling = enumOr(v, KeySecuritySignalsContentLevelCeiling, ContentLevels(), s.ContentLevelCeiling)
	s.DefaultIdentityMode = enumOr(v, KeySecuritySignalsDefaultIdentityMode, IdentityModes(), s.DefaultIdentityMode)
	s.AddressTruncation = enumOr(v, KeySecuritySignalsAddressTruncation, AddressTruncations(), s.AddressTruncation)
	return s
}

func enumOr(v platformconfig.Values, key string, allowed []string, fallback string) string {
	if got := v.String(key, ""); slices.Contains(allowed, got) {
		return got
	}
	return fallback
}

// ValidateSecuritySignalsValues checks the keys present in a save of the
// section and returns the sentence the operator is shown, naming the key,
// or "". reg is the registry the overrides address.
func ValidateSecuritySignalsValues(reg *securitysignal.Registry, values map[string]any) string {
	for _, key := range SecuritySignalKeys() {
		raw, present := values[key]
		if !present {
			continue
		}
		var reason string
		switch key {
		case KeySecuritySignalsEnabledCategories:
			reason = validateCategories(reg, raw)
		case KeySecuritySignalsSeverityOverrides:
			reason = validateOverrideList(reg, raw)
		case KeySecuritySignalsCoalescingWindow:
			n, ok := raw.(float64)
			if !ok || n != float64(int64(n)) || n < MinSecuritySignalWindowSeconds || n > MaxSecuritySignalWindowSeconds {
				reason = fmt.Sprintf("must be a whole number of seconds from %d to %d",
					MinSecuritySignalWindowSeconds, MaxSecuritySignalWindowSeconds)
			}
		case KeySecuritySignalsContentLevelCeiling:
			reason = validateEnum(raw, ContentLevels())
		case KeySecuritySignalsDefaultIdentityMode:
			reason = validateEnum(raw, IdentityModes())
		case KeySecuritySignalsAddressTruncation:
			reason = validateEnum(raw, AddressTruncations())
		}
		if reason != "" {
			return fmt.Sprintf("%q %s", key, reason)
		}
	}
	return ""
}

func validateEnum(raw any, allowed []string) string {
	if text, ok := raw.(string); ok && slices.Contains(allowed, text) {
		return ""
	}
	return "must be one of: " + strings.Join(allowed, ", ")
}

func validateCategories(reg *securitysignal.Registry, raw any) string {
	entries, ok := raw.([]any)
	if !ok {
		return "must be a list of categories"
	}
	known := SignalCategories(reg)
	seen := map[string]bool{}
	for i, entry := range entries {
		c, ok := entry.(string)
		if !ok || !slices.Contains(known, c) {
			return fmt.Sprintf("[%d] must be one of: %s", i, strings.Join(known, ", "))
		}
		if seen[c] {
			return fmt.Sprintf("[%d] repeats %q", i, c)
		}
		seen[c] = true
	}
	if !seen[requiredSignalCategory] {
		return fmt.Sprintf("must include %q: it holds the floor types, which cannot be switched off", requiredSignalCategory)
	}
	return ""
}

func validateOverrideList(reg *securitysignal.Registry, raw any) string {
	entries, ok := raw.([]any)
	if !ok {
		return "must be a list of entries such as \"access.authz_denied=high\""
	}
	if len(entries) > MaxSeverityOverrides {
		return fmt.Sprintf("has %d entries; at most %d", len(entries), MaxSeverityOverrides)
	}
	overrides := make([]SeverityOverride, 0, len(entries))
	for i, entry := range entries {
		text, ok := entry.(string)
		if !ok {
			return fmt.Sprintf("[%d] must be text", i)
		}
		o, err := ParseSeverityOverride(text)
		if err != nil {
			return fmt.Sprintf("[%d] %v", i, err)
		}
		overrides = append(overrides, o)
	}
	if index, err := ValidatePlatformOverrides(reg, overrides); err != nil {
		return fmt.Sprintf("[%d] %v", index, err)
	}
	return ""
}
