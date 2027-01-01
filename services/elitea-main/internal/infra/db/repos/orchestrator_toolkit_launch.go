package repos

// The launch of a toolkit from a chat (ADR-0080): a child with this one toolkit.
// Main derives its ids and its definition, so nothing is saved in the project.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
	chatdiscoveryapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/chatdiscovery"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/foldervisibility"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/safety"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/chatdiscovery"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/discoveryclearance"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/guardrails"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/toolkitlaunch"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
)

// WithCredentialScope makes the launch of a toolkit possible: the state of its
// settings covers the credentials that they name. Without it no toolkit starts.
func (r *OrchestratorCapabilitiesRepository) WithCredentialScope(credentials CredentialScope) *OrchestratorCapabilitiesRepository {
	if r != nil {
		r.credentials = credentials
	}
	return r
}

// toolkitLaunches finds a toolkit that one person may start, and its definition.
// Everything that other stores answer is read before the transaction.
type toolkitLaunches struct {
	find             findableToolkits
	project          objectids.ProjectID
	personal, public objectids.ProjectID
}

func newToolkitLaunches(
	ctx context.Context, rules *chatdiscoveryapp.ToolkitRules, credentials CredentialScope, schema string,
	project objectids.ProjectID, person objectids.UserID, access foldervisibility.Access, mode chatdiscovery.Mode,
) (toolkitLaunches, error) {
	launches := toolkitLaunches{project: project}
	if credentials == nil {
		return launches, nil
	}
	launches.find = findToolkits(ctx, rules, schema, project, access, mode)
	if !launches.find.rule.Active() {
		return launches, nil
	}
	var err error
	if launches.personal, err = personalCredentialProject(ctx, credentials, person); err != nil {
		return launches, fmt.Errorf("find the credentials of the person who starts a toolkit: %w", err)
	}
	if launches.public, err = credentials.PublicProjectID(ctx); err != nil {
		return launches, fmt.Errorf("find the shared credentials for a toolkit: %w", err)
	}
	return launches, nil
}

// startableToolkit is a toolkit as it is now.
type startableToolkit struct {
	definition toolkitlaunch.Definition
	settings   map[string]any
	meta       map[string]any
}

// read answers the toolkit, or false when the person's chat cannot find it.
func (l toolkitLaunches) read(ctx context.Context, sql sqlExecutor, id objectids.ToolkitID) (startableToolkit, bool, error) {
	found, err := l.find.list(ctx, sql)
	if err != nil {
		return startableToolkit{}, false, err
	}
	for _, toolkit := range found {
		if toolkit.id != id {
			continue
		}
		stored := storedToolkit{id: id, kind: toolkit.Type, name: toolkit.Name}
		started := startableToolkit{}
		var settings, meta []byte
		if err := sql.QueryRow(ctx, fmt.Sprintf(
			`SELECT COALESCE(settings, '{}'::jsonb), COALESCE(meta, '{}'::jsonb) FROM %s.elitea_tools WHERE id = $1`, l.find.schema), id).
			Scan(&settings, &meta); errors.Is(err, pgx.ErrNoRows) {
			return startableToolkit{}, false, nil
		} else if err != nil {
			return startableToolkit{}, false, fmt.Errorf("read the toolkit to start: %w", err)
		}
		if err := json.Unmarshal(settings, &stored.settings); err != nil {
			return startableToolkit{}, false, fmt.Errorf("read the settings of the toolkit to start: %w", err)
		}
		_ = json.Unmarshal(meta, &started.meta) // another shape reads as none, as in the list
		fingerprint, _, err := toolkitStateReader{
			sql: sql, project: l.project,
			personal: func() (objectids.ProjectID, error) { return l.personal, nil },
			public:   func() (objectids.ProjectID, error) { return l.public, nil },
		}.fingerprint(ctx, stored, l.find.rule.BlockedTools(toolkit.Type))
		if err != nil {
			return startableToolkit{}, false, err
		}
		started.settings = stored.settings
		started.definition = toolkitlaunch.Definition{
			ToolkitID: id, Type: toolkit.Type, Name: toolkit.Name, Tools: toolkit.Tools, SettingsSHA256: fingerprint,
		}
		return started, true, nil
	}
	return startableToolkit{}, false, nil
}

