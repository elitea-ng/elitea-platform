package agentexecution

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"maps"
	"slices"
	"strings"

	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/projectskills"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/runtime/securitycontext"
)

const (
	// currentMaxProjectSkillBytes bounds the instructions of all invoked
	// skills together, the pinned and the named ones, once a turn uses a
	// project skill. More is refused, not cut: a cut skill would be applied
	// half-way. It is the desktop host's MAX_SKILL_BYTES, so both clients
	// refuse the same turn. The pins do not get a second 64 KiB: every model
	// call of the turn carries the text.
	currentMaxProjectSkillBytes = 64 * 1024
	// currentMaxProjectSkillPicks bounds the picks one request may carry; with
	// the `~name` skills of the version it shares currentMaxInvokedSkills.
	currentMaxProjectSkillPicks = currentMaxInvokedSkills
	// currentMaxPinnedSkills bounds the conversation's pins a turn applies on
	// top of the skills its message names (#4090). It is the bound the pin
	// route keeps, held here again.
	currentMaxPinnedSkills = 5
)

var (
	// ErrProjectSkillUnknown refuses a project skill the caller cannot read:
	// it does not exist in the project, is hidden from the caller by folder
	// access, or has no base version with instructions. The three answer the
	// same on purpose, so a caller cannot probe for skills it may not see.
	ErrProjectSkillUnknown = errors.New("project skill is not available to the caller")
	// ErrProjectSkillsTooMany refuses a message that names more than five
	// skills, the version's `~name` skills and the picked project skills
	// together. The skills pinned to the conversation do not count (#4090).
	ErrProjectSkillsTooMany = errors.New("a message names at most five skills")
	// ErrProjectSkillsTooLarge refuses a turn whose invoked skills carry more
	// than 64 KiB of instructions together.
	ErrProjectSkillsTooLarge = errors.New("the invoked skills' instructions exceed 64 KiB")
	// ErrProjectSkillNameConflict refuses a project skill that shares a name
	// with a different skill the agent version carries: the runtime's
	// catalogue holds one skill per name.
	ErrProjectSkillNameConflict = errors.New("a project skill shares its name with another skill of the agent")
)

// SkillInvocationLimitError refuses a turn whose message names more skills
// than one message may: its distinct `~name` mentions and the picked project
// skills together, without the skills only the conversation pins. It is an ErrProjectSkillsTooMany, so the start
// route answers it with the same `project_skills_limit` code, and its Count
// lets the message name how many the turn asked for, as the legacy
// SKILL_INVOCATION_LIMIT refusal did.
type SkillInvocationLimitError struct {
	Count int
	// Pinned is true when the conversation itself holds too many pins, which
	// the pin route does not allow: then Count is the pins.
	Pinned bool
}

func (e *SkillInvocationLimitError) Error() string {
	if e.Pinned {
		return fmt.Sprintf("%s: the conversation pins %d skills", ErrProjectSkillsTooMany, e.Count)
	}
	return fmt.Sprintf("%s: the message names %d skills", ErrProjectSkillsTooMany, e.Count)
}

// Unwrap makes errors.Is(err, ErrProjectSkillsTooMany) hold.
func (e *SkillInvocationLimitError) Unwrap() error { return ErrProjectSkillsTooMany }

// MaxInvokedSkillsPerMessage is the number of skills one message may name. The
// skills pinned to the conversation come on top.
const MaxInvokedSkillsPerMessage = currentMaxInvokedSkills

// SkillTextLimitError refuses a turn whose skills hold more text together than
// one turn takes. It is an ErrProjectSkillsTooLarge, and it names the largest
// skill, so the person knows what to remove or to unpin.
type SkillTextLimitError struct {
	Bytes         int
	Largest       string
	LargestBytes  int
	LargestPinned bool
}

func (e *SkillTextLimitError) Error() string {
	return fmt.Sprintf("%s: they hold %d bytes", ErrProjectSkillsTooLarge, e.Bytes)
}

// Unwrap makes errors.Is(err, ErrProjectSkillsTooLarge) hold.
func (e *SkillTextLimitError) Unwrap() error { return ErrProjectSkillsTooLarge }

// MaxSkillTextBytes is the skill text one turn takes in all.
const MaxSkillTextBytes = currentMaxProjectSkillBytes

// CurrentSkillFileManifestEntry is one frozen file entry of a skill package.
type CurrentSkillFileManifestEntry struct {
	Path      string `json:"path"`
	SizeBytes uint64 `json:"size_bytes"`
	IsText    bool   `json:"is_text"`
	SHA256    string `json:"sha256"`
}

// CurrentSkillRunSettings holds optional frozen LLM/context run settings for a skill version.
type CurrentSkillRunSettings struct {
	ModelName            *string  `json:"model_name,omitempty"`
	Temperature          *float64 `json:"temperature,omitempty"`
	MaxTokens            *uint32  `json:"max_tokens,omitempty"`
	ReasoningEffort      *string  `json:"reasoning_effort,omitempty"`
	IgnoreProjectContext *bool    `json:"ignore_project_context,omitempty"`
}

// CurrentSkillPackageMetadata holds the immutable package manifest and trust
// attributes of one frozen skill version.
type CurrentSkillPackageMetadata struct {
	SkillVersionID         objectids.SkillVersionID
	ManifestSHA256         string
	DisableModelInvocation bool
	ArgumentHint           string
	Untrusted              bool
	PublisherProjectID     objectids.ProjectID
	FilesManifest          []CurrentSkillFileManifestEntry
	AllowedTools           []string
	RunSettings            *CurrentSkillRunSettings
}

