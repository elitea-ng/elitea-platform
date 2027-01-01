package repos

// What Main knows about one call of a tool that the model found itself
// (ADR-0080, issue 5040), read at the moment of the call: the turn and the person
// who started it, the toolkit among Main's own attachments, the state of its
// settings and credentials, and the rules of the administrators. Nothing here
// trusts the worker for more than the name of the call.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/connectorapproval"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/safety"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/discoveryclearance"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/guardrails"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/toolcategory"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/toolkitaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
)

// DiscoveryClearanceWorld are the live reads behind a call that are not rows of
// the project. All but Connectors are required.
type DiscoveryClearanceWorld struct {
	// Guardrails is the blocked and the marked tools of the administrators.
	Guardrails func(ctx context.Context) (guardrails.Policy, error)
	// Suspensions is the kill switch.
	Suspensions func(ctx context.Context) ([]safety.Suspension, error)
	// MayUse: the person holds discoveryclearance.UsePermission in the project now.
	MayUse func(ctx context.Context, projectID objectids.ProjectID, person objectids.UserID) (bool, error)
	// Scope finds the project that holds a person's own credentials, and the
	// project whose shared credentials every project can use.
	Scope interface {
		PersonalProjectID(ctx context.Context, userID objectids.UserID) (objectids.ProjectID, error)
		PublicProjectID(ctx context.Context) (objectids.ProjectID, error)
	}
	// Connectors holds the categories of the approved tools of MCP servers.
	Connectors connectorapproval.ProjectViewer
}

func (w DiscoveryClearanceWorld) valid() bool {
	return w.Guardrails != nil && w.Suspensions != nil && w.MayUse != nil && w.Scope != nil
}

// discoveryTurn is the turn that a call belongs to.
type discoveryTurn struct {
	conversationTurn
	schema   string
	response string
	// person is who wrote the question of the turn. It is not valid for a turn
	// that no person started.
	person objectids.UserID
}

// discoveryTurnOf finds the turn of a running execution: the conversation that
// Main admitted it for, the answer it writes, and the author of the question.
// The answer keeps its id while a paused turn goes on; the execution does not.
func discoveryTurnOf(ctx context.Context, pool *pgxpool.Pool, executionID string, generation uint64) (discoveryTurn, error) {
	lineage, err := executionConversationOf(ctx, pool, executionID, int64(generation))
	if err != nil {
		return discoveryTurn{}, err
	}
	if lineage.conversation.IsZero() {
		return discoveryTurn{}, storage.ErrContentRejected
	}
	schema, err := currentProjectSchema(lineage.project)
	if err != nil {
		return discoveryTurn{}, err
	}
	turn := discoveryTurn{conversationTurn: lineage, schema: schema}
	var person string
	err = pool.QueryRow(ctx, fmt.Sprintf(`
SELECT response.id::text,
       CASE WHEN author.entity_name = 'user' THEN COALESCE(author.entity_meta ->> 'id', '') ELSE '' END
FROM %[1]s.chat_message_group AS response
JOIN %[1]s.chat_message_group AS question
  ON question.id = response.reply_to_id AND question.conversation_id = response.conversation_id
JOIN %[1]s.chat_participants AS author ON author.id = question.author_participant_id
WHERE response.conversation_id = $1 AND response.task_id = $2
ORDER BY response.created_at DESC
LIMIT 1`, schema), lineage.conversation, lineage.root).Scan(&turn.response, &person)
	if errors.Is(err, pgx.ErrNoRows) {
		return discoveryTurn{}, storage.ErrContentRejected
	}
	if err != nil {
		return discoveryTurn{}, fmt.Errorf("read the turn of a found tool: %w", err)
	}
	turn.person, _ = objectids.Param[objectids.UserID](person)
	return turn, nil
}

// discoveryItem is the toolkit, and the agent or pipeline, of a call.
type discoveryItem struct {
	kind        discoveryclearance.Kind
	toolkitID   objectids.ToolkitID
	versionID   objectids.ApplicationVersionID
	application objectids.ApplicationID
	toolkitType string
	settings    map[string]any
	// linkSelection is the selection on the link to the agent version, if any.
	linkSelection []any
	// fingerprint is the state that an allow or a deny covers, and
	// toolkitFingerprint the state that a consent covers.
	fingerprint, toolkitFingerprint string
	// signIn is the name of the person's own credential that the toolkit uses,
	// or empty.
	signIn string
}

