package storage

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/dbaction"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/safety"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/agentlifecycle"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/pipelinelimits"
)

const (
	// RuntimeApplicationVersionSchemaVersion is the exact discriminator the
	// worker compares before it will read the body at all
	// (APPLICATION_VERSION_SCHEMA,
	// services/elitea-worker-rust/src/transport/runtime_context.rs:36,554).
	RuntimeApplicationVersionSchemaVersion = "elitea.runtime.application-version.v1"

	// maxRuntimeApplicationVersionResponseBytes is the worker's own ceiling,
	// restated here so this side REFUSES rather than sends a body the client
	// will reject after buffering it. The client's configuration cannot be
	// larger than this: `RuntimeContextConfig::validate` rejects a
	// `max_application_response_bytes` above MAX_APPLICATION_VERSION_BYTES
	// (1 MiB, runtime_context.rs:40,94), and bootstrap.rs:212 sets exactly
	// that constant. This version-document bound remains 1 MiB even when an
	// agent input permits a larger conversation history.
	maxRuntimeApplicationVersionResponseBytes = 1024 * 1024

	runtimeContextStageNestedVersionRead   = "nested_version_read"
	runtimeContextStageNestedVersionFreeze = "nested_version_freeze"
)

// CurrentApplicationVersionRecord is one saved application version exactly as
// the tenant schema holds it, before the freeze. VersionDetails carries the
// same projection the interactive start path resolves for the parent agent.
type CurrentApplicationVersionRecord struct {
	ApplicationID  objectids.ApplicationID
	VersionID      objectids.ApplicationVersionID
	VersionDetails json.RawMessage
}

// CurrentApplicationVersionSource reads one exact application version from the
// tenant schema of the project the CLAIM selected. Implementations must not
// accept a project from the request: the caller passes the authorized one.
type CurrentApplicationVersionSource interface {
	ReadCurrentApplicationVersion(
		ctx context.Context,
		projectID objectids.ProjectID,
		applicationID objectids.ApplicationID,
		versionID objectids.ApplicationVersionID,
	) (CurrentApplicationVersionRecord, error)
}

// RuntimeApplicationVersionContext is the wire document. Its fields are the
// versioned fields defined by application-version.schema.json. Deploy the
// compatible Worker before adding a response field to this strict envelope.
type RuntimeApplicationVersionContext struct {
	SchemaVersion          string                         `json:"schema_version"`
	ProjectID              objectids.ProjectID            `json:"project_id"`
	ApplicationID          objectids.ApplicationID        `json:"application_id"`
	VersionID              objectids.ApplicationVersionID `json:"version_id"`
	VersionDetails         json.RawMessage                `json:"version_details"`
	FrozenDefinitionSHA256 string                         `json:"frozen_definition_sha256,omitempty"`
	// DataClasses are the child's declared data classes (its agent registry
	// row; ADR-0044 decision 3): the worker narrows a delegation to them.
	// Omitted when it declares none, so such a response is unchanged.
	DataClasses []string `json:"data_classes,omitempty"`
}

// ApplicationDataClassReader reads the declared data classes of one agent's
// registry row. No row is none.
type ApplicationDataClassReader interface {
	AgentDataClasses(ctx context.Context, projectID objectids.ProjectID, applicationID objectids.ApplicationID) ([]string, error)
}

// AgentRuntimeContextAuthorizer applies every check RuntimeContextAuthorizer
// does — workload certificate, session, claim, generation, desired state,
// fence — and additionally requires the claimed execution to be an AGENT
// execution.
//
// It is a separate interface rather than a flag because the difference is not
// cosmetic. RuntimeContextAuthorizer admits any live claim, index ingest
// included, which is right for the client-token route both capabilities reach
// and wrong for a route that hands back agent definitions. Taking the narrow
// interface makes the wrong dependency a compile error instead of a comment
// somebody has to remember to believe.
type AgentRuntimeContextAuthorizer interface {
	AuthorizeAgentRuntimeContext(context.Context, ContentClaim) (RuntimeContextAuthorization, error)
}

