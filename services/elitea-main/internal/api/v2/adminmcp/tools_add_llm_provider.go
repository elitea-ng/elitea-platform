package adminmcp

// plan_add_llm_provider (ADR-0064 decision 3; story M1.8, issue 3827): a global
// LLM provider with its endpoint and its credential slot, the models it serves,
// their prices, and optionally the default model.
//
// Creating a global provider sets an endpoint and a credential for every
// project, so the step is critical in the action table, and in this release a
// critical plan is applied in the console only: apply_plan answers the console
// link. The key is never an argument. The step has a credential slot, and the
// person fills it on a page of Main that asks for the step's own permission
// (llm.catalogue.manage), not for the vault's.
//
// Planning calls nothing outside the platform's own database: no provider
// check, no model listing, no revalidation. The "check connection" step, which
// dials the provider with the stored key, is a step of the plan and runs only at
// apply, after the provider and its models exist.
//
// The tool's input:
//
//	name               the label of the provider, which its models name as their credential
//	provider_type      a type the platform can publish (open_ai, anthropic, vllm, ...)
//	api_base           the endpoint of the provider
//	requires_key       false for an endpoint that takes no key; there is no slot then
//	models             [{title, name, kind, context_window, max_output_tokens, prices}]
//	default_model      the title of one of the models, for the deployment's default
//	check_connection   adds the step that tests the connection at apply

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/plans"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/slots"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/steprunner"
	configurationapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/configurations"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

// ToolPlanAddLLMProvider is the name of the tool.
const ToolPlanAddLLMProvider = "plan_add_llm_provider"

// The step kinds of the tool.
const (
	KindProviderCreate  = "provider.create"
	KindProviderModel   = "provider.add_model"
	KindProviderPrice   = "provider.set_price"
	KindProviderCheck   = "provider.check_connection"
	KindProviderDefault = "provider.set_default_model"
)

// The routes of the tool, as the action table lists them.
const (
	providersRoute      = "/api/v2/console/gateway/providers"
	providerCheckRoute  = "/api/v2/console/gateway/providers/{configID}/check"
	platformModelsRoute = "/api/v2/console/gateway/platform_models"
	modelPricesRoute    = "/api/v2/console/gateway/models"
	defaultModelRoute   = "/api/v2/console/gateway/default_model"
)

const (
	noGatewayOperation = "v2.yaml has no path for this route of the gateway catalogue"
	maxProviderModels  = 20
	maxProviderField   = 100
)

// AddLLMProviderDecl is the declaration of plan_add_llm_provider. The provider
// step is critical and adds an outside endpoint; the others are plain writes of
// the same catalogue.
var AddLLMProviderDecl = WriteDecl{
	Tool: ToolPlanAddLLMProvider,
	Entries: []EntryDecl{
		{Method: http.MethodPost, Pattern: providersRoute, GrantsAccess: true, Confirmation: plans.LevelCritical, NoOperation: noGatewayOperation},
		{Method: http.MethodPost, Pattern: providerCheckRoute, Confirmation: plans.LevelNone, NoOperation: noGatewayOperation},
		{Method: http.MethodPost, Pattern: platformModelsRoute, Confirmation: plans.LevelNone, NoOperation: noGatewayOperation},
		{Method: http.MethodPut, Pattern: modelPricesRoute, Confirmation: plans.LevelNone, NoOperation: noGatewayOperation},
		{Method: http.MethodPut, Pattern: defaultModelRoute, Confirmation: plans.LevelNone, NoOperation: noGatewayOperation},
	},
}

// ProviderRow is a global provider as the plan reads it.
type ProviderRow struct {
	ID, Type, APIBase string
}

// ModelRow is a platform model as the plan reads it: the id it has at its
// provider and the label of the provider it names.
type ModelRow struct {
	Name, Provider string
}

// PriceRow is a stored price row of the catalogue. A column that is NULL is "".
// The six columns are input and output per 1M tokens, seconds and characters.
type PriceRow struct {
	Found      bool
	Overridden bool
	Columns    [6]string
}

