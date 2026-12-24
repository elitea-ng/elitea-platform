package skills

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"io"
	"net/http"
	posixpath "path"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/skilllimit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/entitylimits"
)

// SkillVersion holds one independently selected skill version.
type SkillVersion struct {
	ID           string   `json:"id,omitempty"`
	Name         string   `json:"name"`
	Instructions string   `json:"instructions"`
	Tags         []string `json:"tags"`
	// Meta is skill_versions.meta. It carries `icon_meta`, the {name,url}
	// pair the skill icon routes write
	// (internal/api/v2/eliteacore/skill_icon.go).
	//
	// WITHOUT THIS FIELD the icon is written and never read. The web client
	// renders `version_details.meta.icon_meta` — it is the shape the old
	// app's own optimistic update patches — so a read path that drops `meta`
	// turns a working write into an invisible one: the PUT answers
	// `{"updated": true}`, the row holds the icon, and the form still shows
	// the placeholder. Omitted when the column is NULL or `{}`.
	Meta map[string]any `json:"meta,omitempty"`
	// Status is skill_versions.status: "draft" or "published" (#249). A
	// published version is frozen — UpdateVersion and DeleteVersion both
	// refuse it, mirroring application_versions' own published/embedded
	// guard (skills.go's guardEntityVersion already applies this rule to
	// entity_skill_mapping writes; #874 applies the same status read to
	// version content writes).
	Status string `json:"status,omitempty"`
	// CreatedAt is skill_versions.created_at, surfaced so the version
	// selector can sort newest-first the way AgentPipelineVersionSelector
	// does.
	CreatedAt time.Time `json:"created_at,omitempty"`
	// ParentVersionID is skill_versions.parent_version_id
	// (migrations/tenant/0136_skill_version_lineage.sql): which version this
	// one was cloned or restored from. Omitted when the row has no recorded
	// ancestor — every skill's original `base` version, and any version
	// created before this migration ran.
	ParentVersionID string `json:"parent_version_id,omitempty"`
	// Author is skill_versions.author_id resolved against
	// public.auth_core__user — who created this version.
	//
	// #917/ELITEA-3294: the version selector's dropdown names the creator
	// beside the timestamp, and searches by it. `author_id` alone cannot do
	// either: a name the user saw beside a version would become an id on the
	// next read. Joined here for the same reason and in the same shape
	// applications/handler.go's own `getVersions`/`fetchVersionDetails`
	// already join it (`{id, email, name}`), and — like that one's `author`
	// and `is_default` — the field rides on the response ahead of the
	// generated schema, which the frontend reads with a narrow cast rather
	// than rippling a spec edit through two codegens and several pinned
	// gates. Absent (not present-with-nulls) when the row's author could not
	// be resolved.
	Author *SkillVersionAuthor `json:"author,omitempty"`
	// IsDefault reports whether this is the version named by
	// skills.meta.default_version_id — the version a new attachment
	// proposes and the one skillpublish's ExportFork prefers when nothing
	// else pins one. Mirrors ApplicationVersionDetail's own `is_default`.
	IsDefault bool `json:"is_default,omitempty"`
	// ManifestSHA256 is the deterministic digest of skill_version_files for
	// this version (0256_skill_package_files_and_spec.sql).
	ManifestSHA256 string `json:"manifest_sha256,omitempty"`
	// Frontmatter holds validated Agent Skills Spec frontmatter fields
	// (disable-model-invocation, user-invocable, argument-hint, license,
	// compatibility, allowed-tools, foreign metadata).
	Frontmatter map[string]any `json:"frontmatter_json,omitempty"`
	// RunSettings holds per-version standalone run configuration.
	RunSettings map[string]any `json:"run_settings,omitempty"`
	// Files carries the package file manifest (never file bytes).
	Files []SkillFileEntry `json:"files,omitempty"`
}

// SkillVersionAuthor is one skill version's creator — the same `{id, email,
// name}` shape an application version's `author` carries.
type SkillVersionAuthor struct {
	ID    string `json:"id"`
	Email string `json:"email"`
	Name  string `json:"name"`
}

// SkillTrust is what a project trusts of a skill's current base text (ADR-0051
// amendment 1, A1.6), carried on list rows and reads so a client shows the
// Untrusted badge without asking once per skill.
type SkillTrust struct {
	// Foreign is true when the skill was written in another project.
	Foreign bool `json:"foreign"`
	// State is `not_required` (not foreign), `trusted` or `untrusted`.
	State              string               `json:"state"`
	PublisherProjectID *objectids.ProjectID `json:"publisher_project_id,omitempty"`
	// PublisherTrusted is true when the state is `trusted` because an
	// administrator trusts the publisher project, not because this project
	// reviewed the text.
	PublisherTrusted bool `json:"publisher_trusted,omitempty"`
}

type Skill struct {
	// AuthorID comes from the authenticated principal, never the request body.
	AuthorID int64 `json:"-"`
	// MetadataOnly leaves version content unchanged during a metadata update.
	MetadataOnly bool           `json:"-"`
	Meta         map[string]any `json:"meta,omitempty"`
	ID           string         `json:"id"`
	ProjectID    string         `json:"project_id"`
	Name         string         `json:"name"`
	Description  string         `json:"description,omitempty"`
	Type         string         `json:"type"`
	Config       map[string]any `json:"config,omitempty"`
	IsDefault    bool           `json:"is_default"`
	// Instructions/Tags mirror the selected version's content at the top level
	// for convenience; Versions/VersionDetails carry the same data in the
	// shape the frontend actually reads (skill.version_details ?? skill.versions[0]).
	Instructions   string         `json:"instructions,omitempty"`
	Tags           []string       `json:"tags,omitempty"`
	Versions       []SkillVersion `json:"versions,omitempty"`
	VersionDetails *SkillVersion  `json:"version_details,omitempty"`
	// DefaultVersionID is skills.meta->>'default_version_id' (#874),
	// mirroring applications.meta->>'default_version_id'
	// (repos/applications.go). It is the version a new attachment proposes;
	// it does NOT affect which version a chat turn reads — that stays keyed
	// off entity_skill_mapping.skill_version_id, fixed at attach time.
	DefaultVersionID string `json:"default_version_id,omitempty"`
	// Trust is what the project trusts of the skill's base text; absent when the
	// skill has no base version.
	Trust                 *SkillTrust `json:"trust,omitempty"`
	UnusedFrontmatterKeys []string    `json:"unused_frontmatter_keys,omitempty"`
	// UserInvocable and ArgumentHint are read from the frontmatter of the
	// version the row projects (issue 3895): the chat skill menus hide a skill
	// with `user-invocable: false` and show its `argument-hint`. Set on every
	// row the repository reads back (list, read, create, the version writes,
	// import) and on the attached-skills items.
	UserInvocable *bool     `json:"user_invocable,omitempty"`
	ArgumentHint  string    `json:"argument_hint,omitempty"`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
}

// skillVersionInput lets Create accept the {versions: [{name, instructions, tags}]}
// shape the frontend's createSkill() sends, distinct from Update's flat shape.
type skillVersionInput struct {
	Name         string         `json:"name,omitempty"`
	Instructions string         `json:"instructions,omitempty"`
	Tags         []string       `json:"tags,omitempty"`
	Frontmatter  map[string]any `json:"frontmatter_json,omitempty"`
	RunSettings  map[string]any `json:"run_settings,omitempty"`
}

type createRequest struct {
	Name         string              `json:"name"`
	Description  string              `json:"description"`
	Instructions string              `json:"instructions,omitempty"`
	Tags         []string            `json:"tags,omitempty"`
	Frontmatter  map[string]any      `json:"frontmatter_json,omitempty"`
	RunSettings  map[string]any      `json:"run_settings,omitempty"`
	Versions     []skillVersionInput `json:"versions,omitempty"`
}