func (i discoveryItem) resolved() bool { return i.toolkitID.Valid() }

type storedToolkit struct {
	id       objectids.ToolkitID
	kind     string
	name     string
	settings map[string]any
	// linkSelection is the selection of tools on the link to an agent version, as
	// stored. It is part of what the agent can do.
	linkSelection []byte
}

func scanStoredToolkits(rows pgx.Rows, err error) ([]storedToolkit, error) {
	if err != nil {
		return nil, fmt.Errorf("read the toolkits of a found tool: %w", err)
	}
	defer rows.Close()
	var found []storedToolkit
	for rows.Next() {
		var toolkit storedToolkit
		var raw []byte
		if err := rows.Scan(&toolkit.id, &toolkit.kind, &toolkit.name, &raw, &toolkit.linkSelection); err != nil {
			return nil, fmt.Errorf("read the toolkits of a found tool: %w", err)
		}
		if err := json.Unmarshal(raw, &toolkit.settings); err != nil {
			return nil, fmt.Errorf("read the settings of a found toolkit: %w", err)
		}
		found = append(found, toolkit)
	}
	return found, rows.Err()
}

// itemOf finds what a call is about, among the toolkits of the agent version
// that makes the call, or else among the toolkits of the conversation. A name
// that no toolkit has, or that two have, is answered as unresolved.
func (s *DiscoveryClearanceStore) itemOf(
	ctx context.Context, turn discoveryTurn, call storage.DiscoveryClearanceCall, policy guardrails.Policy,
) (discoveryItem, error) {
	item := discoveryItem{kind: discoveryclearance.KindPlatform, toolkitType: call.ToolkitType}
	version, hasVersion := objectids.Param[objectids.ApplicationVersionID](call.AgentVersionID)
	if call.AgentVersionID != "" && !hasVersion {
		return item, nil
	}
	var all []storedToolkit
	var err error
	if hasVersion {
		if err := s.pool.QueryRow(ctx, fmt.Sprintf(
			`SELECT application_id FROM %s.application_versions WHERE id = $1`, turn.schema), version).
			Scan(&item.application); errors.Is(err, pgx.ErrNoRows) {
			return item, nil
		} else if err != nil {
			return item, fmt.Errorf("read the version of a found agent: %w", err)
		}
		all, err = scanStoredToolkits(s.pool.Query(ctx, fmt.Sprintf(`
SELECT tool.id, tool.type, COALESCE(tool.name, ''), COALESCE(tool.settings, '{}'::jsonb), COALESCE(mapping.selected_tools, '[]'::jsonb)
FROM %[1]s.entity_tool_mapping AS mapping
JOIN %[1]s.elitea_tools AS tool ON tool.id = mapping.tool_id
WHERE mapping.entity_version_id = $1 AND mapping.entity_type IN ('agent', 'application')
ORDER BY tool.id`, turn.schema), version))
	} else {
		all, err = scanStoredToolkits(s.pool.Query(ctx, fmt.Sprintf(`
SELECT tool.id, tool.type, COALESCE(tool.name, ''), COALESCE(tool.settings, '{}'::jsonb), '[]'::jsonb
FROM %[1]s.chat_participant_mapping AS mapping
JOIN %[1]s.chat_participants AS participant
  ON participant.id = mapping.participant_id AND participant.entity_name = 'toolkit'
JOIN %[1]s.elitea_tools AS tool ON tool.id::text = participant.entity_meta ->> 'id'
WHERE mapping.conversation_id = $1 AND participant.entity_meta ->> 'project_id' = $2
ORDER BY tool.id`, turn.schema), turn.conversation, turn.project.String()))
	}
	if err != nil {
		return item, err
	}
	matched := slices.DeleteFunc(slices.Clone(all), func(toolkit storedToolkit) bool {
		return call.PlatformTool || call.ToolkitName == "" || toolkit.name != call.ToolkitName
	})
	if len(matched) != 1 {
		return item, nil
	}
	item.kind, item.toolkitID, item.toolkitType = discoveryclearance.KindToolkit, matched[0].id, matched[0].kind
	item.settings = matched[0].settings
	_ = json.Unmarshal(matched[0].linkSelection, &item.linkSelection) // another shape selects nothing
	if item.toolkitFingerprint, item.signIn, err = s.toolkitFingerprint(ctx, turn, matched[0], policy); err != nil {
		return item, err
	}
	item.fingerprint = item.toolkitFingerprint
	if hasVersion {
		item.kind, item.versionID = discoveryclearance.KindAgent, version
		item.fingerprint, err = s.agentFingerprint(ctx, turn, version, all, policy)
	}
	return item, err
}