// The names of the six price columns, in the order of PriceRow.Columns.
var priceColumns = [6]string{
	"input_cost_per_1m_tokens", "output_cost_per_1m_tokens", "input_cost_per_1m_seconds",
	"output_cost_per_1m_seconds", "input_cost_per_1m_characters", "output_cost_per_1m_characters",
}

// ProviderFacts is what the tool reads of the platform's own rows. It dials
// nothing.
type ProviderFacts interface {
	// ProviderOf finds a global provider by its label.
	ProviderOf(ctx context.Context, title string) (ProviderRow, bool, error)
	// ModelOf finds a platform model by its title.
	ModelOf(ctx context.Context, title string) (ModelRow, bool, error)
	// ModelPrice is the stored price row of a model of the catalogue; provider is
	// the key the gateway reads it by.
	ModelPrice(ctx context.Context, provider, model string) (PriceRow, error)
}

// ProviderDeps are what plan_add_llm_provider and its step kinds use.
type ProviderDeps struct {
	Runner *steprunner.Runner
	Plans  PlanMaker
	Facts  ProviderFacts
	Routes RouteCaller
	Writes func(ctx context.Context) bool
}

const providerInputSchema = `{"type":"object","properties":{` +
	`"name":{"type":"string","minLength":1,"maxLength":100,"description":"The label of the provider. Its models name it as their credential."},` +
	`"provider_type":{"type":"string","enum":["open_ai","anthropic","vllm","ollama"],"description":"The provider type. Types that need more than an address and a key (Azure, Bedrock, Vertex) are set up in the console."},` +
	`"api_base":{"type":"string","maxLength":2000,"description":"The address of the provider's endpoint. It is not called while planning."},` +
	`"requires_key":{"type":"boolean","description":"Default true. The key is never an argument: the person enters it on a page of the console. false for an endpoint that takes none."},` +
	`"models":{"type":"array","maxItems":20,"description":"The models of the provider.","items":{"type":"object","properties":{` +
	`"title":{"type":"string","minLength":1,"maxLength":100,"description":"The name callers use for the model."},` +
	`"name":{"type":"string","minLength":1,"maxLength":100,"description":"The model's id at the provider."},` +
	`"kind":{"type":"string","enum":["llm","embedding","image_generation","asr","tts"],"description":"Default llm."},` +
	`"context_window":{"type":"integer","minimum":1},"max_output_tokens":{"type":"integer","minimum":1},` +
	`"input_price_per_1m_tokens":{"type":"number","minimum":0},"output_price_per_1m_tokens":{"type":"number","minimum":0}},` +
	`"required":["title","name"],"additionalProperties":false}},` +
	`"default_model":{"type":"string","maxLength":100,"description":"The title of one of the models, to make the deployment's default model."},` +
	`"check_connection":{"type":"boolean","description":"Adds a step that tests the connection with the stored key. It runs when the plan is applied, never while planning."}` +
	`},"required":["name","provider_type","api_base"],"additionalProperties":false}`

// ProviderTools builds plan_add_llm_provider.
func ProviderTools(deps ProviderDeps) []Tool {
	decl := AddLLMProviderDecl
	return []Tool{{
		Name: ToolPlanAddLLMProvider, Title: "Plan a new LLM provider", Writes: true, AnyScope: true, Declaration: &decl,
		Reaches: decl.Reaches(),
		Description: "Plans a global LLM provider: its endpoint, a slot for its key, the models it serves with their " +
			"prices, and optionally the default model. Changes nothing and calls nothing yet: it does not test the " +
			"endpoint or list its models. Creating a provider sets an endpoint and a credential for every project, so it " +
			"is critical: apply_plan answers a link to the console, where the person enters the key, reviews the plan and " +
			"applies it. Never put a key in an argument.",
		InputSchema: json.RawMessage(providerInputSchema), OutputSchema: json.RawMessage(planOutputSchema),
		Annotations: &Annotations{Idempotent: true},
		Opens: func(granted []string) bool {
			for _, entry := range decl.Entries {
				row, ok := adminaccess.ActionTable().Lookup(entry.Method, entry.Pattern, entry.Name)
				if ok && adminaccess.AgentScopeOpens(granted, row.Permission, adminaccess.ScopeRead) {
					return true
				}
			}
			return false
		},
		Run: func(ctx context.Context, user auth.User, arguments json.RawMessage) (any, error) {
			return deps.plan(ctx, user, arguments)
		},
	}}
}

