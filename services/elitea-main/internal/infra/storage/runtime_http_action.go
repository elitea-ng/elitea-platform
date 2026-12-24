package storage

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	app "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/httpaction"
	scope "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/executionchildscope"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/guardrails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/proto"
)

// HTTPActionRetryableHeader carries the rule's authoritative effect class
// ("true" = class I, "false" = class C) on ExecuteHTTPAction gRPC responses
// without altering the 8-field receipt schema or disclosing the rule body.
const HTTPActionRetryableHeader = "x-elitea-http-action-retryable"

// HTTPActionRetryAfterHeader is emitted on pool saturation (503/Unavailable)
// so callers back off cleanly under Map concurrency 8 / pool saturation.
const HTTPActionRetryAfterHeader = "retry-after"

// HTTP action pool (T-5D §3.4, decision D5): a dedicated pool so HTTP calls
// (up to 30 s each) never hold the shared content slots that token, version
// and artifact reads use. Per Main replica, in process.
const (
	// MaxHTTPActionSlots bounds concurrent HTTP actions on one Main replica.
	MaxHTTPActionSlots = 32
	// MaxHTTPActionsPerExecution bounds one execution's concurrent actions;
	// the 9th gets 503 + Retry-After, which the Worker retries.
	MaxHTTPActionsPerExecution = 8
)

type HTTPActionInput struct {
	Payload             []byte
	ProjectID           objectids.ProjectID
	ActorID             int64
	TenantID            string
	ProjectionProjectID objectids.ProjectID
	ClaimID             string
	LeaseEpoch          uint64
	Deadline            time.Time
}
type HTTPActionSource interface {
	ReadHTTPActionInput(context.Context, ContentClaim) (HTTPActionInput, error)
}

// RuntimeHTTPActionService serves runtime-context/http-actions. The route is
// live wherever this service is composed; its Worker caller arrives in 5d-2.
type RuntimeHTTPActionService struct {
	source      HTTPActionSource
	scopes      SavedChildScopeReader
	rules       app.Rules
	effects     app.Effects
	credentials app.Credentials
	artifacts   app.Artifacts
	transport   app.Transport
	logger      *slog.Logger

	slots       chan struct{}
	mu          sync.Mutex
	inExecution map[string]int
}

// WithSavedChildScopes attaches the execution_saved_child_scopes (0152) reader
// required to admit Parallel/Map fan-out children and nested saved pipelines.
// When unset, scoped invocations fail closed with policy_denied.
func (s *RuntimeHTTPActionService) WithSavedChildScopes(scopes SavedChildScopeReader) *RuntimeHTTPActionService {
	if s != nil {
		s.scopes = scopes
	}
	return s
}