// toolkitLaunchNotReady refuses while the table of frozen definitions still has
// numbers for ids: the derived ids of a toolkit are GUIDs and do not fit.
func toolkitLaunchNotReady(ctx context.Context, sql pgxQueryer) (*agentexecutionapp.AdmitDelegatedLaunchOutcome, error) {
	var kind string
	if err := sql.QueryRow(ctx, `
SELECT format_type(atttypid, atttypmod) FROM pg_attribute
WHERE attrelid = 'elitea_runtime.execution_captured_definitions'::regclass AND attname = 'application_id' AND NOT attisdropped`).
		Scan(&kind); err != nil {
		return nil, fmt.Errorf("read the type of the ids of frozen definitions: %w", err)
	}
	if kind == "uuid" {
		return nil, nil
	}
	return &agentexecutionapp.AdmitDelegatedLaunchOutcome{
		RefusalCode: agentexecutionapp.LaunchRefusalToolkitNotReady,
		RefusalMessage: "Starting a toolkit is not available yet on this installation. " +
			"Do not try again: answer with what you have, or tell the person to add the toolkit to the conversation.",
	}, nil
}

// toolkitTarget is a toolkit. One that the chat cannot find, for whatever reason,
// is "not found", also when it was stopped a moment ago.
func (r *OrchestratorCapabilitiesRepository) toolkitTarget(
	ctx context.Context, tx sqlExecutor, in launchTargetRequest,
) (launchTarget, *agentexecutionapp.AdmitDelegatedLaunchOutcome, error) {
	// A toolkit has no version, and only a launch with a receipt is kept as it was
	// started.
	if in.VersionID.Valid() || !in.hasReceipt {
		return launchTarget{}, nil, agentexecutionapp.ErrCapabilityNotFound
	}
	started, ok, err := in.toolkits.read(ctx, tx, objectids.ToolkitID(in.ID))
	if err != nil {
		return launchTarget{}, nil, err
	}
	if !ok {
		return launchTarget{}, nil, agentexecutionapp.ErrCapabilityNotFound
	}
	definition := started.definition
	refused, err := r.fenceLaunch(ctx, tx, safety.Subject{ProjectID: in.ProjectID, ToolkitType: definition.Type})
	if err != nil {
		return launchTarget{}, nil, err
	}
	if refused != nil {
		return launchTarget{}, nil, agentexecutionapp.ErrCapabilityNotFound
	}
	if changed, err := startedWithOtherSettings(ctx, tx, in.AdmitDelegatedLaunchRequest, definition); err != nil {
		return launchTarget{}, nil, err
	} else if changed {
		return launchTarget{}, &agentexecutionapp.AdmitDelegatedLaunchOutcome{
			RefusalCode: agentexecutionapp.LaunchRefusalToolkitChanged,
			RefusalMessage: "The settings of this toolkit changed after it was started, so this call did not go on. " +
				"If the task is still needed, start the toolkit again: the person is then asked again.",
		}, nil
	}
	encoded, err := definition.Encode()
	if err != nil {
		return launchTarget{}, nil, fmt.Errorf("write the definition of a started toolkit: %w", err)
	}
	return launchTarget{
		applicationID: toolkitlaunch.ApplicationID(definition.ToolkitID), versionID: definition.VersionID(),
		kind: toolkitlaunch.Kind, name: definition.Name, definition: encoded,
		toolkitTypes: []string{guardrails.CanonicalKey(definition.Type)},
	}, nil, nil
}