type providerModelInput struct {
	Title           string   `json:"title"`
	Name            string   `json:"name"`
	Kind            string   `json:"kind"`
	ContextWindow   int      `json:"context_window"`
	MaxOutputTokens int      `json:"max_output_tokens"`
	InputPrice      *float64 `json:"input_price_per_1m_tokens"`
	OutputPrice     *float64 `json:"output_price_per_1m_tokens"`
}

type providerInput struct {
	Name            string               `json:"name"`
	ProviderType    string               `json:"provider_type"`
	APIBase         string               `json:"api_base"`
	RequiresKey     *bool                `json:"requires_key"`
	Models          []providerModelInput `json:"models"`
	DefaultModel    string               `json:"default_model"`
	CheckConnection bool                 `json:"check_connection"`
}

func (in providerInput) needsKey() bool { return in.RequiresKey == nil || *in.RequiresKey }

// providerTypes are the types whose credential has no field but the address and
// the key, the two that this tool can send. The others (Azure, Bedrock, Vertex)
// need an API version, cloud fields or a project, and are refused while
// planning, before anyone is asked for a key.
var providerTypes = []string{"open_ai", "anthropic", "vllm", "ollama"}

var modelKinds = []string{"llm", "embedding", "image_generation", "asr", "tts"}

func parseProviderInput(arguments json.RawMessage) (providerInput, error) {
	var in providerInput
	decoder := json.NewDecoder(bytes.NewReader(arguments))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&in); err != nil {
		return in, &ArgumentError{}
	}
	in.Name, in.ProviderType = strings.TrimSpace(in.Name), strings.TrimSpace(in.ProviderType)
	address, addressOK := plainURL(in.APIBase)
	switch {
	case in.Name == "" || utf8.RuneCountInString(in.Name) > maxProviderField:
		return in, &ArgumentError{Argument: "name"}
	case !slices.Contains(providerTypes, in.ProviderType) || !configurationapp.CurrentProviderCredentialType(in.ProviderType):
		return in, &ArgumentError{Argument: "provider_type"}
	case !addressOK:
		return in, &ArgumentError{Argument: "api_base"}
	case len(in.Models) > maxProviderModels:
		return in, &ArgumentError{Argument: "models"}
	}
	in.APIBase = address.String()
	titles := map[string]bool{}
	for i, model := range in.Models {
		model.Title, model.Name = strings.TrimSpace(model.Title), strings.TrimSpace(model.Name)
		if model.Kind == "" {
			model.Kind = "llm"
		}
		if model.Title == "" || model.Name == "" || utf8.RuneCountInString(model.Title) > maxProviderField ||
			utf8.RuneCountInString(model.Name) > maxProviderField || !slices.Contains(modelKinds, model.Kind) ||
			model.ContextWindow < 0 || model.MaxOutputTokens < 0 || titles[model.Title] ||
			(model.InputPrice != nil && *model.InputPrice < 0) || (model.OutputPrice != nil && *model.OutputPrice < 0) {
			return in, &ArgumentError{Argument: "models"}
		}
		titles[model.Title] = true
		in.Models[i] = model
	}
	in.DefaultModel = strings.TrimSpace(in.DefaultModel)
	if in.DefaultModel != "" {
		index := slices.IndexFunc(in.Models, func(m providerModelInput) bool { return m.Title == in.DefaultModel })
		if index < 0 || in.Models[index].Kind != "llm" {
			return in, &ArgumentError{Argument: "default_model"}
		}
	}
	return in, nil
}

func (d ProviderDeps) writes(ctx context.Context) bool { return d.Writes != nil && d.Writes(ctx) }

