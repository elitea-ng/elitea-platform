package projectbackup

import (
	"encoding/json"
	"fmt"
)

// foreignKeys name a person, a project or an object of the SOURCE. They have
// no meaning in the target, so a restore never reads them, whatever the file
// says; the owner and the author of everything restored is the person who
// restores.
var foreignKeys = []string{
	"id", "owner_id", "author_id", "created_by", "updated_by", "application_id",
	"shared_id", "shared_owner_id", "original_exported", "project_id",
	"key", "key_derived", "user_id",
}

// authorityKeys carry a power: a grant, a mandate, a trust, a consent. An
// archive never carries authority, so a restore removes them from a file that
// was edited to add one.
var authorityKeys = []string{
	"grant", "grants", "mandate", "mandate_id", "approval_grants", "delegation", "delegations",
	"trust", "trusted", "consent", "consents", "identity", "agent_identity", "run_without_asking",
	"thread_grant", "target_grant",
}

// configurationKeys point at a saved configuration of the source project.
var configurationKeys = []string{"configuration_uuid", "configuration_project_id", "model_project_id"}

// Sanitize makes the definitions of a file that came from outside safe to hand
// to the import. It removes what names the source, what carries authority and
// what points at a configuration of another project, and it refuses a file that
// holds a system application or passes the limit of objects. The import then
// runs its own validators on what is left; this is the part that no validator
// of a normal import has a reason to run.
func Sanitize(defs *Definitions) error {
	if defs.ObjectCount() > MaxObjects {
		return ErrLimits
	}
	for _, entry := range defs.Applications {
		if holdsSystemMark(entry) {
			return ErrUnreadable
		}
		deleteKeys(entry, foreignKeys, authorityKeys)
		versions, _ := entry["versions"].([]any)
		for _, raw := range versions {
			version, ok := raw.(map[string]any)
			if !ok {
				return ErrUnreadable
			}
			if holdsSystemMark(version) {
				return ErrUnreadable
			}
			// A version is named by import_version_uuid inside the file; its own
			// id is the source's.
			deleteKeys(version, foreignKeys, authorityKeys)
			if llm, ok := version["llm_settings"].(map[string]any); ok {
				deleteKeys(llm, configurationKeys)
			}
			if meta, ok := version["meta"].(map[string]any); ok {
				deleteKeys(meta, authorityKeys, []string{"system"})
			}
		}
	}
	for _, entry := range defs.Toolkits {
		deleteKeys(entry, foreignKeys, authorityKeys)
		if settings, ok := entry["settings"].(map[string]any); ok {
			deleteKeysDeep(settings, configurationKeys, 0)
		}
	}
	for _, entry := range defs.Skills {
		deleteKeys(entry, foreignKeys, authorityKeys)
		versions, _ := entry["versions"].([]any)
		for _, raw := range versions {
			version, ok := raw.(map[string]any)
			if !ok {
				return ErrUnreadable
			}
			deleteKeys(version, foreignKeys, authorityKeys)
		}
	}
	for _, list := range [][]map[string]any{defs.Folders, defs.Schedules, defs.Webhooks, defs.Heartbeats} {
		for _, entry := range list {
			deleteKeys(entry, foreignKeys, authorityKeys, []string{
				"active", "enabled", "state", "secret", "secret_name", "secret_hash", "token", "token_hash", "token_id",
				"release_id", "home_conversation_uuid", "target_conversation_uuid", "target_prompt", "revoked_at",
			})
		}
	}
	return nil
}

// holdsSystemMark reports an entry that claims to be a system application: one
// the platform made for itself. A backup never holds one, so one that is in a
// file was put there.
func holdsSystemMark(entry map[string]any) bool {
	meta, ok := entry["meta"].(map[string]any)
	if !ok {
		return false
	}
	value, present := meta["system"]
	if !present || value == nil {
		return false
	}
	if text, isText := value.(string); isText && text == "" {
		return false
	}
	if flag, isBool := value.(bool); isBool && !flag {
		return false
	}
	return true
}

func deleteKeys(entry map[string]any, lists ...[]string) {
	for _, list := range lists {
		for _, key := range list {
			delete(entry, key)
		}
	}
}

func deleteKeysDeep(value any, keys []string, depth int) {
	if depth > maxScanDepth {
		return
	}
	switch typed := value.(type) {
	case map[string]any:
		for _, key := range keys {
			delete(typed, key)
		}
		for _, nested := range typed {
			deleteKeysDeep(nested, keys, depth+1)
		}
	case []any:
		for _, nested := range typed {
			deleteKeysDeep(nested, keys, depth+1)
		}
	}
}

// RemoveSourceNames cleans the definitions that a backup is about to write:
// the names of people and projects of the source are not kept in the archive.
// It works on the typed maps that the readers build, so a version is a
// map[string]any in a []map[string]any or in a []any.
func RemoveSourceNames(defs *Definitions) error {
	// The writer builds the lists of maps; round trip through JSON so that the
	// cleaning sees the same shape that a reader of the file will see.
	data, err := json.Marshal(defs)
	if err != nil {
		return fmt.Errorf("projectbackup: encode the definitions: %w", err)
	}
	var generic Definitions
	if err := json.Unmarshal(data, &generic); err != nil {
		return fmt.Errorf("projectbackup: decode the definitions: %w", err)
	}
	for _, entry := range generic.Applications {
		deleteKeys(entry, []string{"owner_id", "author_id", "shared_id", "shared_owner_id", "key", "key_derived", "original_exported"})
		versions, _ := entry["versions"].([]any)
		for _, raw := range versions {
			if version, ok := raw.(map[string]any); ok {
				deleteKeys(version, []string{"author_id"})
				if llm, ok := version["llm_settings"].(map[string]any); ok {
					deleteKeys(llm, []string{"model_project_id"})
				}
			}
		}
	}
	for _, entry := range generic.Skills {
		deleteKeys(entry, []string{"owner_id"})
		versions, _ := entry["versions"].([]any)
		for _, raw := range versions {
			if version, ok := raw.(map[string]any); ok {
				deleteKeys(version, []string{"author_id"})
			}
		}
	}
	*defs = generic
	return nil
}
