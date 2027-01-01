package agentexecution

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/applicationcomposition"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/chatdiscovery"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/toolkitlaunch"
)

// Stage 1/2/3 progressive-disclosure and RootBudgetEnvelope bounds.
const (
	MaxCapabilityIndexItems       = 64
	MaxCapabilityIndexBytes       = 16 * 1024
	MaxSearchCapabilitiesLimit    = 15
	MaxDescribeCapabilityBytes    = 32 * 1024
	MaxCapabilitySummaryChars     = 160
	MaxCapabilityTags             = 5
	MaxCapabilityTagChars         = 32
	DefaultRootBudgetMaxTokens    = uint64(1_000_000)
	DefaultRootBudgetMaxCostMicro = uint64(50_000_000)
	DefaultRootBudgetMaxSpawns    = uint32(12)
	DefaultRootBudgetTTL          = 30 * time.Minute
)

// Refusal codes returned by AdmitDelegatedLaunch.
const (
	LaunchRefusalCompositionInvalid = applicationcomposition.Code
	LaunchRefusalDelegationMissing  = "DELEGATION_GRANT_MISSING"
	LaunchRefusalRetired            = "APPLICATION_RETIRED"
	LaunchRefusalBudgetExceeded     = "DELEGATION_BUDGET_EXCEEDED"
	// LaunchRefusalFloorUnsupported is the fault code of the same name.
	LaunchRefusalFloorUnsupported = string(faults.DiscoveryFloorUnsupported)
	// LaunchRefusalToolkitChanged: the settings of the toolkit are not those that
	// this call started it with.
	LaunchRefusalToolkitChanged = "TOOLKIT_SETTINGS_CHANGED"
	// LaunchRefusalToolkitNotReady: the installation still has numbers for ids.
	LaunchRefusalToolkitNotReady = "TOOLKIT_LAUNCH_NOT_AVAILABLE"
)

// ErrCapabilityNotFound is returned uniformly for missing, foreign, hidden,
// or unauthorized capabilities so no existence oracle is exposed.
var ErrCapabilityNotFound = errors.New("capability not found")

// CapabilityEntry is one actor-visible capability in Stage 1 / SearchCapabilities.
type CapabilityEntry struct {
	ID objectids.ObjectID `json:"id"`
	// VersionID is an agent version for an agent or a pipeline and a skill
	// version for a skill, so it is a GUID whose kind Kind tells.
	VersionID objectids.ObjectID `json:"version_id,omitzero"`
	Kind      string             `json:"kind"`
	Name      string             `json:"name"`
	Tags      []string           `json:"tags,omitempty"`
	Summary   string             `json:"summary,omitempty"`
	Trust     string             `json:"trust"`
	// Similar marks a row of a search by words that has only similar words.
	// The mark reaches the model in the summary (boundSearchRows).
	Similar bool `json:"-"`
}

// CapabilityIndex is the frozen Stage 1 index attached to OrchestratorConfigV1.
type CapabilityIndex struct {
	Entries          []CapabilityEntry
	JSONBytes        []byte
	SearchOnlyMode   bool
	TotalCount       uint32
	MaxDelegationMax uint32
}

// RootBudget is the monotonic budget envelope created once at root admission.
type RootBudget struct {
	RootExecutionID    string
	ProjectID          objectids.ProjectID
	MaxTokens          uint64
	MaxCostMicros      uint64
	MaxChildSpawns     uint32
	MaxDelegationDepth uint32
	HardDeadline       time.Time
}

// DefaultRootBudget creates the initial monotonic budget for a root turn.
func DefaultRootBudget(rootExecutionID string, projectID objectids.ProjectID, now time.Time) *RootBudget {
	depth := uint32(applicationcomposition.MaxAgentTiers)
	if depth == 0 {
		depth = 1
	}
	return &RootBudget{
		RootExecutionID:    rootExecutionID,
		ProjectID:          projectID,
		MaxTokens:          DefaultRootBudgetMaxTokens,
		MaxCostMicros:      DefaultRootBudgetMaxCostMicro,
		MaxChildSpawns:     DefaultRootBudgetMaxSpawns,
		MaxDelegationDepth: depth,
		HardDeadline:       now.UTC().Add(DefaultRootBudgetTTL),
	}
}