func (d ProviderDeps) plan(ctx context.Context, user auth.User, arguments json.RawMessage) (any, error) {
	person, err := steprunner.PersonOf(user)
	if err != nil {
		return nil, err
	}
	in, invalid := parseProviderInput(arguments)
	entries := providerEntries(in)
	if invalid != nil {
		return d.Runner.Run(ctx, person, steprunner.Step{
			Tool: ToolPlanAddLLMProvider, View: "arguments", Route: providersRoute, Method: http.MethodPost, Plan: true,
			Entries: entries[:1], Arguments: arguments,
		}, func(context.Context, steprunner.Facts) (steprunner.Outcome, error) {
			return steprunner.Outcome{}, invalid
		})
	}
	ref := &steprunner.PlanRef{Op: steprunner.OpCreate}
	return d.Runner.Run(ctx, person, steprunner.Step{
		Tool: ToolPlanAddLLMProvider, View: "plan", Route: entries[0].Pattern, Method: entries[0].Method, Plan: true,
		Entries: entries[:1], Arguments: arguments, Ref: ref,
	}, func(ctx context.Context, facts steprunner.Facts) (steprunner.Outcome, error) {
		if !d.writes(ctx) {
			return steprunner.Outcome{}, writesOff()
		}
		for _, entry := range entries[1:] {
			if refusal := admitPlanEntry(ctx, facts, entry); refusal != nil {
				return steprunner.Outcome{}, refusal
			}
		}
		plan, err := d.makePlan(ctx, person, in, arguments)
		if err != nil {
			return steprunner.Outcome{}, err
		}
		ref.ID = plan.ID
		return steprunner.Outcome{Value: viewOf(plan, ""), Count: 1}, nil
	})
}

// providerEntries are the entries the input's steps will be: the provider
// first, then those the input asks for.
func providerEntries(in providerInput) []adminaccess.Action {
	table := adminaccess.ActionTable()
	priced := slices.ContainsFunc(in.Models, func(m providerModelInput) bool { return m.InputPrice != nil || m.OutputPrice != nil })
	want := map[string]bool{
		providersRoute: true, platformModelsRoute: len(in.Models) > 0, modelPricesRoute: priced,
		providerCheckRoute: in.CheckConnection, defaultModelRoute: in.DefaultModel != "",
	}
	var entries []adminaccess.Action
	for _, entry := range AddLLMProviderDecl.Entries {
		if row, ok := table.Lookup(entry.Method, entry.Pattern, entry.Name); ok && want[entry.Pattern] {
			entries = append(entries, row)
		}
	}
	return entries
}

// providerParams is what a step keeps while its plan is open. It holds no key:
// the key waits in the slot of the provider step, sealed.
type providerParams struct {
	Title        string `json:"title,omitempty"`
	ProviderType string `json:"provider_type,omitempty"`
	APIBase      string `json:"api_base,omitempty"`
	ModelName    string `json:"model_name,omitempty"`
	Kind         string `json:"kind,omitempty"`
	// Provider is the label of the provider that a model step names.
	Provider string `json:"provider,omitempty"`
	// ProviderKey is the key of the price rows of the provider's models in the
	// gateway's catalogue.
	ProviderKey     string   `json:"provider_key,omitempty"`
	ContextWindow   int      `json:"context_window,omitempty"`
	MaxOutputTokens int      `json:"max_output_tokens,omitempty"`
	InputPrice      *float64 `json:"input_price,omitempty"`
	OutputPrice     *float64 `json:"output_price,omitempty"`
	Base            string   `json:"base,omitempty"`
}