// CurrentProjectSkill is one project skill as read for a turn: its `base`
// version, which is the only version a project skill is ever applied at.
type CurrentProjectSkill struct {
	SkillID       objectids.SkillID
	BaseVersionID objectids.SkillVersionID
	Name          string
	Description   string
	Instructions  string
	IconMeta      json.RawMessage
	// Untrusted is true for a skill written in another project (its base
	// version records a parent project that is not this one) whose current
	// text this project has not trusted (ADR-0051 amendment 1, A1.6). The
	// worker then shows the text as quoted untrusted data, not as an
	// instruction. The resolver decides it; the request never does.
	Untrusted bool
	// PublisherProjectID is the project the skill was forked from, when
	// Untrusted. Zero otherwise.
	PublisherProjectID objectids.ProjectID
	// AuthorID is skill_versions.author_id of the base version (a user id;
	// 0 when unknown). It decides author_is_actor on an untrusted snapshot
	// (ADR-0058 E1.18a, #2566).
	AuthorID objectids.UserID
	// ManifestSHA256 is the deterministic digest of skill_version_files for
	// BaseVersionID (migration 0256), empty when no package manifest was sealed.
	ManifestSHA256 string
	// DisableModelInvocation hides the skill from Stage 1 <available_skills>
	// when true while keeping explicit invocation allowed.
	DisableModelInvocation bool
	// ArgumentHint is the frozen Agent Skills Spec argument-hint frontmatter.
	ArgumentHint string
	// FilesManifest holds the frozen file inventory for BaseVersionID.
	FilesManifest []CurrentSkillFileManifestEntry
	// AllowedTools holds optional Agent Skills Spec allowed-tools narrowing patterns.
	AllowedTools []string
	// RunSettings holds optional frozen LLM/context overrides for this skill version.
	RunSettings *CurrentSkillRunSettings
}

// CurrentProjectSkillResolver reads the project skills a turn names by id,
// under the caller's own visibility. Implemented by
// internal/infra/db/repos.ProjectSkillsRepo. The ids are what the client
// sent; the content is read here and never taken from the request.
//
// It returns ErrProjectSkillUnknown for any id the caller cannot read, so one
// refused id refuses the turn rather than silently dropping the skill.
type CurrentProjectSkillResolver interface {
	ResolveCurrentProjectSkills(ctx context.Context, projectID objectids.ProjectID, skillIDs []objectids.SkillID) ([]CurrentProjectSkill, error)
}

// CurrentVisibleProjectSkillLister reads the project skills one person can
// read that the model may load (excluding disable_model_invocation), for the
// skill catalogue of a turn (ADR-0050 amendment 3). personUserID is the person
// the turn runs for (decision 4): the caller, or the holder of an unattended
// run's mandate. It is never read from ctx, because an unattended turn has no
// signed-in caller there.
type CurrentVisibleProjectSkillLister interface {
	ListActorVisibleProjectSkills(ctx context.Context, projectID objectids.ProjectID, personUserID objectids.UserID, limit int) ([]CurrentProjectSkill, error)
}

// CurrentSkillPackageResolver enriches application-attached skill versions with
// frozen package manifests and trust metadata at admission.
type CurrentSkillPackageResolver interface {
	ResolveSkillPackageMetadata(ctx context.Context, projectID objectids.ProjectID, versionIDs []objectids.SkillVersionID) (map[objectids.SkillVersionID]CurrentSkillPackageMetadata, error)
}

// CurrentListingSkill is a Marketplace skill listing version pinned to a
// conversation, read for a turn: its text comes from the listing version, and
// nothing about it was ever forked into the project. It is always untrusted
// (ADR-0051 amendment 1, A1.6): trusting needs a project skill, so the person
// adds the skill first.
type CurrentListingSkill struct {
	ListingID   objectids.ListingID
	VersionID   objectids.SkillVersionID
	Name        string
	Description string
	// Instructions is the listing version's text.
	Instructions string
}

// ConversationSkills are the skills pinned to a conversation (ADR-0050
// amendment 1, A1.2), oldest pin first.
type ConversationSkills struct {
	// ProjectSkillIDs are the pinned project skills, read like a message's
	// picks, under the caller's visibility.
	ProjectSkillIDs []objectids.SkillID
	// Listing are the pinned listing versions, already read.
	Listing []CurrentListingSkill
	// CatalogueOff is the conversation's "Let the model use project skills"
	// set to off (ADR-0050 amendment 3, decision 3): the turn gets its pins
	// and picks only, whichever agent or model answers, the Orchestrator
	// included (decision 6). Absent in the conversation is on.
	CatalogueOff bool
}

// CurrentConversationSkillResolver reads what a conversation has pinned. It
// answers ErrProjectSkillUnknown for a pinned listing version that is yanked,
// withdrawn or delisted: the turn is refused with the answer a missing skill
// gets, not run without the skill.
type CurrentConversationSkillResolver interface {
	ResolveConversationSkills(ctx context.Context, projectID objectids.ProjectID, conversationUUID string) (ConversationSkills, error)
}

// WithConversationSkills attaches the resolver, in the same idiom as
// WithProjectSkills. A service without it applies no pins.
func (service *CurrentApplicationStartService) WithConversationSkills(
	resolver CurrentConversationSkillResolver,
) *CurrentApplicationStartService {
	service.conversationSkills = resolver
	return service
}

// WithProjectSkills attaches the resolver, in the same after-construction
// idiom as WithMemories. A service without it refuses a request that names a
// project skill (ErrProjectSkillUnknown) instead of ignoring the pick.
func (service *CurrentApplicationStartService) WithProjectSkills(
	resolver CurrentProjectSkillResolver,
) *CurrentApplicationStartService {
	service.projectSkills = resolver
	return service
}

