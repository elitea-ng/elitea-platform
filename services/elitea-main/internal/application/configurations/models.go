package configurations

import (
	"encoding/json"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/keepready"
	"sort"
	"strings"
)

type CurrentModelSection string

const (
	CurrentModelSectionLLM             CurrentModelSection = "llm"
	CurrentModelSectionEmbedding       CurrentModelSection = "embedding"
	CurrentModelSectionVectorStorage   CurrentModelSection = "vectorstorage"
	CurrentModelSectionImageGeneration CurrentModelSection = "image_generation"
	CurrentModelSectionASR             CurrentModelSection = "asr"
	CurrentModelSectionTTS             CurrentModelSection = "tts"
)

const (
	DefaultLLMContextWindow   = 128000
	DefaultLLMMaxOutputTokens = 16000
)

// CurrentModelCatalogItem is the union of the current model-list response
// shapes. Pointer fields distinguish a present false/zero value from a field
// that is absent for another section.
type CurrentModelCatalogItem struct {
	Name string `json:"name"`
	// GatewayModelID is the id GET /llm/v1/models lists for this model
	// (gateway_model_id.go, issue 4291). Set on section=llm items only, and
	// absent when the gateway serves another model, or none, for that id.
	GatewayModelID *string `json:"gateway_model_id,omitempty"`
	// RowID is the configuration row the item was read from. It never
	// reaches the wire; with ProjectID it decides GatewayModelID.
	RowID       objectids.ConfigurationID `json:"-"`
	DisplayName *string                   `json:"display_name,omitempty"`
	// Description is the llm_model's optional one-line description
	// (model_description.go). It is display text for the pickers only.
	Description     *string             `json:"description,omitempty"`
	ProjectID       objectids.ProjectID `json:"project_id"`
	Shared          bool                `json:"shared"`
	ContextWindow   *int                `json:"context_window,omitempty"`
	MaxOutputTokens *int                `json:"max_output_tokens,omitempty"`
	MaxInputTokens  *int                `json:"max_input_tokens,omitempty"`
	// InputLimitTokens is the input the model can read under the default
	// budget of an agent, resolved as the worker resolves it from the three
	// numbers above, the catalogue's defaults included (ADR-0073). The agent
	// page measures what is kept ready against it. Absent when the model
	// leaves no room for input.
	InputLimitTokens *int `json:"input_limit_tokens,omitempty"`
	// These flags retain the provenance of catalogue read-time defaults.
	ContextWindowFallback bool  `json:"-"`
	MaxOutputFallback     bool  `json:"-"`
	SupportsReasoning     *bool `json:"supports_reasoning,omitempty"`
	// ReasoningControl is how the model's thinking is controlled, and
	// ReasoningToolSteps whether reasoning_effort auto keeps thinking on
	// routine tool steps (ADR-0038 decision 3, reasoning_control.go). The
	// row's own keys win; otherwise a family default of shared migration 0225
	// fills them for a reasoning model. Both are absent when neither applies,
	// and the caller then keeps its previous form. ReasoningOffWithTools
	// says auto sends thinking off on every step of a request that carries
	// tools (the gpt-5.6 family); it is filled the same way.
	ReasoningControl      *string `json:"reasoning_control,omitempty"`
	ReasoningToolSteps    *bool   `json:"reasoning_tool_steps,omitempty"`
	ReasoningOffWithTools *bool   `json:"reasoning_off_with_tools,omitempty"`
	SupportsVision        *bool   `json:"supports_vision,omitempty"`
	// ToolsInRequests is "Tools in requests" of the model (ADR-0073):
	// automatic or send_all. Absent reads as automatic.
	ToolsInRequests *string `json:"tools_in_requests,omitempty"`
	LowTier         *bool   `json:"low_tier,omitempty"`
	HighTier        *bool   `json:"high_tier,omitempty"`
	// OpenAICompatible says the model is called over the OpenAI dialect. It
	// is the row's own flag, or true when the provider the row links speaks
	// only that dialect (model_protocol.go, issue #4114).
	OpenAICompatible *bool `json:"openai_compatible,omitempty"`
	Default          bool  `json:"default"`

	// The price fields are the gateway's own catalogue price for this model
	// (model_prices.go), served on section=llm items only and only to a caller
	// who may see amounts. Every one is absent when the price is unknown, so
	// an unpriced item keeps the shape it had before they existed.
	InputCostPer1MTokens       *json.Number `json:"input_cost_per_1m_tokens,omitempty"`
	OutputCostPer1MTokens      *json.Number `json:"output_cost_per_1m_tokens,omitempty"`
	CachedInputCostPer1MTokens *json.Number `json:"cached_input_cost_per_1m_tokens,omitempty"`
	Currency                   *string      `json:"currency,omitempty"`

	// Grant is the row's platform GRANT SCOPE, read off its `data` object by
	// the adapter (model_grant.go). It never reaches the wire: it is the rule
	// that decides whether a catalogue row is offered to the caller at all,
	// and a client that could read it would learn which other projects hold a
	// grant it does not.
	//
	// It is meaningful on a PUBLIC-scope candidate only. A project's own row is
	// its own and is offered to it whatever the field says.
	Grant ModelGrant `json:"-"`

	// Credential is the provider credential the row links (model_protocol.go).
	// It never reaches the wire; it decides OpenAICompatible.
	Credential ModelCredentialLink `json:"-"`
}