func (d ProviderDeps) makePlan(ctx context.Context, person steprunner.Person, in providerInput, arguments json.RawMessage) (plans.Plan, error) {
	existing, exists, err := d.Facts.ProviderOf(ctx, in.Name)
	if err != nil {
		return plans.Plan{}, err
	}
	// A provider of this name and type is the one an earlier plan made before it
	// failed: the plan goes on with it. Its key and its address are not touched.
	if exists && existing.Type != in.ProviderType {
		return plans.Plan{}, &ArgumentError{Argument: "name"}
	}
	apiBase := in.APIBase
	if exists {
		apiBase = existing.APIBase
	}
	gatewayKey, ok := configurationapp.GatewayProviderFor(in.ProviderType, apiBase)
	if !ok {
		return plans.Plan{}, &ArgumentError{Argument: "provider_type"}
	}
	var (
		steps   []plans.StepSpec
		diff    []plans.DiffField
		summary []string
	)
	add := func(kind, route, method string, params providerParams, sentence string, slot, dependent bool, fields ...plans.DiffField) error {
		step, err := AddLLMProviderDecl.Spec(kind, AddLLMProviderDecl.entry2(method, route), jsonOf(params), sentence)
		if err != nil {
			return err
		}
		step.Slot, step.DependsOnEarlier = slot, dependent
		for i := range fields {
			fields[i].Step = len(steps)
		}
		steps, diff = append(steps, step), append(diff, fields...)
		summary = append(summary, sentence)
		return nil
	}
	null := json.RawMessage("null")
	if exists {
		summary = append(summary, fmt.Sprintf("The provider %q exists already, with its own key and address: the plan goes on with it and changes neither.", in.Name))
		diff = append(diff, plans.DiffField{Field: "provider.name", Before: jsonOf(in.Name), After: jsonOf(in.Name)})
	} else {
		after := []plans.DiffField{
			{Field: "provider.name", Before: null, After: jsonOf(in.Name)},
			{Field: "provider.type", Before: null, After: jsonOf(in.ProviderType)},
			{Field: "provider.api_base", Before: null, After: jsonOf(in.APIBase)},
			{Field: "provider.api_base_encrypted", Before: null, After: jsonOf(strings.HasPrefix(in.APIBase, "https://"))},
		}
		sentence := fmt.Sprintf("Create the global provider %q of type %s, an outside endpoint.", in.Name, in.ProviderType)
		if strings.HasPrefix(in.APIBase, "http://") {
			sentence = fmt.Sprintf("Create the global provider %q of type %s, an outside endpoint whose address is http and not encrypted.", in.Name, in.ProviderType)
		}
		if err := add(KindProviderCreate, providersRoute, http.MethodPost,
			providerParams{Title: in.Name, ProviderType: in.ProviderType, APIBase: in.APIBase, Base: providerHash(in.Name, true)},
			sentence, in.needsKey(), false, after...); err != nil {
			return plans.Plan{}, err
		}
	}
	for _, model := range in.Models {
		row, taken, err := d.Facts.ModelOf(ctx, model.Title)
		if err != nil {
			return plans.Plan{}, err
		}
		if taken {
			// Made by an earlier plan of this provider: left as it is.
			if !exists || row.Name != model.Name || row.Provider != in.Name {
				return plans.Plan{}, &ArgumentError{Argument: "models"}
			}
			summary = append(summary, fmt.Sprintf("The model %q exists already: left as it is.", model.Title))
			continue
		}
		if err := add(KindProviderModel, platformModelsRoute, http.MethodPost, providerParams{
			Title: model.Title, ModelName: model.Name, Kind: model.Kind, Provider: in.Name,
			ContextWindow: model.ContextWindow, MaxOutputTokens: model.MaxOutputTokens, Base: modelHash(model.Title, "free"),
		}, fmt.Sprintf("Add the %s model %q of provider %q, available to every project.", model.Kind, model.Title, in.Name), false, !exists,
			plans.DiffField{Field: "model." + model.Title, Before: null, After: jsonOf(map[string]string{
				"name": model.Name, "kind": model.Kind, "available_to": "all projects"})}); err != nil {
			return plans.Plan{}, err
		}
	}
	for _, model := range in.Models {
		if model.InputPrice == nil && model.OutputPrice == nil {
			continue
		}
		stored, err := d.Facts.ModelPrice(ctx, gatewayKey, model.Name)
		if err != nil {
			return plans.Plan{}, err
		}
		params := providerParams{
			ProviderKey: gatewayKey, ModelName: model.Name, InputPrice: model.InputPrice, OutputPrice: model.OutputPrice,
			Base: priceHash(gatewayKey, model.Name, stored),
		}
		after := priceBody(stored, params)
		if err := add(KindProviderPrice, modelPricesRoute, http.MethodPut, params,
			fmt.Sprintf("Set the prices of the model %q. A price that is set takes the model out of the price sync: the sync no longer changes it.", model.Title), false, false,
			plans.DiffField{Field: "price." + model.Title, Before: priceShown(stored), After: after},
			plans.DiffField{Field: "price." + model.Title + ".price_sync", Before: jsonOf(!stored.Overridden), After: jsonOf(false)}); err != nil {
			return plans.Plan{}, err
		}
	}
	if in.CheckConnection {
		if err := add(KindProviderCheck, providerCheckRoute, http.MethodPost, providerParams{Title: in.Name, Base: stateHash(KindProviderCheck, in.Name)},
			fmt.Sprintf("Test the connection of provider %q with the stored key. This calls the provider, when the plan is applied.", in.Name), false, true,
			plans.DiffField{Field: "provider.connection_check", Before: null, After: jsonOf("at apply")}); err != nil {
			return plans.Plan{}, err
		}
	}
	if in.DefaultModel != "" {
		index := slices.IndexFunc(in.Models, func(m providerModelInput) bool { return m.Title == in.DefaultModel })
		name := in.Models[index].Name
		if err := add(KindProviderDefault, defaultModelRoute, http.MethodPut, providerParams{Title: in.DefaultModel, ModelName: name, Base: stateHash(KindProviderDefault, in.DefaultModel, name)},
			fmt.Sprintf("Make %q the default model of the deployment. It is available to every project, which the default needs.", in.DefaultModel), false, true,
			plans.DiffField{Field: "default_model", After: jsonOf(map[string]string{"title": in.DefaultModel, "name": name})}); err != nil {
			return plans.Plan{}, err
		}
	}
	if len(steps) == 0 {
		return plans.Plan{}, &ArgumentError{Argument: "name"}
	}
	plan, _, err := d.Plans.Create(pinned(ctx), plans.NewPlan{
		Person: person, Tool: ToolPlanAddLLMProvider, Input: canonicalJSON(arguments),
		Summary: strings.Join(summary, " "), Steps: steps, Diff: diff, Target: plans.Target{Name: in.Name},
	})
	if err != nil {
		return plans.Plan{}, planFailureOf(err)
	}
	return plan, nil
}