// Proto converts the budget into its signed WorkerCommandV1 proto representation.
func (b *RootBudget) Proto() *runtimev1.RootBudgetEnvelopeV1 {
	if b == nil {
		return nil
	}
	return &runtimev1.RootBudgetEnvelopeV1{
		RootExecutionId:    b.RootExecutionID,
		MaxTotalTokens:     b.MaxTokens,
		MaxTotalCostMicros: b.MaxCostMicros,
		HardDeadlineUnixMs: b.HardDeadline.UTC().UnixMilli(),
		MaxChildSpawns:     b.MaxChildSpawns,
		MaxDelegationDepth: b.MaxDelegationDepth,
	}
}

// Clone returns a shallow copy of RootBudget.
func (b *RootBudget) Clone() *RootBudget {
	if b == nil {
		return nil
	}
	clone := *b
	return &clone
}

// Stage1CapabilityReader resolves actor-visible capabilities for an Orchestrator turn.
type Stage1CapabilityReader interface {
	// ListActorVisibleCapabilities is the list of legacy.
	ListActorVisibleCapabilities(ctx context.Context, projectID objectids.ProjectID, actorUserID objectids.UserID) ([]CapabilityEntry, error)
	// ListFindableCapabilities is the list of the modes after legacy.
	ListFindableCapabilities(ctx context.Context, projectID objectids.ProjectID, actorUserID objectids.UserID, mode chatdiscovery.Mode) ([]CapabilityEntry, error)
}

// WithOrchestratorCapabilities configures Stage 1 capability resolution on the start service.
func (service *CurrentApplicationStartService) WithOrchestratorCapabilities(reader Stage1CapabilityReader) *CurrentApplicationStartService {
	if service != nil {
		service.orchestratorCaps = reader
	}
	return service
}

// BuildCapabilityIndex bounds and serializes actor-visible capabilities for Stage 1.
func BuildCapabilityIndex(raw []CapabilityEntry) (CapabilityIndex, error) {
	maxDepth := uint32(applicationcomposition.MaxAgentTiers)
	if maxDepth == 0 {
		maxDepth = 1
	}
	normalized := make([]CapabilityEntry, 0, len(raw))
	for _, entry := range raw {
		if !entry.ID.Valid() || entry.Name == "" || !validCapabilityKind(entry.Kind) {
			continue
		}
		normalized = append(normalized, normalizeCapabilityEntry(entry))
	}
	sort.Slice(normalized, func(i, j int) bool {
		if normalized[i].Kind != normalized[j].Kind {
			return normalized[i].Kind < normalized[j].Kind
		}
		if normalized[i].Name != normalized[j].Name {
			return normalized[i].Name < normalized[j].Name
		}
		return normalized[i].ID.Compare(normalized[j].ID) < 0
	})
	total := uint32(len(normalized))
	if len(normalized) > MaxCapabilityIndexItems {
		return CapabilityIndex{
			SearchOnlyMode:   true,
			TotalCount:       total,
			MaxDelegationMax: maxDepth,
		}, nil
	}
	encoded, err := json.Marshal(normalized)
	if err != nil {
		return CapabilityIndex{}, err
	}
	if len(encoded) > MaxCapabilityIndexBytes {
		return CapabilityIndex{
			SearchOnlyMode:   true,
			TotalCount:       total,
			MaxDelegationMax: maxDepth,
		}, nil
	}
	return CapabilityIndex{
		Entries:          normalized,
		JSONBytes:        encoded,
		SearchOnlyMode:   false,
		TotalCount:       total,
		MaxDelegationMax: maxDepth,
	}, nil
}