func (r createRequest) toSkill(opts liftOptions) (Skill, error) {
	sk := Skill{Name: r.Name, Description: r.Description, Instructions: r.Instructions, Tags: r.Tags}
	fm := r.Frontmatter
	rs := r.RunSettings
	if len(r.Versions) > 0 {
		if sk.Instructions == "" {
			sk.Instructions = r.Versions[0].Instructions
		}
		if sk.Tags == nil {
			sk.Tags = r.Versions[0].Tags
		}
		if fm == nil && r.Versions[0].Frontmatter != nil {
			fm = r.Versions[0].Frontmatter
		}
		if rs == nil && r.Versions[0].RunSettings != nil {
			rs = r.Versions[0].RunSettings
		}
	}
	// #3698: a SKILL.md header at the start of the instructions is lifted
	// into the write; the request's and the stored values win over the header's.
	fm, rs, err := liftInstructionsHeader(&sk, fm, rs, opts)
	if err != nil {
		return Skill{}, err
	}
	if fm != nil || rs != nil {
		cleanedFM, err := ValidateAndCleanFrontmatter(fm)
		if err != nil {
			return Skill{}, err
		}
		validatedRS, err := ValidateRunSettings(rs)
		if err != nil {
			return Skill{}, err
		}
		// Keep a non-nil empty map when the caller explicitly passed {} so
		// updates can clear frontmatter_json / run_settings while nil means
		// "not provided / preserve existing".
		if fm != nil && cleanedFM == nil {
			cleanedFM = map[string]any{}
		}
		if rs != nil && validatedRS == nil {
			validatedRS = map[string]any{}
		}
		sk.VersionDetails = &SkillVersion{
			Frontmatter: cleanedFM,
			RunSettings: validatedRS,
		}
	}
	return sk, nil
}

type ListParams struct {
	Limit     int
	Offset    int
	IDs       []int64
	TagIDs    []int64
	AuthorID  int64
	Statuses  []string
	Page      int
	PageSize  int
	Query     string
	SortBy    string
	SortOrder string
}

// Window returns the row window a list reads: an explicit Limit/Offset, or
// the 1-based Page and a PageSize of at most 100. It is the one paging rule
// every Repository applies, so a caller (or a test fake) can check its params
// against the same rule the database reader enforces (#3391).
func (p ListParams) Window() (limit, offset int, err error) {
	limit, offset = p.Limit, p.Offset
	if limit == 0 {
		if p.Page < 1 || p.PageSize < 1 || p.PageSize > 100 {
			return 0, 0, apierr.BadRequest("invalid skill pagination")
		}
		limit = p.PageSize
		offset = (p.Page - 1) * p.PageSize
	}
	if len(p.IDs) > limit {
		limit = len(p.IDs)
	}
	if limit < 1 || limit > 1000 || offset < 0 || offset > 100000 || len(p.IDs) > 100 || len(p.TagIDs) > 100 {
		return 0, 0, apierr.BadRequest("invalid skill list bounds")
	}
	return limit, offset, nil
}

type ListResponse struct {
	Items      []Skill `json:"items"`
	Total      int     `json:"total"`
	Page       int     `json:"page"`
	PageSize   int     `json:"page_size"`
	TotalPages int     `json:"total_pages"`
}

// SkillEntityTypeAgent is the only entity type that can carry a skill.
//
// The legacy runtime closes the set to one member: `SkillEntityTypes` has
// `agent` and nothing else
// (legacy/plugins/elitea_core/models/enums/all.py:72-74), and the request model
// types the field as that enum
// (legacy/plugins/elitea_core/models/pd/skill.py:355), so "pipeline" is a 400
// there. Both read paths filter on this literal — the chat read
// (internal/db/queries/agent_chat.sql:132) and the attached-skill registry
// (internal/api/v2/applications/handler.go:1398) — so a row written with any
// other value is a row nothing reads.
const SkillEntityTypeAgent = "agent"

// MaxSkillsPerEntityVersion caps the skills one agent version may carry.
//
// It is the legacy MAX_SKILLS_PER_AGENT
// (legacy/plugins/elitea_core/utils/skill_utils.py:31). The read side already
// publishes the same number: applicationskills.MaxCurrentApplicationSkills,
// which the old skill picker renders as "n/5 skills added" and uses to disable
// the menu (raised from the legacy 5 to 50, #2023). Without the same cap on the write side the counter can show 6/5.
//
// The value and the one check every live attach path runs live in
// internal/domain/skilllimit (#3710).
const MaxSkillsPerEntityVersion = skilllimit.MaxPerEntityVersion

// SkillInstructionsMaxLength is the one ceiling, in characters (runes), on a
// skill version's instructions. elitea-web's editor already allows 50 000
// (SKILL_INSTRUCTIONS_MAX_LENGTH in features/skills/lib/skillValidation.ts),
// and issue #6744 asked to lift the legacy runtime's 5 000. The MCP skill tools and the
// skill draft generator held 5 000 each, so a skill saved in the editor could
// not be read back or edited through them. They all use this constant now,
// and so do the REST writes here (create, version create, update, import)
// through checkInstructionsLength. A REST write could otherwise store a skill
// that the MCP tools then refuse to read back.
const SkillInstructionsMaxLength = 50000

// checkInstructionsLength refuses instructions longer than
// SkillInstructionsMaxLength characters (runes) with a 400. An empty value is
// not checked here: each write path keeps its own rule for that.
func checkInstructionsLength(instructions string) error {
	if utf8.RuneCountInString(instructions) > SkillInstructionsMaxLength {
		return apierr.BadRequest(fmt.Sprintf(
			"instructions must contain at most %d characters", SkillInstructionsMaxLength))
	}
	return nil
}

// SkillRelation is one row of entity_skill_mapping, as the relation form of
// PATCH /skill/{mode}/{projectID}/{skillID} names it.
//
// The table has NO entity_id column (001_initial.sql:422-431). Its key is
// (entity_version_id, skill_id, entity_type), and the skill id comes from the
// path, so these three fields plus the path segment address one row exactly.
type SkillRelation struct {
	// EntityVersionID is application_versions.id, not applications.id.
	EntityVersionID string
	// EntityType is "agent" when the request does not name one.
	EntityType string
	// SkillVersionID names the skill version the attachment serves. Attach
	// requires it; detach does not read it, because it is not part of the key.
	SkillVersionID string
}

// SkillAttachment is the attach response body.
//
// It is the legacy four-key dict, verbatim
// (legacy/plugins/elitea_core/utils/skill_utils.py:1228-1233). The ids are
// numbers there, so they are numbers here.
type SkillAttachment struct {
	SkillID        objectids.SkillID        `json:"skill_id"`
	SkillVersionID objectids.SkillVersionID `json:"skill_version_id"`
	SkillName      string                   `json:"skill_name"`
	VersionName    string                   `json:"version_name"`
}