// resolveProjectSkills turns the request's picks into frozen skill snapshots
// of the same shape freezeCurrentInstructionSnapshots gives a version's own
// skills, so the runtime admits them by the same rules (id, digest revision,
// scope). Nothing about a skill but its id comes from the client.
func (service *CurrentApplicationStartService) resolveProjectSkills(
	ctx context.Context,
	request CurrentApplicationStartRequest,
) ([]map[string]any, error) {
	snapshots, _, err := service.resolveTurnSkills(ctx, request.ProjectID, request.ActorUserID, request.ConversationUUID, request.ProjectSkillIDs)
	return snapshots, err
}

// resolveTurnSkills freezes the skills of one turn: the conversation's pins
// first, then the message's picks (ADR-0050 amendment 1). A pin that is also
// picked is applied once, as the pick. A pin never refuses a turn for what is only the pin's
// own trouble for this caller: a name the answering agent already holds, or a
// pick of the message has, drops the pin (mergeProjectSkills), and a project skill this caller cannot read is
// not applied for them. A pinned LISTING version that was yanked, withdrawn or
// delisted does refuse (the resolver's answer), because the conversation was
// pinned to text that is no longer offered.
//
// Idempotent retry (skills epic 2169, #2184): the pins and the picks are read
// here, BEFORE the start's idempotency replay answers a retried request. So a
// start that is sent again after a pin was removed in between, or after the
// caller lost the right to read a picked skill, is refused like a pick of that
// skill is, instead of replaying the first answer. The client sends the message
// again with the pin in place, or without it. Documented in menus/skills.
//
// catalogueAllowed is the conversation's "Let the model use project skills"
// (ADR-0050 amendment 3, decision 3): true unless the conversation turned it
// off. It is only one of the gates; skillCatalogueGate applies the others.
func (service *CurrentApplicationStartService) resolveTurnSkills(
	ctx context.Context,
	projectID objectids.ProjectID,
	actorUserID objectids.UserID,
	conversationUUID string,
	picks []objectids.SkillID,
) (snapshots []map[string]any, catalogueAllowed bool, err error) {
	var pinned ConversationSkills
	if service.conversationSkills != nil && conversationUUID != "" {
		if pinned, err = service.conversationSkills.ResolveConversationSkills(ctx, projectID, conversationUUID); err != nil {
			return nil, false, err
		}
	}
	snapshots, err = service.resolvePinsAndPicks(ctx, projectID, actorUserID, pinned, picks)
	return snapshots, !pinned.CatalogueOff, err
}

// resolvePinsAndPicks is resolveTurnSkills once the pins are read.
func (service *CurrentApplicationStartService) resolvePinsAndPicks(
	ctx context.Context,
	projectID objectids.ProjectID,
	actorUserID objectids.UserID,
	pinned ConversationSkills,
	picks []objectids.SkillID,
) ([]map[string]any, error) {
	if len(pinned.ProjectSkillIDs) == 0 && len(pinned.Listing) == 0 {
		return service.resolveProjectSkillIDs(ctx, projectID, actorUserID, picks)
	}
	// The pins and the skills a message names have a limit each, so a pin never
	// blocks a skill the person asks for (#4090).
	if len(picks) > currentMaxProjectSkillPicks {
		return nil, &SkillInvocationLimitError{Count: len(picks)}
	}
	if len(pinned.ProjectSkillIDs)+len(pinned.Listing) > currentMaxPinnedSkills {
		return nil, &SkillInvocationLimitError{Count: len(pinned.ProjectSkillIDs) + len(pinned.Listing), Pinned: true}
	}
	// Each pin is read on its own, under the caller's visibility. A pin this
	// caller cannot read (a folder that hides it from them) or that has no text
	// is not applied for them; it never refuses their turn, so one person's pin
	// cannot make the conversation unusable for another. A pin is marked so that
	// a name the answering agent already holds drops the pin, too. A pin that
	// is also picked is left to the picks: it is applied as a named skill.
	pinSnapshots := make([]map[string]any, 0, len(pinned.ProjectSkillIDs)+len(pinned.Listing))
	for _, id := range pinned.ProjectSkillIDs {
		if slices.Contains(picks, id) {
			continue
		}
		one, err := service.resolveProjectSkillIDs(ctx, projectID, actorUserID, []objectids.SkillID{id})
		if errors.Is(err, ErrProjectSkillUnknown) {
			continue
		}
		if err != nil {
			return nil, err
		}
		one[0]["pinned"] = true
		pinSnapshots = append(pinSnapshots, one[0])
	}
	// Pinned listing versions sit with the pins, ahead of the message's picks.
	for _, skill := range pinned.Listing {
		snapshot, err := listingSkillSnapshot(skill)
		if err != nil {
			return nil, err
		}
		pinSnapshots = append(pinSnapshots, snapshot)
	}
	pickSnapshots, err := service.resolveProjectSkillIDs(ctx, projectID, actorUserID, picks)
	if err != nil {
		return nil, err
	}
	return append(pinSnapshots, pickSnapshots...), nil
}

// listingSkillSnapshot freezes a pinned Marketplace listing version as a skill
// snapshot the runtime admits like any other: its id names the listing and the
// version, its scope says where it came from, and it is untrusted.
func listingSkillSnapshot(skill CurrentListingSkill) (map[string]any, error) {
	if !skill.ListingID.Valid() || !skill.VersionID.Valid() || strings.TrimSpace(skill.Name) == "" ||
		strings.TrimSpace(skill.Instructions) == "" {
		return nil, ErrProjectSkillUnknown
	}
	return map[string]any{
		"skill_id":         nil,
		"skill_version_id": nil,
		"name":             skill.Name,
		"version_name":     "listing",
		"description":      skill.Description,
		"icon_meta":        nil,
		"instructions":     skill.Instructions,
		"id":               fmt.Sprintf("listing:%d:version:%s", skill.ListingID, skill.VersionID),
		"revision":         currentInstructionRevision(skill.Instructions),
		"scope":            fmt.Sprintf("marketplace:%d:%s", skill.ListingID, skill.VersionID),
		"trust":            "untrusted",
		"pinned":           true,
	}, nil
}