// CurrentApplicationVersionMaterializer redeems frozen settings after claim authorization.
type CurrentApplicationVersionMaterializer interface {
	MaterializeCurrentApplicationVersion(context.Context, objectids.ProjectID, objectids.UserID, objectids.ApplicationID, objectids.ApplicationVersionID, json.RawMessage) (json.RawMessage, error)
}

// RuntimeApplicationVersionService serves one nested (agent-as-tool) child
// definition to the native runtime, under the same durable claim that already
// authorized the parent turn.
//
// It exists because the worker deliberately has no other way to obtain a child:
// its loader refuses to fall back to the mutable public version endpoint or the
// legacy `X-SECRET` expansion path (runtime_context.rs:328-333). Both halves of
// that contract matter here: the definition is frozen before credentials are
// redeemed, and the claim selects its project. The request cannot select a project.
type RuntimeApplicationVersionService struct {
	materializer      CurrentApplicationVersionMaterializer
	savedChildCapture FrozenSavedChildVersionCapture
	authorizer        AgentRuntimeContextAuthorizer
	versions          CurrentApplicationVersionSource
	freezer           agentexecutionapp.CurrentApplicationVersionFreezer
	dataClasses       ApplicationDataClassReader
	dbActionRules     dbaction.RuleLoader
	suspensions       SuspensionChecker
	startedToolkits   StartedToolkitReader
}

// StartedToolkit is the agent that Main generates for a toolkit which a chat
// started (ADR-0080): its definition with the stored settings of the toolkit, and
// the digest of the definition that the receipt of the launch names.
type StartedToolkit struct {
	VersionDetails   json.RawMessage
	DefinitionSHA256 string
}

// StartedToolkitReader reads it for the run that started it. It answers false for
// a pair that is no started toolkit of the run, and ErrContentNotFound when the
// run may not use it, or when its settings changed since the start.
type StartedToolkitReader interface {
	ReadStartedToolkit(context.Context, ContentClaim, objectids.ProjectID, objectids.UserID, objectids.ApplicationID, objectids.ApplicationVersionID) (StartedToolkit, bool, error)
}

// WithStartedToolkits makes the service answer the toolkits that a run started.
// Without it such a pair is not found.
func (service *RuntimeApplicationVersionService) WithStartedToolkits(reader StartedToolkitReader) *RuntimeApplicationVersionService {
	if service != nil && reader != nil {
		service.startedToolkits = reader
	}
	return service
}

// SuspensionChecker is the kill switch's live check (*safety.Gate).
type SuspensionChecker interface {
	Check(ctx context.Context, subject safety.Subject) error
}

// WithSuspensionGate makes the service refuse a saved agent that a suspension
// covers, with the typed refusal (safety.ErrExecutionSuspended). The worker
// then leaves that sub-agent out and goes on with the rest. A nil gate leaves
// the service as it was.
func (service *RuntimeApplicationVersionService) WithSuspensionGate(gate SuspensionChecker) *RuntimeApplicationVersionService {
	if service != nil && gate != nil {
		service.suspensions = gate
	}
	return service
}

// WithDataClasses makes every served child carry its declared data classes
// (ADR-0044 decision 3). Without it none is served, and the worker narrows on
// toolkits, tools, credentials and hosts only.
func (service *RuntimeApplicationVersionService) WithDataClasses(reader ApplicationDataClassReader) *RuntimeApplicationVersionService {
	if service != nil {
		service.dataClasses = reader
	}
	return service
}

// WithDBActionRules attaches the claim-time DB action rule freezer for saved
// child pipelines containing `type: db` nodes (5e-4). Without it, any saved
// child pipeline declaring a `type: db` node fails closed.
func (service *RuntimeApplicationVersionService) WithDBActionRules(loader dbaction.RuleLoader) *RuntimeApplicationVersionService {
	if service != nil {
		service.dbActionRules = loader
	}
	return service
}