type Repository interface {
	List(ctx context.Context, projectID string, params ListParams) (ListResponse, error)
	// NOTE(#395): ListForApplicationVersion was declared here. It served
	// GET /application_skills/{mode}/{projectID}/{appVersionID}, the PROTOTYPE
	// fallback for the attached-skills read, and #395 deleted that route.
	// internal/api/v2/applicationskills owns the read now, through its own
	// tenant-scoped repository.
	//
	// AttachSkill and DetachSkill own the entity_skill_mapping row that read
	// looks at. They stay on this interface: a repository that cannot write the
	// attachment does not compile.
	AttachSkill(ctx context.Context, projectID, skillID string, relation SkillRelation) (SkillAttachment, error)
	DetachSkill(ctx context.Context, projectID, skillID string, relation SkillRelation) error
	Get(ctx context.Context, projectID, skillID string) (Skill, error)
	GetByName(ctx context.Context, projectID, name string) (Skill, bool, error)
	Create(ctx context.Context, projectID string, skill Skill) (Skill, error)
	Update(ctx context.Context, projectID, skillID string, skill Skill) (Skill, error)
	Delete(ctx context.Context, projectID, skillID string) error

	// ---- Version machinery (#874) --------------------------------------
	//
	// The unversioned Get/Update/Delete above stay exactly as they were —
	// they always read and write the skill's `base` version, the same
	// version a skill has always had. These five methods are what a skill
	// gained: multiple NAMED versions alongside `base`, get/create/update/
	// delete over that set, and a rollback that copies a named version's
	// content back onto `base`.
	//
	// There is no separate ListVersions: Get/GetVersion already carry the
	// FULL Versions slice (every version, not just `base`, since #874) — the
	// version selector and compare UI's "list versions" need is served by
	// the same read that already answers the skill's detail view, matching
	// features/skills/api/skillsApi.ts's contract
	// (apps/elitea-web/src/shared/api/endpoints.manifest.json's
	// skills.getSkill/getSkillVersion entries; there is no
	// skills.listVersions entry to serve).

	// GetVersion returns the skill with VersionDetails/Instructions/Tags set
	// to the NAMED version (not necessarily `base`), and Versions carrying
	// every version — the shape the version-switch and compare UI need.
	// Answers NotFound when versionID does not belong to skillID.
	GetVersion(ctx context.Context, projectID, skillID, versionID string) (Skill, error)
	// CreateVersion adds one NAMED version ("Save As Version"). `Name` must
	// be non-empty and not "base" — the handler refuses those before this is
	// called — and a duplicate name is a Conflict. When Instructions is
	// empty, the new version clones SourceVersionID's content (default:
	// `base`), matching entity-versioning.mdx's "Save As Version" for
	// agents/pipelines; the frontend's existing createSkillVersion() call
	// already sends the full instructions/tags of whatever is on screen, so
	// the common path never takes the clone branch.
	CreateVersion(ctx context.Context, projectID, skillID string, input VersionCreateInput) (Skill, error)
	// UpdateVersion edits ONE named version's instructions/tags (plus the
	// skill's own name/description, shared across every version, same as
	// Update). Refuses a published version with Conflict, mirroring
	// application_versions' "Unpublish first" guard.
	UpdateVersion(ctx context.Context, projectID, skillID, versionID string, skill Skill) (Skill, error)
	// DeleteVersion removes one named version. Refuses `base` and the
	// current default version with BadRequest, and a published version with
	// Conflict.
	DeleteVersion(ctx context.Context, projectID, skillID, versionID string) error
	// RestoreVersion is the rollback: it copies versionID's
	// instructions/tags/meta onto `base` and records the lineage
	// (parent_version_id), then returns the skill with `base` as
	// VersionDetails. Unlike agents' "Set as default" — which repoints a
	// pointer and leaves every version's content untouched — skills have no
	// distinguished "currently active" row to repoint: entity_skill_mapping
	// pins a skill_version_id at ATTACH time (skills.go's AttachSkill), so
	// restoring a version means overwriting the one row every unversioned
	// read and every new attachment actually uses.
	RestoreVersion(ctx context.Context, projectID, skillID, versionID string) (Skill, error)
	// SetDefaultVersion writes skills.meta.default_version_id. It does not
	// change which version any existing agent attachment resolves — see
	// Skill.DefaultVersionID's doc comment.
	SetDefaultVersion(ctx context.Context, projectID, skillID, versionID string) (Skill, error)
}

// VersionCreateInput is CreateVersion's request shape.
type VersionCreateInput struct {
	AuthorID     int64
	Name         string
	Instructions string
	Tags         []string
	Frontmatter  map[string]any
	RunSettings  map[string]any
	// SourceVersionID names the version to clone Instructions/Tags from when
	// both are empty. Empty means `base`.
	SourceVersionID string
}

type Handler struct {
	repo          Repository
	files         PackageFileRepository
	verifiedFiles VerifiedSkillFileReader
	conflicts     ImportConflictRepository
	canUpdate     UpdatePermissionCheck
	canList       UpdatePermissionCheck
}

// HandlerOption configures optional dependencies on Handler.
type HandlerOption func(*Handler)

// WithPackageFiles wires a PackageFileRepository explicitly.
func WithPackageFiles(files PackageFileRepository) HandlerOption {
	return func(h *Handler) {
		h.files = files
		if rdr, ok := files.(VerifiedSkillFileReader); ok {
			h.verifiedFiles = rdr
		}
	}
}

func NewHandler(repo Repository, opts ...HandlerOption) *Handler {
	h := &Handler{repo: repo}
	if pf, ok := repo.(PackageFileRepository); ok {
		h.files = pf
	}
	if vf, ok := repo.(VerifiedSkillFileReader); ok {
		h.verifiedFiles = vf
	}
	if cf, ok := repo.(ImportConflictRepository); ok {
		h.conflicts = cf
	}
	for _, opt := range opts {
		if opt != nil {
			opt(h)
		}
	}
	return h
}

func (h *Handler) Routes() chi.Router {
	r := chi.NewRouter()
	r.Get("/", h.List)
	r.Post("/", h.Create)
	r.Get("/{skillID}", h.Get)
	r.Get("/{skillID}/{versionID}", h.Get)
	r.Put("/{skillID}", h.Update)
	r.Put("/{skillID}/{versionID}", h.Update)
	r.Delete("/{skillID}", h.Delete)
	r.Delete("/{skillID}/{versionID}", h.Delete)
	r.Post("/{skillID}/versions", h.CreateVersion)
	r.Post("/{skillID}/versions/{versionID}/restore", h.RestoreVersion)
	r.Patch("/{skillID}/default_version", h.SetDefaultVersion)
	return r
}

func (h *Handler) List(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, "projectID")
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	pageSize, _ := strconv.Atoi(r.URL.Query().Get("page_size"))
	if page < 1 {
		page = 1
	}
	if pageSize < 1 || pageSize > 100 {
		pageSize = 20
	}

	params := ListParams{
		Page:      page,
		PageSize:  pageSize,
		Query:     strings.TrimSpace(r.URL.Query().Get("query")),
		SortBy:    r.URL.Query().Get("sort_by"),
		SortOrder: r.URL.Query().Get("sort_order"),
	}

	resp, err := h.repo.List(r.Context(), projectID, params)
	if err != nil {
		apierr.Write(w, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

// NOTE(#395): `func (h *Handler) ListForApplication` and its helper
// `isPositiveInteger` stood here, mounted at
// GET /application_skills/{mode}/{projectID}/{appVersionID}.
//
// It was the PROTOTYPE fallback for the attached-skills read. The route
// pointed at List until #367; List never reads {appVersionID}, so opening any
// agent version answered with every skill in the project, at 200, in the same
// envelope. #393 pointed the mount at this handler, and #395 deletes the mount
// and the handler.
//
// internal/api/v2/applicationskills answers this path now. It reads
// entity_skill_mapping through a transaction-local tenant search_path and
// carries the published SkillsList keys beside the legacy ones, so both shipped
// clients accept one body.

// Get selects the requested version or the configured default.
func (h *Handler) Get(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, "projectID")
	skillID := chi.URLParam(r, "skillID")
	versionID := chi.URLParam(r, "versionID")

	var skill Skill
	var err error
	if versionID != "" {
		skill, err = h.repo.GetVersion(r.Context(), projectID, skillID, versionID)
	} else {
		skill, err = h.repo.Get(r.Context(), projectID, skillID)
	}
	if err != nil {
		apierr.Write(w, err)
		return
	}
	writeJSON(w, http.StatusOK, skill)
}

func (h *Handler) Create(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, "projectID")
	r.Body = http.MaxBytesReader(w, r.Body, maxUpdateBytes)

	var req createRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			apierr.Write(w, &apierr.APIError{
				Status:  http.StatusRequestEntityTooLarge,
				Code:    "payload_too_large",
				Message: "request body exceeds maximum allowed size",
			})
			return
		}
		apierr.Write(w, apierr.BadRequest("invalid request body"))
		return
	}

	authorID, ok := skillAuthor(r)
	if !ok {
		apierr.Write(w, apierr.Unauthorized("authenticated skill author is required"))
		return
	}
	skill, err := req.toSkill(liftOptions{identity: true})
	if err != nil {
		apierr.Write(w, err)
		return
	}
	if err := entitylimits.CheckName("name", skill.Name); err != nil {
		apierr.Write(w, err)
		return
	}
	if err := entitylimits.CheckDescription("description", skill.Description); err != nil {
		apierr.Write(w, err)
		return
	}
	if err := checkInstructionsLength(skill.Instructions); err != nil {
		apierr.Write(w, err)
		return
	}
	skill.AuthorID = authorID
	created, err := h.repo.Create(r.Context(), projectID, skill)
	if err != nil {
		apierr.Write(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, created)
}