// resolveProjectSkillIDs is resolveProjectSkills for the ids of either start
// contract: an agent turn and a model chat read and freeze a pick the same
// way, so the runtime admits both by the same rules. actorUserID is the
// asking user of the admitted turn: an untrusted snapshot says whether that
// user wrote the skill version.
func (service *CurrentApplicationStartService) resolveProjectSkillIDs(
	ctx context.Context,
	projectID objectids.ProjectID,
	actorUserID objectids.UserID,
	skillIDs []objectids.SkillID,
) ([]map[string]any, error) {
	if len(skillIDs) == 0 {
		return nil, nil
	}
	if len(skillIDs) > currentMaxProjectSkillPicks {
		return nil, &SkillInvocationLimitError{Count: len(skillIDs)}
	}
	if service.projectSkills == nil {
		return nil, ErrProjectSkillUnknown
	}
	skills, err := service.projectSkills.ResolveCurrentProjectSkills(ctx, projectID, skillIDs)
	if err != nil {
		return nil, err
	}
	if len(skills) != len(skillIDs) {
		return nil, ErrProjectSkillUnknown
	}
	scope := fmt.Sprintf("project:%s", projectID)
	snapshots := make([]map[string]any, 0, len(skills))
	for _, skill := range skills {
		snapshot, err := buildCurrentProjectSkillSnapshot(scope, actorUserID, skill)
		if err != nil {
			return nil, err
		}
		snapshots = append(snapshots, snapshot)
	}
	return snapshots, nil
}

const (
	// currentCatalogueMaxSkills and currentCatalogueMaxSkillBytes bound what a
	// turn's skill catalogue can load (ADR-0050 amendment 3, decision 2). The
	// skill items of one input hold at most 64 entries in all, so the
	// catalogue also yields to the turn's own skills (catalogueBudget).
	currentCatalogueMaxSkills = 64
	// currentCatalogueReadWindow is how many visible skills one turn reads to
	// fill the catalogue's 64.
	currentCatalogueReadWindow    = 4 * currentCatalogueMaxSkills
	currentCatalogueMaxSkillBytes = 512 * 1024
	// currentInstructionCatalogueBytes is the worker's bound on the text of
	// every frozen source of one turn (instruction_authority MAX_TOTAL_BYTES).
	currentInstructionCatalogueBytes = 1024 * 1024
)

// skillCatalogueSnapshotKey marks a snapshot that only the skill catalogue
// brought: the worker leaves it out of the instructions, lists it through
// list_skills, holds a load of it to the turn's five-skill and 64 KiB bounds,
// and records a load as "used by the model".
const skillCatalogueSnapshotKey = "catalogue"

// catalogueBudget is what the catalogue may still add to a turn whose own
// skills (the version's, the pins, the picks) are already frozen.
type catalogueBudget struct {
	skills int
	bytes  int
}

// newCatalogueBudget bounds the catalogue by its own limits and by what the
// turn's sources leave of the input's 64 skill items and of the worker's
// instruction bytes. held are the turn's skill snapshots, otherBytes the text
// of its other frozen sources (the Project Context).
func newCatalogueBudget(held []map[string]any, otherBytes int) catalogueBudget {
	used := otherBytes
	for _, skill := range held {
		text, _ := skill["instructions"].(string)
		used += len(text)
	}
	return catalogueBudget{
		skills: max(0, min(currentCatalogueMaxSkills, currentCatalogueMaxSkills-len(held))),
		bytes:  max(0, min(currentCatalogueMaxSkillBytes, currentInstructionCatalogueBytes-used)),
	}
}

// cataloguePerson is the person whose read access a turn's skill catalogue
// uses (ADR-0050 amendment 3, decision 4): the holder of the run's mandate on
// an unattended or heartbeat turn, else the caller. A mandate with no subject
// (an autonomous one) acts for nobody, so its run gets no catalogue. It is
// never the agent owner's access unless the owner is that person.
func cataloguePerson(ctx context.Context, actorUserID objectids.UserID) (objectids.UserID, bool) {
	if authority, mandated := securitycontext.RunAuthorityFrom(ctx); mandated {
		return authority.SubjectUserID, authority.SubjectUserID.Valid()
	}
	return actorUserID, actorUserID.Valid()
}

// resolveSkillCatalogue reads the skill catalogue of one turn (ADR-0050
// amendment 3): the project skills the person of decision 4 can read, minus
// every skill the turn already holds by id or by name (the version's own,
// the pins, the picks), within budget. Decision 5 is applied here, for every
// catalogue, the Orchestrator's included: a skill marked
// disable_model_invocation, one the person cannot read (the lister's folder
// predicate) and one the project has not trusted are never offered, and a
// Marketplace listing version never is (the catalogue reads project skills
// only; a pinned listing applies as a pin).
func (service *CurrentApplicationStartService) resolveSkillCatalogue(
	ctx context.Context,
	projectID objectids.ProjectID,
	actorUserID objectids.UserID,
	held []map[string]any,
	budget catalogueBudget,
) ([]map[string]any, error) {
	lister, ok := service.projectSkills.(CurrentVisibleProjectSkillLister)
	person, hasPerson := cataloguePerson(ctx, actorUserID)
	if !ok || !hasPerson || !projectID.Valid() || budget.skills <= 0 {
		return nil, nil
	}
	// A wider window than the catalogue holds: the skills left out below
	// (untrusted, held by the turn, a repeated name, too large) must not use
	// up its slots.
	visible, err := lister.ListActorVisibleProjectSkills(ctx, projectID, person, currentCatalogueReadWindow)
	if err != nil {
		return nil, err
	}
	seenIDs := make(map[string]struct{}, len(held))
	seenNames := make(map[string]struct{}, len(held))
	for _, s := range held {
		if id, _ := s["id"].(string); id != "" {
			seenIDs[id] = struct{}{}
		}
		if name, _ := s["name"].(string); name != "" {
			seenNames[strings.ToLower(strings.TrimSpace(name))] = struct{}{}
		}
	}
	scope := fmt.Sprintf("project:%s", projectID)
	out := make([]map[string]any, 0, min(len(visible), budget.skills))
	totalBytes := 0
	for _, skill := range visible {
		if len(out) >= budget.skills {
			break
		}
		if skill.DisableModelInvocation || skill.Untrusted {
			continue
		}
		snapshot, err := buildCurrentProjectSkillSnapshot(scope, person, skill)
		if err != nil {
			continue
		}
		id, _ := snapshot["id"].(string)
		lowerName := strings.ToLower(strings.TrimSpace(skill.Name))
		if _, dup := seenIDs[id]; dup {
			continue
		}
		if _, dup := seenNames[lowerName]; dup {
			continue
		}
		if totalBytes+len(skill.Instructions) > budget.bytes {
			// Too large for what is left; a smaller one after it may fit.
			continue
		}
		totalBytes += len(skill.Instructions)
		seenIDs[id] = struct{}{}
		seenNames[lowerName] = struct{}{}
		snapshot[skillCatalogueSnapshotKey] = true
		out = append(out, snapshot)
	}
	return out, nil
}