// CurrentModelDefault identifies one configured model. ProjectID is canonical
// decimal text because the current secrets may contain either a JSON number or
// string and compare both through their string representation.
type CurrentModelDefault struct {
	Name      string
	ProjectID string
}

// CurrentModelDefaultSources carries already-read project and public values.
// The application seam performs the current per-field project-then-public
// fallback without knowing whether the adapter reads Vault or another store.
type CurrentModelDefaultSources struct {
	Project CurrentModelDefault
	Public  CurrentModelDefault
}

type CurrentModelCatalogDefaults struct {
	Model    CurrentModelDefaultSources
	LowTier  CurrentModelDefaultSources
	HighTier CurrentModelDefaultSources
	// Platform is the platform default model (#6826). It is the second step
	// of the precedence in platform_default_model.go: it applies when the
	// project's own stored default does not resolve in the caller's
	// catalogue. Model.Public already carries the same value for a project
	// that stored no default of its own; this field covers a project whose
	// own default names a model that was deleted, disabled or withdrawn.
	Platform CurrentModelDefault
}

type CurrentModelCatalogRequest struct {
	Section           CurrentModelSection
	ProjectID         objectids.ProjectID
	PublicProjectID   objectids.ProjectID
	IncludeShared     bool
	ProjectItems      []CurrentModelCatalogItem
	PublicSharedItems []CurrentModelCatalogItem
	Defaults          CurrentModelCatalogDefaults
}

type CurrentModelCatalogResponse struct {
	Total                 int                       `json:"total"`
	Items                 []CurrentModelCatalogItem `json:"items"`
	DefaultModelName      *string                   `json:"default_model_name"`
	DefaultModelProjectID *objectids.ProjectID      `json:"default_model_project_id"`
	// DefaultModelConfigured is true when DefaultModelName is the default an
	// admin configured (for the project, or for the platform). It is false
	// when no configured default is in the catalogue and DefaultModelName is
	// only the first item. A caller that has a better fallback than "the
	// first model" (Edit with AI has the agent's own model) reads it. It is
	// omitted when false, so the legacy response shape stays byte-identical
	// for a project with no configured default.
	DefaultModelConfigured bool `json:"default_model_configured,omitempty"`

	LowTierDefaultModelName      *string              `json:"low_tier_default_model_name,omitempty"`
	LowTierDefaultModelProjectID *objectids.ProjectID `json:"low_tier_default_model_project_id,omitempty"`
	HighTierDefaultModelName     *string              `json:"high_tier_default_model_name,omitempty"`
	// The tier project-ID fields are the project GUID of an explicit match and
	// are omitted when no match exists (the contract: uuid, omitted when unset).
	HighTierDefaultModelProjectID *objectids.ProjectID `json:"high_tier_default_model_project_id,omitempty"`
}

func IsSupportedCurrentModelSection(section CurrentModelSection) bool {
	switch section {
	case CurrentModelSectionLLM,
		CurrentModelSectionEmbedding,
		CurrentModelSectionVectorStorage,
		CurrentModelSectionImageGeneration,
		CurrentModelSectionASR,
		CurrentModelSectionTTS:
		return true
	default:
		return false
	}
}