// createVersionRequest is CreateVersion's body: `{name, instructions, tags}`,
// the exact shape features/skills/api/skillsApi.ts's createSkillVersion()
// already sends. SourceVersionID is new surface: when a caller omits
// Instructions, the new version clones SourceVersionID's content (default
// `base`) rather than being created empty.
type createVersionRequest struct {
	Name            string         `json:"name"`
	Instructions    string         `json:"instructions,omitempty"`
	Tags            []string       `json:"tags,omitempty"`
	Frontmatter     map[string]any `json:"frontmatter_json,omitempty"`
	RunSettings     map[string]any `json:"run_settings,omitempty"`
	SourceVersionID string         `json:"source_version_id,omitempty"`
}

// CreateVersion serves POST /skill/{mode}/{projectID}/{skillID} — the route
// that used to be bound to Create and silently created an unrelated new
// skill instead of a version of this one (see router.go's mount comment).
func (h *Handler) CreateVersion(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, "projectID")
	skillID := chi.URLParam(r, "skillID")
	r.Body = http.MaxBytesReader(w, r.Body, maxUpdateBytes)

	var req createVersionRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			apierr.Write(w, &apierr.APIError{
				Status:  http.StatusRequestEntityTooLarge,
				Code:    "payload_too_large",
				Message: "request body exceeds maximum allowed size",
			})
			return
		}
		apierr.Write(w, apierr.BadRequest("invalid request body"))
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		apierr.Write(w, apierr.BadRequest("version name is required"))
		return
	}
	if err := entitylimits.CheckName("name", name); err != nil {
		apierr.Write(w, err)
		return
	}
	if name == "base" {
		apierr.Write(w, apierr.BadRequest(`"base" is reserved and cannot be used as a version name`))
		return
	}
	// #3698: a version shares the skill's name and description, so a SKILL.md
	// header here only contributes tags, frontmatter and run settings.
	lifted := Skill{Instructions: req.Instructions, Tags: req.Tags}
	liftedFM, liftedRS, err := liftInstructionsHeader(&lifted, req.Frontmatter, req.RunSettings, liftOptions{})
	if err != nil {
		apierr.Write(w, err)
		return
	}
	// Empty instructions mean "clone the source version" to the repository;
	// a header with no body after it must not silently become that clone.
	if req.Instructions != "" && lifted.Instructions == "" {
		apierr.Write(w, apierr.BadRequest("instructions hold only a SKILL.md header: the body after it is empty"))
		return
	}
	req.Instructions, req.Tags, req.Frontmatter, req.RunSettings = lifted.Instructions, lifted.Tags, liftedFM, liftedRS
	if err := checkInstructionsLength(req.Instructions); err != nil {
		apierr.Write(w, err)
		return
	}
	cleanedFM, err := ValidateAndCleanFrontmatter(req.Frontmatter)
	if err != nil {
		apierr.Write(w, err)
		return
	}
	validatedRS, err := ValidateRunSettings(req.RunSettings)
	if err != nil {
		apierr.Write(w, err)
		return
	}

	authorID, ok := skillAuthor(r)
	if !ok {
		apierr.Write(w, apierr.Unauthorized("authenticated skill author is required"))
		return
	}
	created, err := h.repo.CreateVersion(r.Context(), projectID, skillID, VersionCreateInput{
		AuthorID:        authorID,
		Name:            name,
		Instructions:    req.Instructions,
		Tags:            req.Tags,
		Frontmatter:     cleanedFM,
		RunSettings:     validatedRS,
		SourceVersionID: req.SourceVersionID,
	})
	if err != nil {
		apierr.Write(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, created)
}

// RestoreVersion serves POST
// /skill_version_restore/{mode}/{projectID}/{skillID}/{versionID} — the
// rollback the issue asks for. It copies versionID's content back onto
// `base` and returns the skill with `base` as VersionDetails.
func (h *Handler) RestoreVersion(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, "projectID")
	skillID := chi.URLParam(r, "skillID")
	versionID := chi.URLParam(r, "versionID")

	restored, err := h.repo.RestoreVersion(r.Context(), projectID, skillID, versionID)
	if err != nil {
		apierr.Write(w, err)
		return
	}
	writeJSON(w, http.StatusOK, restored)
}

// SetDefaultVersion serves PATCH
// /skill_default_version/{mode}/{projectID}/{skillID}. Before #874 this URL
// was bound to the generic Update, which decodes {name, description,
// instructions, tags} and reads no "version_id" key — the frontend's
// setDefaultSkillVersion() has sent {"version_id": N} here since before this
// change, Update saw no "name" key in that body, and wrote the skill's own
// name to "" on every "Set default" click. This reads version_id (numeric or
// string, same leniency as the skill-relation body) and writes
// skills.meta.default_version_id.
func (h *Handler) SetDefaultVersion(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, "projectID")
	skillID := chi.URLParam(r, "skillID")

	raw, err := io.ReadAll(io.LimitReader(r.Body, maxUpdateBytes))
	if err != nil {
		apierr.Write(w, apierr.BadRequest("invalid request body"))
		return
	}
	var keys map[string]json.RawMessage
	if len(strings.TrimSpace(string(raw))) > 0 {
		if err := json.Unmarshal(raw, &keys); err != nil {
			apierr.Write(w, apierr.BadRequest("invalid request body"))
			return
		}
	}

	versionID, err := relationID(keys, "version_id")
	if err != nil {
		apierr.Write(w, apierr.BadRequest(err.Error()))
		return
	}
	if versionID == "" {
		apierr.Write(w, apierr.BadRequest("version_id is required"))
		return
	}

	updated, err := h.repo.SetDefaultVersion(r.Context(), projectID, skillID, versionID)
	if err != nil {
		apierr.Write(w, err)
		return
	}
	writeJSON(w, http.StatusOK, updated)
}