// catalogueAllowed is the conversation's "Let the model use project skills"
// (ADR-0050 amendment 3, decision 6): off, the index names no skill, so the
// Orchestrator gets pins and picks only. A skill the project has not trusted
// is never in the index (decision 5).
func (service *CurrentApplicationStartService) buildOrchestratorConfig(
	ctx context.Context,
	request CurrentAdhocStartRequest,
	catalogueAllowed bool,
) (*runtimev1.OrchestratorConfigV1, error) {
	maxDepth := uint32(applicationcomposition.MaxAgentTiers)
	if maxDepth == 0 {
		maxDepth = 1
	}
	if service.orchestratorCaps == nil {
		return &runtimev1.OrchestratorConfigV1{
			Enabled:             true,
			CapabilityIndexJson: []byte("[]"),
			SearchOnlyMode:      false,
			TotalCapabilities:   0,
			MaxDelegationDepth:  maxDepth,
		}, nil
	}
	mode := service.discoveryMode(ctx)
	list := func(person objectids.UserID) ([]CapabilityEntry, error) {
		if mode.Governed() {
			return service.orchestratorCaps.ListFindableCapabilities(ctx, request.ProjectID, person, mode)
		}
		return service.orchestratorCaps.ListActorVisibleCapabilities(ctx, request.ProjectID, person)
	}
	entries, err := list(request.ActorUserID)
	if err != nil {
		return nil, err
	}
	skillsAllowed := catalogueAllowed && orchestratorSkillsAllowed(ctx, request.ActorUserID)
	if person, _ := cataloguePerson(ctx, request.ActorUserID); skillsAllowed && person != request.ActorUserID {
		// A mandated run whose holder is someone else: the skills are the
		// ones the holder can read, as the catalogue of every other turn.
		// The agents, pipelines and toolkits stay the actor's.
		held, err := list(person)
		if err != nil {
			return nil, err
		}
		entries = withHolderSkills(entries, held)
	}
	entries = catalogueCapabilities(entries, skillsAllowed)
	if mode.Governed() {
		return governedOrchestratorConfig(entries, mode, service.discovery.DiscoveryLimits(ctx)), nil
	}
	index, err := BuildCapabilityIndex(entries)
	if err != nil {
		return nil, err
	}
	return &runtimev1.OrchestratorConfigV1{
		Enabled:             true,
		CapabilityIndexJson: index.JSONBytes,
		SearchOnlyMode:      index.SearchOnlyMode,
		TotalCapabilities:   index.TotalCount,
		MaxDelegationDepth:  index.MaxDelegationMax,
	}, nil
}

// withHolderSkills is the actor's entries with their skills replaced by the
// skills in holder's, the entries the mandate holder can read.
func withHolderSkills(actor, holder []CapabilityEntry) []CapabilityEntry {
	out := make([]CapabilityEntry, 0, len(actor))
	for _, entry := range actor {
		if entry.Kind != "skill" {
			out = append(out, entry)
		}
	}
	for _, entry := range holder {
		if entry.Kind == "skill" {
			out = append(out, entry)
		}
	}
	return out
}

// orchestratorSkillsAllowed decides, once for the index and for the turn's
// skill catalogue, whether an Orchestrator turn may offer project skills
// (ADR-0050 amendment 3, decision 4): when the turn has a person to read them
// as, the holder of the run's mandate or the caller. A mandate with no subject
// acts for nobody and gets no skill. The index reads the skills as that
// person (buildOrchestratorConfig), so the index and list_skills never
// disagree about whose skills a turn sees.
func orchestratorSkillsAllowed(ctx context.Context, actorUserID objectids.UserID) bool {
	_, ok := cataloguePerson(ctx, actorUserID)
	return ok
}

