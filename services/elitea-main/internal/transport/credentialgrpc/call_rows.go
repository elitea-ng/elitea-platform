package credentialgrpc

// call_rows.go — the rows a model-scoped grant admits (issue #3501).
//
// elitea-main binds the model the caller asked for into the credential
// grant. Here Main decides, from its own database, which ai_credentials rows
// the LLM gateway can select for a call of that model. The gateway decides
// in this order (services/elitea-llm-gateway/internal/llmproxy/modelmap.go
// and account.GetKeysForProvider):
//
//  1. It finds the caller's model row (its own rows, then the public
//     project's published rows granted to it) whose title or data.name is
//     the requested model. A "provider/" prefix on the request is also
//     tried without the prefix.
//  2. A row that links a credential (data.ai_credentials) pins that one
//     credential.
//  3. A row without a usable link offers every credential of the provider
//     that the model name's prefix names.
//  4. A routing rule can rewrite the target. The pin is then cleared, and
//     every credential of the target provider is offered.
//
// The set below admits each of these, and nothing else. It is a little
// wider than one call can use: every matching model row counts, every
// enabled routing rule of the project counts, and a title link counts in
// both the caller's and the public project. The owner rule (handler.go)
// still applies first, so a row of another project is never admitted.

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"slices"
	"strings"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/configurations"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/tenantschema"
)

// providerCredentialTypes maps a gateway provider to the credential types
// that serve it. It is the gateway's providerConfigTypes
// (services/elitea-llm-gateway/internal/account/credentials.go); the two
// modules share no code, so keep them in step.
var providerCredentialTypes = map[string][]string{
	"openai":    {"open_ai"},
	"azure":     {"azure_open_ai", "open_ai_azure", "ai_dial"},
	"anthropic": {"anthropic"},
	"ollama":    {"ollama"},
	"bedrock":   {"amazon_bedrock"},
	"vertex":    {"vertex_ai"},
	"vllm":      {"vllm"},
}

// CallRowSet is what a ScopeModel grant admits. The zero value and nil
// admit nothing.
type CallRowSet struct {
	ids    map[rowRef]struct{}
	titles map[string]struct{}
	types  map[string]struct{}
}

type rowRef struct {
	owner objectids.ProjectID
	id    string
}

// AdmitRow admits the row configurationID of owner (a model's expanded
// link).
func (s *CallRowSet) AdmitRow(owner objectids.ProjectID, configurationID string) {
	if s.ids == nil {
		s.ids = map[rowRef]struct{}{}
	}
	s.ids[rowRef{owner, configurationID}] = struct{}{}
}

// AdmitTitle admits the rows with this title (a model's stored link).
func (s *CallRowSet) AdmitTitle(title string) {
	if s.titles == nil {
		s.titles = map[string]struct{}{}
	}
	s.titles[title] = struct{}{}
}

// AdmitProvider admits every row whose type serves provider. An unknown
// provider admits nothing: the gateway has no credential for it.
func (s *CallRowSet) AdmitProvider(provider string) {
	for _, t := range providerCredentialTypes[strings.ToLower(provider)] {
		if s.types == nil {
			s.types = map[string]struct{}{}
		}
		s.types[t] = struct{}{}
	}
}

// Admits reports whether the row of owner is in the set.
func (s *CallRowSet) Admits(owner objectids.ProjectID, row CredentialRow) bool {
	if s == nil {
		return false
	}
	if _, ok := s.ids[rowRef{owner, row.ConfigurationID}]; ok {
		return true
	}
	if _, ok := s.titles[row.Title]; ok && row.Title != "" {
		return true
	}
	_, ok := s.types[row.Type]
	return ok && row.Type != ""
}

// modelCandidates are the spellings of the requested model that can name a
// model row, and the provider its prefix names (or ""). The gateway splits a
// known provider prefix; here every first segment is tried, which can only
// admit more.
func modelCandidates(model string) ([]string, string) {
	candidates := []string{model}
	if i := strings.Index(model, "/"); i > 0 && i < len(model)-1 {
		return append(candidates, model[i+1:]), model[:i]
	}
	return candidates, ""
}