// Update serves PUT and PATCH on /skill/{mode}/{projectID}/{skillID}.
//
// The URL is overloaded, and the body shape selects the operation. A body that
// carries a `has_relation` key attaches or detaches a skill; any other body
// updates the skill itself. This is the convention the old app already uses on
// this exact URL (apps/elitea-ui/src/[fsd]/features/skill/api/skillsApi.js:306-331,
// `updateSkillRelation`), and the convention the toolkit twin already
// implements in Go (internal/api/v2/toolkits/handler.go:826). A new route would
// leave the contract the frontend calls unserved.
//
// Before this change the relation body decoded into `createRequest`, which
// names none of its four keys. Every field was dropped, the skill's own name
// and description were overwritten with "", and the caller got 200. Nothing was
// attached.
func (h *Handler) Update(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, "projectID")
	skillID := chi.URLParam(r, "skillID")
	versionID := chi.URLParam(r, "versionID")

	// The body is read once and unmarshalled twice, because presence of a key
	// cannot be seen through `createRequest`.
	body, err := io.ReadAll(io.LimitReader(r.Body, maxUpdateBytes))
	if err != nil {
		apierr.Write(w, apierr.BadRequest("invalid request body"))
		return
	}

	var keys map[string]json.RawMessage
	if err := json.Unmarshal(body, &keys); err != nil {
		apierr.Write(w, apierr.BadRequest("invalid request body"))
		return
	}
	if _, present := keys["has_relation"]; present {
		h.updateSkillRelation(w, r, projectID, skillID, keys)
		return
	}

	var req createRequest
	if err := json.Unmarshal(body, &req); err != nil {
		apierr.Write(w, apierr.BadRequest("invalid request body"))
		return
	}
	skill, err := req.toSkill(liftOptions{
		stored:   h.storedVersion(r.Context(), projectID, skillID, versionID),
		identity: versionID == "",
	})
	if err != nil {
		apierr.Write(w, err)
		return
	}
	if err := entitylimits.CheckName("name", skill.Name); err != nil {
		apierr.Write(w, err)
		return
	}
	if err := entitylimits.CheckDescription("description", skill.Description); err != nil {
		apierr.Write(w, err)
		return
	}
	if err := checkInstructionsLength(skill.Instructions); err != nil {
		apierr.Write(w, err)
		return
	}

	// #874: the {versionID}-scoped PUT edits a NAMED version's
	// instructions/tags instead of `base`. The skill's own name/description
	// still come from the same body — they are columns on `skills`, shared
	// across every version — so UpdateVersion writes both the shared row and
	// the one named version.
	var updated Skill
	if versionID != "" {
		updated, err = h.repo.UpdateVersion(r.Context(), projectID, skillID, versionID, skill)
	} else {
		updated, err = h.repo.Update(r.Context(), projectID, skillID, skill)
	}
	if err != nil {
		apierr.Write(w, err)
		return
	}
	writeJSON(w, http.StatusOK, updated)
}

// storedVersion reads the version an update writes: versionID, or `base`
// when the update is not version-scoped (#3698: a lifted SKILL.md header
// fills around its stored frontmatter and run settings instead of replacing
// them). Called only when a header needs it.
func (h *Handler) storedVersion(ctx context.Context, projectID, skillID, versionID string) storedVersionLoader {
	return func() (*SkillVersion, error) {
		if versionID != "" {
			sk, err := h.repo.GetVersion(ctx, projectID, skillID, versionID)
			if err != nil {
				return nil, err
			}
			return sk.VersionDetails, nil
		}
		sk, err := h.repo.Get(ctx, projectID, skillID)
		if err != nil {
			return nil, err
		}
		for i := range sk.Versions {
			if sk.Versions[i].Name == "base" {
				return &sk.Versions[i], nil
			}
		}
		return nil, nil
	}
}

// maxUpdateBytes bounds the body Update reads into memory before it can tell
// the two operations apart.
const maxUpdateBytes = 1 << 20 // 1MiB

