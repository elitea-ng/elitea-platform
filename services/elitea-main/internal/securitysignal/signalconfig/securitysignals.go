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
// is the boot default.

import (
	"fmt"
	"slices"
	"sort"
	"strings"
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
		KeySecuritySignalsAddressTruncation:   "E7.4 (#2432)",
	}
}

// Bounds and enumerations of the section.
const (
	// The coalescing window applies to types without a window of their own
	// (the registry's DefaultWindow is the default).
	MinSecuritySignalWindowSeconds     = 10
	MaxSecuritySignalWindowSeconds     = 3600
	DefaultSecuritySignalWindowSeconds = int64(securitysignal.DefaultWindow / time.Second)

	// MaxSeverityOverrides caps the platform list and each project's rows.
	MaxSeverityOverrides = 256
	// maxSeverityOverrideEntryBytes bounds one entry of the list.
	maxSeverityOverrideEntryBytes = 256

	ContentLevelMetadata  = "metadata"
	ContentLevelReference = "reference"
	ContentLevelExcerpt   = "excerpt"

	IdentityModeIdentified   = "identified"
	IdentityModePseudonymous = "pseudonymous"

	// AddressTruncated keeps /24 for IPv4 and /48 for IPv6 in exports.
	AddressTruncated = "truncated"
	AddressFull      = "full"
)

// ContentLevels, IdentityModes and AddressTruncations are the enumerations.
func ContentLevels() []string {
	return []string{ContentLevelMetadata, ContentLevelReference, ContentLevelExcerpt}
}

// IdentityModes is the closed set of default_identity_mode.
func IdentityModes() []string { return []string{IdentityModeIdentified, IdentityModePseudonymous} }

// AddressTruncations is the closed set of address_truncation.
func AddressTruncations() []string { return []string{AddressTruncated, AddressFull} }

// SignalCategories are the categories of the registry, sorted. The
// platform category holds the floor types and cannot be switched off.
func SignalCategories(reg *securitysignal.Registry) []string {
	seen := map[string]bool{}
	for _, t := range reg.Types() {
		seen[t.Category()] = true
	}
	out := make([]string, 0, len(seen))
	for c := range seen {
		out = append(out, c)
	}
	sort.Strings(out)
	return out
}

// requiredSignalCategory is the category that stays enabled.
const requiredSignalCategory = "platform"

// SecuritySignalSettings is the section, read.
type SecuritySignalSettings struct {
	EnabledCategories   []string
	SeverityOverrides   []SeverityOverride
	CoalescingWindow    time.Duration
	ContentLevelCeiling string
	DefaultIdentityMode string
	AddressTruncation   string
}

// DefaultSecuritySignalSettings is the section before any save.
func DefaultSecuritySignalSettings() SecuritySignalSettings {
	return SecuritySignalSettings{
		EnabledCategories:   SignalCategories(securitysignal.Builtin()),
		SeverityOverrides:   nil,
		CoalescingWindow:    time.Duration(DefaultSecuritySignalWindowSeconds) * time.Second,
		ContentLevelCeiling: ContentLevelMetadata,
		DefaultIdentityMode: IdentityModeIdentified,
		AddressTruncation:   AddressTruncated,
	}
}

// SecuritySignalSettingsFromValues reads the stored section. A value the
// save path would refuse (only a hand-written row can hold one) reads as
// the default; a malformed override entry is skipped.
func SecuritySignalSettingsFromValues(v platformconfig.Values) SecuritySignalSettings {
	s := DefaultSecuritySignalSettings()
	if _, ok := v[KeySecuritySignalsEnabledCategories].([]any); ok {
		known := s.EnabledCategories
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