// catalogueCapabilities applies the skill catalogue's rules to the
// Orchestrator's capability index: no skill when the conversation turned the
// catalogue off, and never an untrusted one.
func catalogueCapabilities(entries []CapabilityEntry, catalogueAllowed bool) []CapabilityEntry {
	out := make([]CapabilityEntry, 0, len(entries))
	for _, entry := range entries {
		if entry.Kind == "skill" && (!catalogueAllowed || entry.Trust == "untrusted") {
			continue
		}
		out = append(out, entry)
	}
	return out
}

// SearchCapabilitiesRequest filters project capabilities for Stage 1 overflow.
type SearchCapabilitiesRequest struct {
	ProjectID   objectids.ProjectID
	ActorUserID objectids.UserID
	Query       string
	Kinds       []string
	Tags        []string
	Limit       int
	// Mode is the release guard of Auto-discovery (ADR-0080): the modes after
	// legacy search by words, over the findable items. The service sets it; a
	// caller's value is ignored.
	Mode chatdiscovery.Mode
}

// SearchCapabilitiesOutcome holds matched bounded capability entries.
type SearchCapabilitiesOutcome struct {
	Items         []CapabilityEntry
	TotalMatching uint32
	// ProjectItems and ProjectNames are what the project has, when a search by
	// words found nothing: the number of findable items and some of their
	// names. The service makes Note of them.
	ProjectItems int
	ProjectNames []string
	// Note is a sentence for the model beside the rows.
	Note string
}

// DescribeCapabilityRequest asks for Stage 2 invocation metadata of one capability.
type DescribeCapabilityRequest struct {
	ProjectID   objectids.ProjectID
	ActorUserID objectids.UserID
	Kind        string
	ID          objectids.ObjectID
	// VersionID is none for the version that the mode picks. In the modes
	// after legacy another value is only compared with that version.
	VersionID objectids.ObjectID
	// Mode: see SearchCapabilitiesRequest.Mode.
	Mode chatdiscovery.Mode
}

// DescribeCapabilityOutcome holds bounded Stage 2 metadata.
type DescribeCapabilityOutcome struct {
	ID objectids.ObjectID
	// VersionID follows the rule of CapabilityEntry.VersionID.
	VersionID objectids.ObjectID
	Kind      string
	Name      string
	Trust     string
	SpecJSON  []byte
	Truncated bool
}

// AdmitDelegatedLaunchRequest validates a Stage 3 capability launch.
type AdmitDelegatedLaunchRequest struct {
	ProjectID         objectids.ProjectID
	ActorUserID       objectids.UserID
	ParentExecutionID string
	ParentGeneration  uint64
	Kind              string
	ID                objectids.ObjectID
	// VersionID: see DescribeCapabilityRequest.VersionID.
	VersionID objectids.ObjectID
	// Mode: see SearchCapabilitiesRequest.Mode.
	Mode              chatdiscovery.Mode
	ActiveAncestorIDs []objectids.ApplicationID
	CurrentDepth      uint32
	ClaimID           string
	FenceToken        []byte
	PeerCertificate   *x509.Certificate
	ParentLaunchID    string
	CallID            string
	BatchEventID      string
	Ordinal           uint32
	ArgumentsSHA256   string
	// DiscoveryFloorSupported: the worker runs this launch under the
	// discovery floor.
	DiscoveryFloorSupported bool
	// MaxConversationLaunches is the most launches of the run's conversation;
	// 0 (legacy) counts none.
	MaxConversationLaunches int
}

// AdmitDelegatedLaunchOutcome describes whether the launch is admitted or refused.
type AdmitDelegatedLaunchOutcome struct {
	Admitted               bool
	RefusalCode            string
	RefusalMessage         string
	ApplicationID          objectids.ApplicationID
	VersionID              objectids.ApplicationVersionID
	Kind                   string
	Name                   string
	FrozenApplicationJSON  []byte
	GrantJSON              []byte
	RequiredToolkitTypes   []string
	RequiredDataClasses    []string
	LaunchID               string
	LaunchDigestSHA256     string
	DefinitionSHA256       string
	AdmittedDepth          uint32
	AllowedPurposes        []string
	DurableThreadSupported bool
}