func NewRuntimeApplicationVersionService(
	authorizer AgentRuntimeContextAuthorizer,
	versions CurrentApplicationVersionSource,
	freezer agentexecutionapp.CurrentApplicationVersionFreezer,
	materializer CurrentApplicationVersionMaterializer,
) (*RuntimeApplicationVersionService, error) {
	if authorizer == nil || versions == nil || freezer == nil || materializer == nil {
		return nil, errors.New("runtime application version dependencies are required")
	}
	return &RuntimeApplicationVersionService{
		authorizer:   authorizer,
		versions:     versions,
		freezer:      freezer,
		materializer: materializer,
	}, nil
}

// Resolve materializes one frozen child definition for the claimed execution.
//
// The order is the security boundary: authorize first, and take the project and
// actor ONLY from what the claim resolved. The applicationID/versionID pair is
// the sole thing the request selects, and it selects within that project's
// tenant schema, so a claim cannot reach an agent in a project it does not own.
//
// WHICH claim is the other half of that boundary, and it is why the authorizer
// here is the agent-scoped one. The project bound above is only as narrow as
// the execution that produced it, while the application and version are named
// by the URL — so a live index.ingest.v1 claim, authorized for the same
// project, would otherwise be able to freeze and read any agent version in it.
// A refused capability comes back from the authorizer as ErrContentUnauthorized
// and leaves this route with the same 403 a stale or foreign claim gets; the
// 404 below still means only "the claim was good and the pair was not".
func (service *RuntimeApplicationVersionService) Resolve(
	ctx context.Context,
	claim ContentClaim,
	applicationID objectids.ApplicationID,
	versionID objectids.ApplicationVersionID,
) (RuntimeApplicationVersionContext, error) {
	if service == nil || service.authorizer == nil ||
		service.versions == nil || service.freezer == nil || service.materializer == nil {
		return RuntimeApplicationVersionContext{}, runtimeContextUnavailable(
			runtimeContextStageNestedVersionRead,
		)
	}
	if err := ctx.Err(); err != nil {
		return RuntimeApplicationVersionContext{}, err
	}
	if !applicationID.Valid() ||
		!versionID.Valid() {
		return RuntimeApplicationVersionContext{}, ErrContentNotFound
	}
	authorization, err := service.authorizer.AuthorizeAgentRuntimeContext(ctx, claim)
	if err != nil {
		if contextErr := ctx.Err(); contextErr != nil {
			return RuntimeApplicationVersionContext{}, contextErr
		}
		if errors.Is(err, ErrContentUnauthorized) {
			return RuntimeApplicationVersionContext{}, ErrContentUnauthorized
		}
		return RuntimeApplicationVersionContext{}, runtimeContextUnavailable(
			runtimeContextStageClaimAuthorize,
		)
	}
	if !authorization.ResourceProjectID.Valid() {
		return RuntimeApplicationVersionContext{}, runtimeContextUnavailable(
			runtimeContextStageProjectIdentity,
		)
	}
	actorID, err := objectids.ParseUserID(authorization.ActorID)
	if err != nil || !actorID.Valid() ||
		actorID.String() != authorization.ActorID {
		return RuntimeApplicationVersionContext{}, runtimeContextUnavailable(
			runtimeContextStageExecutionActor,
		)
	}

	// Stopping an agent covers its runs as a sub-agent: the live state, with
	// the gate's bound, before the definition is read.
	if service.suspensions != nil {
		switch err := service.suspensions.Check(ctx, safety.Subject{
			ProjectID: authorization.ResourceProjectID, ApplicationID: applicationID,
		}); {
		case err == nil:
		case errors.Is(err, safety.ErrExecutionSuspended):
			return RuntimeApplicationVersionContext{}, err
		default:
			return RuntimeApplicationVersionContext{}, runtimeContextUnavailable(
				runtimeContextStageNestedVersionRead,
			)
		}
	}
	if service.startedToolkits != nil {
		if answer, ok, err := service.resolveStartedToolkit(
			ctx, claim, authorization.ResourceProjectID, actorID, applicationID, versionID,
		); ok || err != nil {
			return answer, err
		}
	}
	record, frozen, err := freezeSavedApplicationVersion(
		ctx,
		service.versions,
		service.freezer,
		authorization.ResourceProjectID,
		actorID,
		applicationID,
		versionID,
		claim.ExecutionID,
		// A nested child: another agent calls it (#3572).
		true,
	)
	if err != nil {
		if contextErr := ctx.Err(); contextErr != nil {
			return RuntimeApplicationVersionContext{}, contextErr
		}
		if errors.Is(err, ErrContentNotFound) {
			return RuntimeApplicationVersionContext{}, ErrContentNotFound
		}
		var stage *savedApplicationVersionFreezeError
		if errors.As(err, &stage) && stage.read {
			return RuntimeApplicationVersionContext{}, runtimeContextUnavailable(
				runtimeContextStageNestedVersionRead,
			)
		}
		return RuntimeApplicationVersionContext{}, runtimeContextUnavailable(
			runtimeContextStageNestedVersionFreeze,
		)
	}
	// Disabled capture preserves non-snapshot saved-version bytes while still
	// stripping any forged incoming http_action_snapshot or db_action_snapshot.
	// Enabled capture overwrites child HTTP receipts before identity and
	// capture, keeping captured bytes strictly pre-secret and db_action_snapshot-free.
	if service.savedChildCapture != nil {
		frozen, err = FreezeHTTPChildVersion(applicationID, versionID, frozen)
		if err != nil {
			return RuntimeApplicationVersionContext{}, runtimeContextUnavailable(runtimeContextStageNestedVersionFreeze)
		}
	} else {
		frozen, err = stripSavedChildActionSnapshots(frozen)
		if err != nil {
			return RuntimeApplicationVersionContext{}, runtimeContextUnavailable(runtimeContextStageNestedVersionFreeze)
		}
	}
	definitionSHA256, err := runtimeApplicationDefinitionSHA256(
		authorization.ResourceProjectID, applicationID, versionID, frozen,
	)
	if err != nil {
		return RuntimeApplicationVersionContext{}, runtimeContextUnavailable(
			runtimeContextStageNestedVersionFreeze,
		)
	}
	if service.savedChildCapture != nil {
		if err = service.savedChildCapture.CaptureFrozenSavedChildVersion(ctx, claim, applicationID, versionID, definitionSHA256, frozen, record.VersionDetails); err != nil {
			return RuntimeApplicationVersionContext{}, runtimeContextUnavailable(runtimeContextStageNestedVersionFreeze)
		}
	}
	// Freeze db_action_snapshot strictly after pre-secret capture and before
	// claim-bound credential redemption so captured saved-child bytes stay
	// pre-secret and db_action_snapshot-free.
	frozen, err = service.freezeSavedChildDBActionSnapshot(
		ctx,
		authorization.ResourceProjectID,
		actorID,
		applicationID,
		versionID,
		frozen,
	)
	if err != nil {
		if ctx.Err() != nil {
			return RuntimeApplicationVersionContext{}, ctx.Err()
		}
		return RuntimeApplicationVersionContext{}, runtimeContextUnavailable(runtimeContextStageNestedVersionFreeze)
	}
	frozen, err = service.materializer.MaterializeCurrentApplicationVersion(
		ctx,
		authorization.ResourceProjectID,
		actorID,
		applicationID,
		versionID,
		frozen,
	)
	if err != nil {
		if ctx.Err() != nil {
			return RuntimeApplicationVersionContext{}, ctx.Err()
		}
		return RuntimeApplicationVersionContext{}, runtimeContextUnavailable(runtimeContextStageNestedVersionFreeze)
	}
	if len(frozen) == 0 || !json.Valid(frozen) {
		return RuntimeApplicationVersionContext{}, runtimeContextUnavailable(
			runtimeContextStageNestedVersionFreeze,
		)
	}
	dataClasses, err := service.childDataClasses(ctx, authorization.ResourceProjectID, applicationID)
	if err != nil {
		if ctx.Err() != nil {
			return RuntimeApplicationVersionContext{}, ctx.Err()
		}
		return RuntimeApplicationVersionContext{}, runtimeContextUnavailable(runtimeContextStageNestedVersionRead)
	}
	return RuntimeApplicationVersionContext{
		SchemaVersion:          RuntimeApplicationVersionSchemaVersion,
		ProjectID:              authorization.ResourceProjectID,
		ApplicationID:          applicationID,
		VersionID:              versionID,
		VersionDetails:         frozen,
		FrozenDefinitionSHA256: definitionSHA256,
		DataClasses:            dataClasses,
	}, nil
}