// updateSkillRelation attaches or detaches one skill.
//
// Status codes and bodies follow the legacy `patch`
// (legacy/plugins/elitea_core/api/v2/skill.py:209-245): attach answers 201 with
// the four-key attachment, detach answers 200 with {"ok": true}.
func (h *Handler) updateSkillRelation(
	w http.ResponseWriter,
	r *http.Request,
	projectID, skillID string,
	body map[string]json.RawMessage,
) {
	skillID, err := rowID(skillID, "skill id")
	if err != nil {
		apierr.Write(w, apierr.BadRequest(err.Error()))
		return
	}

	// A non-boolean `has_relation` is refused, not coerced. The toolkit twin
	// reads it with a comma-ok assertion, so a string or a null there means
	// false, which means DETACH — a request that says nothing intelligible
	// deletes an attachment. The two directions of this route are not
	// symmetrical in cost, so an unreadable value gets no default.
	//
	// A JSON null needs its own refusal: encoding/json unmarshals null into a
	// bool as a no-op and reports no error, which would leave the false that
	// means detach.
	var hasRelation bool
	raw := body["has_relation"]
	if string(raw) == "null" || json.Unmarshal(raw, &hasRelation) != nil {
		apierr.Write(w, apierr.BadRequest("has_relation must be true or false"))
		return
	}

	entityVersionID, err := relationID(body, "entity_version_id")
	if err != nil {
		apierr.Write(w, apierr.BadRequest(err.Error()))
		return
	}
	if entityVersionID == "" {
		apierr.Write(w, apierr.BadRequest("entity_version_id is required"))
		return
	}

	entityType, err := relationEntityType(body)
	if err != nil {
		apierr.Write(w, apierr.BadRequest(err.Error()))
		return
	}

	relation := SkillRelation{EntityVersionID: entityVersionID, EntityType: entityType}

	if !hasRelation {
		if err := h.repo.DetachSkill(r.Context(), projectID, skillID, relation); err != nil {
			apierr.Write(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		return
	}

	skillVersionID, err := relationID(body, "skill_version_id")
	if err != nil {
		apierr.Write(w, apierr.BadRequest(err.Error()))
		return
	}
	// Required on attach, and the legacy runtime says so in a model validator
	// (legacy/plugins/elitea_core/models/pd/skill.py:357-362). It is not
	// optional in practice either: both readers of the row LEFT JOIN
	// skill_versions through this column and serve
	// COALESCE(instructions, ''), and the registry then DROPS a skill whose
	// instructions are blank. An attachment with no skill version is therefore
	// a row that the agent run cannot see.
	if skillVersionID == "" {
		apierr.Write(w, apierr.BadRequest("skill_version_id is required when has_relation is true"))
		return
	}
	relation.SkillVersionID = skillVersionID

	attachment, err := h.repo.AttachSkill(r.Context(), projectID, skillID, relation)
	if err != nil {
		apierr.Write(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, attachment)
}

// relationEntityType reads `entity_type`, which defaults to "agent".
func relationEntityType(body map[string]json.RawMessage) (string, error) {
	raw, present := body["entity_type"]
	if !present || string(raw) == "null" {
		return SkillEntityTypeAgent, nil
	}
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		return "", fmt.Errorf("entity_type must be %q", SkillEntityTypeAgent)
	}
	value = strings.TrimSpace(value)
	if value == "" {
		return SkillEntityTypeAgent, nil
	}
	if value != SkillEntityTypeAgent {
		return "", fmt.Errorf("entity_type must be %q", SkillEntityTypeAgent)
	}
	return value, nil
}

// relationID reads one id off the relation body and returns it as a decimal
// string, or "" when the key is absent or null.
//
// Both a JSON number and a JSON string are accepted. The legacy runtime types
// these fields `int`, and pydantic coerces a numeric string to an int, so both
// shapes reach the same place there. Anything that is not a positive whole
// number is refused rather than coerced: these values address a row, and a
// coerced id addresses the wrong one.
func relationID(body map[string]json.RawMessage, key string) (string, error) {
	raw, present := body[key]
	if !present || string(raw) == "null" {
		return "", nil
	}

	var text string
	if err := json.Unmarshal(raw, &text); err == nil {
		text = strings.TrimSpace(text)
		if text == "" {
			return "", nil
		}
		return rowID(text, key)
	}

	var number json.Number
	if err := json.Unmarshal(raw, &number); err != nil {
		return "", fmt.Errorf("%s must be a positive integer", key)
	}
	return rowID(number.String(), key)
}

// rowID refuses an id that no row can carry, and returns it in canonical form.
//
// The columns are PostgreSQL INTEGER, so a value above 2147483647 has no row
// and reaches pgx as "value out of range" — a 500 for a request the caller got
// wrong. The bound turns that into a 400.
func rowID(value, key string) (string, error) {
	parsed, err := strconv.ParseInt(value, 10, 32)
	if err != nil || parsed < 1 {
		return "", fmt.Errorf("%s must be a positive integer", key)
	}
	return strconv.FormatInt(parsed, 10), nil
}

// Delete serves both DELETE /skill/{mode}/{projectID}/{skillID} (removes the
// whole skill) and the {versionID}-scoped form (#874, removes one named
// version — DeleteVersion refuses `base` and the current default).
func (h *Handler) Delete(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, "projectID")
	skillID := chi.URLParam(r, "skillID")
	versionID := chi.URLParam(r, "versionID")

	var err error
	if versionID != "" {
		err = h.repo.DeleteVersion(r.Context(), projectID, skillID, versionID)
	} else {
		err = h.repo.Delete(r.Context(), projectID, skillID)
	}
	if err != nil {
		apierr.Write(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ---- Import / Export & Package Files -----------------------------------------

func sanitizeFilename(name string) string {
	var b strings.Builder
	for _, ch := range strings.TrimSpace(name) {
		switch {
		case ch >= 'a' && ch <= 'z', ch >= 'A' && ch <= 'Z', ch >= '0' && ch <= '9', ch == '-', ch == '_', ch == ' ':
			b.WriteRune(ch)
		default:
			b.WriteRune('_')
		}
	}
	result := strings.TrimSpace(b.String())
	if result == "" {
		return "skill"
	}
	return result
}

// Import accepts .md, .zip, or .skill archives (multipart form field "file") OR
// a JSON {content, filename} body for Markdown imports. Supports Agent Skills
// Spec frontmatter, package files (references/, scripts/, assets/), and Claude
// plugin archives (.claude-plugin/plugin.json).
func (h *Handler) Import(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, "projectID")
	r.Body = http.MaxBytesReader(w, r.Body, MaxImportUploadBytes+64*1024)

	raw, filename, _, fields, err := readImportPayload(r)
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			apierr.Write(w, &apierr.APIError{
				Status:  http.StatusRequestEntityTooLarge,
				Code:    "payload_too_large",
				Message: "import upload exceeds 32 MB limit",
			})
			return
		}
		apierr.Write(w, apierr.BadRequest(err.Error()))
		return
	}

	lowerName := strings.ToLower(strings.TrimSpace(filename))
	isPackage := strings.HasSuffix(lowerName, ".zip") || strings.HasSuffix(lowerName, ".skill")
	if filename != "" && !strings.HasSuffix(lowerName, ".md") && !isPackage {
		apierr.Write(w, apierr.BadRequest("skill import only accepts .md, .zip, or .skill files"))
		return
	}

	authorID, ok := skillAuthor(r)
	if !ok {
		apierr.Write(w, apierr.Unauthorized("authenticated skill author is required"))
		return
	}

	mode, err := fields.conflictMode()
	if err != nil {
		apierr.Write(w, err)
		return
	}
	if mode != "" {
		packages, plugin, parseErr := parseImportPackages(raw, isPackage)
		if parseErr != nil {
			apierr.Write(w, parseErr)
			return
		}
		h.importWithChoice(w, r, projectID, authorID, mode, fields, packages, isPackage, plugin)
		return
	}

	if isPackage {
		h.importPackageArchive(w, r, projectID, authorID, raw)
		return
	}
	if !IsTextContent(raw) {
		apierr.Write(w, apierr.BadRequest("could not read file as UTF-8 text"))
		return
	}

	doc, err := ParseAndValidateSkillMarkdown(string(raw))
	if err != nil {
		apierr.Write(w, err)
		return
	}

	if existing, found, lookupErr := h.repo.GetByName(r.Context(), projectID, doc.Name); lookupErr == nil && found {
		writeJSON(w, http.StatusOK, skillWithNotice{
			Skill:  existing,
			Notice: fmt.Sprintf("A skill named %q already exists; reusing it.", doc.Name),
		})
		return
	}

	pkg := documentToPackageImport(doc, nil)
	created, err := h.persistImportedPackage(r.Context(), projectID, authorID, pkg)
	if err != nil {
		apierr.Write(w, err)
		return
	}
	created.UnusedFrontmatterKeys = doc.UnusedKeys
	writeJSON(w, http.StatusCreated, created)
}

func (h *Handler) importPackageArchive(w http.ResponseWriter, r *http.Request, projectID string, authorID int64, raw []byte) {
	pluginPkgs, isPlugin, err := ReadPluginZIP(raw)
	if err != nil {
		apierr.Write(w, err)
		return
	}
	if isPlugin {
		imports := make([]SkillPackageImport, 0, len(pluginPkgs))
		for _, p := range pluginPkgs {
			imports = append(imports, documentToPackageImport(p.Document, p.Files))
		}
		createdList, err := h.persistImportedPlugin(r.Context(), projectID, authorID, imports)
		if err != nil {
			apierr.Write(w, err)
			return
		}
		writeJSON(w, http.StatusCreated, map[string]any{"skills": createdList})
		return
	}

	mdText, pkgFiles, err := ReadSkillZIP(raw)
	if err != nil {
		apierr.Write(w, err)
		return
	}
	doc, err := ParseAndValidateSkillMarkdown(mdText)
	if err != nil {
		apierr.Write(w, err)
		return
	}
	pkg := documentToPackageImport(doc, pkgFiles)
	created, err := h.persistImportedPackage(r.Context(), projectID, authorID, pkg)
	if err != nil {
		apierr.Write(w, err)
		return
	}
	created.UnusedFrontmatterKeys = doc.UnusedKeys
	writeJSON(w, http.StatusCreated, created)
}

func documentToPackageImport(doc ParsedSkillDocument, files []SkillPackageFileData) SkillPackageImport {
	entries := make([]SkillFileEntry, 0, len(files))
	for _, f := range files {
		entries = append(entries, f.Entry)
	}
	return SkillPackageImport{
		Name:           doc.Name,
		Description:    doc.Description,
		Instructions:   doc.Body,
		Tags:           doc.Tags,
		Frontmatter:    doc.Frontmatter,
		RunSettings:    doc.RunSettings,
		Files:          files,
		ManifestSHA256: ComputeManifestSHA256(entries),
		UnusedKeys:     doc.UnusedKeys,
	}
}

func (h *Handler) persistImportedPackage(ctx context.Context, projectID string, authorID int64, pkg SkillPackageImport) (Skill, error) {
	if h.files != nil {
		return h.files.ImportSkillPackage(ctx, projectID, authorID, pkg)
	}
	if len(pkg.Files) > 0 {
		return Skill{}, &apierr.APIError{
			Status:  http.StatusServiceUnavailable,
			Code:    "service_unavailable",
			Message: "skill package storage is not configured",
		}
	}
	var details *SkillVersion
	if len(pkg.Frontmatter) > 0 || len(pkg.RunSettings) > 0 {
		details = &SkillVersion{
			Frontmatter: pkg.Frontmatter,
			RunSettings: pkg.RunSettings,
		}
	}
	return h.repo.Create(ctx, projectID, Skill{
		AuthorID:       authorID,
		Name:           pkg.Name,
		Description:    pkg.Description,
		Instructions:   pkg.Instructions,
		Tags:           pkg.Tags,
		VersionDetails: details,
	})
}

func (h *Handler) persistImportedPlugin(ctx context.Context, projectID string, authorID int64, pkgs []SkillPackageImport) ([]Skill, error) {
	if h.files != nil {
		return h.files.ImportPluginPackages(ctx, projectID, authorID, pkgs)
	}
	created := make([]Skill, 0, len(pkgs))
	for _, pkg := range pkgs {
		sk, err := h.persistImportedPackage(ctx, projectID, authorID, pkg)
		if err != nil {
			return nil, err
		}
		sk.UnusedFrontmatterKeys = pkg.UnusedKeys
		created = append(created, sk)
	}
	return created, nil
}

type skillWithNotice struct {
	Skill
	Notice string `json:"notice"`
}

func readImportPayload(r *http.Request) (raw []byte, filename string, isBinary bool, fields importFields, err error) {
	contentType := r.Header.Get("Content-Type")
	if strings.HasPrefix(contentType, "multipart/") {
		defer func() {
			if r.MultipartForm != nil {
				_ = r.MultipartForm.RemoveAll()
			}
		}()
		if parseErr := r.ParseMultipartForm(MaxImportUploadBytes); parseErr != nil {
			var maxErr *http.MaxBytesError
			if errors.As(parseErr, &maxErr) {
				return nil, "", true, importFields{}, parseErr
			}
			return nil, "", true, importFields{}, fmt.Errorf("invalid multipart form: %w", parseErr)
		}
		file, header, formErr := r.FormFile("file")
		if formErr == nil {
			defer func() { _ = file.Close() }()
			body, readErr := io.ReadAll(io.LimitReader(file, MaxImportUploadBytes+1))
			if readErr != nil {
				return nil, "", true, importFields{}, fmt.Errorf("failed to read uploaded file: %w", readErr)
			}
			if int64(len(body)) > MaxImportUploadBytes {
				return nil, "", true, importFields{}, fmt.Errorf("uploaded file exceeds %s limit", describeSize(MaxImportUploadBytes))
			}
			return body, header.Filename, true, multipartImportFields(r), nil
		}
	}

	var body struct {
		Content      string `json:"content"`
		Filename     string `json:"filename"`
		OnConflict   string `json:"on_conflict"`
		TargetID     string `json:"target_id"`
		ExpectedBase string `json:"expected_base"`
		// A JSON object in the body, or the same object as text.
		ExpectedBases json.RawMessage `json:"expected_bases"`
	}
	if decodeErr := json.NewDecoder(io.LimitReader(r.Body, MaxImportUploadBytes)).Decode(&body); decodeErr != nil || strings.TrimSpace(body.Content) == "" {
		if decodeErr != nil {
			var maxErr *http.MaxBytesError
			if errors.As(decodeErr, &maxErr) {
				return nil, "", false, importFields{}, decodeErr
			}
		}
		return nil, "", false, importFields{}, fmt.Errorf("missing file or content")
	}
	return []byte(body.Content), body.Filename, false, importFields{
		OnConflict: body.OnConflict, TargetID: body.TargetID, ExpectedBase: body.ExpectedBase,
		ExpectedBases: expectedBasesText(body.ExpectedBases),
	}, nil
}

// multipartImportFields reads the conflict choice of a parsed multipart
// import. A field that is absent reads as "".
func multipartImportFields(r *http.Request) importFields {
	value := func(key string) string {
		if r.MultipartForm == nil {
			return ""
		}
		if values := r.MultipartForm.Value[key]; len(values) > 0 {
			return values[0]
		}
		return ""
	}
	return importFields{OnConflict: value("on_conflict"), TargetID: value("target_id"), ExpectedBase: value("expected_base"), ExpectedBases: value("expected_bases")}
}

// expectedBasesText reads expected_bases of a JSON body: an object, or an
// object sent as a string, as the multipart form carries it.
func expectedBasesText(raw json.RawMessage) string {
	var asText string
	if json.Unmarshal(raw, &asText) == nil {
		return asText
	}
	return string(raw)
}

// parseImportPackages parses an import file into the skills it holds: one for
// a Markdown file or a skill package, several for a plugin archive. plugin
// says which. The parsing is the one the unchanged import path does.
func parseImportPackages(raw []byte, isPackage bool) (packages []SkillPackageImport, plugin bool, err error) {
	if !isPackage {
		if !IsTextContent(raw) {
			return nil, false, apierr.BadRequest("could not read file as UTF-8 text")
		}
		doc, err := ParseAndValidateSkillMarkdown(string(raw))
		if err != nil {
			return nil, false, err
		}
		return []SkillPackageImport{documentToPackageImport(doc, nil)}, false, nil
	}
	pluginPkgs, isPlugin, err := ReadPluginZIP(raw)
	if err != nil {
		return nil, false, err
	}
	if isPlugin {
		packages = make([]SkillPackageImport, 0, len(pluginPkgs))
		for _, p := range pluginPkgs {
			packages = append(packages, documentToPackageImport(p.Document, p.Files))
		}
		return packages, true, nil
	}
	mdText, pkgFiles, err := ReadSkillZIP(raw)
	if err != nil {
		return nil, false, err
	}
	doc, err := ParseAndValidateSkillMarkdown(mdText)
	if err != nil {
		return nil, false, err
	}
	return []SkillPackageImport{documentToPackageImport(doc, pkgFiles)}, false, nil
}

// Export renders the selected skill version as Markdown (.md), or as a ZIP
// archive (<folder>/SKILL.md + package files) when the version holds files.
func (h *Handler) Export(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, "projectID")
	skillID := chi.URLParam(r, "skillID")
	versionID := chi.URLParam(r, "versionID")

	var sk Skill
	var files []SkillPackageFileData
	var err error
	if h.files != nil {
		var cleanSkillID string
		cleanSkillID, err = rowID(skillID, "skill_id")
		if err != nil {
			apierr.Write(w, apierr.BadRequest(err.Error()))
			return
		}
		var cleanVersionID string
		if versionID != "" {
			cleanVersionID, err = rowID(versionID, "version_id")
			if err != nil {
				apierr.Write(w, apierr.BadRequest(err.Error()))
				return
			}
		}
		var pkg SkillExportPackage
		pkg, err = h.files.ExportVersionPackage(r.Context(), projectID, cleanSkillID, cleanVersionID)
		sk = pkg.Skill
		files = pkg.Files
	} else if versionID != "" {
		sk, err = h.repo.GetVersion(r.Context(), projectID, skillID, versionID)
	} else {
		sk, err = h.repo.Get(r.Context(), projectID, skillID)
	}
	if err != nil {
		apierr.Write(w, err)
		return
	}

	content, err := composeExportYAML(sk)
	if err != nil {
		apierr.Write(w, apierr.Internal("failed to render skill markdown"))
		return
	}

	w.Header().Set("Access-Control-Expose-Headers", "Content-Disposition")
	if len(files) > 0 {
		stem := SlugifySkillName(sk.Name)
		if sk.VersionDetails != nil && sk.VersionDetails.Name != "" && sk.VersionDetails.Name != "base" {
			stem = stem + "." + SlugifySkillName(sk.VersionDetails.Name)
		}
		zipBytes, zipErr := BuildSkillZIP(SlugifySkillName(sk.Name), content, files)
		if zipErr != nil {
			apierr.Write(w, apierr.Internal("failed to build skill archive"))
			return
		}
		w.Header().Set("Content-Type", "application/zip")
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s.zip"`, sanitizeFilename(stem)))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(zipBytes)
		return
	}

	filename := sanitizeFilename(sk.Name) + ".md"
	w.Header().Set("Content-Type", "text/markdown")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(content))
}