// addSkillCatalogue adds the turn's skill catalogue to an input whose own
// skills are frozen: the catalogue joins the disclosable set the model lists
// and loads from, and the turn's skills (the version's, the pins, the picks)
// stay as they are, ahead of it. The caller has applied the gates of
// decision 3.
func (service *CurrentApplicationStartService) addSkillCatalogue(
	ctx context.Context,
	projectID objectids.ProjectID,
	actorUserID objectids.UserID,
	input *runtimev1.AgentExecutionInputV1,
) error {
	attached, err := decodeSkillSnapshots(input.GetAttachedSkills())
	if err != nil {
		return err
	}
	invoked, err := decodeSkillSnapshots(input.GetInvokedSkills())
	if err != nil {
		return err
	}
	held := slices.Concat(attached, invoked)
	budget := newCatalogueBudget(held, len(input.GetProjectContext().GetContent()))
	budget.skills = min(budget.skills, currentCatalogueMaxSkills-len(input.GetSkillItems()))
	catalogue, err := service.resolveSkillCatalogue(ctx, projectID, actorUserID, held, budget)
	if err != nil {
		return fmt.Errorf("resolve the skill catalogue: %w", err)
	}
	if len(catalogue) == 0 {
		return nil
	}
	encoded, err := json.Marshal(append(attached, catalogue...))
	if err != nil {
		return UnsupportedStartRefused(RefusalSkillsInvalid)
	}
	input.AttachedSkills = encoded
	input.SkillItems = append(input.SkillItems, buildSkillExecutionItems(catalogue, nil, nil)...)
	return nil
}

// decodeSkillSnapshots reads an input's frozen skill snapshots: empty bytes
// are none, and numbers keep their digits (json.Number), so re-encoding the
// list with the catalogue appended changes no id.
func decodeSkillSnapshots(raw []byte) ([]map[string]any, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, nil
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var snapshots []map[string]any
	if err := decoder.Decode(&snapshots); err != nil {
		return nil, UnsupportedStartRefused(RefusalSkillsInvalid)
	}
	return snapshots, nil
}

// versionUsesProjectSkills reads the frozen agent version's "Use project
// skills" (ADR-0050 amendment 3, decision 3; domain/projectskills). Absent is
// off, which is every version saved before the amendment. A pipeline gets no
// catalogue: it has no disclosable skills.
func versionUsesProjectSkills(versionDetails json.RawMessage) bool {
	version, err := decodeCurrentApplicationVersion(versionDetails)
	if err != nil || version["agent_type"] == "pipeline" {
		return false
	}
	meta, _ := version["meta"].(map[string]any)
	return projectskills.Enabled(meta)
}

func buildCurrentProjectSkillSnapshot(
	scope string,
	actorUserID objectids.UserID,
	skill CurrentProjectSkill,
) (map[string]any, error) {
	if !skill.SkillID.Valid() || !skill.BaseVersionID.Valid() || strings.TrimSpace(skill.Name) == "" ||
		strings.TrimSpace(skill.Instructions) == "" {
		return nil, ErrProjectSkillUnknown
	}
	var iconMeta any
	if len(skill.IconMeta) != 0 && json.Valid(skill.IconMeta) {
		_ = json.Unmarshal(skill.IconMeta, &iconMeta)
	}
	snapshot := map[string]any{
		"skill_id":         skill.SkillID.String(),
		"skill_version_id": skill.BaseVersionID.String(),
		"name":             skill.Name,
		"version_name":     "base",
		"description":      skill.Description,
		"icon_meta":        iconMeta,
		"instructions":     skill.Instructions,
		"id":               fmt.Sprintf("skill:%s:version:%s", skill.SkillID, skill.BaseVersionID),
		"revision":         currentInstructionRevision(skill.Instructions),
		"scope":            scope,
	}
	if skill.Untrusted {
		// Absent when trusted, so a trusted skill's snapshot and digest
		// are the ones every earlier turn froze.
		snapshot["trust"] = "untrusted"
		// ADR-0058 E1.18a (#2566): the worker copies these into the
		// skill's envelope header. A skill the asker wrote in another
		// project is their own turn; one another person wrote is not.
		// Only on the untrusted snapshot, the only one enveloped.
		snapshot["record"] = skill.BaseVersionID.String()
		snapshot["author_is_actor"] = actorUserID.Valid() && skill.AuthorID == actorUserID
	}
	if skill.PublisherProjectID.Valid() {
		snapshot["publisher_project_id"] = skill.PublisherProjectID.String()
	}
	if skill.ManifestSHA256 != "" {
		snapshot["manifest_sha256"] = skill.ManifestSHA256
	}
	if skill.DisableModelInvocation {
		snapshot["disable_model_invocation"] = true
	}
	if skill.ArgumentHint != "" {
		snapshot["argument_hint"] = skill.ArgumentHint
	}
	if len(skill.FilesManifest) > 0 {
		snapshot["files_manifest"] = skill.FilesManifest
	}
	if len(skill.AllowedTools) > 0 {
		snapshot["allowed_tools"] = skill.AllowedTools
	}
	if skill.RunSettings != nil {
		snapshot["run_settings"] = skill.RunSettings
	}
	return snapshot, nil
}