// priceShown is a stored price row as the confirmation shows it, null for none.
func priceShown(stored PriceRow) json.RawMessage {
	if !stored.Found {
		return json.RawMessage("null")
	}
	shown := map[string]any{"price_overridden": stored.Overridden}
	for i, name := range priceColumns {
		shown[name] = numberOrNull(stored.Columns[i])
	}
	return jsonOf(shown)
}

func numberOrNull(text string) json.RawMessage {
	if text == "" {
		return json.RawMessage("null")
	}
	return json.RawMessage(text)
}

// priceBody is what the route is sent: the stored value of every column the plan
// does not name, and the named ones. The route writes all six columns, so a
// column left out would be cleared.
func priceBody(stored PriceRow, params providerParams) json.RawMessage {
	body := map[string]any{}
	for i, name := range priceColumns {
		body[name] = numberOrNull(stored.Columns[i])
	}
	if params.InputPrice != nil {
		body[priceColumns[0]] = *params.InputPrice
	}
	if params.OutputPrice != nil {
		body[priceColumns[1]] = *params.OutputPrice
	}
	return jsonOf(body)
}

/* ── the state hashes ───────────────────────────────────────────────────── */

func providerHash(title string, free bool) string {
	return stateHash(KindProviderCreate, title, strconv.FormatBool(free))
}

func modelHash(title, state string) string { return stateHash(KindProviderModel, title, state) }

// priceHash covers the whole stored row, the flag that keeps the row out of the
// sync included.
func priceHash(provider, model string, stored PriceRow) string {
	return stateHash(KindProviderPrice, provider, model, strconv.FormatBool(stored.Found), strconv.FormatBool(stored.Overridden),
		strings.Join(stored.Columns[:], "|"))
}

/* ── the step kinds ─────────────────────────────────────────────────────── */

