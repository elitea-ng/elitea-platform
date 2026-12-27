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
	"net/url"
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
	providersRoute      = "/api/v2/admin/gateway/providers"
	providerCheckRoute  = "/api/v2/admin/gateway/providers/{configID}/check"
	platformModelsRoute = "/api/v2/admin/gateway/platform_models"
	modelPricesRoute    = "/api/v2/admin/gateway/models"
	defaultModelRoute   = "/api/v2/admin/gateway/default_model"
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

// ProviderFacts is what the tool reads of the platform's own rows. It dials
// nothing.
type ProviderFacts interface {
	// ProviderID finds a global provider by its label.
	ProviderID(ctx context.Context, title string) (id string, found bool, err error)
	// ModelTaken reports whether a platform model has the title.
	ModelTaken(ctx context.Context, title string) (bool, error)
	// ModelPrice is the stored price row of a model of the catalogue as text, ""
	// for none.
	ModelPrice(ctx context.Context, provider, model string) (string, error)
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
	`"provider_type":{"type":"string","minLength":1,"maxLength":100,"description":"A provider type the platform can publish, for example open_ai, anthropic or vllm."},` +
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

var modelKinds = []string{"llm", "embedding", "image_generation", "asr", "tts"}

func parseProviderInput(arguments json.RawMessage) (providerInput, error) {
	var in providerInput
	decoder := json.NewDecoder(bytes.NewReader(arguments))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&in); err != nil {
		return in, &ArgumentError{}
	}
	in.Name, in.ProviderType = strings.TrimSpace(in.Name), strings.TrimSpace(in.ProviderType)
	address, err := url.Parse(strings.TrimSpace(in.APIBase))
	switch {
	case in.Name == "" || utf8.RuneCountInString(in.Name) > maxProviderField:
		return in, &ArgumentError{Argument: "name"}
	case !configurationapp.CurrentProviderCredentialType(in.ProviderType):
		return in, &ArgumentError{Argument: "provider_type"}
	case err != nil || address.Host == "" || address.Scheme != "https" && address.Scheme != "http" || address.User != nil:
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
	Provider        string   `json:"provider,omitempty"`
	ContextWindow   int      `json:"context_window,omitempty"`
	MaxOutputTokens int      `json:"max_output_tokens,omitempty"`
	InputPrice      *float64 `json:"input_price,omitempty"`
	OutputPrice     *float64 `json:"output_price,omitempty"`
	Base            string   `json:"base,omitempty"`
}

func (d ProviderDeps) makePlan(ctx context.Context, person steprunner.Person, in providerInput, arguments json.RawMessage) (plans.Plan, error) {
	if _, taken, err := d.Facts.ProviderID(ctx, in.Name); err != nil {
		return plans.Plan{}, err
	} else if taken {
		return plans.Plan{}, &ArgumentError{Argument: "name"}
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
	if err := add(KindProviderCreate, providersRoute, http.MethodPost,
		providerParams{Title: in.Name, ProviderType: in.ProviderType, APIBase: in.APIBase, Base: providerHash(in.Name, true)},
		fmt.Sprintf("Create the global provider %q of type %s, an outside endpoint.", in.Name, in.ProviderType), in.needsKey(), false,
		plans.DiffField{Field: "provider.name", Before: null, After: jsonOf(in.Name)},
		plans.DiffField{Field: "provider.type", Before: null, After: jsonOf(in.ProviderType)},
		plans.DiffField{Field: "provider.api_base", Before: null, After: jsonOf(in.APIBase)}); err != nil {
		return plans.Plan{}, err
	}
	for _, model := range in.Models {
		taken, err := d.Facts.ModelTaken(ctx, model.Title)
		if err != nil {
			return plans.Plan{}, err
		}
		if taken {
			return plans.Plan{}, &ArgumentError{Argument: "models"}
		}
		if err := add(KindProviderModel, platformModelsRoute, http.MethodPost, providerParams{
			Title: model.Title, ModelName: model.Name, Kind: model.Kind, Provider: in.Name,
			ContextWindow: model.ContextWindow, MaxOutputTokens: model.MaxOutputTokens, Base: modelHash(model.Title, true),
		}, fmt.Sprintf("Add the %s model %q of provider %q.", model.Kind, model.Title, in.Name), false, true,
			plans.DiffField{Field: "model." + model.Title, Before: null, After: jsonOf(map[string]string{"name": model.Name, "kind": model.Kind})}); err != nil {
			return plans.Plan{}, err
		}
	}
	for _, model := range in.Models {
		if model.InputPrice == nil && model.OutputPrice == nil {
			continue
		}
		stored, err := d.Facts.ModelPrice(ctx, in.ProviderType, model.Name)
		if err != nil {
			return plans.Plan{}, err
		}
		before := null
		if stored != "" {
			before = jsonOf(stored)
		}
		if err := add(KindProviderPrice, modelPricesRoute, http.MethodPut, providerParams{
			ProviderType: in.ProviderType, ModelName: model.Name, InputPrice: model.InputPrice, OutputPrice: model.OutputPrice,
			Base: priceHash(in.ProviderType, model.Name, stored),
		}, fmt.Sprintf("Set the prices of the model %q.", model.Title), false, false,
			plans.DiffField{Field: "price." + model.Title, Before: before, After: jsonOf(map[string]*float64{"input": model.InputPrice, "output": model.OutputPrice})}); err != nil {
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
		if err := add(KindProviderDefault, defaultModelRoute, http.MethodPut, providerParams{Title: in.DefaultModel, Base: stateHash(KindProviderDefault, in.DefaultModel)},
			fmt.Sprintf("Make %q the default model of the deployment.", in.DefaultModel), false, true,
			plans.DiffField{Field: "default_model", After: jsonOf(in.DefaultModel)}); err != nil {
			return plans.Plan{}, err
		}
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

/* ── the state hashes ───────────────────────────────────────────────────── */

func providerHash(title string, free bool) string {
	return stateHash(KindProviderCreate, title, strconv.FormatBool(free))
}

func modelHash(title string, free bool) string {
	return stateHash(KindProviderModel, title, strconv.FormatBool(free))
}

func priceHash(provider, model, stored string) string {
	return stateHash(KindProviderPrice, provider, model, stored)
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
	_, taken, err := d.Facts.ProviderID(ctx, params.Title)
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
	taken, err := d.Facts.ModelTaken(ctx, params.Title)
	if err != nil {
		return "", err
	}
	return modelHash(params.Title, !taken), nil
}

func (d ProviderDeps) priceState(ctx context.Context, raw json.RawMessage) (string, error) {
	params, err := readProvider(raw)
	if err != nil {
		return "", err
	}
	if building(ctx) {
		return params.Base, nil
	}
	stored, err := d.Facts.ModelPrice(ctx, params.ProviderType, params.ModelName)
	if err != nil {
		return "", err
	}
	return priceHash(params.ProviderType, params.ModelName, stored), nil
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
		Reason: facts.Reason,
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
	data := map[string]any{"name": params.ModelName, "ai_credentials": map[string]string{"elitea_title": params.Provider}}
	if params.ContextWindow > 0 {
		data["context_window"] = params.ContextWindow
	}
	if params.MaxOutputTokens > 0 {
		data["max_output_tokens"] = params.MaxOutputTokens
	}
	reply, err := callRoute(ctx, d.Routes, RouteCall{
		User: facts.User, Method: http.MethodPost, Route: platformModelsRoute,
		Body:   jsonOf(map[string]any{"elitea_title": params.Title, "type": params.Kind + "_model", "data": data}),
		Reason: facts.Reason,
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
	body := map[string]any{"provider": params.ProviderType, "model_name": params.ModelName}
	if params.InputPrice != nil {
		body["input_cost_per_1m_tokens"] = *params.InputPrice
	}
	if params.OutputPrice != nil {
		body["output_cost_per_1m_tokens"] = *params.OutputPrice
	}
	if _, err := callRoute(ctx, d.Routes, RouteCall{
		User: facts.User, Method: http.MethodPut, Route: modelPricesRoute, Body: jsonOf(body), Reason: facts.Reason,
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
	id, found, err := d.Facts.ProviderID(ctx, params.Title)
	if err != nil {
		return plans.StepResult{}, err
	}
	if !found {
		return plans.StepResult{}, gone()
	}
	if _, err := callRoute(ctx, d.Routes, RouteCall{
		User: facts.User, Method: http.MethodPost, Route: providerCheckRoute, Path: map[string]string{"configID": id}, Reason: facts.Reason,
	}); err != nil {
		return plans.StepResult{}, err
	}
	return plans.StepResult{ID: "check:" + id}, nil
}

func (d ProviderDeps) runDefault(ctx context.Context, facts steprunner.Facts, raw json.RawMessage) (plans.StepResult, error) {
	params, err := readProvider(raw)
	if err != nil {
		return plans.StepResult{}, err
	}
	if _, err := callRoute(ctx, d.Routes, RouteCall{
		User: facts.User, Method: http.MethodPut, Route: defaultModelRoute,
		Body: jsonOf(map[string]string{"model_name": params.Title}), Reason: facts.Reason,
	}); err != nil {
		return plans.StepResult{}, err
	}
	return plans.StepResult{ID: "default_model:" + params.Title}, nil
}
