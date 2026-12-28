package projectbackup

import (
	"fmt"
	"slices"
)

// Category is one part of a project that a backup can hold.
type Category string

// The categories. The wire values are part of the contract (BackupCategoryId in
// v2.yaml) and of the archive format.
const (
	// CategoryDefinitions is always in a backup: agents, pipelines, skills with
	// their package files, toolkits without credentials, variables, tags,
	// folders, evaluation datasets, schedules, webhooks, triggers, settings.
	CategoryDefinitions Category = "definitions"
	// CategoryAgentMemory is what the project's agents remember for everyone.
	CategoryAgentMemory Category = "agent_memory"
	// CategoryChats is chats with their attachments, and personal memory.
	CategoryChats Category = "chats"
	// CategoryMembers is the members of the project and their roles.
	CategoryMembers Category = "members"
	// CategoryRunHistory is pipeline runs, evaluation runs and their step
	// records, as history only.
	CategoryRunHistory Category = "run_history"
	// CategorySecrets is passwords and keys. Only in an encrypted archive and
	// only when an administrator allowed it.
	CategorySecrets Category = "secrets"
)

// AllCategories is every category, in the order the screens show them.
var AllCategories = []Category{
	CategoryDefinitions, CategoryAgentMemory, CategoryChats,
	CategoryMembers, CategoryRunHistory, CategorySecrets,
}

// Valid reports a category of the list.
func (c Category) Valid() bool { return slices.Contains(AllCategories, c) }

// DefaultSelected says whether the dialog ticks the category at first.
func (c Category) DefaultSelected() bool {
	return c == CategoryDefinitions || c == CategoryAgentMemory
}

// RecommendPassphrase says whether the dialog advises a passphrase when the
// category is ticked.
func (c Category) RecommendPassphrase() bool {
	switch c {
	case CategoryAgentMemory, CategoryChats, CategoryMembers, CategoryRunHistory, CategorySecrets:
		return true
	}
	return false
}

// NeedsPassphrase says whether the archive must be encrypted with the category.
func (c Category) NeedsPassphrase() bool { return c == CategorySecrets }

// ParseCategories turns the names of a request into a clean list: no unknown
// name, no repeat, `definitions` first and always present.
func ParseCategories(names []string) ([]Category, error) {
	out := []Category{CategoryDefinitions}
	for _, name := range names {
		category := Category(name)
		if !category.Valid() {
			return nil, fmt.Errorf("projectbackup: unknown category %q", name)
		}
		if !slices.Contains(out, category) {
			out = append(out, category)
		}
	}
	// The order of AllCategories, so two requests that ask the same thing give
	// the same archive.
	ordered := make([]Category, 0, len(out))
	for _, category := range AllCategories {
		if slices.Contains(out, category) {
			ordered = append(ordered, category)
		}
	}
	return ordered, nil
}

// Names is the text form of a list of categories, for the journal.
func Names(categories []Category) []string {
	out := make([]string, len(categories))
	for index, category := range categories {
		out[index] = string(category)
	}
	return out
}

// Unavailable reasons. The wire values are BackupCategoryUnavailableReason.
const (
	ReasonSettingOff        = "setting_off"
	ReasonPermissionMissing = "permission_missing"
	ReasonPassphraseNeeded  = "passphrase_required"
	ReasonNotInArchive      = "not_in_archive"
	ReasonNotYetAvailable   = "not_yet_available"
	ReasonTargetRule        = "target_rule"
	ReasonDirectoryManaged  = "directory_managed"
	ReasonSettingUnreadable = "setting_unreadable"
)