// toolkitFingerprint is the state that a yes for a toolkit is given for, and the
// name of the person's own sign-in that the toolkit uses.
func (s *DiscoveryClearanceStore) toolkitFingerprint(
	ctx context.Context, turn discoveryTurn, toolkit storedToolkit, policy guardrails.Policy,
) (string, string, error) {
	state := discoveryclearance.ToolkitState{
		ToolkitID: toolkit.id.String(), Type: toolkit.kind, Settings: toolkit.settings,
		BlockedTools: policy.Runtime().BlockedTools[guardrails.CanonicalKey(toolkit.kind)],
	}
	signIn := ""
	for _, reference := range discoveryclearance.References(toolkit.settings) {
		credential, err := s.credential(ctx, turn, reference)
		if err != nil {
			return "", "", err
		}
		if credential.Own && signIn == "" {
			signIn = credential.label
		}
		state.Credentials = append(state.Credentials, credential.Credential)
	}
	fingerprint, err := discoveryclearance.Fingerprint(state)
	return fingerprint, signIn, err
}

type namedCredential struct {
	discoveryclearance.Credential
	label string
}

// credential resolves a name of the settings as a run does
// (application/configurations): the person's own project, or the project of the
// chat, and then a shared one of the public project.
func (s *DiscoveryClearanceStore) credential(
	ctx context.Context, turn discoveryTurn, reference discoveryclearance.Reference,
) (namedCredential, error) {
	home := turn.project
	if reference.Own {
		if !turn.person.Valid() {
			return namedCredential{}, storage.ErrContentRejected
		}
		personal, err := s.world.Scope.PersonalProjectID(ctx, turn.person)
		if err != nil && !errors.Is(err, ErrCurrentPersonalProjectNotFound) {
			return namedCredential{}, err
		}
		home = personal
	}
	found := namedCredential{Credential: discoveryclearance.Credential{Title: reference.Title}}
	if home.Valid() {
		ok, err := s.readCredential(ctx, home, reference.Title, false, &found)
		if err != nil || ok {
			found.Own = ok && reference.Own
			return found, err
		}
	}
	public, err := s.world.Scope.PublicProjectID(ctx)
	if err != nil {
		return found, err
	}
	if public != home {
		_, err = s.readCredential(ctx, public, reference.Title, true, &found)
	}
	return found, err
}

func (s *DiscoveryClearanceStore) readCredential(
	ctx context.Context, projectID objectids.ProjectID, title string, sharedOnly bool, into *namedCredential,
) (bool, error) {
	schema, err := currentProjectSchema(projectID)
	if err != nil {
		return false, err
	}
	err = s.pool.QueryRow(ctx, fmt.Sprintf(`
SELECT id::text, COALESCE(updated_at::text, ''), COALESCE(NULLIF(label, ''), elitea_title)
FROM %s.configuration
WHERE elitea_title = $1 AND (NOT $2 OR shared)
ORDER BY id LIMIT 1`, schema), title, sharedOnly).Scan(&into.ID, &into.UpdatedAt, &into.label)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read the credential of a found toolkit: %w", err)
	}
	return true, nil
}

// agentFingerprint is the state that a yes for an agent or a pipeline is given
// for. A version can be edited in place and has no time of its last change, so
// the stored row itself is part of it, with its variables and its toolkits.
func (s *DiscoveryClearanceStore) agentFingerprint(
	ctx context.Context, turn discoveryTurn, version objectids.ApplicationVersionID, toolkits []storedToolkit,
	policy guardrails.Policy,
) (string, error) {
	state := discoveryclearance.AgentState{VersionID: version.String()}
	if err := s.pool.QueryRow(ctx, fmt.Sprintf(`
SELECT encode(sha256(convert_to(to_jsonb(version)::text || COALESCE((
         SELECT jsonb_agg(jsonb_build_array(variable.name, variable.value) ORDER BY variable.name)::text
         FROM %[1]s.application_variables AS variable WHERE variable.application_version_id = version.id), ''), 'UTF8')), 'hex')
FROM %[1]s.application_versions AS version WHERE version.id = $1`, turn.schema), version).Scan(&state.Content); err != nil {
		return "", fmt.Errorf("read the state of a found agent: %w", err)
	}
	for _, toolkit := range toolkits {
		fingerprint, _, err := s.toolkitFingerprint(ctx, turn, toolkit, policy)
		if err != nil {
			return "", err
		}
		state.Toolkits = append(state.Toolkits, fingerprint+" "+toolkit.name+" "+string(toolkit.linkSelection))
	}
	return discoveryclearance.Fingerprint(state)
}