// modelSectionsPredicate is the model sections the gateway can dispatch
// (its addressableModelSections), as in publishedModelsSQL.
const modelSectionsPredicate = `(section, type) IN (
		('llm', 'llm_model'), ('embedding', 'embedding_model'),
		('image_generation', 'image_generation_model'), ('asr', 'asr_model'), ('tts', 'tts_model'))`

// callModelsSQL reads the model rows whose title or data.name is one of $1.
// %s is the quoted schema and %s the scope predicate.
const callModelsSQL = `SELECT data FROM %s.configuration
	WHERE status_ok = true AND ` + modelSectionsPredicate + `
	  AND (elitea_title = ANY($1) OR data->>'name' = ANY($1))%s`

// routingRulesSQL reads the enabled routing rules.
const routingRulesSQL = `SELECT data FROM gateway.governance_config
	WHERE type = 'routing_rule' AND enabled = true`

// CallRows implements RowReader.
func (p *PostgresRows) CallRows(ctx context.Context, publicProjectID, callerProjectID objectids.ProjectID, model string) (*CallRowSet, error) {
	public, caller := publicProjectID, callerProjectID
	set := &CallRowSet{}
	if model == "" || !caller.Valid() {
		return set, nil
	}
	candidates, requestProvider := modelCandidates(model)
	matched := false
	scopes := []struct {
		owner      objectids.ProjectID
		sharedOnly bool
	}{{caller, false}}
	if public.Valid() && public != caller {
		scopes = append(scopes, struct {
			owner      objectids.ProjectID
			sharedOnly bool
		}{public, true})
	}
	for _, scope := range scopes {
		found, err := p.admitModels(ctx, set, scope.owner, caller, scope.sharedOnly, candidates, requestProvider)
		if err != nil {
			return nil, err
		}
		matched = matched || found
	}
	if !matched {
		// The gateway answers model_not_found before it reads a credential.
		return set, nil
	}
	if err := p.admitRoutingTargets(ctx, set, caller); err != nil {
		return nil, err
	}
	return set, nil
}

// admitModels admits the rows the matching model rows of one schema can
// use, and reports whether any model row matched.
func (p *PostgresRows) admitModels(ctx context.Context, set *CallRowSet, owner, caller objectids.ProjectID, sharedOnly bool,
	candidates []string, requestProvider string,
) (bool, error) {
	schema, err := tenantschema.Quote(owner.String())
	if err != nil {
		return false, nil
	}
	predicate := ""
	if sharedOnly {
		predicate = " AND shared = true"
	}
	rows, err := p.db.Query(ctx, fmt.Sprintf(callModelsSQL, schema, predicate), candidates)
	if missingSchema(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read call models: %w", err)
	}
	defer rows.Close()
	matched := false
	for rows.Next() {
		var data []byte
		if err := rows.Scan(&data); err != nil {
			return false, fmt.Errorf("scan call model: %w", err)
		}
		if admitModel(set, data, caller, sharedOnly, requestProvider) {
			matched = true
		}
	}
	if err := rows.Err(); missingSchema(err) {
		return false, nil
	} else if err != nil {
		return false, fmt.Errorf("iterate call models: %w", err)
	}
	return matched, nil
}

// admitModel admits what one model row can use. A published row that is
// not granted to caller is not the caller's model.
func admitModel(set *CallRowSet, data []byte, caller objectids.ProjectID, sharedOnly bool, requestProvider string) bool {
	var decoded map[string]any
	if err := json.Unmarshal(data, &decoded); err != nil {
		decoded = nil
	}
	if sharedOnly && !configurations.ReadModelGrant(decoded).Allows(caller) {
		return false
	}
	var model struct {
		Name string     `json:"name"`
		Link *modelLink `json:"ai_credentials"`
	}
	if err := json.Unmarshal(data, &model); err != nil {
		model.Name, model.Link = "", nil
	}
	if link := model.Link; link != nil {
		if link.ConfigurationUUID != "" {
			if linkOwner, ok := objectids.Param[objectids.ProjectID](string(link.ConfigurationProjectID)); ok {
				set.AdmitRow(linkOwner, link.ConfigurationUUID)
			}
		}
		title := link.EliteaTitle
		if title == "" {
			title = link.AlitaTitle
		}
		if title != "" {
			set.AdmitTitle(title)
		}
	}
	// A row whose link does not resolve keeps the provider of its name's
	// prefix, or of the request's prefix: the gateway's mapModel re-splits
	// the stored name with the request's provider as the default. A row with
	// no link and no prefix in either has no provider, and the gateway cannot
	// dispatch it (bifrost refuses an empty provider), so it admits no row.
	if i := strings.Index(model.Name, "/"); i > 0 {
		set.AdmitProvider(model.Name[:i])
	}
	if requestProvider != "" {
		set.AdmitProvider(requestProvider)
	}
	return true
}

