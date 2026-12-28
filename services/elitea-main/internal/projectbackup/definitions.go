package projectbackup

import (
	"context"
	"io"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// Definitions is definitions.json: the objects of a project that make it work,
// in the shape the import reads. Agents, toolkits and skills link to each other
// by import_uuid, which is only a name inside the file: a restore makes new ids.
type Definitions struct {
	Applications []map[string]any `json:"applications"`
	Toolkits     []map[string]any `json:"toolkits"`
	Skills       []map[string]any `json:"skills"`
	// Folders are the folders of the project with the items in them. An item
	// names its object by import_uuid and kind.
	Folders []map[string]any `json:"folders"`
	// Schedules are the schedules of pipelines. They come back switched off.
	Schedules []map[string]any `json:"schedules"`
	// Webhooks are the inbound webhooks of agents and pipelines: name, mode,
	// filter and limits. No secret, no owner, no grant. They come back paused.
	Webhooks []map[string]any `json:"webhooks"`
	// Heartbeats are the agents that had a heartbeat. They come back switched off.
	Heartbeats []map[string]any `json:"heartbeats"`
	// Dimensions are the scoring criteria of the project's evaluation library
	// (tier project). A suite names them by import_uuid.
	Dimensions []map[string]any `json:"dimensions,omitempty"`
	// Suites are the evaluation suites: limits, mode, and the changes to
	// dimensions. The cases that a suite excludes are not carried (a case gets a
	// new id on restore).
	Suites []map[string]any `json:"suites,omitempty"`
	// Settings are the project settings that a backup holds: proactive_agents_enabled
	// and webhook_run_without_asking (written back switched off; the switch is
	// authority and a person turns it on).
	Settings map[string]any `json:"settings,omitempty"`
}

// ObjectCount is the number of objects, for the limit of MaxObjects.
func (d Definitions) ObjectCount() int {
	return len(d.Applications) + len(d.Toolkits) + len(d.Skills) + len(d.Folders) + len(d.Schedules) + len(d.Webhooks) + len(d.Heartbeats) + len(d.Dimensions) + len(d.Suites)
}

// SkillFile is one package file of one version of a skill. The bytes are in the
// entry files/<sha256>, once for every version that uses them.
type SkillFile struct {
	Skill       string `json:"skill"`
	Version     string `json:"version"`
	Path        string `json:"path"`
	SHA256      string `json:"sha256"`
	Size        int64  `json:"size"`
	ContentType string `json:"content_type"`
	IsText      bool   `json:"is_text"`
}

// FilesIndex is files/index.json.
type FilesIndex struct {
	Files []SkillFile `json:"files"`
}

// MemoryEntry is one line of memory.jsonl: something that an agent remembers
// for everyone. The agent is named by its import_uuid.
type MemoryEntry struct {
	Agent         string    `json:"agent"`
	Kind          string    `json:"kind"`
	Content       string    `json:"content"`
	Pinned        bool      `json:"pinned"`
	Status        string    `json:"status"`
	WrittenByKind string    `json:"written_by_kind"`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
}

// Source reads a project for a backup. It is implemented by the product code.
// Everything it returns is unscrubbed: the backup runs the Scrubber over it.
type Source interface {
	// Definitions reads the definitions of the project.
	Definitions(ctx context.Context, project objectids.ProjectID) (Definitions, error)
	// SkillFiles lists the package files of every version of every skill.
	SkillFiles(ctx context.Context, project objectids.ProjectID) ([]SkillFile, error)
	// OpenSkillFile streams the bytes of one file. The caller checks the hash.
	OpenSkillFile(ctx context.Context, project objectids.ProjectID, file SkillFile) (io.ReadCloser, error)
	// AgentMemory calls yield for each memory entry that is for everyone.
	AgentMemory(ctx context.Context, project objectids.ProjectID, yield func(MemoryEntry) error) error
	// LeftOut counts what the backup does not hold in this version, by type, so
	// the manifest shows the omission.
	LeftOut(ctx context.Context, project objectids.ProjectID) (excluded, notIncluded []CountRecord, err error)
}

// Clash is a name that is taken in the target and so gets a new one.
type Clash struct {
	Type    string `json:"type"`
	Name    string `json:"name"`
	NewName string `json:"new_name"`
}

// ObjectPlan counts what a restore does with one type of object.
type ObjectPlan struct {
	Type   string `json:"type"`
	Create int    `json:"create"`
	Rename int    `json:"rename"`
	Skip   int    `json:"skip"`
}

// Plan is what a restore would do. A preview writes nothing and returns it.
type Plan struct {
	Objects   []ObjectPlan `json:"objects"`
	Clashes   []Clash      `json:"clashes"`
	Reconnect Reconnect    `json:"reconnect"`
	Warnings  []string     `json:"warnings"`
	// Chats says what a restore would do with the chats and the personal memory
	// of the archive. Nil when the archive has none or the sink cannot say.
	Chats *ChatRestoreResult `json:"chats,omitempty"`
	// Skipped are objects that a restore would not write, with the reason
	// (the preview shows them as cannot_restore).
	Skipped []Skipped `json:"skipped,omitempty"`
	// People are the members of the archive with the roles and what a restore
	// does with each (members category only).
	People []MemberLine `json:"-"`
}

// ApplyInput is what a restore writes.
type ApplyInput struct {
	// JobID is the restore job. The sink writes the applied marker with it in
	// its transaction (MarkAppliedArgs).
	JobID       string
	Target      objectids.ProjectID
	Person      objectids.UserID
	Definitions Definitions
	// Files lists the skill files, and OpenFile reads the verified bytes of one.
	Files    []SkillFile
	OpenFile func(sha256 string) (io.ReadCloser, error)
	// Memory is set when the agent_memory category is restored.
	Memory func(yield func(MemoryEntry) error) error
	// WithMemory says whether Memory is to be read.
	WithMemory bool
	// Chats is set when the chats category is restored (step D).
	Chats *ChatRestore
	// History is set when the run_history category is restored: the runs of the
	// archive, written as history only. WithHistory says whether it is read.
	History     func(yield func(HistoryRecord) error) error
	WithHistory bool
	// KeptTitles and KeptSecrets are the saved credentials (by their title now)
	// and the secrets (by their name now) that THIS restore wrote. A toolkit keeps
	// its reference to exactly these; every other reference is dropped and
	// listed, as an import of a file does.
	KeptTitles  []string
	KeptSecrets []string
	// NewProject says that the target is a project that this restore made, so
	// the settings of the project come with the objects. A project that exists
	// keeps its own settings.
	NewProject bool
}

// ApplyResult is what a restore wrote.
type ApplyResult struct {
	// ModelsMissing are the models that agents of the archive name and this
	// installation does not hold: the agents got the default model instead.
	ModelsMissing []string
	Objects       []ObjectPlan
	Skipped       []Skipped
}

// Skipped is something that a restore did not write, with the reason.
type Skipped struct {
	Category Category `json:"category"`
	Reason   string   `json:"reason"`
	Count    int      `json:"count"`
}

// ModelChecker is implemented by a sink that can say which models of an archive
// the target does not hold. The preview asks it; a sink without it names none.
type ModelChecker interface {
	ModelsMissing(ctx context.Context, target objectids.ProjectID, defs Definitions) ([]string, error)
}

// Sink writes a restore. It is implemented by the product code and runs the same
// validators as a normal import.
type Sink interface {
	// RemoveProject removes a project that a failed restore made. Best effort.
	RemoveProject(ctx context.Context, project objectids.ProjectID) error
	// TakenNames lists the names in use in the target, by type, in lower case.
	TakenNames(ctx context.Context, target objectids.ProjectID) (map[string]map[string]bool, error)
	// Validate runs the validators of the import on the definitions of the
	// archive, for a person, and writes nothing. A refusal is returned as an
	// error whose text may be shown (it names a field, never a value).
	Validate(ctx context.Context, target objectids.ProjectID, person objectids.UserID, defs Definitions) error
	// Apply writes everything in one transaction. A failure leaves nothing.
	Apply(ctx context.Context, in ApplyInput) (ApplyResult, error)
}