// ---- Package File Endpoints --------------------------------------------------

func (h *Handler) requirePackageFilesRepo(w http.ResponseWriter) bool {
	if h.files == nil {
		apierr.Write(w, &apierr.APIError{
			Status:  http.StatusServiceUnavailable,
			Code:    "service_unavailable",
			Message: "skill package storage is not configured",
		})
		return false
	}
	return true
}

func (h *Handler) extractPackageFilePath(r *http.Request) (string, error) {
	rawPath := r.URL.RawPath
	if rawPath == "" {
		rawPath = r.URL.EscapedPath()
	}
	if err := ValidateRawFilePathParam(rawPath); err != nil {
		return "", err
	}
	return NormalizeSkillFilePath(chi.URLParam(r, "*"))
}

// ListFiles serves GET /elitea_core/skill_files/{mode}/{projectID}/{skillID}/{versionID}.
func (h *Handler) ListFiles(w http.ResponseWriter, r *http.Request) {
	if !h.requirePackageFilesRepo(w) {
		return
	}
	projectID := chi.URLParam(r, "projectID")
	skillID, err := rowID(chi.URLParam(r, "skillID"), "skill_id")
	if err != nil {
		apierr.Write(w, apierr.BadRequest(err.Error()))
		return
	}
	versionID, err := rowID(chi.URLParam(r, "versionID"), "version_id")
	if err != nil {
		apierr.Write(w, apierr.BadRequest(err.Error()))
		return
	}
	files, err := h.files.ListVersionFiles(r.Context(), projectID, skillID, versionID)
	if err != nil {
		apierr.Write(w, err)
		return
	}
	if files == nil {
		files = []SkillFileEntry{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"files": files})
}