// OrchestratorCapabilityBackend backs SearchCapabilities, DescribeCapability,
// and AdmitDelegatedLaunch in PostgreSQL under actor RBAC + folder visibility.
type OrchestratorCapabilityBackend interface {
	SearchCapabilities(ctx context.Context, req SearchCapabilitiesRequest) (SearchCapabilitiesOutcome, error)
	DescribeCapability(ctx context.Context, req DescribeCapabilityRequest) (DescribeCapabilityOutcome, error)
	AdmitDelegatedLaunch(ctx context.Context, req AdmitDelegatedLaunchRequest) (AdmitDelegatedLaunchOutcome, error)
}

// OrchestratorCapabilityService validates inputs and delegates to the backend.
type OrchestratorCapabilityService struct {
	backend OrchestratorCapabilityBackend
	// discovery is optional (WithDiscovery): a project that switched
	// Auto-discovery off, or an installation that forbids it, finds nothing and
	// starts nothing, whatever a running turn asks (ADR-0080).
	discovery DiscoveryGate
}

// WithDiscovery attaches the gate of Auto-discovery. Without it the service
// behaves as before the epic.
func (s *OrchestratorCapabilityService) WithDiscovery(gate DiscoveryGate) *OrchestratorCapabilityService {
	if s != nil {
		s.discovery = gate
	}
	return s
}

// discoveryOff is true for a project whose Auto-discovery is switched off.
func (s *OrchestratorCapabilityService) discoveryOff(ctx context.Context, projectID objectids.ProjectID) bool {
	return s.discovery != nil && s.discovery.Off(ctx, projectID)
}

// mode is the release guard; legacy without a gate.
func (s *OrchestratorCapabilityService) mode(ctx context.Context) chatdiscovery.Mode {
	if s.discovery == nil {
		return chatdiscovery.ModeLegacy
	}
	return s.discovery.DiscoveryMode(ctx)
}

// NewOrchestratorCapabilityService creates a capability discovery/launch service.
func NewOrchestratorCapabilityService(backend OrchestratorCapabilityBackend) (*OrchestratorCapabilityService, error) {
	if backend == nil {
		return nil, errors.New("orchestrator capability backend is required")
	}
	return &OrchestratorCapabilityService{backend: backend}, nil
}

// SearchCapabilities searches actor-visible capabilities bounded to MaxSearchCapabilitiesLimit.
func (s *OrchestratorCapabilityService) SearchCapabilities(
	ctx context.Context,
	req SearchCapabilitiesRequest,
) (SearchCapabilitiesOutcome, error) {
	if s == nil || s.backend == nil {
		return SearchCapabilitiesOutcome{}, ErrCapabilityNotFound
	}
	if !req.ProjectID.Valid() || !req.ActorUserID.Valid() {
		return SearchCapabilitiesOutcome{}, ErrCapabilityNotFound
	}
	if s.discoveryOff(ctx, req.ProjectID) {
		return SearchCapabilitiesOutcome{}, nil
	}
	req.Mode = s.mode(ctx)
	governed := req.Mode.Governed()
	maxRows := MaxSearchCapabilitiesLimit
	if governed {
		maxRows = GovernedSearchRows
	}
	limit := req.Limit
	if limit <= 0 || limit > maxRows {
		limit = maxRows
	}
	req.Limit = limit
	req.Query = strings.TrimSpace(req.Query)
	// A project skill reaches the Orchestrator through its skill catalogue
	// only (list_skills, load_skill), where the conversation's setting and the
	// trust rule apply (ADR-0050 amendment 3, decisions 5 and 6). The search
	// cannot read the conversation, so it ranks no skill: a request for skills
	// alone answers nothing, and the others rank without them, so the limit
	// and the total count only what is returned.
	req.Kinds = searchableCapabilityKinds(req.Kinds)
	if governed && !req.Mode.Toolkits() {
		req.Kinds = slices.DeleteFunc(req.Kinds, func(kind string) bool { return kind == "toolkit" })
	}
	if len(req.Kinds) == 0 {
		return SearchCapabilitiesOutcome{}, nil
	}
	out, err := s.backend.SearchCapabilities(ctx, req)
	if err != nil {
		return SearchCapabilitiesOutcome{}, err
	}
	items := out.Items[:0]
	for _, item := range out.Items {
		if item.Kind == "skill" { // a backend that ignored Kinds
			continue
		}
		items = append(items, normalizeCapabilityEntry(item))
	}
	out.Items = items
	if len(out.Items) > limit {
		out.Items = out.Items[:limit]
	}
	if governed {
		out.Items = boundSearchRows(out.Items)
		kinds := "agents and pipelines"
		if req.Mode.Toolkits() {
			kinds = "agents, pipelines and toolkits"
		}
		out.Note = nothingFoundNote(out.ProjectItems, out.ProjectNames, kinds)
	}
	return out, nil
}

