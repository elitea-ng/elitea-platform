package projectbackup

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// Schema is the format of the archive. The major version is part of the text:
// a reader refuses a higher major and reads every lower minor.
const (
	Schema       = "elitea.project-backup/v1"
	FormatMajor  = 1
	FormatMinor  = 0
	ManifestName = "manifest.json"
)

// The names of the entries of an archive. The reader accepts these and the
// patterns in reader.go, and nothing else.
const (
	DefinitionsName = "definitions.json"
	MemoryName      = "memory.jsonl"
	MembersName     = "members.json"
	SecretsName     = "secrets.json"
	FilesIndexName  = "files/index.json"
	FilesPrefix     = "files/"
)

// ErrManifest wraps every refusal of a manifest.
var ErrManifest = errors.New("projectbackup: the manifest is not valid")

// EntryRecord names one entry of the zip with its size and hash. The manifest
// lists every entry except itself, so an entry that the manifest does not name
// is refused.
type EntryRecord struct {
	Name   string `json:"name"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

// CategoryRecord says what the archive holds of one category.
type CategoryRecord struct {
	Category      Category `json:"category"`
	Included      bool     `json:"included"`
	Count         int      `json:"count"`
	LeftOut       int      `json:"left_out,omitempty"`
	LeftOutReason string   `json:"left_out_reason,omitempty"`
}

// CountRecord is a number of objects of one type.
type CountRecord struct {
	Type  string `json:"type"`
	Count int    `json:"count"`
	// Code is a stable code of the line, for the app to translate the reason.
	Code string `json:"code,omitempty"`
	// Reason is why the backup leaves the type out, in simple English. The
	// person reads it next to the count.
	Reason string `json:"reason,omitempty"`
}

// WithheldField names a free text that looked like a secret and was cut out.
// It holds the object and the field, never the text.
type WithheldField struct {
	ObjectType string `json:"object_type"`
	ObjectName string `json:"object_name"`
	Field      string `json:"field"`
}

// ToolkitField is a credential field that must be entered again.
type ToolkitField struct {
	Toolkit string `json:"toolkit"`
	Field   string `json:"field"`
}

// ConfigurationName is a saved credential or provider of the source project
// that the person must pick again. Title and type only.
type ConfigurationName struct {
	Title string `json:"title"`
	Type  string `json:"type"`
}

// SwitchedOff counts what a restore brings back switched off.
type SwitchedOff struct {
	Triggers   int `json:"triggers"`
	Schedules  int `json:"schedules"`
	Webhooks   int `json:"webhooks"`
	Heartbeats int `json:"heartbeats"`
}

// SecretHostsLine is the list of allowed hosts of one secret.
type SecretHostsLine struct {
	Name  string   `json:"name"`
	Hosts []string `json:"hosts"`
}

// Reconnect is what a person must enter or pick again after a restore: names
// and types, never a value (ReconnectList in v2.yaml).
type Reconnect struct {
	ToolkitFields   []ToolkitField      `json:"toolkit_fields,omitempty"`
	Configurations  []ConfigurationName `json:"configurations,omitempty"`
	SecretNames     []string            `json:"secret_names,omitempty"`
	EnterAgain      []string            `json:"enter_again,omitempty"`
	ModelsMissing   []string            `json:"models_missing,omitempty"`
	SwitchedOff     SwitchedOff         `json:"switched_off"`
	NeedsIndexing   []string            `json:"needs_indexing,omitempty"`
	MembersNotFound []string            `json:"members_not_found,omitempty"`
	// PendingMemory is how many memory entries come back as pending: a person
	// approves them (approveAgentMemory) before an agent reads them.
	PendingMemory int `json:"pending_memory,omitempty"`
	// DisabledMemory is how many personal memory entries come back switched off:
	// the person turns them on, as an entry is read into a chat once it is on.
	DisabledMemory int `json:"disabled_memory,omitempty"`
	// SecretsKept are secrets that the target already held; they were not changed.
	SecretsKept []string `json:"secrets_kept,omitempty"`
	// SecretHosts are the lists of allowed hosts of secrets that are named for
	// reconnecting (hidden from people, or named by a toolkit): their values are
	// not in the file, so the list is shown, and a person sets it on the secret
	// again. A list is not a value.
	SecretHosts []SecretHostsLine `json:"secret_hosts,omitempty"`
	// HostsMissing are restored secrets that came without a list of allowed
	// hosts, so they have none until a person sets one.
	HostsMissing []string `json:"hosts_missing,omitempty"`
}

// Manifest is manifest.json: what the archive holds, what it leaves out and why.
// It is the last entry written and the first one read.
type Manifest struct {
	// index finds an entry by name. It is built when a manifest is read, and a
	// manifest built in memory without it falls back to a scan.
	index           map[string]EntryRecord
	Schema          string    `json:"schema"`
	FormatMajor     int       `json:"format_major"`
	FormatMinor     int       `json:"format_minor"`
	CreatedAt       time.Time `json:"created_at"`
	PlatformVersion string    `json:"platform_version"`
	// Installation is a mark of the installation that made the archive (a hash,
	// never an address). A restore compares it with its own mark: a missing or
	// an unknown mark counts as another installation.
	Installation string `json:"installation,omitempty"`
	// SourceProject is information only. A restore never trusts it.
	SourceProject string           `json:"source_project,omitempty"`
	Categories    []CategoryRecord `json:"categories"`
	Counts        []CountRecord    `json:"counts"`
	// Excluded are the types that a backup never holds, with the count in the
	// source, so the omission is visible.
	Excluded []CountRecord `json:"excluded"`
	// Notes are things that are in the archive with a caveat. Not a list of
	// what is left out.
	Notes []CountRecord `json:"notes,omitempty"`
	// NotIncluded are the parts that a later format can add without a new
	// major: the bucket files of the project, with their count.
	NotIncluded []CountRecord   `json:"not_included"`
	Withheld    []WithheldField `json:"withheld,omitempty"`
	Reconnect   Reconnect       `json:"reconnect"`
	// Entries lists every other entry of the zip.
	Entries []EntryRecord `json:"entries"`
}

// Included reports whether the archive holds the category.
func (m Manifest) Included(category Category) bool {
	for _, record := range m.Categories {
		if record.Category == category {
			return record.Included
		}
	}
	return false
}

// Count answers the number of objects of a category.
func (m Manifest) Count(category Category) int {
	for _, record := range m.Categories {
		if record.Category == category {
			return record.Count
		}
	}
	return 0
}

// Entry finds an entry record by name.
func (m Manifest) Entry(name string) (EntryRecord, bool) {
	if m.index != nil {
		entry, ok := m.index[name]
		return entry, ok
	}
	for _, entry := range m.Entries {
		if entry.Name == name {
			return entry, true
		}
	}
	return EntryRecord{}, false
}

// Validate checks the manifest of an archive that was read. An unknown major
// version is refused (ErrUnsupportedVersion); unknown optional keys are
// ignored by the decoder.
func (m Manifest) Validate() error {
	if m.Schema == "" {
		return fmt.Errorf("%w: no schema", ErrManifest)
	}
	if m.FormatMajor != FormatMajor {
		return ErrUnsupportedVersion
	}
	if m.Schema != Schema {
		return fmt.Errorf("%w: schema", ErrManifest)
	}
	if len(m.Entries) > MaxEntries {
		return ErrLimits
	}
	seen := make(map[string]bool, len(m.Entries))
	for _, entry := range m.Entries {
		if !ValidEntryName(entry.Name) || entry.Name == ManifestName {
			return fmt.Errorf("%w: an entry name", ErrManifest)
		}
		if seen[entry.Name] {
			return fmt.Errorf("%w: a name twice", ErrManifest)
		}
		seen[entry.Name] = true
		if entry.Size < 0 || !validHexSHA256(entry.SHA256) {
			return fmt.Errorf("%w: an entry size or hash", ErrManifest)
		}
	}
	if !m.Included(CategoryDefinitions) || !seen[DefinitionsName] {
		return fmt.Errorf("%w: no definitions", ErrManifest)
	}
	for _, record := range m.Categories {
		if !record.Category.Valid() || record.Count < 0 {
			return fmt.Errorf("%w: a category", ErrManifest)
		}
	}
	return nil
}

// DecodeManifest reads manifest.json. Unknown keys are ignored.
func DecodeManifest(data []byte) (Manifest, error) {
	var manifest Manifest
	if err := json.Unmarshal(data, &manifest); err != nil {
		return Manifest{}, fmt.Errorf("%w: not JSON", ErrManifest)
	}
	if err := manifest.Validate(); err != nil {
		return Manifest{}, err
	}
	manifest.index = make(map[string]EntryRecord, len(manifest.Entries))
	for _, entry := range manifest.Entries {
		manifest.index[entry.Name] = entry
	}
	return manifest, nil
}

func validHexSHA256(value string) bool {
	if len(value) != 64 {
		return false
	}
	for _, r := range value {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return false
		}
	}
	return true
}
