package material

// The model's thinking control, for the engines' model client (ADR-0038
// decisions 3 and 4, #1452).
//
// The engines (DeepWiki, Inventory) read llm_settings through
// libs/rust/model-client: with reasoning_control (and reasoning_tool_steps,
// reasoning_off_with_tools) there, `auto` is the per-step policy and every setting takes the model's
// own form; without it, the client keeps the reasoning_effort form and
// thinks at the default level on every call. The block carries the model's
// catalogue resolution, the same one admission freezes for an agent run.

import (
	"context"
	"errors"
	"fmt"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"log/slog"

	configurationapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/configurations"
)

// Reasoning is one model's catalogue reasoning data. Control "" means the
// catalogue declares none; a nil rule is not declared.
type Reasoning struct {
	Control      string
	ToolSteps    *bool
	OffWithTools *bool
}

// ModelReasoning reads one model's control form, tool-step rule and
// off-with-tools rule from the project's catalogue, in one read.
type ModelReasoning interface {
	ModelReasoning(ctx context.Context, projectID objectids.ProjectID, model string) (Reasoning, error)
}

// ModelCatalog is the project model catalogue (the configurations runtime's).
type ModelCatalog interface {
	Get(context.Context, configurationapp.CurrentModelCatalogQuery) (configurationapp.CurrentModelCatalogResponse, error)
}

// WithModelReasoning returns a Minter that also reads the model's reasoning
// for every rewrite it mints for: Settle and SourceRewriter settle the
// callback block with it when they name no reader of their own. The
// composition root wraps each facade's minter once, so no facade carries
// the plumbing (ADR-0012 budget). A nil reasoning returns minter unchanged.
func WithModelReasoning(minter Minter, reasoning ModelReasoning) Minter {
	if minter == nil || reasoning == nil {
		return minter
	}
	return reasoningMinter{Minter: minter, reasoning: reasoning}
}

// reasoningMinter names its reader: an embedded ModelReasoning field would
// shadow the method of the same name, and the type would not satisfy it.
type reasoningMinter struct {
	Minter
	reasoning ModelReasoning
}

func (m reasoningMinter) ModelReasoning(ctx context.Context, projectID objectids.ProjectID, model string) (Reasoning, error) {
	return m.reasoning.ModelReasoning(ctx, projectID, model)
}

// ModelAvailable answers from the carried reader when it can; a reader that
// cannot check the catalogue is an error, never an admission.
func (m reasoningMinter) ModelAvailable(ctx context.Context, projectID objectids.ProjectID, model string) (bool, error) {
	available, ok := m.reasoning.(ModelAvailability)
	if !ok {
		return false, errNoCatalogue
	}
	return available.ModelAvailable(ctx, projectID, model)
}

// ModelAvailability answers whether a model is in a project's LLM catalogue
// (its own rows and the shared ones): the resolution the chat and predict
// paths apply (configurationapp.FindModelCatalogItem). Settle checks a
// model a client chose per call with it (#3970).
type ModelAvailability interface {
	ModelAvailable(ctx context.Context, projectID objectids.ProjectID, model string) (bool, error)
}

// errNoCatalogue is a deployment that wired no catalogue reader: a model
// the client chose cannot be checked, so it is not used.
var errNoCatalogue = errors.New("this deployment cannot check the model catalogue")

// availabilityFor is the catalogue a rewrite checks a chosen model in: its
// own reader's, else the one its minter carries.
func availabilityFor(own ModelReasoning, minter Minter) ModelAvailability {
	if available, ok := own.(ModelAvailability); ok {
		return available
	}
	available, _ := minter.(ModelAvailability)
	return available
}

// reasoningFor is the reader a rewrite settles with: its own, else the one
// its minter carries.
func reasoningFor(own ModelReasoning, minter Minter) ModelReasoning {
	if own != nil {
		return own
	}
	carried, _ := minter.(ModelReasoning)
	return carried
}

// CatalogueReasoning resolves a model through the project catalogue, shared
// models included: the project's own row of the name first.
type CatalogueReasoning struct {
	Models          ModelCatalog
	PublicProjectID objectids.ProjectID
}

// item is the catalogue row a model name resolves to for the project, or
// nil when the catalogue has none of that name.
func (c CatalogueReasoning) item(ctx context.Context, projectID objectids.ProjectID, model string) (*configurationapp.CurrentModelCatalogItem, error) {
	project, ok := NarrowRowID(projectID.Int64())
	if !ok {
		return nil, fmt.Errorf("project %s is out of range", projectID)
	}
	catalog, err := c.Models.Get(ctx, configurationapp.CurrentModelCatalogQuery{
		Section: configurationapp.CurrentModelSectionLLM, ProjectID: objectids.ProjectIDFromInt64(int64(project)),
		PublicProjectID: c.PublicProjectID, IncludeShared: true,
	})
	if err != nil {
		return nil, err
	}
	return configurationapp.FindModelCatalogItem(catalog.Items, model, objectids.ProjectIDFromInt64(int64(project))), nil
}

// ModelAvailable implements ModelAvailability.
func (c CatalogueReasoning) ModelAvailable(ctx context.Context, projectID objectids.ProjectID, model string) (bool, error) {
	item, err := c.item(ctx, projectID, model)
	return item != nil, err
}

// ModelReasoning implements ModelReasoning.
func (c CatalogueReasoning) ModelReasoning(ctx context.Context, projectID objectids.ProjectID, model string) (Reasoning, error) {
	item, err := c.item(ctx, projectID, model)
	if err != nil {
		return Reasoning{}, err
	}
	if item == nil {
		return Reasoning{}, nil
	}
	return Reasoning{
		Control:      configurationapp.ModelItemReasoningControl(item),
		ToolSteps:    item.ReasoningToolSteps,
		OffWithTools: item.ReasoningOffWithTools,
	}, nil
}

// SettleReasoning writes the model's control form, tool-step rule and
// off-with-tools rule into the callback block. A stored setting the model cannot honour (the toolkit's
// saved default, or a value a client lifted into the block) runs as auto and
// is logged at warn: the one run-time rule of every surface
// (configurations.RunReasoningEffort). It never refuses the call. A block
// with no model, a nil reader, or a catalogue that cannot be read keeps the
// block as it is: the engine then sends the reasoning_effort form, as before
// ADR-0038.
func SettleReasoning(ctx context.Context, reasoning ModelReasoning, block map[string]any, projectID objectids.ProjectID) error {
	model, _ := block["model_name"].(string)
	if reasoning == nil || model == "" {
		return nil
	}
	declared, err := reasoning.ModelReasoning(ctx, projectID, model)
	if err != nil {
		slog.WarnContext(ctx, "provider callback: model catalogue unavailable; the engine keeps the reasoning_effort form",
			"project_id", projectID.Int64(), "model", model, "err", err)
		return nil
	}
	control := declared.Control
	if control == "" {
		return nil
	}
	if effort, ok := block["reasoning_effort"].(string); ok && effort != "" {
		block["reasoning_effort"] = configurationapp.RunReasoningEffort(ctx, control, effort, model, "engine")
	}
	block["reasoning_control"] = control
	if declared.ToolSteps != nil {
		block["reasoning_tool_steps"] = *declared.ToolSteps
	}
	if declared.OffWithTools != nil {
		block["reasoning_off_with_tools"] = *declared.OffWithTools
	}
	return nil
}