// admitRoutingTargets admits every credential of a provider that an
// enabled routing rule for caller can send the call to. A rule scoped to
// other projects does not apply; every other scope dimension is ignored,
// which can only admit more.
func (p *PostgresRows) admitRoutingTargets(ctx context.Context, set *CallRowSet, caller objectids.ProjectID) error {
	rows, err := p.db.Query(ctx, routingRulesSQL)
	if missingSchema(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read routing rules: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var data []byte
		if err := rows.Scan(&data); err != nil {
			return fmt.Errorf("scan routing rule: %w", err)
		}
		admitRoutingRow(set, data, caller)
	}
	if err := rows.Err(); missingSchema(err) {
		return nil
	} else if err != nil {
		return fmt.Errorf("iterate routing rules: %w", err)
	}
	return nil
}

// admitRoutingRow reads a routing row in the gateway's two shapes (one rule
// inline, or a routing.rules / rules array; policy.routingPayloads).
func admitRoutingRow(set *CallRowSet, data []byte, caller objectids.ProjectID) {
	var doc map[string]any
	if err := json.Unmarshal(data, &doc); err != nil {
		return
	}
	rowScoped := scopedTo(scopeOf(doc), caller)
	var payloads []any
	if _, inline := doc["cel"]; inline {
		payloads = []any{doc}
	} else if routing, ok := doc["routing"].(map[string]any); ok {
		payloads, _ = routing["rules"].([]any)
	} else {
		payloads, _ = doc["rules"].([]any)
	}
	for _, raw := range payloads {
		rule, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		// The gateway takes the rule's own scope when it names any
		// dimension, and the row's scope otherwise (policy.Compile).
		applies := rowScoped
		if ruleScope := scopeOf(rule); scoped(ruleScope) {
			applies = scopedTo(ruleScope, caller)
		}
		if !applies {
			continue
		}
		targets, _ := rule["targets"].([]any)
		for _, t := range targets {
			if target, ok := t.(map[string]any); ok {
				provider, _ := target["provider"].(string)
				set.AdmitProvider(strings.TrimSpace(provider))
			}
		}
	}
}

// scopeOf is the scope object of a rule or a row: its "scope" object, or
// the document itself when it has none (the gateway's parseScope).
func scopeOf(doc map[string]any) map[string]any {
	if scope, ok := doc["scope"].(map[string]any); ok && len(scope) > 0 {
		return scope
	}
	return doc
}

// scopeDimensions are the scope lists the gateway counts as a rule's own
// scope (policy.Scope.specificity).
var scopeDimensions = []string{"providers", "models", "project_ids", "team_ids", "agent_ids", "user_ids"}

// scoped reports a scope that names at least one dimension.
func scoped(scope map[string]any) bool {
	for _, key := range scopeDimensions {
		if list, ok := scope[key].([]any); ok && len(list) > 0 {
			return true
		}
	}
	return false
}

// scopedTo reports whether a scope admits caller by its project_ids. No
// project_ids admits every project; the other dimensions are ignored, which
// can only admit more.
func scopedTo(scope map[string]any, caller objectids.ProjectID) bool {
	projects, ok := guardrailProjects(map[string]any{"scope": scope})
	if !ok {
		// One entry that is not a project GUID rejects the row in the gateway,
		// so the rule runs for nobody.
		return false
	}
	if len(projects) == 0 {
		return true
	}
	return slices.Contains(projects, caller)
}
