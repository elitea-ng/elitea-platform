package inventoryrefresh

import (
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// The keys of a source's `source_configs` entry that this package reads and
// writes. The entry is free-form JSON the web app saves with the toolkit; the
// facade reads `branch` and the patterns and ignores the rest.
const (
	KeyAutoRefresh       = "auto_refresh"
	KeyMinInterval       = "min_interval_minutes"
	KeyBranch            = "branch"
	KeyReason            = "auto_refresh_reason"
	KeyCheckedAt         = "auto_refresh_checked_at"
	sourceConfigsKey     = "source_configs"
	legacyConfigsKey     = "toolkit_configuration_source_configs"
	sourcesKey           = "sources"
	legacySourcesKey     = "toolkit_configuration_sources"
	maxSourcesPerToolkit = 256
)

// SourceSetting is one source's auto-refresh setting as its toolkit saved it.
type SourceSetting struct {
	SourceID    objectids.ToolkitID
	Enabled     bool
	Branch      string
	MinInterval time.Duration
}

// ParseSettings reads the sources of an Inventory toolkit's settings that
// follow their branch: listed in `sources` (a source the toolkit no longer
// lists is never refreshed, as the facade would refuse it) and with
// `auto_refresh` exactly true. The map of `source_configs` is read the way
// the web app reads it: the bare key unless it is unset or empty, then the
// legacy alias.
func ParseSettings(settings map[string]any) []SourceSetting {
	listed := listedSources(settings)
	configs := objectOf(firstSet(settings, sourceConfigsKey, legacyConfigsKey))
	var out []SourceSetting
	for _, id := range listed {
		entry := objectOf(configs[id.String()])
		if entry[KeyAutoRefresh] != true {
			continue
		}
		out = append(out, SourceSetting{
			SourceID: id, Enabled: true, Branch: text(entry[KeyBranch]),
			MinInterval: ClampInterval(entry[KeyMinInterval]),
		})
	}
	return out
}

// ClampInterval reads a minimum interval in minutes: the default for a value
// that is not a whole number of minutes, else the value held to the limits.
func ClampInterval(value any) time.Duration {
	minutes, ok := wholeNumber(value)
	if !ok {
		return DefaultMinInterval
	}
	interval := time.Duration(minutes) * time.Minute
	switch {
	case minutes > int64(MaxMinInterval/time.Minute):
		return MaxMinInterval
	case interval < MinMinInterval:
		return MinMinInterval
	default:
		return interval
	}
}

func wholeNumber(value any) (int64, bool) {
	switch typed := value.(type) {
	case json.Number:
		parsed, err := typed.Int64()
		return parsed, err == nil
	case float64:
		whole := int64(typed)
		return whole, float64(whole) == typed
	case int:
		return int64(typed), true
	case int64:
		return typed, true
	case string:
		parsed, err := strconv.ParseInt(strings.TrimSpace(typed), 10, 64)
		return parsed, err == nil
	}
	return 0, false
}

func listedSources(settings map[string]any) []objectids.ToolkitID {
	raw, _ := firstSet(settings, sourcesKey, legacySourcesKey).([]any)
	var ids []objectids.ToolkitID
	seen := map[objectids.ToolkitID]bool{}
	for _, entry := range raw {
		text, isText := entry.(string)
		if !isText {
			continue
		}
		id, ok := objectids.Param[objectids.ToolkitID](strings.TrimSpace(text))
		if !ok || seen[id] {
			continue
		}
		if seen[id] = true; len(ids) >= maxSourcesPerToolkit {
			break
		}
		ids = append(ids, id)
	}
	return ids
}

// firstSet is the bare key unless it is unset, null or empty, then the alias.
func firstSet(settings map[string]any, bare, alias string) any {
	if value, ok := settings[bare]; ok && value != nil && value != "" {
		return value
	}
	return settings[alias]
}

func objectOf(value any) map[string]any {
	if object, ok := value.(map[string]any); ok {
		return object
	}
	return map[string]any{}
}

func text(value any) string {
	if s, ok := value.(string); ok {
		return strings.TrimSpace(s)
	}
	return ""
}