// NewRuntimeHTTPActionService wires the action path. transport must be the
// egress guard's RoundTripper (see NewHTTPActionTransport).
func NewRuntimeHTTPActionService(source HTTPActionSource, rules app.Rules, effects app.Effects, credentials app.Credentials, artifacts app.Artifacts, transport app.Transport, logger *slog.Logger) (*RuntimeHTTPActionService, error) {
	if source == nil || rules == nil || effects == nil || credentials == nil || transport == nil {
		return nil, app.ErrUnavailable
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &RuntimeHTTPActionService{source: source, rules: rules, effects: effects, credentials: credentials, artifacts: artifacts, transport: transport, logger: logger, slots: make(chan struct{}, MaxHTTPActionSlots), inExecution: make(map[string]int, MaxHTTPActionSlots)}, nil
}

func (s *RuntimeHTTPActionService) Execute(ctx context.Context, claim ContentClaim, inv app.Invocation) (app.Receipt, error) {
	runner, err := app.New(httpAdmitter{source: s.source, scopes: s.scopes, claim: claim}, s.rules, s.effects, s.credentials, s.artifacts, s.transport)
	if err != nil {
		return app.Receipt{}, err
	}
	return runner.Execute(ctx, inv)
}

// acquire takes one global and one per-execution slot without blocking.
func (s *RuntimeHTTPActionService) acquire(executionID string) bool {
	select {
	case s.slots <- struct{}{}:
	default:
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.inExecution[executionID] >= MaxHTTPActionsPerExecution {
		<-s.slots
		return false
	}
	s.inExecution[executionID]++
	return true
}

func (s *RuntimeHTTPActionService) release(executionID string) {
	s.mu.Lock()
	if s.inExecution[executionID] <= 1 {
		delete(s.inExecution, executionID)
	} else {
		s.inExecution[executionID]--
	}
	s.mu.Unlock()
	<-s.slots
}

type httpAdmitter struct {
	source HTTPActionSource
	scopes SavedChildScopeReader
	claim  ContentClaim
}

// Admit reads the live claim and the frozen start input (or, for a scoped
// fan-out/saved-child invocation, the active execution_saved_child_scopes row).
// Project, actor, guardrails and template come only from Main's records, never
// from the invocation.
func (a httpAdmitter) Admit(ctx context.Context, inv app.Invocation) (app.Admission, error) {
	input, err := a.source.ReadHTTPActionInput(ctx, a.claim)
	if err != nil {
		return app.Admission{}, app.ErrUnauthorized
	}
	var execution runtimev1.AgentExecutionInputV1
	if len(input.Payload) > 8*1024*1024 || proto.Unmarshal(input.Payload, &execution) != nil || len(execution.ToolkitGuardrails) == 0 {
		return app.Admission{}, app.ErrUnauthorized
	}
	var application struct {
		ID             int64                          `json:"id"`
		VersionID      objectids.ApplicationVersionID `json:"version_id"`
		VersionDetails struct {
			Instructions string             `json:"instructions"`
			Snapshot     app.FrozenSnapshot `json:"http_action_snapshot"`
		} `json:"version_details"`
	}
	if json.Unmarshal(execution.Application, &application) != nil {
		return app.Admission{}, app.ErrUnauthorized
	}
	var frozen guardrails.RuntimePolicy
	if json.Unmarshal(execution.ToolkitGuardrails, &frozen) != nil {
		return app.Admission{}, app.ErrUnauthorized
	}
	policy := guardrails.NewPolicy(guardrails.PolicyInput{BlockedToolkits: frozen.BlockedToolkits, BlockedTools: frozen.BlockedTools, SensitiveTools: frozen.SensitiveTools})
	rootThread := app.RootGraphThread(input.TenantID, input.ProjectID.Int64(), input.ProjectionProjectID.Int64(), execution.GetThreadId())

	if inv.ScopeRef == nil {
		// Root graph only; non-root threads without scope_ref fail closed and
		// never fall back to root authority.
		if inv.ThreadID != rootThread {
			return app.Admission{}, app.ErrUnauthorized
		}
		owned, err := app.IsFanoutOwnedNode(application.VersionDetails.Instructions, inv.NodeID)
		if err != nil || owned {
			return app.Admission{}, app.ErrUnauthorized
		}
		template, err := application.VersionDetails.Snapshot.Verify(objectids.ApplicationIDFromInt64(application.ID), application.VersionID, application.VersionDetails.Instructions, inv)
		if err != nil {
			return app.Admission{}, app.ErrUnauthorized
		}
		return app.Admission{ExecutionID: a.claim.ExecutionID, Generation: a.claim.Generation, ProjectID: input.ProjectID, ActorID: input.ActorID, ClaimID: input.ClaimID, LeaseEpoch: input.LeaseEpoch, Deadline: input.Deadline, Template: template, Tools: toolPolicy{policy}}, nil
	}

	// Fan-out / saved-child scope (5d-3): verify against execution_saved_child_scopes (0152).
	if a.scopes == nil || !inv.ScopeRef.Valid() || inv.ThreadID == rootThread {
		return app.Admission{}, app.ErrUnauthorized
	}
	ref := scope.Reference{ScopeID: inv.ScopeRef.ScopeID, Revision: inv.ScopeRef.Revision, DigestSHA256: inv.ScopeRef.DigestSHA256}
	owner, err := a.scopes.ReadRegisteredSavedChildScope(ctx, a.claim, ref, scope.NestedHTTP, inv.ThreadID)
	if err != nil {
		if errors.Is(err, scope.ErrUnavailable) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return app.Admission{}, app.ErrUnavailable
		}
		return app.Admission{}, app.ErrUnauthorized
	}
	if owner.Reference != ref || owner.ExecutionID != a.claim.ExecutionID || owner.Generation != a.claim.Generation ||
		owner.TenantID != input.TenantID || owner.ResourceProjectID != input.ProjectID ||
		owner.ProjectionProjectID != input.ProjectionProjectID || owner.ActorID != input.ActorID ||
		owner.RootInputSHA256 != scope.Digest(input.Payload) || owner.ThreadID != inv.ThreadID ||
		!owner.AllowsNode(inv.NodeID) {
		return app.Admission{}, app.ErrUnauthorized
	}
	template, err := VerifySavedChildHTTPSnapshot(owner, objectids.ApplicationIDFromInt64(application.ID), application.VersionID, application.VersionDetails.Instructions, application.VersionDetails.Snapshot, inv)
	if err != nil {
		return app.Admission{}, app.ErrUnauthorized
	}
	scopeCopy := *inv.ScopeRef
	return app.Admission{
		ExecutionID:      a.claim.ExecutionID,
		Generation:       a.claim.Generation,
		ProjectID:        input.ProjectID,
		ActorID:          input.ActorID,
		ClaimID:          input.ClaimID,
		LeaseEpoch:       input.LeaseEpoch,
		Deadline:         input.Deadline,
		Template:         template,
		Tools:            toolPolicy{policy},
		SavedChildScope:  &scopeCopy,
		SavedChildThread: inv.ThreadID,
	}, nil
}

// VerifySavedChildHTTPSnapshot verifies an invocation against the frozen
// http_action_snapshot carried by a registered saved-child owner definition
// (or, for a direct root Parallel/Map HTTP child whose pre-redemption root
// capture precedes start-time snapshot freezing, the start-time root snapshot
// matching the exact root application, version, and instructions).
func VerifySavedChildHTTPSnapshot(
	owner scope.OwningDefinition,
	rootAppID objectids.ApplicationID, rootVersionID objectids.ApplicationVersionID,
	rootInstructions string,
	rootSnapshot app.FrozenSnapshot,
	inv app.Invocation,
) (app.NodeTemplate, error) {
	if owner.ApplicationID == 0 || owner.VersionID == 0 || !owner.AllowsNode(inv.NodeID) {
		return app.NodeTemplate{}, app.ErrUnauthorized
	}
	var childVersion struct {
		Snapshot *app.FrozenSnapshot `json:"http_action_snapshot"`
	}
	if len(owner.PreRedemptionVersion) > 0 && json.Unmarshal(owner.PreRedemptionVersion, &childVersion) == nil && childVersion.Snapshot != nil {
		return childVersion.Snapshot.Verify(objectids.ApplicationIDFromInt64(int64(owner.ApplicationID)), objectids.ApplicationVersionIDFromInt64(int64(owner.VersionID)), owner.Instructions, inv)
	}
	isDirectRootFanout := owner.MemberPath == "" && len(owner.Ancestors) == 0 &&
		(owner.Family.Kind == "map_item" || owner.Family.Kind == "parallel_branch") &&
		objectids.ApplicationIDFromInt64(int64(owner.ApplicationID)) == rootAppID && objectids.ApplicationVersionIDFromInt64(int64(owner.VersionID)) == rootVersionID &&
		owner.Instructions == rootInstructions
	if isDirectRootFanout {
		return rootSnapshot.Verify(rootAppID, rootVersionID, rootInstructions, inv)
	}
	return app.NodeTemplate{}, app.ErrUnauthorized
}

type toolPolicy struct{ policy guardrails.Policy }

// Permits refuses blocked toolkits and tools. No alternate sensitive or
// delegated decision is invented by the HTTP path: until call-bound HTTP
// approval exists, a sensitive rule fails closed.
func (p toolPolicy) Permits(toolkit, tool string) bool {
	if p.policy.ToolkitBlocked(toolkit) || p.policy.ToolBlocked(toolkit, tool) {
		return false
	}
	_, sensitive := p.policy.SensitiveMatch(tool, toolkit)
	return !sensitive
}

func (s *ContentServer) WithRuntimeHTTPActions(actions *RuntimeHTTPActionService) *ContentServer {
	if s != nil {
		s.runtimeHTTPActions = actions
	}
	return s
}

// httpActionStatus maps typed failures to the Worker-facing gRPC status code
// and log code. Unknown errors are codes.Internal with no detail.
func httpActionStatus(err error) (codes.Code, string) {
	switch {
	case app.FailureCode(err) == app.CodeInputsTooBig:
		return codes.ResourceExhausted, app.CodeInputsTooBig
	case errors.Is(err, app.ErrNonDeterministic):
		return codes.Aborted, app.CodeNonDetermined
	case errors.Is(err, app.ErrInvalid):
		return codes.InvalidArgument, app.CodeInvalidInput
	case errors.Is(err, app.ErrUnauthorized):
		return codes.PermissionDenied, app.CodePolicyDenied
	case errors.Is(err, app.ErrDispatchInFlight):
		return codes.Unavailable, "dispatch_in_flight"
	case errors.Is(err, app.ErrUnavailable), errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return codes.Unavailable, "unavailable"
	default:
		return codes.Internal, "internal"
	}
}

// ExecuteHTTPAction runs one claim-scoped HTTP action invocation using the
// dedicated HTTP action pool (D5) so long outbound calls never starve content
// or token reads on the shared pool.
func (s *ContentServer) ExecuteHTTPAction(ctx context.Context, request *runtimev1.ExecuteHTTPActionRequestV1) (*runtimev1.ExecuteHTTPActionResponseV1, error) {
	started := time.Now()
	actions := s.runtimeHTTPActions
	if actions == nil {
		return nil, contentStatus(codes.Unimplemented)
	}
	claim, err := parseExecutionClaim(ctx, request.GetScope())
	if err != nil {
		return nil, s.unauthenticated(ctx, "ExecuteHTTPAction", request.GetScope().GetExecutionId())
	}
	if !actions.acquire(claim.ExecutionID) {
		md := metadata.Pairs(HTTPActionRetryAfterHeader, "1")
		_ = grpc.SetHeader(ctx, md)
		_ = grpc.SetTrailer(ctx, md)
		return nil, contentStatus(codes.Unavailable)
	}
	defer actions.release(claim.ExecutionID)
	data := request.GetInvocationJson()
	if len(data) > app.MaxInvocation {
		return nil, contentStatus(codes.ResourceExhausted)
	}
	var invocation app.Invocation
	if app.Decode(data, &invocation) != nil {
		return nil, contentStatus(codes.InvalidArgument)
	}
	receipt, err := actions.Execute(ctx, claim, invocation)
	// Safe fields only: never the URL, headers, bodies, inputs or credential.
	fields := []any{
		slog.String("execution_id", claim.ExecutionID),
		slog.Uint64("generation", claim.Generation),
		slog.String("node_id", boundedLogID(invocation.NodeID)),
		slog.Uint64("attempt", uint64(invocation.Attempt)),
		slog.Int64("duration_ms", time.Since(started).Milliseconds()),
	}
	if err != nil {
		code, failure := httpActionStatus(err)
		actions.logger.WarnContext(ctx, "http action refused", append(fields, slog.String("grpc_code", code.String()), slog.String("code", failure))...)
		return nil, contentStatus(code)
	}
	failure := ""
	if receipt.FailureCode != nil {
		failure = *receipt.FailureCode
	}
	actions.logger.InfoContext(ctx, "http action", append(fields, slog.String("state", receipt.State), slog.String("failure_code", failure), slog.String("effect_id", receipt.EffectID))...)
	body, err := json.Marshal(receipt)
	if err != nil || len(body) > 3*1024*1024 {
		return nil, contentStatus(codes.Unavailable)
	}
	retryableHeader := "false"
	if receipt.Retryable {
		retryableHeader = "true"
	}
	_ = grpc.SetHeader(ctx, metadata.Pairs(HTTPActionRetryableHeader, retryableHeader))
	return &runtimev1.ExecuteHTTPActionResponseV1{ReceiptJson: body}, nil
}

func boundedLogID(value string) string {
	if len(value) > 128 {
		return value[:128]
	}
	return value
}