// BuildCurrentModelCatalog reproduces the pure selection and response-shaping
// behavior of the current ModelConfigurationService. Fetching configurations
// and defaults remains the responsibility of adapters outside this seam.
func BuildCurrentModelCatalog(request CurrentModelCatalogRequest) CurrentModelCatalogResponse {
	response := CurrentModelCatalogResponse{Items: []CurrentModelCatalogItem{}}
	if !IsSupportedCurrentModelSection(request.Section) {
		return response
	}

	items := deduplicateCurrentModelItems(request.Section, request.ProjectItems, nil, false)
	if request.IncludeShared && request.ProjectID != request.PublicProjectID {
		// THE GRANT IS APPLIED HERE, on the public candidates alone.
		//
		// `shared = true` says a row is a platform row; the grant says which
		// projects it is offered to. A row this project does not hold a grant
		// for must not reach the picker at all — an entry a caller can see and
		// cannot dispatch is worse than an absent one, because the refusal
		// arrives at the first message rather than at the choice.
		//
		// The caller's OWN rows are never filtered: the catalogue project reads
		// its own catalogue through ProjectItems, so a `none` row stays visible
		// to the operator who has to be able to re-grant it.
		granted := grantedCurrentModelItems(request.PublicSharedItems, request.ProjectID)
		items = deduplicateCurrentModelItems(request.Section, granted, items, true)
	}

	defaultName, defaultProjectID := selectCurrentModelCatalogDefault(items, request.Defaults)
	for index := range items {
		items[index].Default = defaultName != nil && defaultProjectID != nil &&
			items[index].Name == *defaultName && items[index].ProjectID == *defaultProjectID
	}
	sortCurrentModelItems(items)

	response.Total = len(items)
	response.Items = items
	response.DefaultModelName = defaultName
	response.DefaultModelProjectID = defaultProjectID
	response.DefaultModelConfigured = currentModelDefaultMatches(defaultName, defaultProjectID, resolveCurrentModelDefault(request.Defaults.Model)) ||
		currentModelDefaultMatches(defaultName, defaultProjectID, request.Defaults.Platform)
	if request.Section == CurrentModelSectionLLM {
		populateCurrentLLMTierDefaults(&response, items, request.Defaults)
	}
	return response
}

// grantedCurrentModelItems keeps the catalogue candidates projectID holds a
// grant for. See model_grant.go for what an absent grant means.
func grantedCurrentModelItems(
	candidates []CurrentModelCatalogItem, projectID objectids.ProjectID,
) []CurrentModelCatalogItem {
	granted := make([]CurrentModelCatalogItem, 0, len(candidates))
	for _, candidate := range candidates {
		if candidate.Grant.Allows(projectID) {
			granted = append(granted, candidate)
		}
	}
	return granted
}

func deduplicateCurrentModelItems(
	section CurrentModelSection,
	candidates, existing []CurrentModelCatalogItem,
	sharedOnly bool,
) []CurrentModelCatalogItem {
	type modelKey struct {
		projectID objectids.ProjectID
		name      string
	}

	items := make([]CurrentModelCatalogItem, len(existing))
	copy(items, existing)
	indexes := make(map[modelKey]int, len(items)+len(candidates))
	for index, item := range items {
		indexes[modelKey{projectID: item.ProjectID, name: item.Name}] = index
	}
	for _, candidate := range candidates {
		if sharedOnly && !candidate.Shared {
			continue
		}
		candidate = normalizeCurrentModelItem(section, candidate)
		key := modelKey{projectID: candidate.ProjectID, name: candidate.Name}
		if index, ok := indexes[key]; ok {
			items[index] = candidate
			continue
		}
		indexes[key] = len(items)
		items = append(items, candidate)
	}
	return items
}

func normalizeCurrentModelItem(section CurrentModelSection, item CurrentModelCatalogItem) CurrentModelCatalogItem {
	item.Default = false
	if section == CurrentModelSectionLLM {
		item.ContextWindowFallback = item.ContextWindowFallback || item.ContextWindow == nil
		item.MaxOutputFallback = item.MaxOutputFallback || item.MaxOutputTokens == nil
		item.ContextWindow = currentModelIntDefault(item.ContextWindow, DefaultLLMContextWindow)
		item.MaxOutputTokens = currentModelIntDefault(item.MaxOutputTokens, DefaultLLMMaxOutputTokens)
		item.InputLimitTokens = nil
		if limit, ok := keepready.InputLimit(*item.ContextWindow, *item.MaxOutputTokens, item.MaxInputTokens); ok {
			item.InputLimitTokens = &limit
		}
		item.SupportsReasoning = currentModelBoolDefault(item.SupportsReasoning, false)
		item.SupportsVision = currentModelBoolDefault(item.SupportsVision, true)
		item.LowTier = currentModelBoolDefault(item.LowTier, false)
		item.HighTier = currentModelBoolDefault(item.HighTier, false)
		item.OpenAICompatible = currentModelBoolDefault(item.OpenAICompatible, false)
		if OpenAIProtocolCredentialType(item.Credential.Type) {
			// The provider decides, not the name and not a stale row flag.
			*item.OpenAICompatible = true
		}
		return item
	}

	item.Description = nil
	item.GatewayModelID = nil
	item.ContextWindow = nil
	item.MaxOutputTokens = nil
	item.MaxInputTokens = nil
	item.InputLimitTokens = nil
	item.SupportsReasoning = nil
	item.ReasoningControl = nil
	item.ReasoningToolSteps = nil
	item.ReasoningOffWithTools = nil
	item.SupportsVision = nil
	item.ToolsInRequests = nil
	item.LowTier = nil
	item.HighTier = nil
	item.OpenAICompatible = nil
	if section == CurrentModelSectionVectorStorage {
		item.DisplayName = nil
	}
	return item
}