// DescribeCapability returns bounded Stage 2 metadata or uniform ErrCapabilityNotFound.
func (s *OrchestratorCapabilityService) DescribeCapability(
	ctx context.Context,
	req DescribeCapabilityRequest,
) (DescribeCapabilityOutcome, error) {
	// A skill is described by list_skills, under the catalogue's rules (see
	// SearchCapabilities).
	if s == nil || s.backend == nil || !req.ProjectID.Valid() || !req.ActorUserID.Valid() || !req.ID.Valid() ||
		!validCapabilityKind(req.Kind) || req.Kind == "skill" {
		return DescribeCapabilityOutcome{}, ErrCapabilityNotFound
	}
	if s.discoveryOff(ctx, req.ProjectID) {
		return DescribeCapabilityOutcome{}, ErrCapabilityNotFound
	}
	req.Mode = s.mode(ctx)
	out, err := s.backend.DescribeCapability(ctx, req)
	if err != nil {
		return DescribeCapabilityOutcome{}, err
	}
	out.Trust = normalizeTrustState(out.Trust)
	if req.Mode.Governed() {
		if req.Kind != "toolkit" { // the description of a toolkit is made for these modes
			out.SpecJSON, out.Truncated = governedCapabilitySpec(out.SpecJSON)
		}
		return out, nil
	}
	if len(out.SpecJSON) > MaxDescribeCapabilityBytes {
		wrapped, _ := json.Marshal(map[string]any{
			"truncated":   true,
			"preview":     truncateUTF8Runes(string(out.SpecJSON), MaxDescribeCapabilityBytes/2),
			"description": "Capability metadata exceeded 32 KiB limit and was truncated.",
		})
		out.SpecJSON = wrapped
		out.Truncated = true
	}
	return out, nil
}