// startedWithOtherSettings reports that this call already started the toolkit, in
// this turn or before a pause of it, when its settings were others.
func startedWithOtherSettings(
	ctx context.Context, tx sqlExecutor, req agentexecutionapp.AdmitDelegatedLaunchRequest, definition toolkitlaunch.Definition,
) (bool, error) {
	var changed bool
	if err := tx.QueryRow(ctx, `
SELECT EXISTS (
  SELECT 1
  FROM elitea_runtime.agent_execution_jobs AS current_run
  JOIN elitea_runtime.agent_execution_jobs AS run
    ON run.client_stream_id = current_run.client_stream_id
  JOIN elitea_runtime.execution_delegated_launches AS launch
    ON launch.execution_id = run.execution_id AND launch.generation = run.generation
  WHERE current_run.execution_id = $1 AND current_run.generation = $2
    AND launch.resource_project_id = $3 AND launch.kind = $4 AND launch.application_id = $5 AND launch.version_id <> $6
    AND launch.call_id = $7 AND launch.batch_event_id = $8 AND launch.ordinal = $9)`,
		strings.TrimSpace(req.ParentExecutionID), int64(req.ParentGeneration), req.ProjectID, toolkitlaunch.Kind,
		toolkitlaunch.ApplicationID(definition.ToolkitID), definition.VersionID(),
		req.CallID, req.BatchEventID, int32(req.Ordinal)).Scan(&changed); err != nil {
		return false, fmt.Errorf("read the earlier start of a toolkit: %w", err)
	}
	return changed, nil
}

// startedToolkitDefinition reads the definition that a run froze for a toolkit it
// started. It answers false when the version is no started toolkit of the run.
func startedToolkitDefinition(
	ctx context.Context, sql sqlExecutor, executionID string, generation uint64, version objectids.ApplicationVersionID,
) (toolkitlaunch.Definition, delegatedToolkitReceipt, bool, error) {
	// The receipt is read alone first: before the switch to GUIDs the ids of the
	// two tables have different types, and there is no such receipt then.
	var receipt delegatedToolkitReceipt
	err := sql.QueryRow(ctx, `
SELECT resource_project_id, actor_id, application_id, definition_sha256
FROM elitea_runtime.execution_delegated_launches
WHERE execution_id = $1 AND generation = $2 AND version_id = $3 AND kind = $4 AND state = 'admitted'
ORDER BY admitted_at DESC
LIMIT 1`, executionID, int64(generation), version, toolkitlaunch.Kind).
		Scan(&receipt.project, &receipt.actor, &receipt.application, &receipt.definitionSHA256)
	if errors.Is(err, pgx.ErrNoRows) {
		return toolkitlaunch.Definition{}, receipt, false, nil
	}
	if err != nil {
		return toolkitlaunch.Definition{}, receipt, false, fmt.Errorf("read the receipt of a started toolkit: %w", err)
	}
	var raw []byte
	if err := sql.QueryRow(ctx, `
SELECT definition_bytes FROM elitea_runtime.execution_captured_definitions
WHERE resource_project_id = $1 AND application_id = $2 AND version_id = $3 AND definition_sha256 = $4`,
		receipt.project, receipt.application, version, receipt.definitionSHA256).Scan(&raw); err != nil {
		return toolkitlaunch.Definition{}, receipt, false, fmt.Errorf("read the definition of a started toolkit: %w", err)
	}
	definition, err := toolkitlaunch.Decode(raw)
	return definition, receipt, err == nil, err
}

type delegatedToolkitReceipt struct {
	project          objectids.ProjectID
	actor            objectids.UserID
	application      objectids.ApplicationID
	definitionSHA256 string
}

// StartedToolkits answers the worker's read of a toolkit that its run started.
type StartedToolkits struct {
	pool        *pgxpool.Pool
	rules       *chatdiscoveryapp.ToolkitRules
	credentials CredentialScope
}

// NewStartedToolkits builds the reader. Without rules or credentials no toolkit
// was ever started, and it is nil.
func NewStartedToolkits(pool *pgxpool.Pool, rules *chatdiscoveryapp.ToolkitRules, credentials CredentialScope) *StartedToolkits {
	if pool == nil || rules == nil || credentials == nil {
		return nil
	}
	return &StartedToolkits{pool: pool, rules: rules, credentials: credentials}
}