func currentModelIntDefault(value *int, fallback int) *int {
	if value != nil {
		copied := *value
		return &copied
	}
	return &fallback
}

func currentModelBoolDefault(value *bool, fallback bool) *bool {
	if value != nil {
		copied := *value
		return &copied
	}
	return &fallback
}

// selectCurrentModelCatalogDefault applies the default-model precedence that
// platform_default_model.go documents: the project's stored default, then the
// platform default, then the first catalogue model. Each step must name a
// model in THIS catalogue, so a dangling id is never returned.
func selectCurrentModelCatalogDefault(
	items []CurrentModelCatalogItem,
	defaults CurrentModelCatalogDefaults,
) (*string, *objectids.ProjectID) {
	name, projectID := selectCurrentModelDefault(items, resolveCurrentModelDefault(defaults.Model), false, nil)
	if name != nil {
		return name, projectID
	}
	return selectCurrentModelDefault(items, defaults.Platform, true, nil)
}

// currentModelDefaultMatches reports whether the selected default is the
// configured default named by want. An empty want never matches, so the
// first-item fallback is never reported as configured.
func currentModelDefaultMatches(name *string, projectID *objectids.ProjectID, want CurrentModelDefault) bool {
	return name != nil && projectID != nil && want.Name != "" &&
		*name == want.Name && projectID.String() == want.ProjectID
}

// currentProjectModelDefaultUnresolved reports a project whose OWN stored
// default names a model the response did not select. Only that case needs the
// platform default: a project with no stored default already fell back to it
// through Model.Public.
func currentProjectModelDefaultUnresolved(
	defaults CurrentModelCatalogDefaults,
	response CurrentModelCatalogResponse,
) bool {
	own := defaults.Model.Project
	if own.Name == "" || own.ProjectID == "" {
		return false
	}
	return response.DefaultModelName == nil || response.DefaultModelProjectID == nil ||
		*response.DefaultModelName != own.Name ||
		response.DefaultModelProjectID.String() != own.ProjectID
}

func resolveCurrentModelDefault(sources CurrentModelDefaultSources) CurrentModelDefault {
	resolved := sources.Project
	if resolved.Name == "" {
		resolved.Name = sources.Public.Name
	}
	if resolved.ProjectID == "" {
		resolved.ProjectID = sources.Public.ProjectID
	}
	return resolved
}

func selectCurrentModelDefault(
	items []CurrentModelCatalogItem,
	configured CurrentModelDefault,
	fallbackToFirst bool,
	capability func(CurrentModelCatalogItem) bool,
) (*string, *objectids.ProjectID) {
	if configured.Name != "" && configured.ProjectID != "" {
		for _, item := range items {
			if item.Name != configured.Name || item.ProjectID.String() != configured.ProjectID {
				continue
			}
			if capability != nil && !capability(item) {
				return nil, nil
			}
			name := item.Name
			projectID := item.ProjectID
			return &name, &projectID
		}
	}
	if fallbackToFirst && len(items) > 0 {
		name := items[0].Name
		projectID := items[0].ProjectID
		return &name, &projectID
	}
	return nil, nil
}

func populateCurrentLLMTierDefaults(response *CurrentModelCatalogResponse, items []CurrentModelCatalogItem, defaults CurrentModelCatalogDefaults) {
	empty := ""
	response.LowTierDefaultModelName = &empty
	response.LowTierDefaultModelProjectID = nil
	response.HighTierDefaultModelName = &empty
	response.HighTierDefaultModelProjectID = nil

	lowName, lowProjectID := selectCurrentModelDefault(items, resolveCurrentModelDefault(defaults.LowTier), false, func(item CurrentModelCatalogItem) bool {
		return item.LowTier != nil && *item.LowTier
	})
	if lowName != nil && lowProjectID != nil {
		response.LowTierDefaultModelName = lowName
		response.LowTierDefaultModelProjectID = lowProjectID
	}

	highName, highProjectID := selectCurrentModelDefault(items, resolveCurrentModelDefault(defaults.HighTier), false, func(item CurrentModelCatalogItem) bool {
		return item.HighTier != nil && *item.HighTier
	})
	if highName != nil && highProjectID != nil {
		response.HighTierDefaultModelName = highName
		response.HighTierDefaultModelProjectID = highProjectID
	}
}

func sortCurrentModelItems(items []CurrentModelCatalogItem) {
	sort.SliceStable(items, func(left, right int) bool {
		if items[left].Shared != items[right].Shared {
			return items[left].Shared
		}
		return strings.ToLower(currentModelDisplayName(items[left])) < strings.ToLower(currentModelDisplayName(items[right]))
	})
}

func currentModelDisplayName(item CurrentModelCatalogItem) string {
	if item.DisplayName != nil && *item.DisplayName != "" {
		return *item.DisplayName
	}
	return item.Name
}
