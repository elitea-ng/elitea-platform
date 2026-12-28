package applications

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/ownership"
)

type Author struct {
	ID    string `json:"id"`
	Email string `json:"email"`
	Name  string `json:"name"`
}

type Application struct {
	ID          string `json:"id"`
	ProjectID   string `json:"project_id,omitempty"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Type        string `json:"type,omitempty"`
	Icon        string `json:"icon,omitempty"`
	// Key is the stable identity of the agent inside its project (ADR-0070,
	// tenant 0283): nil for an agent that has none and for every copy. An
	// agent file names the agent by it.
	Key *string `json:"key,omitempty"`
	// Tags are the names of every tag on every version of the application,
	// deduplicated and sorted. List fills them; the wire always carries the
	// key, and an application with no tags carries `[]` (#841). Get and
	// Create build their own response maps and do not use this field.
	Tags      []string       `json:"tags"`
	FolderID  string         `json:"folder_id,omitempty"`
	Status    string         `json:"status,omitempty"`
	Metadata  map[string]any `json:"metadata,omitempty"`
	CreatedAt time.Time      `json:"created_at"`
	// UpdatedAt is `applications.updated_at`, stamped by every write that
	// changes the agent or one of its versions (repos/applications.go). The
	// `omitempty` is deliberate but INERT — encoding/json never omits a
	// struct — so the key is always on the wire; it used to be on the wire
	// as the zero sentinel "0001-01-01T00:00:00Z", because there was no
	// column to scan and nothing scanned one (tenant/0134 adds it).
	UpdatedAt time.Time `json:"updated_at,omitempty"`
	// CreatedBy stays empty for an application. The table has no creator
	// column: `owner_id` is the project. The list path leaves it empty as
	// well, so an empty value is what every read of this type answers with.
	CreatedBy string `json:"created_by,omitempty"`
	// OwnerID is the owning PROJECT of the application, as
	// `applications.owner_id` holds it (#533). It is not the creator. The
	// creator of a version is Version.AuthorID.
	OwnerID      string         `json:"owner_id"`
	Authors      []Author       `json:"authors,omitempty"`
	IsForked     bool           `json:"is_forked"`
	Meta         map[string]any `json:"meta"`
	HasInterrupt bool           `json:"has_interrupt"`
	// HasSwarm is true when the default version has Swarm Mode on
	// (`meta.internal_tools` lists `swarm`). Such an agent cannot be attached
	// as a tool, so the + Agent menu shows it disabled (issue 3425). Only the
	// LIST read fills it; omitempty keeps it off the responses that do not
	// compute it, where `false` would be a claim nobody checked.
	HasSwarm bool `json:"has_swarm,omitempty"`
	// AgentSubtreeTiers and MaxAgentNestingTiers are filled only when the list
	// asks for them (ListRequest.IncludeNestingTiers, issue 3542): the agent
	// tiers the default version uses when attached as a tool, and the limit.
	// Nil keeps them off every other response.
	AgentSubtreeTiers    *int   `json:"agent_subtree_tiers,omitempty"`
	MaxAgentNestingTiers *int   `json:"max_agent_nesting_tiers,omitempty"`
	AgentType            string `json:"agent_type,omitempty"`
	// DefaultVersionID is the version the list card describes and an attach
	// picks (cardVersionJoin); not serialized.
	DefaultVersionID objectids.ApplicationVersionID `json:"-"`
	// Versions carries the versions created alongside the application by
	// Create (CreateRequest.InitialVersion). Read paths populate versions
	// through ListVersions/GetVersion instead.
	Versions []Version `json:"versions,omitempty"`
}

// IsForkedFromMeta mirrors ApplicationVersionDetailModel.set_is_forked
// (legacy/plugins/elitea_core/models/pd/version.py:282-287) and
// api/v2/applications/handler.go's own private copy of the same rule: a
// version was created by Fork exactly when its `meta` carries BOTH
// `parent_entity_id` and `parent_project_id` (eliteacore/handler.go's Fork
// handler stamps both together, always — see that file's `forkMeta` build).
// Exported here, in the domain package both the applications API handler and
// the repos layer already import, so #915 (List's own `is_forked` read the
// WRONG signal — `applications.shared_id`, a catalog/publish "shared copy"
// column Fork never writes — instead of this one) has exactly one rule to
// share, not two copies that can drift.
func IsForkedFromMeta(meta map[string]any) bool {
	_, hasEntity := meta["parent_entity_id"]
	_, hasProject := meta["parent_project_id"]
	return hasEntity && hasProject
}

// ForkOrigin reads the fork-provenance keys `Fork` stamps onto a version's
// `meta` (`parent_entity_id`/`parent_project_id` — see `IsForkedFromMeta`),
// as the strings they were written as. `ok` is false whenever either key is
// absent, not merely falsy, matching `IsForkedFromMeta`'s own presence-only
// rule.
func ForkOrigin(meta map[string]any) (entityID string, projectID string, ok bool) {
	if !IsForkedFromMeta(meta) {
		return "", "", false
	}
	entityID, _ = meta["parent_entity_id"].(string)
	projectID, _ = meta["parent_project_id"].(string)
	return entityID, projectID, true
}

type Version struct {
	ID            string `json:"id"`
	ApplicationID string `json:"application_id"`
	Name          string `json:"name"`
	Description   string `json:"description,omitempty"`
	// Config is a DERIVED, READ-ONLY projection of the columns that actually
	// exist (see VersionConfig). Repository writes reject a non-zero Config;
	// set the column-backed fields below instead.
	Config    VersionConfig `json:"config"`
	IsDefault bool          `json:"is_default"`
	Status    string        `json:"status"`
	CreatedAt time.Time     `json:"created_at"`
	UpdatedAt time.Time     `json:"updated_at"`

	// Column-backed fields — these are the write surface, one per
	// application_versions column (migrations/001_initial.sql).
	AuthorID     objectids.UserID `json:"author_id,omitzero"`
	AgentType    string           `json:"agent_type,omitempty"`
	Instructions string           `json:"instructions,omitempty"`
	// ExpectedInstructionsSHA256 is a precondition of an UPDATE: the hex SHA-256
	// of the instructions the caller read. When it is set, the save is refused
	// with InstructionsChangedMessage unless the stored instructions still have
	// that digest, checked under the version's row lock in the same transaction
	// as the write. Empty is no precondition.
	ExpectedInstructionsSHA256 string         `json:"-"`
	WelcomeMessage             string         `json:"welcome_message,omitempty"`
	LLMSettings                map[string]any `json:"llm_settings,omitempty"`
	ConversationStarters       []any          `json:"conversation_starters,omitempty"`
	// Meta is the version's key bag: `step_limit`, `icon_meta`,
	// `internal_tools`, `variables` (which have no column of their own) and
	// the three fork-provenance keys. Each key belongs to a different
	// feature and no client sends them all, so on the UPDATE path this map
	// is a PATCH: the repository merges it into the stored object key by
	// key rather than replacing the column. Nil is still "the caller sent
	// nothing", and the stored object is then left alone.
	Meta map[string]any `json:"meta,omitempty"`
	// PipelineSettings is the pipeline flow-graph layout ({nodes, edges,
	// orientation, layout_version}) stored verbatim in the
	// application_versions.pipeline_settings jsonb column. Nil means "the
	// caller did not send the key"; the repository then leaves the stored
	// value alone rather than blanking it.
	PipelineSettings map[string]any `json:"pipeline_settings,omitempty"`
	// Soul is the version's soul document (ADR-0050 decision 1a): the
	// canonical JSON of an AgentSoulV1 that internal/domain/agentsoul has
	// checked, or nil for none. On an UPDATE, Present.Soul with a nil Soul
	// clears the column; without the flag the stored soul is left alone.
	Soul json.RawMessage `json:"soul,omitempty"`
	// AvatarPack is the version's avatar pack (ADR-0050 decision 6): the
	// canonical JSON of an AgentAvatarPackV1 that internal/domain/agentmedia
	// has checked, or nil for none. Present.AvatarPack with a nil pack clears
	// the column on an UPDATE; without the flag the stored pack is left alone.
	AvatarPack json.RawMessage `json:"avatar_pack,omitempty"`

	// Present names the string-valued columns above that the caller
	// EXPLICITLY sent. The map-valued and slice-valued fields carry their own
	// absent marker — nil is "not sent" and an empty map/slice is a real
	// value — but a string cannot: "" is both "the caller cleared this" and
	// "the caller said nothing". Without this flag UpdateVersion read "" as
	// absence, so a client that cleared the welcome message got a 201 and
	// read the old text back (#824).
	//
	// It is a separate flag rather than a *string on each field because the
	// same struct is the READ surface: every caller of GetVersion /
	// ListVersions dereferences Name and Instructions directly, and the
	// scanner writes them from the row. Only the write paths set Present.
	// It is not part of the wire shape — the HTTP layer decodes presence
	// from the request body and sets it here.
	Present VersionFieldSet `json:"-"`

	// CopySkillsFromVersionID is a create-version option, not stored metadata.
	// Zero disables copying. The repository requires the same application and tenant.
	CopySkillsFromVersionID objectids.SkillVersionID `json:"-"`
	// CopyToolsFromVersionID copies the source version's toolkit and tool
	// bindings (entity_tool_mapping, with their selected tools) onto the new
	// version, in the same transaction. Zero disables copying. The source must
	// be a version of the same application.
	CopyToolsFromVersionID objectids.ApplicationVersionID `json:"-"`

	// EditorID is the user who saves an UPDATE, recorded as the author of
	// the version revision the save appends (ADR-0040 decision 2). It is a
	// write option, not a column: zero records a revision with no author.
	EditorID objectids.UserID `json:"-"`
}

// VersionFieldSet marks which string-valued columns a version write carries.
//
// A false flag with a non-empty value still writes the column, so a caller
// that only fills the value keeps working. A true flag with an empty value
// CLEARS the column, which is the whole point of the type.
//
// Whether an empty value is ALLOWED is the caller's policy, not the
// repository's: the HTTP layer refuses an explicit empty `name` or
// `agent_type` (both NOT NULL, both given a default when the create path sees
// "") and accepts an explicit empty `instructions` or `welcome_message`.
type VersionFieldSet struct {
	Name           bool
	AgentType      bool
	Instructions   bool
	WelcomeMessage bool
	// Soul: the write carries `soul` (an object or null).
	Soul bool
	// AvatarPack: the write carries `avatar_pack` (an object or null).
	AvatarPack bool
}

// VersionConfig is a derived projection over the application_versions columns
// that can carry it, not a storage shape of its own:
//
//	Model        <-> llm_settings->>'model_name'
//	Temperature  <-> llm_settings->'temperature'
//	MaxTokens    <-> llm_settings->'max_tokens'
//	SystemPrompt <-> instructions
//
// Tools, Skills, Datasources and Guardrails have NO storage: tools and skills
// live in the entity_tool_mapping / entity_skill_mapping association tables
// this repository does not own, and datasources/guardrails have no column and
// no table anywhere in the tenant schema. Rather than accept and silently drop
// them, the repository rejects a write that sets any field of this struct.
type VersionConfig struct {
	Model        string         `json:"model,omitempty"`
	Temperature  float64        `json:"temperature,omitempty"`
	MaxTokens    int            `json:"max_tokens,omitempty"`
	SystemPrompt string         `json:"system_prompt,omitempty"`
	Tools        []ToolRef      `json:"tools,omitempty"`
	Skills       []SkillRef     `json:"skills,omitempty"`
	Datasources  []string       `json:"datasources,omitempty"`
	Guardrails   *GuardrailsCfg `json:"guardrails,omitempty"`
}

type ToolRef struct {
	ToolkitID string `json:"toolkit_id"`
	ToolName  string `json:"tool_name"`
}

type SkillRef struct {
	SkillID   string `json:"skill_id"`
	VersionID string `json:"version_id,omitempty"`
}

type GuardrailsCfg struct {
	Input  []GuardrailRule `json:"input,omitempty"`
	Output []GuardrailRule `json:"output,omitempty"`
}

type GuardrailRule struct {
	Type   string         `json:"type"`
	Config map[string]any `json:"config,omitempty"`
}

type ListRequest struct {
	ProjectID string `json:"-"`
	Page      int    `json:"page,omitempty"`
	PageSize  int    `json:"page_size,omitempty"`
	Search    string `json:"search,omitempty"`
	Tags      string `json:"tags,omitempty"`
	FolderID  string `json:"folder_id,omitempty"`
	// Pinned narrows the list to what the CALLER pinned (the personal Pinned
	// group, tenant/0249).
	Pinned     bool   `json:"pinned,omitempty"`
	AgentsType string `json:"-"`
	// IDs narrows the list to these agents. An entry that is not a GUID is the
	// nil GUID, which no agent has: it matches nothing, like an unknown GUID.
	IDs      []objectids.ApplicationID `json:"ids,omitempty"`
	AuthorID objectids.UserID          `json:"author_id,omitzero"`
	Statuses []string                  `json:"statuses,omitempty"`
	// Status narrows the list to agents in ONE publish state, `draft` or
	// `published`, the state the row itself reports (`Application.Status`).
	Status string `json:"status,omitempty"`
	// Origin narrows the list to agents the project `own`s, that are `installed`
	// from the Marketplace, or that are `forked`.
	Origin string `json:"origin,omitempty"`
	// UpdateAvailable keeps installed and forked agents whose listing has a
	// newer hireable version.
	UpdateAvailable bool `json:"update_available,omitempty"`
	// IncludeNestingTiers adds AgentSubtreeTiers and MaxAgentNestingTiers to
	// every row (issue 3542).
	IncludeNestingTiers bool       `json:"-"`
	MyLiked             bool       `json:"my_liked,omitempty"`
	WithoutTags         bool       `json:"without_tags,omitempty"`
	TrendStart          *time.Time `json:"trend_start_period,omitempty"`
	TrendEnd            *time.Time `json:"trend_end_period,omitempty"`
	SortBy              string     `json:"sort_by,omitempty"`
	SortOrder           string     `json:"sort_order,omitempty"`
	// Offset preserves arbitrary HTTP offsets. Nil uses Page and PageSize.
	Offset *int `json:"-"`
}

type ListResponse struct {
	Rows       []Application `json:"rows"`
	Total      int           `json:"total"`
	Page       int           `json:"page"`
	PageSize   int           `json:"page_size"`
	TotalPages int           `json:"total_pages"`
	// Facets counts the matching agents by status and by origin, so a list
	// offers only the filter values that occur.
	Facets *ListFacets `json:"facets,omitempty"`
}

// ListFacets are the per-value counts of one list query. Each count ignores
// the status and origin filters themselves and honours every other filter
// (search, tags, folder), so a facet never shrinks to zero because it is the
// one selected.
type ListFacets struct {
	Statuses map[string]int `json:"statuses"`
	Origins  map[string]int `json:"origins"`
	// UpdateAvailable counts the installed and forked agents whose listing has a
	// newer hireable version.
	UpdateAvailable int `json:"update_available"`
}

type CreateRequest struct {
	ProjectID   string   `json:"-"`
	Name        string   `json:"name"`
	Description string   `json:"description,omitempty"`
	Type        string   `json:"type"`
	Icon        string   `json:"icon,omitempty"`
	Tags        []string `json:"tags,omitempty"`
	FolderID    string   `json:"folder_id,omitempty"`
	// AuthorID is the authenticated principal's owning auth_core__user id. It
	// is never decoded from the request body — the transport layer sets it
	// from the request context (auth.User.OwningUserID).
	//
	// It was called OwnerID, and the repository wrote it into
	// `applications.owner_id`. That column holds the owning PROJECT (#533), so
	// the name promised the wrong column and the writer stored the wrong kind
	// of number. The value is the AUTHOR of the first version, and the type
	// says which kind of number it is.
	AuthorID ownership.UserID `json:"-"`
	// InitialVersion, when set, is created in the SAME transaction as the
	// application row. An application with no version row is invisible to
	// List (which INNER JOINs application_versions), so a create that only
	// inserts the parent row does not round-trip.
	InitialVersion *Version       `json:"-"`
	Config         *VersionConfig `json:"config,omitempty"`
}

type UpdateRequest struct {
	ProjectID     string   `json:"-"`
	ApplicationID string   `json:"-"`
	Name          *string  `json:"name,omitempty"`
	Description   *string  `json:"description,omitempty"`
	Icon          *string  `json:"icon,omitempty"`
	Tags          []string `json:"tags,omitempty"`
	FolderID      *string  `json:"folder_id,omitempty"`
}

type PredictRequest struct {
	ProjectID string         `json:"-"`
	VersionID string         `json:"-"`
	Input     string         `json:"input"`
	Variables map[string]any `json:"variables,omitempty"`
	Stream    bool           `json:"stream,omitempty"`
}

type PredictResponse struct {
	MessageGroupUID string `json:"message_group_uid"`
	Content         string `json:"content,omitempty"`
	IsStreaming     bool   `json:"is_streaming"`
}

// InstructionsChangedMessage is the 409 answer of a version save whose
// ExpectedInstructionsSHA256 no longer matches: someone else changed the
// instructions after the caller read them. It is a code, so a client can tell
// it from any other 409.
const InstructionsChangedMessage = "version_instructions_changed"

// InstructionsMatchDigest reports whether stored instructions have the hex
// SHA-256 a save named in ExpectedInstructionsSHA256. An empty digest is no
// precondition and always holds.
func InstructionsMatchDigest(stored, digest string) bool {
	if digest == "" {
		return true
	}
	sum := sha256.Sum256([]byte(stored))
	return hex.EncodeToString(sum[:]) == digest
}