// resolveStartedToolkit answers a toolkit that the run started. The definition was
// frozen with the receipt of the launch. What is frozen here has the settings of
// the toolkit, so it is not stored a second time.
func (service *RuntimeApplicationVersionService) resolveStartedToolkit(
	ctx context.Context, claim ContentClaim, projectID objectids.ProjectID, actorID objectids.UserID,
	applicationID objectids.ApplicationID, versionID objectids.ApplicationVersionID,
) (RuntimeApplicationVersionContext, bool, error) {
	refuse := func(err error, stage string) (RuntimeApplicationVersionContext, bool, error) {
		if contextErr := ctx.Err(); contextErr != nil {
			return RuntimeApplicationVersionContext{}, true, contextErr
		}
		if errors.Is(err, ErrContentNotFound) {
			return RuntimeApplicationVersionContext{}, true, ErrContentNotFound
		}
		return RuntimeApplicationVersionContext{}, true, runtimeContextUnavailable(stage)
	}
	started, ok, err := service.startedToolkits.ReadStartedToolkit(ctx, claim, projectID, actorID, applicationID, versionID)
	if err != nil {
		return refuse(err, runtimeContextStageNestedVersionRead)
	}
	if !ok {
		return RuntimeApplicationVersionContext{}, false, nil
	}
	frozen, err := service.freezer.FreezeCurrentApplicationVersion(ctx, agentexecutionapp.CurrentApplicationVersionFreezeRequest{
		ProjectID: projectID, ActorUserID: actorID, VersionDetails: started.VersionDetails,
		ParentExecutionID: claim.ExecutionID, Delegated: true,
	})
	if err != nil {
		return refuse(err, runtimeContextStageNestedVersionFreeze)
	}
	frozen, err = service.materializer.MaterializeCurrentApplicationVersion(ctx, projectID, actorID, applicationID, versionID, frozen)
	if err != nil {
		return refuse(err, runtimeContextStageNestedVersionFreeze)
	}
	if frozen, err = agentexecutionapp.WithoutResolvedModel(frozen); err != nil {
		return refuse(err, runtimeContextStageNestedVersionFreeze)
	}
	return RuntimeApplicationVersionContext{
		SchemaVersion: RuntimeApplicationVersionSchemaVersion, ProjectID: projectID, ApplicationID: applicationID, VersionID: versionID,
		VersionDetails: frozen, FrozenDefinitionSHA256: started.DefinitionSHA256,
	}, true, nil
}