func (service *CurrentApplicationStartService) resolveAttachedSkillPackages(
	ctx context.Context,
	projectID objectids.ProjectID,
	versionDetails json.RawMessage,
) (map[objectids.SkillVersionID]CurrentSkillPackageMetadata, error) {
	resolver, ok := service.projectSkills.(CurrentSkillPackageResolver)
	if !ok || !projectID.Valid() {
		return nil, nil
	}
	version, err := decodeCurrentApplicationVersion(versionDetails)
	if err != nil {
		return nil, nil
	}
	attached, ok := currentAttachedSkillObjects(version["skills"])
	if !ok || len(attached) == 0 {
		return nil, nil
	}
	seen := make(map[objectids.SkillVersionID]struct{}, len(attached))
	versionIDs := make([]objectids.SkillVersionID, 0, len(attached))
	for _, skill := range attached {
		vid, ok := jsonAnyID[objectids.SkillVersionID](skill["skill_version_id"])
		if !ok {
			continue
		}
		if _, dup := seen[vid]; dup {
			continue
		}
		seen[vid] = struct{}{}
		versionIDs = append(versionIDs, vid)
	}
	if len(versionIDs) == 0 {
		return nil, nil
	}
	return resolver.ResolveSkillPackageMetadata(ctx, projectID, versionIDs)
}