// GetFile serves GET /elitea_core/skill_file/{mode}/{projectID}/{skillID}/{versionID}/*.
func (h *Handler) GetFile(w http.ResponseWriter, r *http.Request) {
	if !h.requirePackageFilesRepo(w) {
		return
	}
	projectID := chi.URLParam(r, "projectID")
	skillID, err := rowID(chi.URLParam(r, "skillID"), "skill_id")
	if err != nil {
		apierr.Write(w, apierr.BadRequest(err.Error()))
		return
	}
	versionID, err := rowID(chi.URLParam(r, "versionID"), "version_id")
	if err != nil {
		apierr.Write(w, apierr.BadRequest(err.Error()))
		return
	}
	filePath, err := h.extractPackageFilePath(r)
	if err != nil {
		apierr.Write(w, err)
		return
	}
	entry, data, err := h.files.GetVersionFile(r.Context(), projectID, skillID, versionID, filePath)
	if err != nil {
		w.Header().Set("Cache-Control", "no-store")
		apierr.Write(w, err)
		return
	}
	baseName := sanitizeFilename(posixpath.Base(entry.Path))
	w.Header().Set("Content-Type", entry.ContentType)
	w.Header().Set("ETag", fmt.Sprintf("%q", entry.SHA256))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "sandbox")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`inline; filename="%s"`, baseName))
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

// PutFile serves PUT /elitea_core/skill_file/{mode}/{projectID}/{skillID}/{versionID}/*.
func (h *Handler) PutFile(w http.ResponseWriter, r *http.Request) {
	if !h.requirePackageFilesRepo(w) {
		return
	}
	projectID := chi.URLParam(r, "projectID")
	skillID, err := rowID(chi.URLParam(r, "skillID"), "skill_id")
	if err != nil {
		apierr.Write(w, apierr.BadRequest(err.Error()))
		return
	}
	versionID, err := rowID(chi.URLParam(r, "versionID"), "version_id")
	if err != nil {
		apierr.Write(w, apierr.BadRequest(err.Error()))
		return
	}
	filePath, err := h.extractPackageFilePath(r)
	if err != nil {
		apierr.Write(w, err)
		return
	}

	const envelopeOverhead = 64 * 1024
	contentType := r.Header.Get("Content-Type")
	maxBody := MaxFileSizeBytes + envelopeOverhead
	if strings.HasPrefix(contentType, "application/json") {
		maxBody = MaxFileSizeBytes*6 + envelopeOverhead
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBody)

	var data []byte
	if strings.HasPrefix(contentType, "multipart/") {
		defer func() {
			if r.MultipartForm != nil {
				_ = r.MultipartForm.RemoveAll()
			}
		}()
		if parseErr := r.ParseMultipartForm(maxBody); parseErr != nil {
			var maxErr *http.MaxBytesError
			if errors.As(parseErr, &maxErr) {
				apierr.Write(w, &apierr.APIError{
					Status:  http.StatusRequestEntityTooLarge,
					Code:    "payload_too_large",
					Message: fmt.Sprintf("upload exceeds %s limit", describeSize(MaxFileSizeBytes)),
				})
				return
			}
			apierr.Write(w, apierr.BadRequest("invalid multipart upload"))
			return
		}
		file, _, formErr := r.FormFile("file")
		if formErr != nil {
			apierr.Write(w, apierr.BadRequest("missing multipart 'file' part"))
			return
		}
		defer func() { _ = file.Close() }()
		readBytes, readErr := io.ReadAll(io.LimitReader(file, MaxFileSizeBytes+1))
		if readErr != nil {
			apierr.Write(w, apierr.BadRequest("failed to read uploaded file"))
			return
		}
		if int64(len(readBytes)) > MaxFileSizeBytes {
			apierr.Write(w, &apierr.APIError{
				Status:  http.StatusRequestEntityTooLarge,
				Code:    "payload_too_large",
				Message: fmt.Sprintf("file exceeds %s limit", describeSize(MaxFileSizeBytes)),
			})
			return
		}
		data = readBytes
	} else {
		var body struct {
			Content *string `json:"content"`
		}
		dec := json.NewDecoder(r.Body)
		dec.DisallowUnknownFields()
		if err := dec.Decode(&body); err != nil {
			var maxErr *http.MaxBytesError
			if errors.As(err, &maxErr) {
				apierr.Write(w, &apierr.APIError{
					Status:  http.StatusRequestEntityTooLarge,
					Code:    "payload_too_large",
					Message: fmt.Sprintf("upload exceeds %s limit", describeSize(MaxFileSizeBytes)),
				})
				return
			}
			apierr.Write(w, apierr.BadRequest(`send a multipart 'file' part or JSON {"content": "..."}`))
			return
		}
		if body.Content == nil {
			apierr.Write(w, apierr.BadRequest(`missing "content" field`))
			return
		}
		data = []byte(*body.Content)
	}

	entry, err := h.files.PutVersionFile(r.Context(), projectID, skillID, versionID, filePath, data)
	if err != nil {
		apierr.Write(w, err)
		return
	}
	writeJSON(w, http.StatusOK, entry)
}

// RenameFile serves PATCH /elitea_core/skill_file/{mode}/{projectID}/{skillID}/{versionID}/*.
func (h *Handler) RenameFile(w http.ResponseWriter, r *http.Request) {
	if !h.requirePackageFilesRepo(w) {
		return
	}
	projectID := chi.URLParam(r, "projectID")
	skillID, err := rowID(chi.URLParam(r, "skillID"), "skill_id")
	if err != nil {
		apierr.Write(w, apierr.BadRequest(err.Error()))
		return
	}
	versionID, err := rowID(chi.URLParam(r, "versionID"), "version_id")
	if err != nil {
		apierr.Write(w, apierr.BadRequest(err.Error()))
		return
	}
	oldPath, err := h.extractPackageFilePath(r)
	if err != nil {
		apierr.Write(w, err)
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, 16*1024)
	var body struct {
		NewPath string `json:"new_path"`
	}
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil {
		apierr.Write(w, apierr.BadRequest("invalid rename body"))
		return
	}
	newPath, err := NormalizeSkillFilePath(body.NewPath)
	if err != nil {
		apierr.Write(w, err)
		return
	}

	entry, err := h.files.RenameVersionFile(r.Context(), projectID, skillID, versionID, oldPath, newPath)
	if err != nil {
		apierr.Write(w, err)
		return
	}
	writeJSON(w, http.StatusOK, entry)
}

// DeleteFile serves DELETE /elitea_core/skill_file/{mode}/{projectID}/{skillID}/{versionID}/*.
func (h *Handler) DeleteFile(w http.ResponseWriter, r *http.Request) {
	if !h.requirePackageFilesRepo(w) {
		return
	}
	projectID := chi.URLParam(r, "projectID")
	skillID, err := rowID(chi.URLParam(r, "skillID"), "skill_id")
	if err != nil {
		apierr.Write(w, apierr.BadRequest(err.Error()))
		return
	}
	versionID, err := rowID(chi.URLParam(r, "versionID"), "version_id")
	if err != nil {
		apierr.Write(w, apierr.BadRequest(err.Error()))
		return
	}
	filePath, err := h.extractPackageFilePath(r)
	if err != nil {
		apierr.Write(w, err)
		return
	}
	if err := h.files.DeleteVersionFile(r.Context(), projectID, skillID, versionID, filePath); err != nil {
		apierr.Write(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func skillAuthor(r *http.Request) (int64, bool) {
	user, ok := auth.UserFromContext(r.Context())
	if !ok {
		return 0, false
	}
	return user.OwningUserID()
}