// AdmitDelegatedLaunch enforces depth/cycle/RBAC/visibility/delegation bounds.
func (s *OrchestratorCapabilityService) AdmitDelegatedLaunch(
	ctx context.Context,
	req AdmitDelegatedLaunchRequest,
) (AdmitDelegatedLaunchOutcome, error) {
	if s == nil || s.backend == nil || !req.ProjectID.Valid() || !req.ActorUserID.Valid() || !req.ID.Valid() {
		return AdmitDelegatedLaunchOutcome{}, ErrCapabilityNotFound
	}
	req.Mode = s.mode(ctx)
	if req.Kind != "agent" && req.Kind != "pipeline" && (req.Kind != toolkitlaunch.Kind || !req.Mode.Toolkits()) {
		return AdmitDelegatedLaunchOutcome{}, ErrCapabilityNotFound
	}
	if s.discoveryOff(ctx, req.ProjectID) {
		return AdmitDelegatedLaunchOutcome{}, ErrCapabilityNotFound
	}
	if !req.DiscoveryFloorSupported && s.discovery != nil && s.discovery.FloorRequired(ctx) {
		return AdmitDelegatedLaunchOutcome{
			Admitted:       false,
			RefusalCode:    LaunchRefusalFloorUnsupported,
			RefusalMessage: "This run cannot ask before the calls of what it starts, so nothing was started. Send the message again.",
		}, nil
	}
	if strings.TrimSpace(req.ParentExecutionID) == "" {
		return AdmitDelegatedLaunchOutcome{
			Admitted:       false,
			RefusalCode:    LaunchRefusalDelegationMissing,
			RefusalMessage: "Parent execution identity is required for delegated launch.",
		}, nil
	}
	maxDepth := uint32(applicationcomposition.MaxAgentTiers)
	if maxDepth == 0 {
		maxDepth = 1
	}
	if req.CurrentDepth >= maxDepth {
		return AdmitDelegatedLaunchOutcome{
			Admitted:       false,
			RefusalCode:    LaunchRefusalCompositionInvalid,
			RefusalMessage: applicationcomposition.RuntimeMessage,
		}, nil
	}
	if slices.Contains(req.ActiveAncestorIDs, objectids.ApplicationID(req.ID)) {
		return AdmitDelegatedLaunchOutcome{
			Admitted:       false,
			RefusalCode:    LaunchRefusalCompositionInvalid,
			RefusalMessage: applicationcomposition.RuntimeMessage,
		}, nil
	}
	if !req.Mode.Governed() {
		return s.backend.AdmitDelegatedLaunch(ctx, req)
	}
	req.MaxConversationLaunches = s.discovery.DiscoveryLimits(ctx).LaunchesPerConversation
	out, err := s.backend.AdmitDelegatedLaunch(ctx, req)
	if err == nil && out.RefusalCode == LaunchRefusalBudgetExceeded && !strings.HasPrefix(out.RefusalMessage, LimitReached) {
		out.RefusalMessage = LimitReached + "this turn can start no more " + LaunchNoun(req.Mode) + ". Answer with what you have."
	}
	return out, err
}

// LaunchNoun names what a chat can start, for the texts of the limits.
func LaunchNoun(mode chatdiscovery.Mode) string {
	if mode.Toolkits() {
		return "agents, pipelines or toolkits"
	}
	return "agents or pipelines"
}

// FilterAndRankCapabilities applies query/kind/tag filters and relevance sorting.
func FilterAndRankCapabilities(entries []CapabilityEntry, req SearchCapabilitiesRequest) ([]CapabilityEntry, uint32) {
	kindFilter := make(map[string]struct{}, len(req.Kinds))
	for _, k := range req.Kinds {
		if validCapabilityKind(k) {
			kindFilter[k] = struct{}{}
		}
	}
	tagFilter := make(map[string]struct{}, len(req.Tags))
	for _, tag := range req.Tags {
		trimmed := strings.ToLower(strings.TrimSpace(tag))
		if trimmed != "" {
			tagFilter[trimmed] = struct{}{}
		}
	}
	q := strings.ToLower(strings.TrimSpace(req.Query))
	type scored struct {
		entry CapabilityEntry
		score int
	}
	var matches []scored
	for _, entry := range entries {
		if !validCapabilityKind(entry.Kind) || !entry.ID.Valid() || entry.Name == "" {
			continue
		}
		if len(kindFilter) > 0 {
			if _, ok := kindFilter[entry.Kind]; !ok {
				continue
			}
		}
		if len(tagFilter) > 0 && !entryHasAllTags(entry.Tags, tagFilter) {
			continue
		}
		score := 1
		if q != "" {
			score = capabilityMatchScore(entry, q)
			if score == 0 {
				continue
			}
		}
		matches = append(matches, scored{entry: normalizeCapabilityEntry(entry), score: score})
	}
	sort.Slice(matches, func(i, j int) bool {
		if matches[i].score != matches[j].score {
			return matches[i].score > matches[j].score
		}
		if matches[i].entry.Kind != matches[j].entry.Kind {
			return matches[i].entry.Kind < matches[j].entry.Kind
		}
		if matches[i].entry.Name != matches[j].entry.Name {
			return matches[i].entry.Name < matches[j].entry.Name
		}
		return matches[i].entry.ID.Compare(matches[j].entry.ID) < 0
	})
	total := uint32(len(matches))
	limit := req.Limit
	if limit <= 0 || limit > MaxSearchCapabilitiesLimit {
		limit = MaxSearchCapabilitiesLimit
	}
	out := []CapabilityEntry{}
	for i := 0; i < len(matches) && i < limit; i++ {
		out = append(out, matches[i].entry)
	}
	return out, total
}