// ProviderKinds are the step kinds of plan_add_llm_provider. The provider step
// has the credential slot, sealed by the sealer of a global provider.
func ProviderKinds(deps ProviderDeps) []plans.Kind {
	return []plans.Kind{
		{
			Name: KindProviderCreate, State: deps.createState, RunSlot: deps.runCreate,
			Slot: &plans.Slot{Sealer: slots.SealerGlobalProvider, Label: "API key"},
		},
		{Name: KindProviderModel, State: deps.modelState, Run: deps.runModel},
		{Name: KindProviderPrice, State: deps.priceState, Run: deps.runPrice},
		{Name: KindProviderCheck, State: deps.constState(KindProviderCheck), Run: deps.runCheck},
		{Name: KindProviderDefault, State: deps.constState(KindProviderDefault), Run: deps.runDefault},
	}
}

func readProvider(raw json.RawMessage) (providerParams, error) {
	var params providerParams
	if err := json.Unmarshal(raw, &params); err != nil {
		return params, fmt.Errorf("the input of a provider step is not valid: %w", err)
	}
	return params, nil
}

func (d ProviderDeps) createState(ctx context.Context, raw json.RawMessage) (string, error) {
	params, err := readProvider(raw)
	if err != nil {
		return "", err
	}
	if building(ctx) {
		return params.Base, nil
	}
	_, taken, err := d.Facts.ProviderOf(ctx, params.Title)
	if err != nil {
		return "", err
	}
	return providerHash(params.Title, !taken), nil
}

func (d ProviderDeps) modelState(ctx context.Context, raw json.RawMessage) (string, error) {
	params, err := readProvider(raw)
	if err != nil {
		return "", err
	}
	if building(ctx) {
		return params.Base, nil
	}
	_, taken, err := d.Facts.ModelOf(ctx, params.Title)
	if err != nil {
		return "", err
	}
	if taken {
		return modelHash(params.Title, "taken"), nil
	}
	return modelHash(params.Title, "free"), nil
}

func (d ProviderDeps) priceState(ctx context.Context, raw json.RawMessage) (string, error) {
	params, err := readProvider(raw)
	if err != nil {
		return "", err
	}
	if building(ctx) {
		return params.Base, nil
	}
	stored, err := d.Facts.ModelPrice(ctx, params.ProviderKey, params.ModelName)
	if err != nil {
		return "", err
	}
	return priceHash(params.ProviderKey, params.ModelName, stored), nil
}

// constState is the state of a step with nothing stored to compare: the check
// and the default. Both depend on the steps before them, so they are read just
// before they run; the route decides whether the model can be the default.
func (d ProviderDeps) constState(kind string) func(context.Context, json.RawMessage) (string, error) {
	return func(_ context.Context, raw json.RawMessage) (string, error) {
		params, err := readProvider(raw)
		if err != nil {
			return "", err
		}
		if kind == KindProviderDefault {
			return stateHash(kind, params.Title, params.ModelName), nil
		}
		return stateHash(kind, params.Title), nil
	}
}

// runCreate creates the provider through the console's route. value is the key
// from the slot: it goes into the body of the call and nowhere else, and the
// route seals it into the vault as it does for the console. A provider made
// without a slot has none.
func (d ProviderDeps) runCreate(ctx context.Context, facts steprunner.Facts, raw json.RawMessage, value *slots.Value) (plans.StepResult, error) {
	params, err := readProvider(raw)
	if err != nil {
		return plans.StepResult{}, err
	}
	data := map[string]any{"api_base": params.APIBase}
	if value != nil {
		data["api_key"] = value.Reveal()
	}
	reply, err := callRoute(ctx, d.Routes, RouteCall{
		User: facts.User, Method: http.MethodPost, Route: providersRoute,
		Body:   jsonOf(map[string]any{"elitea_title": params.Title, "type": params.ProviderType, "data": data}),
		Reason: facts.Reason, SignedInRecently: facts.SignedInRecently,
	})
	if err != nil {
		return plans.StepResult{}, err
	}
	return plans.StepResult{ID: "provider:" + createdID(reply)}, nil
}