func stripSavedChildActionSnapshots(raw json.RawMessage) (json.RawMessage, error) {
	if len(raw) == 0 || len(raw) > maxRuntimeApplicationVersionResponseBytes {
		return nil, errors.New("invalid saved child version document")
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
		return nil, errors.New("invalid saved child version object")
	}
	_, hasHTTP := fields["http_action_snapshot"]
	_, hasDB := fields["db_action_snapshot"]
	if !hasHTTP && !hasDB {
		return raw, nil
	}
	delete(fields, "http_action_snapshot")
	delete(fields, "db_action_snapshot")
	return json.Marshal(fields)
}

func (service *RuntimeApplicationVersionService) freezeSavedChildDBActionSnapshot(
	ctx context.Context,
	projectID objectids.ProjectID, actorID objectids.UserID, applicationID objectids.ApplicationID, versionID objectids.ApplicationVersionID,
	frozen json.RawMessage,
) (json.RawMessage, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(frozen, &fields); err != nil || fields == nil {
		return nil, errors.New("invalid saved child version object")
	}
	var kind string
	if json.Unmarshal(fields["agent_type"], &kind) != nil || kind != "pipeline" {
		return frozen, nil
	}
	var instructions string
	if json.Unmarshal(fields["instructions"], &instructions) != nil {
		return nil, errors.New("invalid saved child pipeline instructions")
	}
	ops, err := pipelinelimits.DBNodeOperations(instructions)
	if err != nil {
		return nil, err
	}
	if len(ops) == 0 {
		return frozen, nil
	}
	if service.dbActionRules == nil {
		return nil, errors.New("db action rules are not configured for saved child pipeline")
	}
	ruleNames := make([]string, 0, len(ops))
	for _, op := range ops {
		ruleNames = append(ruleNames, op.Operation)
	}
	snapshot, err := dbaction.FreezeSnapshot(
		ctx,
		projectID,
		actorID,
		applicationID,
		versionID,
		ruleNames,
		service.dbActionRules,
	)
	if err != nil {
		return nil, err
	}
	if snapshot == nil {
		return nil, errors.New("db action snapshot freeze returned nil")
	}
	byName := make(map[string]dbaction.FrozenRule, len(snapshot.Rules))
	for _, rule := range snapshot.Rules {
		byName[rule.Name] = rule
	}
	for _, op := range ops {
		rule, found := byName[op.Operation]
		if !found {
			return nil, errors.New("frozen db action snapshot missing rule")
		}
		if err := pipelinelimits.ValidateDBNodeAgainstRule(op, rule.Dialect, rule.Mode); err != nil {
			return nil, err
		}
	}
	encodedSnapshot, err := json.Marshal(snapshot)
	if err != nil {
		return nil, err
	}
	fields["db_action_snapshot"] = encodedSnapshot
	encoded, err := json.Marshal(fields)
	if err != nil || len(encoded) > maxRuntimeApplicationVersionResponseBytes {
		return nil, errors.New("saved child version with db_action_snapshot exceeds size bound")
	}
	return encoded, nil
}