func entryHasAllTags(tags []string, required map[string]struct{}) bool {
	present := make(map[string]struct{}, len(tags))
	for _, tag := range tags {
		present[strings.ToLower(strings.TrimSpace(tag))] = struct{}{}
	}
	for req := range required {
		if _, ok := present[req]; !ok {
			return false
		}
	}
	return true
}

func capabilityMatchScore(entry CapabilityEntry, q string) int {
	nameLower := strings.ToLower(entry.Name)
	summaryLower := strings.ToLower(entry.Summary)
	switch {
	case nameLower == q:
		return 100
	case strings.HasPrefix(nameLower, q):
		return 75
	case strings.Contains(nameLower, q):
		return 50
	}
	for _, tag := range entry.Tags {
		if strings.Contains(strings.ToLower(tag), q) {
			return 35
		}
	}
	if strings.Contains(summaryLower, q) {
		return 20
	}
	return 0
}

// searchableCapabilityKinds is the search's kind filter without skills: the
// valid kinds asked for, skill left out; every kind but skill when no valid
// kind is asked (the ranking's own reading of such a filter); none when only
// skills are asked.
func searchableCapabilityKinds(asked []string) []string {
	kinds := make([]string, 0, len(asked))
	askedSkill := false
	for _, kind := range asked {
		switch {
		case kind == "skill":
			askedSkill = true
		case validCapabilityKind(kind):
			kinds = append(kinds, kind)
		}
	}
	if len(kinds) == 0 && !askedSkill {
		return []string{"agent", "pipeline", "toolkit"}
	}
	return kinds
}

func validCapabilityKind(kind string) bool {
	switch kind {
	case "agent", "pipeline", "skill", "toolkit":
		return true
	default:
		return false
	}
}

func normalizeTrustState(trust string) string {
	switch trust {
	case "trusted", "untrusted", "not_required":
		return trust
	default:
		return "not_required"
	}
}

func normalizeCapabilityEntry(entry CapabilityEntry) CapabilityEntry {
	tags := make([]string, 0, min(len(entry.Tags), MaxCapabilityTags))
	for _, tag := range entry.Tags {
		trimmed := strings.TrimSpace(tag)
		if trimmed == "" {
			continue
		}
		tags = append(tags, truncateUTF8Runes(trimmed, MaxCapabilityTagChars))
		if len(tags) == MaxCapabilityTags {
			break
		}
	}
	return CapabilityEntry{
		ID:        entry.ID,
		VersionID: entry.VersionID,
		Kind:      entry.Kind,
		Name:      strings.TrimSpace(entry.Name),
		Tags:      tags,
		Summary:   truncateUTF8Runes(strings.TrimSpace(entry.Summary), MaxCapabilitySummaryChars),
		Trust:     normalizeTrustState(entry.Trust),
		Similar:   entry.Similar,
	}
}

func truncateUTF8Runes(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	if utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	var out strings.Builder
	count := 0
	for _, r := range s {
		if count >= maxRunes {
			break
		}
		out.WriteRune(r)
		count++
	}
	return out.String()
}