// ReadStartedToolkit answers the agent with the one toolkit, with the stored
// settings as they are now. It answers false when the pair is no toolkit that the
// claimed run started, and storage.ErrContentNotFound when the run may not start
// it any more or the settings are not those that it was started with.
func (s *StartedToolkits) ReadStartedToolkit(
	ctx context.Context, claim storage.ContentClaim, project objectids.ProjectID, actor objectids.UserID,
	application objectids.ApplicationID, version objectids.ApplicationVersionID,
) (storage.StartedToolkit, bool, error) {
	sql := pgxExecutor{queryer: s.pool}
	definition, receipt, ok, err := startedToolkitDefinition(ctx, sql, claim.ExecutionID, claim.Generation, version)
	if err != nil || !ok {
		return storage.StartedToolkit{}, false, err
	}
	if receipt.project != project || receipt.actor != actor || receipt.application != application {
		return storage.StartedToolkit{}, true, storage.ErrContentNotFound
	}
	schema, err := currentProjectSchema(project)
	if err != nil {
		return storage.StartedToolkit{}, true, err
	}
	// The worker's call carries no person, so the folders are read for the actor.
	folders := &OrchestratorCapabilitiesRepository{pool: s.pool}
	access, err := folders.resolveAccess(ctx, schema, actor)
	if errors.Is(err, foldervisibility.ErrIdentity) {
		return storage.StartedToolkit{}, true, storage.ErrContentNotFound
	}
	if err != nil {
		return storage.StartedToolkit{}, true, err
	}
	launches, err := newToolkitLaunches(auth.ContextWithRunExecution(ctx, claim.ExecutionID), s.rules, s.credentials,
		schema, project, actor, access, chatdiscovery.ModeGovernedToolkits)
	if err != nil {
		return storage.StartedToolkit{}, true, err
	}
	now, ok, err := launches.read(ctx, sql, definition.ToolkitID)
	if err != nil {
		return storage.StartedToolkit{}, true, err
	}
	if !ok || now.definition.SettingsSHA256 != definition.SettingsSHA256 {
		return storage.StartedToolkit{}, true, storage.ErrContentNotFound
	}
	runnable, err := definition.Runnable(now.settings, now.meta)
	if err != nil {
		return storage.StartedToolkit{}, true, fmt.Errorf("write the started toolkit: %w", err)
	}
	return storage.StartedToolkit{VersionDetails: runnable, DefinitionSHA256: receipt.definitionSHA256}, true, nil
}

var _ storage.StartedToolkitReader = (*StartedToolkits)(nil)

// startedToolkit is the item of a call that a started toolkit makes: the toolkit
// itself, so the answers of the person for it count.
func (s *DiscoveryClearanceStore) startedToolkit(
	ctx context.Context, turn discoveryTurn, call storage.DiscoveryClearanceCall, version objectids.ApplicationVersionID,
	policy guardrails.Policy,
) (discoveryItem, bool, error) {
	item := discoveryItem{kind: discoveryclearance.KindPlatform, toolkitType: call.ToolkitType}
	definition, receipt, ok, err := startedToolkitDefinition(ctx, pgxExecutor{queryer: s.pool}, call.ExecutionID, call.Generation, version)
	if err != nil || !ok {
		return item, false, err
	}
	if call.PlatformTool || call.ToolkitName != definition.Name || receipt.project != turn.project {
		return item, true, nil
	}
	stored, err := scanStoredToolkits(s.pool.Query(ctx, fmt.Sprintf(`
SELECT id, type, COALESCE(name, ''), COALESCE(settings, '{}'::jsonb), '[]'::jsonb
FROM %s.elitea_tools WHERE id = $1`, turn.schema), definition.ToolkitID))
	if err != nil || len(stored) != 1 {
		return item, true, err
	}
	item.kind, item.toolkitID, item.toolkitType = discoveryclearance.KindToolkit, stored[0].id, stored[0].kind
	item.settings = stored[0].settings
	for _, tool := range definition.Tools {
		item.linkSelection = append(item.linkSelection, tool)
	}
	item.toolkitFingerprint, item.signIn, err = s.toolkitFingerprint(ctx, turn, stored[0], policy)
	item.fingerprint = item.toolkitFingerprint
	return item, true, err
}
