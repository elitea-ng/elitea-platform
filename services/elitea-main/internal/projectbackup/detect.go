package projectbackup

import (
	"slices"
	"sort"
	"strings"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/toolkitexport"
)

// NewPlatformScrubber is the scrubber with the rule of the platform: the one
// that judges a toolkit's settings in an export file.
func NewPlatformScrubber() *Scrubber {
	return NewScrubber(toolkitexport.HoldsCredential, toolkitexport.IsSecretName)
}

// ComputeReconnect reads the definitions that the archive holds and lists what
// the person must enter again: the credential fields that an export withheld,
// the saved configurations the toolkits named, the vault names they refer to.
// Names only.
func ComputeReconnect(defs Definitions) Reconnect {
	var out Reconnect
	secrets := map[string]bool{}
	configs := map[ConfigurationName]bool{}
	for _, toolkit := range defs.Toolkits {
		name, _ := toolkit["name"].(string)
		settings, _ := toolkit["settings"].(map[string]any)
		collectReconnect(name, "", settings, &out, configs, secrets, 0)
	}
	for config := range configs {
		out.Configurations = append(out.Configurations, config)
	}
	sort.Slice(out.Configurations, func(i, j int) bool {
		if out.Configurations[i].Title != out.Configurations[j].Title {
			return out.Configurations[i].Title < out.Configurations[j].Title
		}
		return out.Configurations[i].Type < out.Configurations[j].Type
	})
	for name := range secrets {
		out.SecretNames = append(out.SecretNames, name)
	}
	sort.Strings(out.SecretNames)
	sort.Slice(out.ToolkitFields, func(i, j int) bool {
		if out.ToolkitFields[i].Toolkit != out.ToolkitFields[j].Toolkit {
			return out.ToolkitFields[i].Toolkit < out.ToolkitFields[j].Toolkit
		}
		return out.ToolkitFields[i].Field < out.ToolkitFields[j].Field
	})
	sort.Strings(out.NeedsIndexing)
	out.NeedsIndexing = slices.Compact(out.NeedsIndexing)
	out.SwitchedOff.Schedules = len(defs.Schedules)
	out.SwitchedOff.Webhooks = len(defs.Webhooks)
	out.SwitchedOff.Heartbeats = len(defs.Heartbeats)
	return out
}

func collectReconnect(toolkit, path string, value any, out *Reconnect, configs map[ConfigurationName]bool, secrets map[string]bool, depth int) {
	if depth > maxScanDepth {
		return
	}
	switch typed := value.(type) {
	case map[string]any:
		// A toolkit that names an index or an embedding model needs an index run:
		// indexes are never in a backup (they are made again from the source).
		for _, marker := range []string{"index_name", "embedding_model"} {
			if value, ok := typed[marker].(string); ok && strings.TrimSpace(value) != "" && toolkit != "" {
				out.NeedsIndexing = append(out.NeedsIndexing, toolkit)
			}
		}
		if title, ok := typed["elitea_title"].(string); ok && title != "" {
			kind, _ := typed["configuration_type"].(string)
			configs[ConfigurationName{Title: title, Type: kind}] = true
		}
		keys := make([]string, 0, len(typed))
		for key := range typed {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			child := key
			if path != "" {
				child = path + "." + key
			}
			collectReconnect(toolkit, child, typed[key], out, configs, secrets, depth+1)
		}
	case []any:
		for _, item := range typed {
			collectReconnect(toolkit, path, item, out, configs, secrets, depth+1)
		}
	case string:
		if strings.Contains(typed, toolkitexport.Withheld) {
			out.ToolkitFields = append(out.ToolkitFields, ToolkitField{Toolkit: toolkit, Field: path})
		}
		for _, name := range secretReferences(typed) {
			secrets[name] = true
		}
	}
}

// secretReferences finds the names in {{secret.NAME}} references.
func secretReferences(text string) []string {
	var names []string
	rest := text
	for {
		start := strings.Index(rest, "{{secret.")
		if start < 0 {
			return names
		}
		rest = rest[start+len("{{secret."):]
		end := strings.Index(rest, "}}")
		if end < 0 {
			return names
		}
		if name := strings.TrimSpace(rest[:end]); name != "" && name != "withheld_on_export" && len(name) <= 128 {
			names = append(names, name)
		}
		rest = rest[end+2:]
	}
}