// factsOf collects what is true about the call now, without the answers of the
// person, which are read in the transaction.
func (s *DiscoveryClearanceStore) factsOf(
	ctx context.Context, turn discoveryTurn, call storage.DiscoveryClearanceCall,
) (discoveryItem, discoveryclearance.Facts, error) {
	policy, err := s.world.Guardrails(ctx)
	if err != nil {
		return discoveryItem{}, discoveryclearance.Facts{}, fmt.Errorf("read the guardrails: %w", err)
	}
	suspended, err := s.world.Suspensions(ctx)
	if err != nil {
		return discoveryItem{}, discoveryclearance.Facts{}, fmt.Errorf("read the suspensions: %w", err)
	}
	mayUse := false
	if turn.person.Valid() {
		if mayUse, err = s.world.MayUse(ctx, turn.project, turn.person); err != nil {
			return discoveryItem{}, discoveryclearance.Facts{}, fmt.Errorf("read the permission of the person: %w", err)
		}
	}
	item, err := s.itemOf(ctx, turn, call, policy)
	if err != nil {
		return item, discoveryclearance.Facts{}, err
	}
	facts := discoveryclearance.Facts{
		Kind:     item.kind,
		Category: toolcategory.Of(item.toolkitType, call.ToolName),
		Declared: toolcategory.Declared(item.toolkitType, call.ToolName),
		MayUse:   mayUse,
		Suspended: safety.CheckSnapshot(suspended, safety.Subject{
			ProjectID: turn.project, ApplicationID: item.application, ToolkitType: item.toolkitType,
		}) != nil,
		Blocked: policy.ToolkitBlocked(item.toolkitType) || policy.ToolBlocked(item.toolkitType, call.ToolName),
		Offered: offered(item.settings["selected_tools"], call.ToolName) && offered(item.linkSelection, call.ToolName) &&
			!toolkitaccess.Withholds(item.toolkitType, item.settings, call.ToolName),
		// A send or a delete of the contract asks every time, also when the worker
		// does not say so.
		AlwaysAsk:      call.AlwaysAsk || toolkitaccess.AlwaysAsks(item.toolkitType, call.ToolName),
		PersonalSignIn: item.signIn != "",
		// A tool of the platform itself has no toolkit to find. Any other name
		// that Main cannot find is asked on every call.
		Unresolved: !item.resolved() && !call.PlatformTool,
	}
	if _, marked := policy.SensitiveMatch(call.ToolName, item.toolkitType, call.ToolkitName); marked {
		facts.AlwaysAsk = true
	}
	return item, facts, s.pinnedCategory(ctx, turn, item, call.ToolName, &facts)
}

// offered: an empty selection, or none, offers every tool, as it does for a run.
func offered(selection any, tool string) bool {
	selected, _ := selection.([]any)
	if len(selected) == 0 {
		return true
	}
	return slices.ContainsFunc(selected, func(entry any) bool {
		name, _ := entry.(string)
		return name != "" && toolcategory.CanonicalKey(name) == toolcategory.CanonicalKey(tool)
	})
}

// pinnedCategory gives a tool of an approved MCP server the category that was
// approved with it, when the contract declares none.
func (s *DiscoveryClearanceStore) pinnedCategory(
	ctx context.Context, turn discoveryTurn, item discoveryItem, tool string, facts *discoveryclearance.Facts,
) error {
	if facts.Declared || s.world.Connectors == nil || !item.resolved() {
		return nil
	}
	view, err := s.world.Connectors.ForProject(ctx, turn.project, false)
	if err != nil {
		return fmt.Errorf("read the approved connectors: %w", err)
	}
	// The start of the run already left out a server that is not approved.
	for _, pin := range view.Decide(item.toolkitType, item.settings).Pins {
		if category, ok := toolcategory.Parse(string(pin.Category)); ok && pin.Name == tool {
			facts.Category, facts.Declared = category, true
		}
	}
	return nil
}