func buildSkillExecutionItems(
	attached []map[string]any,
	invoked []map[string]any,
	pkgMeta map[objectids.SkillVersionID]CurrentSkillPackageMetadata,
) []*runtimev1.SkillExecutionItemV1 {
	combined := slices.Concat(attached, invoked)
	if len(combined) == 0 {
		return nil
	}
	out := make([]*runtimev1.SkillExecutionItemV1, 0, len(combined))
	seen := make(map[string]struct{}, len(combined))
	for _, raw := range combined {
		name, _ := raw["name"].(string)
		instructions, _ := raw["instructions"].(string)
		if strings.TrimSpace(name) == "" || strings.TrimSpace(instructions) == "" {
			continue
		}
		skillID, _ := jsonAnyID[objectids.SkillID](raw["skill_id"])
		versionID, _ := jsonAnyID[objectids.SkillVersionID](raw["skill_version_id"])
		dedupKey := fmt.Sprintf("%s:%s:%s", skillID, versionID, strings.ToLower(strings.TrimSpace(name)))
		if _, exists := seen[dedupKey]; exists {
			continue
		}
		seen[dedupKey] = struct{}{}
		description, _ := raw["description"].(string)
		sourceScope, _ := raw["scope"].(string)
		trustState, _ := raw["trust"].(string)
		if trustState != "untrusted" {
			trustState = "trusted"
		}
		publisherProjectID, _ := jsonAnyID[objectids.ProjectID](raw["publisher_project_id"])
		manifestSHA256, _ := raw["manifest_sha256"].(string)
		disableModelInvocation, _ := raw["disable_model_invocation"].(bool)
		argumentHint, _ := raw["argument_hint"].(string)
		files := extractFilesManifestEntries(raw["files_manifest"])
		allowedTools := extractStringSlice(raw["allowed_tools"])
		runSettings := extractSkillRunSettings(raw["run_settings"])
		if versionID.Valid() && pkgMeta != nil {
			if meta, found := pkgMeta[versionID]; found {
				if meta.ManifestSHA256 != "" {
					manifestSHA256 = meta.ManifestSHA256
				}
				if meta.DisableModelInvocation {
					disableModelInvocation = true
				}
				if meta.ArgumentHint != "" {
					argumentHint = meta.ArgumentHint
				}
				if meta.Untrusted {
					trustState = "untrusted"
				}
				if meta.PublisherProjectID.Valid() {
					publisherProjectID = meta.PublisherProjectID
				}
				if len(meta.FilesManifest) > 0 {
					files = meta.FilesManifest
				}
				if len(meta.AllowedTools) > 0 && len(allowedTools) == 0 {
					allowedTools = meta.AllowedTools
				}
				if meta.RunSettings != nil && runSettings == nil {
					runSettings = meta.RunSettings
				}
			}
		}
		protoFiles := make([]*runtimev1.SkillFileManifestEntryV1, 0, len(files))
		for _, f := range files {
			protoFiles = append(protoFiles, &runtimev1.SkillFileManifestEntryV1{
				Path:      f.Path,
				SizeBytes: f.SizeBytes,
				IsText:    f.IsText,
				Sha256:    f.SHA256,
			})
		}
		out = append(out, &runtimev1.SkillExecutionItemV1{
			SkillId:                optionalIDText(skillID),
			SkillVersionId:         optionalIDText(versionID),
			PublisherProjectId:     optionalIDText(publisherProjectID),
			Name:                   name,
			Description:            description,
			Instructions:           instructions,
			SourceScope:            sourceScope,
			TrustState:             trustState,
			ManifestSha256:         manifestSHA256,
			DisableModelInvocation: disableModelInvocation,
			ArgumentHint:           argumentHint,
			FilesManifest:          protoFiles,
			AllowedTools:           allowedTools,
			RunSettings:            skillRunSettingsToProto(runSettings),
		})
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func enrichSkillItemsWithPackages(
	items []*runtimev1.SkillExecutionItemV1,
	pkgMeta map[objectids.SkillVersionID]CurrentSkillPackageMetadata,
) []*runtimev1.SkillExecutionItemV1 {
	if len(items) == 0 || len(pkgMeta) == 0 {
		return items
	}
	for _, item := range items {
		if item == nil {
			continue
		}
		itemVersion, ok := objectids.Param[objectids.SkillVersionID](item.GetSkillVersionId())
		if !ok {
			continue
		}
		meta, ok := pkgMeta[itemVersion]
		if !ok {
			continue
		}
		if meta.ManifestSHA256 != "" && item.GetManifestSha256() == "" {
			item.ManifestSha256 = meta.ManifestSHA256
		}
		if meta.DisableModelInvocation {
			item.DisableModelInvocation = true
		}
		if meta.ArgumentHint != "" && item.GetArgumentHint() == "" {
			item.ArgumentHint = meta.ArgumentHint
		}
		if meta.Untrusted {
			item.TrustState = "untrusted"
		} else if item.TrustState != "untrusted" {
			item.TrustState = "trusted"
		}
		if meta.PublisherProjectID.Valid() && item.GetPublisherProjectId() == "" {
			item.PublisherProjectId = meta.PublisherProjectID.String()
		}
		if len(item.GetFilesManifest()) == 0 && len(meta.FilesManifest) > 0 {
			protoFiles := make([]*runtimev1.SkillFileManifestEntryV1, 0, len(meta.FilesManifest))
			for _, f := range meta.FilesManifest {
				protoFiles = append(protoFiles, &runtimev1.SkillFileManifestEntryV1{
					Path:      f.Path,
					SizeBytes: f.SizeBytes,
					IsText:    f.IsText,
					Sha256:    f.SHA256,
				})
			}
			item.FilesManifest = protoFiles
		}
		if len(item.GetAllowedTools()) == 0 && len(meta.AllowedTools) > 0 {
			item.AllowedTools = append([]string(nil), meta.AllowedTools...)
		}
		if item.GetRunSettings() == nil && meta.RunSettings != nil {
			item.RunSettings = skillRunSettingsToProto(meta.RunSettings)
		}
	}
	return items
}

func extractStringSlice(raw any) []string {
	switch v := raw.(type) {
	case []string:
		if len(v) == 0 {
			return nil
		}
		return append([]string(nil), v...)
	case []any:
		out := make([]string, 0, len(v))
		for _, item := range v {
			if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
				out = append(out, strings.TrimSpace(s))
			}
		}
		if len(out) == 0 {
			return nil
		}
		return out
	default:
		return nil
	}
}

func extractSkillRunSettings(raw any) *CurrentSkillRunSettings {
	switch typed := raw.(type) {
	case *CurrentSkillRunSettings:
		return typed
	case map[string]any:
		out := &CurrentSkillRunSettings{}
		if v, ok := typed["ignore_project_context"].(bool); ok {
			out.IgnoreProjectContext = &v
		}
		llmMap := typed
		if nested, ok := typed["llm_settings"].(map[string]any); ok {
			llmMap = nested
		}
		if v, ok := llmMap["model_name"].(string); ok && strings.TrimSpace(v) != "" {
			s := strings.TrimSpace(v)
			out.ModelName = &s
		}
		switch t := llmMap["temperature"].(type) {
		case float64:
			out.Temperature = &t
		case int:
			f := float64(t)
			out.Temperature = &f
		}
		if v, ok := int64Value(llmMap["max_tokens"]); ok && v > 0 && v <= 1_000_000 {
			u := uint32(v)
			out.MaxTokens = &u
		}
		if v, ok := llmMap["reasoning_effort"].(string); ok && strings.TrimSpace(v) != "" {
			s := strings.TrimSpace(v)
			out.ReasoningEffort = &s
		}
		if out.ModelName == nil && out.Temperature == nil && out.MaxTokens == nil && out.ReasoningEffort == nil && out.IgnoreProjectContext == nil {
			return nil
		}
		return out
	default:
		return nil
	}
}

func skillRunSettingsToProto(rs *CurrentSkillRunSettings) *runtimev1.SkillRunSettingsV1 {
	if rs == nil {
		return nil
	}
	if rs.ModelName == nil && rs.Temperature == nil && rs.MaxTokens == nil && rs.ReasoningEffort == nil && rs.IgnoreProjectContext == nil {
		return nil
	}
	return &runtimev1.SkillRunSettingsV1{
		ModelName:            rs.ModelName,
		Temperature:          rs.Temperature,
		MaxTokens:            rs.MaxTokens,
		ReasoningEffort:      rs.ReasoningEffort,
		IgnoreProjectContext: rs.IgnoreProjectContext,
	}
}

func extractFilesManifestEntries(raw any) []CurrentSkillFileManifestEntry {
	switch typed := raw.(type) {
	case []CurrentSkillFileManifestEntry:
		return typed
	case []any:
		out := make([]CurrentSkillFileManifestEntry, 0, len(typed))
		for _, item := range typed {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			path, _ := m["path"].(string)
			sha, _ := m["sha256"].(string)
			isText, _ := m["is_text"].(bool)
			sizeVal, _ := int64Value(m["size_bytes"])
			if sizeVal < 0 {
				sizeVal = 0
			}
			out = append(out, CurrentSkillFileManifestEntry{
				Path:      path,
				SizeBytes: uint64(sizeVal),
				IsText:    isText,
				SHA256:    sha,
			})
		}
		return out
	default:
		return nil
	}
}

func int64Value(value any) (int64, bool) {
	switch typed := value.(type) {
	case int64:
		return typed, true
	case int32:
		return int64(typed), true
	case int:
		return int64(typed), true
	case float64:
		return int64(typed), true
	case json.Number:
		parsed, err := typed.Int64()
		return parsed, err == nil
	case interface{ Int64() int64 }:
		// A typed object id (objectids) that a caller put in the map.
		return typed.Int64(), true
	default:
		return 0, false
	}
}

// mergeProjectSkills adds the picked project skills to the candidates the
// `~name` pass matches against, and answers the picks that still have to be
// invoked whatever the text says (a pick is an explicit choice, not a
// mention). A pick the version already carries under the same id is that
// attached skill; one sharing only a name with a different skill is refused.
// A pin gives way to a pick of its name, because the runtime holds one skill
// per name and a pin never blocks a skill the person names (#4090).
func mergeProjectSkills(attached, picks []map[string]any) (candidates, forced []map[string]any, err error) {
	picks = withoutPinsNamedLikeAPick(picks)
	candidates = append(make([]map[string]any, 0, len(attached)), attached...)
	byName := make(map[string]map[string]any, len(attached))
	for _, skill := range attached {
		if name, ok := skill["name"].(string); ok {
			byName[strings.ToLower(name)] = skill
		}
	}
	seen := make(map[string]struct{}, len(picks))
	for _, pick := range picks {
		identity := currentSkillIdentity(pick["id"])
		if _, dup := seen[identity]; dup {
			continue
		}
		seen[identity] = struct{}{}
		name, _ := pick["name"].(string)
		if existing, ok := byName[strings.ToLower(name)]; ok {
			if currentSkillIdentity(existing["id"]) != identity {
				if isPinnedSkill(pick) {
					// A conversation pin never refuses a turn: the agent's own
					// skill (or an earlier pin) of that name stands.
					continue
				}
				return nil, nil, ErrProjectSkillNameConflict
			}
			if isPinnedSkill(pick) {
				// Still only a pin: it does not count as a named skill.
				existing = maps.Clone(existing)
				existing["pinned"] = true
			}
			forced = append(forced, existing)
			continue
		}
		byName[strings.ToLower(name)] = pick
		candidates = append(candidates, pick)
		forced = append(forced, pick)
	}
	return candidates, forced, nil
}

// isPinnedSkill reports a snapshot that only a conversation pin brought.
func isPinnedSkill(skill map[string]any) bool {
	pinned, _ := skill["pinned"].(bool)
	return pinned
}

// withoutPinsNamedLikeAPick leaves out each pin whose name a pick has too.
func withoutPinsNamedLikeAPick(skills []map[string]any) []map[string]any {
	picked := make(map[string]struct{}, len(skills))
	for _, skill := range skills {
		if name, _ := skill["name"].(string); !isPinnedSkill(skill) {
			picked[strings.ToLower(name)] = struct{}{}
		}
	}
	kept := make([]map[string]any, 0, len(skills))
	for _, skill := range skills {
		name, _ := skill["name"].(string)
		if _, taken := picked[strings.ToLower(name)]; taken && isPinnedSkill(skill) {
			continue
		}
		kept = append(kept, skill)
	}
	return kept
}

// withForcedSkills appends the forced skills the text did not already invoke,
// then holds the turn to its bounds.
//
// The count is of the skills the message NAMES: its `~name` mentions and its
// picks. More than currentMaxInvokedSkills is refused, with or without picks
// (#3711), as a SkillInvocationLimitError (an ErrProjectSkillsTooMany) before
// anything is dispatched. A skill that is only pinned to the conversation does
// not count (#4090); one that is pinned and named counts once, as named.
//
// The text bound is on every skill of the turn, pinned or named. It is only
// enforced when a project skill is in play, so a turn with `~name` skills
// alone keeps its existing behaviour.
func withForcedSkills(invoked, forced []map[string]any) ([]map[string]any, error) {
	named := len(invoked)
	have := make(map[string]struct{}, len(invoked))
	for _, skill := range invoked {
		have[currentSkillIdentity(skill["id"])] = struct{}{}
	}
	onlyPinned := make(map[string]struct{}, len(forced))
	for _, skill := range forced {
		identity := currentSkillIdentity(skill["id"])
		if _, ok := have[identity]; ok {
			continue
		}
		have[identity] = struct{}{}
		if isPinnedSkill(skill) {
			onlyPinned[identity] = struct{}{}
		} else {
			named++
		}
		invoked = append(invoked, currentInvokedSkillProjection(skill))
	}
	if named > currentMaxInvokedSkills {
		return nil, &SkillInvocationLimitError{Count: named}
	}
	if len(forced) == 0 {
		return invoked, nil
	}
	size := SkillTextLimitError{}
	for _, skill := range invoked {
		text, _ := skill["instructions"].(string)
		size.Bytes += len(text)
		if len(text) > size.LargestBytes {
			size.Largest, _ = skill["name"].(string)
			size.LargestBytes = len(text)
			_, size.LargestPinned = onlyPinned[currentSkillIdentity(skill["id"])]
		}
	}
	if size.Bytes > currentMaxProjectSkillBytes {
		return nil, &size
	}
	return invoked, nil
}

// validProjectSkillIDs admits only real GUIDs, none repeated, at most the picks one turn may carry. A request over
// the count is answered ErrProjectSkillsTooMany by resolveProjectSkills; this
// guards the shape, so a malformed id never reaches a query.
func validProjectSkillIDs(ids []objectids.SkillID) bool {
	seen := make(map[objectids.SkillID]struct{}, len(ids))
	for _, id := range ids {
		if !id.Valid() {
			return false
		}
		if _, dup := seen[id]; dup {
			return false
		}
		seen[id] = struct{}{}
	}
	return true
}