// childDataClasses reads the child's declared data classes. A row the
// registry did not normalise is an error, never "none": none lifts the
// constraint.
func (service *RuntimeApplicationVersionService) childDataClasses(ctx context.Context, projectID objectids.ProjectID, applicationID objectids.ApplicationID) ([]string, error) {
	if service.dataClasses == nil {
		return nil, nil
	}
	stored, err := service.dataClasses.AgentDataClasses(ctx, projectID, applicationID)
	if err != nil {
		return nil, err
	}
	classes, err := agentlifecycle.NormalizeDataClasses(stored)
	if err != nil || len(classes) == 0 {
		return nil, err
	}
	return classes, nil
}

// savedApplicationVersionFreezeError tells the two callers of
// freezeSavedApplicationVersion which half failed, without either of them
// re-deriving it: the read (a database fault) or the freeze (the shared
// admission rules refused, or one of their dependencies did).
type savedApplicationVersionFreezeError struct {
	read  bool
	cause error
}

func (e *savedApplicationVersionFreezeError) Error() string {
	if e.read {
		return "saved application version read failed: " + e.cause.Error()
	}
	return "saved application version freeze failed: " + e.cause.Error()
}

func (e *savedApplicationVersionFreezeError) Unwrap() error { return e.cause }

// freezeSavedApplicationVersion is the ONE projection both the worker's nested
// child route (RuntimeApplicationVersionService) and the desktop's resolved
// definition (ClientApplicationVersionService) start from: read the saved
// version out of the project's tenant schema, check the row is the pair that
// was asked for, and freeze it through the same CurrentApplicationVersionFreezer
// the interactive start path uses. The freeze keeps every secret reference
// sealed (configurations.CurrentToolkitSettingsReferenceMode); redemption is a
// separate step only the claim-bound worker route takes.
//
// delegated marks a version another agent calls: its freeze adds no Project
// Context (#3572).
//
// The project and actor are the CALLER's to authorize: this function trusts
// them. It answers ErrContentNotFound for an absent or mismatched pair, the
// context error when the context ended, and *savedApplicationVersionFreezeError
// for everything else.
func freezeSavedApplicationVersion(
	ctx context.Context,
	versions CurrentApplicationVersionSource,
	freezer agentexecutionapp.CurrentApplicationVersionFreezer,
	projectID objectids.ProjectID,
	actorID objectids.UserID,
	applicationID objectids.ApplicationID,
	versionID objectids.ApplicationVersionID,
	parentExecutionID string,
	delegated bool,
) (CurrentApplicationVersionRecord, json.RawMessage, error) {
	if versions == nil || freezer == nil ||
		!projectID.Valid() ||
		!actorID.Valid() {
		return CurrentApplicationVersionRecord{}, nil, &savedApplicationVersionFreezeError{
			read: true, cause: errors.New("saved application version dependencies or identities are invalid"),
		}
	}
	if !applicationID.Valid() ||
		!versionID.Valid() {
		return CurrentApplicationVersionRecord{}, nil, ErrContentNotFound
	}
	record, err := versions.ReadCurrentApplicationVersion(
		ctx,
		projectID,
		applicationID,
		versionID,
	)
	if err != nil {
		if contextErr := ctx.Err(); contextErr != nil {
			return CurrentApplicationVersionRecord{}, nil, contextErr
		}
		if errors.Is(err, ErrContentNotFound) {
			return CurrentApplicationVersionRecord{}, nil, ErrContentNotFound
		}
		return CurrentApplicationVersionRecord{}, nil, &savedApplicationVersionFreezeError{read: true, cause: err}
	}
	// The query already filters on both identity columns, and this repeats the
	// comparison against what the URL asked for. The duplication is deliberate:
	// the worker validates the same pair on its side (runtime_context.rs:554-564)
	// and would reject a mismatched document as an authorization failure with no
	// diagnosis, so the disagreement is worth naming here instead.
	if record.ApplicationID != applicationID ||
		record.VersionID != versionID ||
		len(record.VersionDetails) == 0 || !json.Valid(record.VersionDetails) {
		return CurrentApplicationVersionRecord{}, nil, ErrContentNotFound
	}
	frozen, err := freezer.FreezeCurrentApplicationVersion(
		ctx,
		agentexecutionapp.CurrentApplicationVersionFreezeRequest{
			ProjectID:      projectID,
			ActorUserID:    actorID,
			VersionDetails: record.VersionDetails,
			// A nested child is governed when its parent run is, so its
			// custom MCP tools are pinned as the parent's command gate
			// judges them.
			ParentExecutionID: parentExecutionID,
			// The worker's nested child is called by another agent, so it
			// gets no Project Context (#3572). The desktop's resolved
			// definition is the desktop turn's own agent and keeps it.
			Delegated: delegated,
		},
	)
	if err != nil {
		if contextErr := ctx.Err(); contextErr != nil {
			return CurrentApplicationVersionRecord{}, nil, contextErr
		}
		return CurrentApplicationVersionRecord{}, nil, &savedApplicationVersionFreezeError{cause: err}
	}
	return record, frozen, nil
}