func (d ProviderDeps) runModel(ctx context.Context, facts steprunner.Facts, raw json.RawMessage) (plans.StepResult, error) {
	params, err := readProvider(raw)
	if err != nil {
		return plans.StepResult{}, err
	}
	data := map[string]any{
		"name": params.ModelName, "ai_credentials": map[string]string{"elitea_title": params.Provider},
		// The grant is named, not left to the default: the model is offered to
		// every project, which the default model needs.
		configurationapp.ModelShareScopeField: string(configurationapp.ModelShareScopeAll),
	}
	if params.ContextWindow > 0 {
		data["context_window"] = params.ContextWindow
	}
	if params.MaxOutputTokens > 0 {
		data["max_output_tokens"] = params.MaxOutputTokens
	}
	reply, err := callRoute(ctx, d.Routes, RouteCall{
		User: facts.User, Method: http.MethodPost, Route: platformModelsRoute,
		Body:   jsonOf(map[string]any{"elitea_title": params.Title, "type": params.Kind + "_model", "data": data}),
		Reason: facts.Reason, SignedInRecently: facts.SignedInRecently,
	})
	if err != nil {
		return plans.StepResult{}, err
	}
	return plans.StepResult{ID: "model:" + createdID(reply)}, nil
}

func (d ProviderDeps) runPrice(ctx context.Context, facts steprunner.Facts, raw json.RawMessage) (plans.StepResult, error) {
	params, err := readProvider(raw)
	if err != nil {
		return plans.StepResult{}, err
	}
	// The route writes all six columns: the stored row, read now, is sent back
	// for the columns that the plan does not name.
	stored, err := d.Facts.ModelPrice(ctx, params.ProviderKey, params.ModelName)
	if err != nil {
		return plans.StepResult{}, err
	}
	body := map[string]json.RawMessage{}
	if err := json.Unmarshal(priceBody(stored, params), &body); err != nil {
		return plans.StepResult{}, err
	}
	body["provider"], body["model_name"] = jsonOf(params.ProviderKey), jsonOf(params.ModelName)
	if _, err := callRoute(ctx, d.Routes, RouteCall{
		User: facts.User, Method: http.MethodPut, Route: modelPricesRoute, Body: jsonOf(body), Reason: facts.Reason, SignedInRecently: facts.SignedInRecently,
	}); err != nil {
		return plans.StepResult{}, err
	}
	return plans.StepResult{ID: "price:" + params.ModelName}, nil
}

func (d ProviderDeps) runCheck(ctx context.Context, facts steprunner.Facts, raw json.RawMessage) (plans.StepResult, error) {
	params, err := readProvider(raw)
	if err != nil {
		return plans.StepResult{}, err
	}
	row, found, err := d.Facts.ProviderOf(ctx, params.Title)
	if err != nil {
		return plans.StepResult{}, err
	}
	if !found {
		return plans.StepResult{}, gone()
	}
	if _, err := callRoute(ctx, d.Routes, RouteCall{
		User: facts.User, Method: http.MethodPost, Route: providerCheckRoute, Path: map[string]string{"configID": row.ID}, Reason: facts.Reason, SignedInRecently: facts.SignedInRecently,
	}); err != nil {
		return plans.StepResult{}, err
	}
	return plans.StepResult{ID: "check:" + row.ID}, nil
}

func (d ProviderDeps) runDefault(ctx context.Context, facts steprunner.Facts, raw json.RawMessage) (plans.StepResult, error) {
	params, err := readProvider(raw)
	if err != nil {
		return plans.StepResult{}, err
	}
	// The route takes the model's name at its provider: the candidates it checks
	// the name against are listed by it, not by the title that callers use. It
	// admits only a model that is shared, offered to every project and usable
	// (the platform's admission has marked it).
	if _, err := callRoute(ctx, d.Routes, RouteCall{
		User: facts.User, Method: http.MethodPut, Route: defaultModelRoute,
		Body: jsonOf(map[string]string{"model_name": params.ModelName}), Reason: facts.Reason, SignedInRecently: facts.SignedInRecently,
	}); err != nil {
		return plans.StepResult{}, err
	}
	return plans.StepResult{ID: "default_model:" + params.ModelName}, nil
}
