package desktopops

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"io"
	"log/slog"
	"math"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"

	apimw "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/desktopwire"
	toolkitrun "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/toolkitrun"
	executionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/execution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/localturn"
	toolkitcalltoolapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/toolkitcalltool"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/failurelimit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
)

const (
	RemoteToolkitPath = "/api/v2/elitea_core/remote_toolkit_call/prompt_lib/{projectID}/{toolkitID}"
	// RemotePlatformPath is the same call for a platform MCP server (client
	// contract 2.0): no saved toolkit, so no toolkit id in the path.
	RemotePlatformPath = "/api/v2/elitea_core/remote_toolkit_call/prompt_lib/{projectID}/platform_mcp"
	// RemoteToolkitPermission is the execute permission ADR-0029 decision 5b
	// asks for. It is NOT `models.applications.tool.patch` (what test_tool
	// takes): running a tool an agent may run is a chat-time action, granted
	// to every role that may chat (shared/0156), while patch is an edit of the
	// toolkit. It is a platform string with no legacy `check_api` origin.
	RemoteToolkitPermission = "models.applications.tool.execute"

	// workerRust is runtimecomposition.RustWorkerImplementation, restated so
	// this package does not import the composition root.
	workerRust = "rust"

	remoteToolkitRequiresToken = "remote_toolkit_requires_token"

	// RemoteToolkitCallsPerMinute bounds one caller's remote toolkit calls
	// (per replica, a fixed one-minute window keyed by the owning user). An
	// agent loop calls a tool per step; sixty a minute is far above an
	// interactive loop and far below a scripted flood of provider writes.
	RemoteToolkitCallsPerMinute = 60

	// confirmationMaxAge and confirmationMaxSkew bound approved_at: an
	// approval is for the call the user was just shown, so one older than
	// confirmationMaxAge asks again, and a timestamp from the future is a
	// clock that cannot be trusted.
	confirmationMaxAge  = 15 * time.Minute
	confirmationMaxSkew = 5 * time.Minute

	remoteToolkitAuditEntity = "remote_toolkit_call"

	localWorkPolicyRefused = "local_work_policy_refused"
)

// localWorkRefusal names the policy key that refuses a toolkit type for a
// local turn, or "" when the type is allowed.
func localWorkRefusal(toolkitType string, turn localturn.LiveTurn) string {
	switch {
	case (toolkitType == "web" || toolkitType == "tavily") && !turn.Web:
		return "local_work.web"
	case toolkitType == "host_intel" && !turn.HostIntel:
		return "local_work.host_intel"
	}
	return ""
}

// RemoteToolAuthorizer is *storage.ClientApplicationVersionService: the 5a
// freeze, reused to decide what one remote call may run.
type RemoteToolAuthorizer interface {
	AuthorizeRemoteTool(context.Context, storage.RemoteToolAuthorization) (storage.RemoteToolGrant, error)
}

var _ RemoteToolAuthorizer = (*storage.ClientApplicationVersionService)(nil)

// LiveTurnReader is *localturn.LiveTurns: the start/commit checks for a turn
// that is still running.
type LiveTurnReader interface {
	Live(ctx context.Context, projectID objectids.ProjectID, actorUserID objectids.UserID, credential localturn.Credential, executionID string) (localturn.LiveTurn, error)
}

var _ LiveTurnReader = (*localturn.LiveTurns)(nil)

// RemoteToolkitDependencies is what executeRemoteToolkitTool runs on. Runs,
// Authorizer and Turns may each be nil, and the route then answers 501: a
// deployment without a toolkit worker or without the agent plane still mounts
// it, so a client does not read a 404 as "server too old".
type RemoteToolkitDependencies struct {
	Runs RemoteToolkitUseCase
	// Worker is the deployment's stated worker ("python" or "rust"); it only
	// words the refusal of a tool the worker cannot run remotely.
	Worker     string
	Authorizer RemoteToolAuthorizer
	Turns      LiveTurnReader
	// Confirmations binds a sensitive call's confirmation to that call and
	// uses it once (*repos.LocalTurnsRepo). Nil answers 501, like Turns.
	Confirmations localturn.ConfirmationLedger
	// Audit receives one event per call that names a tool. Required.
	Audit audit.Recorder
	// Limiter counts calls per caller; nil uses RemoteToolkitCallsPerMinute.
	Limiter *failurelimit.Limiter
	// Platform runs a platform MCP server's tool (toolkit id 0) in process
	// (*PlatformToolBridge, bound by the router). Nil answers 501 for those
	// calls only.
	Platform PlatformToolCaller
	// Replays claims each platform call's Idempotency-Key before it runs and
	// keeps its answer, across replicas (*NATSPlatformReplays). Nil (no
	// live-update NATS, or its bucket could not be bound at startup) answers
	// 501 for platform calls: without it a retry on another replica could
	// run a write twice.
	Replays PlatformReplayStore
	// Provider runs a provider toolkit's tool (DeepWiki, Inventory) in
	// process through the provider bridge (#4015, *ProviderToolBridge, bound
	// by the composition root). Nil, or unbound, sends those calls to the
	// cloud worker as before, which cannot run them.
	Provider ProviderToolCaller
}

// RemoteToolkitUseCase is the toolkit.call_tool.v1 producer — the SAME
// *toolkitcalltool.RunService test_tool and the index-start route hold.
type RemoteToolkitUseCase = toolkitrun.UseCase

// NewRemoteToolkitRoute composes POST executeRemoteToolkitTool.
//
// THE AUTHORITY OF A CHAT TURN, AND NO MORE. A remote call runs one tool of one
// saved toolkit on a cloud worker with the toolkit's server-side credentials.
// It is bound to a LIVE local turn the caller started (execution_id: owned by
// the caller, in this project, not committed, not expired, local work
// allowed) and to the agent version that turn runs (or a nested agent
// reachable from it). The server resolves that version with the same freeze a
// cloud turn uses and refuses, before anything runs:
//
//   - a toolkit the version does not hold, or a tool outside its
//     selected_tools: 403 tool_not_in_agent;
//   - a toolkit or tool the guardrails policy blocks: 403 tool_blocked;
//   - a toolkit_ref that is not the one resolveApplicationVersion handed out
//     for this toolkit of this version: 403 toolkit_ref_mismatch;
//   - a sensitive tool without a `confirmation` of THIS call: 409
//     confirmation_required, carrying the chat HITL interrupt shape, so the
//     desktop prompts the user exactly as a cloud turn would pause. The
//     confirmation must echo the interrupt_id that answer named (derived from
//     the turn, toolkit, version, tool and arguments, so it approves only
//     this call), be at most 15 minutes old, and is used once.
//
// The worker is told the approval (or its absence) in the runtime context and
// enforces toolkit_security itself as well.
//
// TOKEN CALLERS ONLY. A browser session answers 403
// `remote_toolkit_requires_token`, as a local turn does. The operation exists
// for the desktop's local agent loop; the browser has test_tool under
// `tool.patch`. Serving a cookie here would hand every viewer (the role set
// this permission is granted to) a cookie-authenticated, write-capable POST,
// whose only CSRF defence would be the JSON content type — a weaker footing
// than "no browser credential is accepted at all".
func NewRemoteToolkitRoute(
	deps RemoteToolkitDependencies,
	authConfig apimw.AuthConfig,
	permissions auth.PermissionResolver,
) (http.Handler, error) {
	if authConfig.PrincipalValidator == nil || permissions == nil || deps.Audit == nil {
		return nil, ErrInvalidRoute
	}
	h := newRemoteToolkitHandler(deps)
	router := chi.NewRouter()
	router.Method(http.MethodPost, RemoteToolkitPath, gate(authConfig, permissions, RemoteToolkitPermission, h.serve))
	router.Method(http.MethodPost, RemotePlatformPath, gate(authConfig, permissions, RemoteToolkitPermission, h.serve))
	return router, nil
}

func newRemoteToolkitHandler(deps RemoteToolkitDependencies) *remoteToolkitHandler {
	limiter := deps.Limiter
	if limiter == nil {
		limiter = failurelimit.New(RemoteToolkitCallsPerMinute, time.Minute)
	}
	recorder := deps.Audit
	if recorder == nil {
		recorder = discardAudit{}
	}
	handler := &remoteToolkitHandler{
		useCase: deps.Runs, worker: deps.Worker, authorizer: deps.Authorizer, turns: deps.Turns,
		confirmations: deps.Confirmations, audit: recorder, limiter: limiter, now: time.Now,
		platform: deps.Platform, replays: deps.Replays, provider: deps.Provider,
		replayWait: platformReplayWait, replayPoll: platformReplayPoll, replayPollMax: platformReplayPollMax,
	}
	return handler
}

type discardAudit struct{}

func (discardAudit) Record(context.Context, audit.Event) {}

type remoteToolkitHandler struct {
	useCase       RemoteToolkitUseCase
	worker        string
	authorizer    RemoteToolAuthorizer
	turns         LiveTurnReader
	confirmations localturn.ConfirmationLedger
	audit         audit.Recorder
	limiter       *failurelimit.Limiter
	now           func() time.Time
	platform      PlatformToolCaller
	replays       PlatformReplayStore
	provider      ProviderToolCaller
	replayWait    time.Duration
	replayPoll    time.Duration
	replayPollMax time.Duration
}

// remoteToolkitConfirmation is the user's approval of ONE sensitive call: it
// echoes the interrupt_id the 409 confirmation_required answer named, which
// the server recomputes from the call it receives, and it is used once.
type remoteToolkitConfirmation struct {
	Approved    bool   `json:"approved"`
	ApprovedAt  string `json:"approved_at"`
	InterruptID string `json:"interrupt_id"`
	// Source is "grant" when the turn's unattended grant answered the
	// confirmation (ADR-0045, client contract 1.30); absent is a person.
	Source string `json:"source,omitempty"`
}

type remoteToolkitBody struct {
	ExecutionID               string                         `json:"execution_id"`
	ApplicationID             objectids.ApplicationID        `json:"application_id"`
	VersionID                 objectids.ApplicationVersionID `json:"version_id"`
	ToolkitRef                string                         `json:"toolkit_ref"`
	ToolName                  string                         `json:"tool_name"`
	Arguments                 json.RawMessage                `json:"arguments"`
	RequestID                 string                         `json:"request_id"`
	MCPAuthorizationReference string                         `json:"mcp_authorization_reference"`
	Confirmation              *remoteToolkitConfirmation     `json:"confirmation"`
	// No llm_model or llm_settings: a toolkit that calls a model uses the
	// running version's (RemoteToolGrant), never a caller's choice. Unknown
	// fields are refused (decodeRemoteToolkitBody), so a client that still
	// sends them learns it at once.
}

// remoteCall is what one call's audit event records.
type remoteCall struct {
	actor                 objectids.UserID
	project               objectids.ProjectID
	toolkit               objectids.ToolkitID
	executionID, toolName string
	toolkitType           string
	confirmedAt           string
	argumentsSHA256       string
	outcome               string
}

// platformPlaceholderToolkit stands in for the toolkit of a platform MCP
// call where RunRequest.Validate checks the bounds of the call: a platform
// server is no saved toolkit, so the call carries no toolkit id of its own.
var platformPlaceholderToolkit = objectids.ToolkitID{6: 0x40, 8: 0x80, 15: 1}

// toolkitField is the toolkit_id of a response: the toolkit the call named, or
// null for a platform MCP server, which names none.
func toolkitField(id objectids.ToolkitID) any {
	if id.IsZero() {
		return nil
	}
	return id
}

func (h *remoteToolkitHandler) serve(writer http.ResponseWriter, request *http.Request) {
	started := h.now()
	projectID, okProject := objectids.Param[objectids.ProjectID](chi.URLParam(request, "projectID"))
	// A platform MCP server (a `platform_mcp` tool's toolkit_ref) is no saved
	// row, Main's own internal builder: it has its own path, with no toolkit id.
	platform := strings.HasSuffix(request.URL.Path, "/platform_mcp")
	var toolkitID objectids.ToolkitID
	okToolkit := true
	if !platform {
		toolkitID, okToolkit = objectids.Param[objectids.ToolkitID](chi.URLParam(request, "toolkitID"))
	}
	if !okProject || !okToolkit {
		desktopwire.WriteError(writer, http.StatusBadRequest, "invalid_remote_toolkit_call", "Invalid project or toolkit id.")
		return
	}
	user, ok := auth.UserFromContext(request.Context())
	if !ok {
		desktopwire.WriteError(writer, http.StatusUnauthorized, "unauthorized", "authentication required")
		return
	}
	actor, ok := user.OwningUserID()
	if !ok {
		desktopwire.WriteError(writer, http.StatusUnauthorized, "unauthorized", "authentication required")
		return
	}
	if user.TokenID == "" || !strings.EqualFold(user.AuthType, "token") {
		desktopwire.WriteError(writer, http.StatusForbidden, remoteToolkitRequiresToken,
			"Remote toolkit calls need a native app token or a personal access token.")
		return
	}
	if (!platform && h.useCase == nil && h.provider == nil) || (platform && h.platform == nil) ||
		h.authorizer == nil || h.turns == nil || h.confirmations == nil {
		desktopwire.WriteError(writer, http.StatusNotImplemented, "remote_toolkit_unavailable",
			"This deployment runs no cloud worker that can execute toolkit tools.")
		return
	}
	if platform && h.replays == nil {
		desktopwire.WriteError(writer, http.StatusNotImplemented, "remote_toolkit_unavailable",
			"This deployment has no shared Idempotency-Key store (the live-update NATS and its platform MCP replay bucket), so it cannot run a platform MCP tool "+
				"without risking a retried write running twice.")
		return
	}
	// REQUIRED, unlike test_tool's. A remote call may write, and a client
	// that retries after a timeout or a dropped connection without the same
	// key would admit and run the write a second time. With the key, a retry
	// joins the run the first attempt admitted (the admission is idempotent
	// on it, scoped to this actor and toolkit) and never starts another.
	if !toolkitcalltoolapp.ValidRequestKey(request.Header.Get("Idempotency-Key")) {
		desktopwire.WriteError(writer, http.StatusBadRequest, "idempotency_key_required",
			"A remote toolkit call needs an Idempotency-Key header (1 to 128 letters, digits, '-' or '_'), "+
				"unique per intended call and repeated on every retry of it.")
		return
	}
	body, ok := decodeRemoteToolkitBody(writer, request)
	if !ok {
		return
	}
	arguments := body.Arguments
	if len(arguments) == 0 || bytes.Equal(bytes.TrimSpace(arguments), []byte("null")) {
		arguments = json.RawMessage(`{}`)
	}
	call := &remoteCall{
		actor: actor, project: projectID, toolkit: toolkitID,
		executionID: body.ExecutionID, toolName: strings.TrimSpace(body.ToolName),
		argumentsSHA256: argumentsDigest(arguments),
	}
	recorder := &statusRecorder{ResponseWriter: writer, status: http.StatusOK}
	writer = recorder
	defer func() { h.record(request.Context(), call, recorder.status, started) }()

	runRequest := toolkitcalltoolapp.RunRequest{
		RequestID:                 body.RequestID,
		IdempotencyKey:            request.Header.Get("Idempotency-Key"),
		ProjectID:                 projectID,
		ActorUserID:               actor,
		ToolkitID:                 toolkitID,
		ToolName:                  call.toolName,
		Arguments:                 arguments,
		MCPAuthorizationReference: body.MCPAuthorizationReference,
		// The worker refuses a sensitive tool without the approval below,
		// whatever this route decided (defence in depth). Only this route
		// opts in; test_tool and the MCP and code-platform runs do not.
		EnforceSensitiveGate: true,
	}
	confirmedAt, confirmationFresh, confirmationOK := h.validConfirmation(body.Confirmation)
	// RunRequest refuses toolkit id 0, so a platform call's bounds (the same
	// tool name, arguments and key rules) are checked on a copy that names a
	// placeholder toolkit. A platform server has no MCP authorisation.
	bounds := runRequest
	if platform {
		bounds.ToolkitID = platformPlaceholderToolkit
	}
	if err := bounds.Validate(); err != nil || (platform && body.MCPAuthorizationReference != "") || !localturn.ValidExecutionID(body.ExecutionID) ||
		!body.ApplicationID.Valid() || !body.VersionID.Valid() ||
		!validToolkitRef(body.ToolkitRef) || !confirmationOK {
		call.outcome = "invalid"
		desktopwire.WriteError(writer, http.StatusBadRequest, "invalid_remote_toolkit_call",
			"Invalid remote toolkit call: execution_id, application_id, version_id, toolkit_ref and tool_name are "+
				"required, arguments must be one JSON object within the size bound, and a confirmation must be "+
				"approved with an RFC 3339 approved_at and the interrupt_id of the call it approves.")
		return
	}

	turn, err := h.turns.Live(request.Context(), projectID, actor,
		localturn.Credential{TokenID: user.TokenID, NativeClientID: user.NativeClientID}, body.ExecutionID)
	if err != nil {
		call.outcome = "turn_refused"
		writeLiveTurnError(request.Context(), writer, err)
		return
	}
	if turn.Cloud {
		// A cloud agent's turn is relayed, not run, by the desktop
		// (ADR-0050 decision 7f): its tools run in the cloud child.
		call.outcome = "refused"
		desktopwire.WriteError(writer, http.StatusForbidden, "tool_not_in_agent",
			"This turn answers for a cloud agent; its tools run in the cloud, not from the desktop.")
		return
	}
	grant, err := h.authorizer.AuthorizeRemoteTool(request.Context(), storage.RemoteToolAuthorization{
		ProjectID: projectID, ActorID: actor,
		TurnApplicationID: turn.ApplicationID, TurnVersionID: turn.VersionID,
		ApplicationID: body.ApplicationID, VersionID: body.VersionID,
		ToolkitID: toolkitID, ToolkitRef: body.ToolkitRef, ToolName: call.toolName,
	})
	if err != nil {
		call.outcome = "refused"
		writeAuthorizationError(request.Context(), writer, err)
		return
	}
	call.toolkitType = grant.ToolkitType
	if refused := localWorkRefusal(grant.ToolkitType, turn); refused != "" {
		// The desktop withholds these tools while the policy is off; a call
		// that arrives anyway is refused here rather than sent to providers.
		call.outcome = "policy_refused"
		desktopwire.WriteError(writer, http.StatusForbidden, localWorkPolicyRefused,
			"The "+grant.ToolkitType+" toolkit is turned off for local turns (native client policy "+refused+").")
		return
	}
	if platform != grant.PlatformMCP {
		// The authorizer resolved a different kind of tool than the path
		// names: never run it.
		call.outcome = "refused"
		writeAuthorizationError(request.Context(), writer, storage.ErrRemoteToolkitRefMismatch)
		return
	}
	runRequest.LLMModel = grant.LLMModel
	// The turn verified live above: the run's metered web spend is attributed
	// to it (#1238), and the /llm edge accepts this id for that run only.
	runRequest.AttributionExecutionID = turn.ExecutionID
	runRequest.LLMSettings = append(json.RawMessage(nil), grant.LLMSettings...)
	if grant.Sensitive != nil {
		confirmationTool := call.toolName
		if platform {
			// Every platform server is toolkit 0: its type keeps one server's
			// confirmation from approving another's tool of the same name.
			confirmationTool = grant.ToolkitType + "." + call.toolName
		}
		confirmationCall := localturn.ConfirmationCall{
			ExecutionID: body.ExecutionID, ToolkitID: toolkitID,
			ApplicationID: body.ApplicationID, VersionID: body.VersionID,
			ToolName: confirmationTool, ArgumentsSHA256: call.argumentsSHA256,
		}.Digest()
		ledgerCall := localturn.ConfirmationLedgerCall{
			ToolName: call.toolName, ToolkitName: grant.ToolkitName, ToolkitType: grant.ToolkitType,
			ArgumentsSHA256: call.argumentsSHA256,
		}
		next := ""
		if body.Confirmation != nil {
			consumed, err := h.confirmations.ConsumeConfirmation(request.Context(), localturn.ConfirmationClaim{
				ExecutionID: body.ExecutionID, CallDigest: confirmationCall,
				InterruptID: body.Confirmation.InterruptID, IdempotencyKey: runRequest.IdempotencyKey,
				Fresh: confirmationFresh, Call: ledgerCall, Source: body.Confirmation.Source,
			})
			if err != nil {
				call.outcome = "confirmation_unavailable"
				writeLiveTurnError(request.Context(), writer, err)
				return
			}
			if !consumed.Accepted {
				next = consumed.NextInterruptID
			}
		} else {
			var err error
			if next, err = h.confirmations.NextConfirmationInterruptID(request.Context(), body.ExecutionID, confirmationCall); err != nil {
				call.outcome = "confirmation_unavailable"
				writeLiveTurnError(request.Context(), writer, err)
				return
			}
		}
		// No confirmation, a stale one, or one of another call or already
		// used: ask the user again, for this call.
		if next != "" {
			// The approval ledger's pause row (ADR-0041 decision 5). A
			// failed record refuses the call: no question is asked that
			// the ledger does not hold.
			if recorder, ok := h.confirmations.(localturn.ConfirmationPauseRecorder); ok {
				if err := recorder.RecordConfirmationPause(request.Context(), body.ExecutionID, next, ledgerCall); err != nil {
					call.outcome = "confirmation_unavailable"
					writeLiveTurnError(request.Context(), writer, err)
					return
				}
			}
			call.outcome = "confirmation_required"
			writeConfirmationRequired(writer, toolkitID, call.toolName, next, grant)
			return
		}
		call.confirmedAt = confirmedAt
		runRequest.SensitiveApproval = &toolkitcalltoolapp.SensitiveActionApproval{
			Source: toolkitcalltoolapp.ApprovalSourceUserConfirmation, ApprovedAt: confirmedAt,
		}
	}

	// RATE. Only a run this request ADMITS is charged, after every check
	// above: a refused or invalid call, and a retry whose Idempotency-Key
	// already admitted its run (a poll for the result), cost nothing.
	// While the caller is over the limit every call is answered 429, a retry
	// of an admitted key included, without being counted; the saved-toolkit
	// and the platform path check it at the same point, before anything is
	// claimed or run.
	limitKey := "actor:" + actor.String()
	if blocked, retry := h.limiter.Blocked(limitKey); blocked {
		call.outcome = "rate_limited"
		writer.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(retry.Seconds()))))
		desktopwire.WriteError(writer, http.StatusTooManyRequests, "rate_limited",
			"Too many remote toolkit calls from this caller. Retry after the interval in Retry-After.")
		return
	}
	if platform {
		h.runPlatformTool(writer, request, call, runRequest.IdempotencyKey, arguments, func() { h.limiter.Fail(limitKey) })
		return
	}
	if h.provider != nil && h.provider.IsProviderToolkitType(grant.ToolkitType) {
		h.runProviderTool(writer, request, call, runRequest.RequestID, arguments, func() { h.limiter.Fail(limitKey) })
		return
	}
	if h.useCase == nil {
		desktopwire.WriteError(writer, http.StatusNotImplemented, "remote_toolkit_unavailable",
			"This deployment runs no cloud worker that can execute toolkit tools.")
		return
	}
	outcome, err := h.useCase.RunTool(request.Context(), runRequest)
	var pending *toolkitcalltoolapp.PendingRun
	if (err == nil && !outcome.Replayed) || (errors.As(err, &pending) && !pending.Replayed) {
		h.limiter.Fail(limitKey)
	}
	if err != nil {
		call.outcome = "run_error"
		h.writeRunError(request.Context(), writer, toolkitID, err)
		return
	}
	call.outcome = string(outcome.Status)
	h.writeOutcome(writer, toolkitID, outcome)
}

// validConfirmation answers the normalized approved_at of a confirmation and
// whether it is fresh (at most confirmationMaxAge old, at most
// confirmationMaxSkew in the future; a stale one asks the user again), and
// false for a confirmation that is malformed or not an approval: a desktop
// that asked the user and was refused sends no call at all.
func (h *remoteToolkitHandler) validConfirmation(confirmation *remoteToolkitConfirmation) (string, bool, bool) {
	if confirmation == nil {
		return "", false, true
	}
	if !confirmation.Approved || !localturn.ValidConfirmationInterruptID(confirmation.InterruptID) ||
		(confirmation.Source != "" && confirmation.Source != localturn.SourceGrant) {
		return "", false, false
	}
	approvedAt, err := time.Parse(time.RFC3339Nano, confirmation.ApprovedAt)
	if err != nil {
		return "", false, false
	}
	now := h.now()
	fresh := !approvedAt.After(now.Add(confirmationMaxSkew)) && !approvedAt.Before(now.Add(-confirmationMaxAge))
	return approvedAt.UTC().Format(time.RFC3339Nano), fresh, true
}

func validToolkitRef(ref string) bool {
	if len(ref) != len(storage.ClientToolkitRefPrefix)+32 || !strings.HasPrefix(ref, storage.ClientToolkitRefPrefix) {
		return false
	}
	_, err := hex.DecodeString(ref[len(storage.ClientToolkitRefPrefix):])
	return err == nil && strings.ToLower(ref) == ref
}

func argumentsDigest(arguments json.RawMessage) string {
	var compacted bytes.Buffer
	if json.Compact(&compacted, arguments) != nil {
		compacted.Reset()
		compacted.Write(arguments)
	}
	digest := sha256.Sum256(compacted.Bytes())
	return hex.EncodeToString(digest[:])
}

// writeConfirmationRequired answers a sensitive call that carries no valid
// confirmation of itself, in the chat HITL interrupt shape
// (ClientFrameHitlInterruptDetail, guardrail_type `sensitive_tool`, as the
// SDK's sensitive tool guard raises it) so the desktop can put the same
// question to the user through its ApprovalChannel and repeat the call with
// `confirmation` echoing interruptID. The arguments are not echoed: the
// desktop holds them, and they are caller content.
func writeConfirmationRequired(writer http.ResponseWriter, toolkitID objectids.ToolkitID, toolName, interruptID string, grant storage.RemoteToolGrant) {
	interrupt := map[string]any{
		"interrupt_id":      interruptID,
		"tool_call_id":      nil,
		"guardrail_type":    "sensitive_tool",
		"message":           grant.Sensitive.PolicyMessage,
		"policy_message":    grant.Sensitive.PolicyMessage,
		"action_label":      grant.Sensitive.ActionLabel,
		"available_actions": []string{"approve", "reject"},
		"tool_name":         toolName,
		"toolkit_name":      grant.ToolkitName,
		"toolkit_type":      grant.ToolkitType,
		"tool_args":         nil,
	}
	desktopwire.WriteJSON(writer, http.StatusConflict, map[string]any{
		"ok": false, "error": "confirmation_required", "toolkit_id": toolkitField(toolkitID),
		"message": grant.Sensitive.PolicyMessage, "hitl_interrupt": interrupt,
	})
}

func writeLiveTurnError(ctx context.Context, writer http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, localturn.ErrConfirmationGrantRefused):
		desktopwire.WriteError(writer, http.StatusForbidden, "confirmation_grant_refused",
			"The turn's unattended grant does not answer remote toolkit confirmations.")
	case errors.Is(err, localturn.ErrLocalWorkDisabled):
		desktopwire.WriteError(writer, http.StatusForbidden, "local_work_disabled",
			"Local work is turned off for this deployment (native client policy local_work.allowed).")
	case errors.Is(err, localturn.ErrNotFound), errors.Is(err, localturn.ErrInvalid):
		desktopwire.WriteError(writer, http.StatusNotFound, "local_turn_not_found",
			"The local turn was not found for this caller in this project.")
	case errors.Is(err, localturn.ErrAlreadyCommitted):
		desktopwire.WriteError(writer, http.StatusConflict, "local_turn_already_committed",
			"This local turn is already committed; a remote toolkit call needs a running turn.")
	case errors.Is(err, localturn.ErrExpired):
		desktopwire.WriteError(writer, http.StatusGone, "local_turn_expired", "This local turn passed its deadline.")
	default:
		if !errors.Is(err, localturn.ErrUnavailable) {
			slog.ErrorContext(ctx, "remote toolkit call: local turn check failed", "err", err)
		}
		writer.Header().Set("Retry-After", "1")
		desktopwire.WriteError(writer, http.StatusServiceUnavailable, "remote_toolkit_unavailable_now",
			"The local turn cannot be checked right now. Retry.")
	}
}

func writeAuthorizationError(ctx context.Context, writer http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, storage.ErrRemoteToolNotInAgent):
		desktopwire.WriteError(writer, http.StatusForbidden, "tool_not_in_agent",
			"This tool is not one the running agent may call: its toolkit is not attached to the version, "+
				"the tool is not selected, or the version is not the turn's agent or one it nests.")
	case errors.Is(err, storage.ErrRemoteToolBlocked):
		desktopwire.WriteError(writer, http.StatusForbidden, "tool_blocked", "This toolkit or tool is blocked by the platform guardrails.")
	case errors.Is(err, storage.ErrRemoteToolkitRefMismatch):
		desktopwire.WriteError(writer, http.StatusForbidden, "toolkit_ref_mismatch",
			"toolkit_ref is not the reference resolveApplicationVersion gives this toolkit of this version.")
	case errors.Is(err, storage.ErrClientApplicationVersionUnresolvable):
		desktopwire.WriteError(writer, http.StatusUnprocessableEntity, "application_version_unresolvable",
			"This version cannot be resolved for execution: a cloud run of it would be refused too.")
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		desktopwire.WriteError(writer, http.StatusServiceUnavailable, "remote_toolkit_unavailable_now", "The call was cancelled.")
	default:
		if !errors.Is(err, storage.ErrContentUnavailable) {
			slog.ErrorContext(ctx, "remote toolkit call: authorization failed", "err", err)
		}
		writer.Header().Set("Retry-After", "1")
		desktopwire.WriteError(writer, http.StatusServiceUnavailable, "remote_toolkit_unavailable_now",
			"The agent version cannot be resolved right now. Retry.")
	}
}

// record writes the call's audit event: who, where, which tool of which
// toolkit, under which turn, with which confirmation, and how it ended. The
// arguments are recorded as a SHA-256 of their compact JSON, never as content.
func (h *remoteToolkitHandler) record(ctx context.Context, call *remoteCall, status int, started time.Time) {
	if call == nil {
		return
	}
	statusCode := int32(status)
	duration := float64(h.now().Sub(started).Microseconds()) / 1000
	confirmation := "none"
	if call.confirmedAt != "" {
		confirmation = "approved_at " + call.confirmedAt
	}
	outcome := call.outcome
	if outcome == "" {
		outcome = "unknown"
	}
	tool := call.toolName
	if call.toolkitType != "" {
		tool = call.toolkitType + "." + call.toolName
	}
	action := "remote toolkit call " + strconv.Quote(tool) + ": " + outcome +
		"; execution " + call.executionID + "; confirmation " + confirmation +
		"; arguments sha256 " + call.argumentsSHA256
	if runes := []rune(action); len(runes) > 512 {
		action = string(runes[:511]) + "…"
	}
	if !utf8.ValidString(action) {
		action = strings.ToValidUTF8(action, "")
	}
	project := call.project
	h.audit.Record(context.WithoutCancel(ctx), audit.Event{
		Timestamp:  h.now().UTC(),
		UserGUID:   audit.UserGUID(call.actor),
		ProjectID:  &project,
		EventType:  audit.EventTypeAgent,
		Action:     action,
		HTTPMethod: http.MethodPost,
		HTTPRoute:  RemoteToolkitPath,
		StatusCode: &statusCode,
		DurationMS: &duration,
		IsError:    status >= http.StatusBadRequest,
		EntityType: remoteToolkitAuditEntity,
		EntityGUID: audit.GUID(call.toolkit),
		EntityName: call.toolName,
	})
}

type statusRecorder struct {
	http.ResponseWriter
	status  int
	written bool
}

func (r *statusRecorder) WriteHeader(status int) {
	if !r.written {
		r.status, r.written = status, true
	}
	r.ResponseWriter.WriteHeader(status)
}

func (r *statusRecorder) Write(body []byte) (int, error) {
	r.written = true
	return r.ResponseWriter.Write(body)
}

func decodeRemoteToolkitBody(writer http.ResponseWriter, request *http.Request) (remoteToolkitBody, bool) {
	mediaType, _, err := mime.ParseMediaType(request.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" {
		desktopwire.WriteError(writer, http.StatusUnsupportedMediaType, "unsupported_media_type", "Content-Type must be application/json")
		return remoteToolkitBody{}, false
	}
	request.Body = http.MaxBytesReader(writer, request.Body, toolkitrun.MaxRequestBodyBytes)
	decoder := json.NewDecoder(request.Body)
	decoder.DisallowUnknownFields()
	var body remoteToolkitBody
	if err := decoder.Decode(&body); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			desktopwire.WriteError(writer, http.StatusRequestEntityTooLarge, "request_too_large", "request body too large")
			return remoteToolkitBody{}, false
		}
		desktopwire.WriteError(writer, http.StatusBadRequest, "invalid_remote_toolkit_call", "Invalid remote toolkit call.")
		return remoteToolkitBody{}, false
	}
	var extra json.RawMessage
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		desktopwire.WriteError(writer, http.StatusBadRequest, "invalid_remote_toolkit_call", "Invalid remote toolkit call.")
		return remoteToolkitBody{}, false
	}
	return body, true
}

func (h *remoteToolkitHandler) writeOutcome(writer http.ResponseWriter, toolkitID objectids.ToolkitID, outcome toolkitcalltoolapp.RunOutcome) {
	body := map[string]any{
		"ok":         outcome.Status == toolkitcalltoolapp.RunStatusOK,
		"task_id":    outcome.ExecutionID,
		"toolkit_id": toolkitField(toolkitID),
		"tool_name":  outcome.ToolName,
	}
	if outcome.ToolkitType != "" {
		body["toolkit_type"] = outcome.ToolkitType
	}
	switch outcome.Status {
	case toolkitcalltoolapp.RunStatusOK:
		body["status"] = "ok"
		if outcome.Truncated {
			body["truncated"] = true
		} else if raw := json.RawMessage(outcome.ResultJSON); len(raw) > 0 && json.Valid(raw) {
			body["result"] = raw
		} else {
			body["result"] = outcome.ResultJSON
		}
		desktopwire.WriteJSON(writer, http.StatusOK, body)
	case toolkitcalltoolapp.RunStatusToolError:
		// The run reached the tool and the tool raised: the answer the agent
		// loop needs, not a transport failure.
		body["status"] = "tool_error"
		body["error"] = outcome.ErrorMessage
		desktopwire.WriteJSON(writer, http.StatusOK, body)
	case toolkitcalltoolapp.RunStatusAuthorizationRequired:
		body["error"] = "mcp_authorization_required"
		body["message"] = outcome.ErrorMessage
		body["authorization_required"] = clientAuthorizationRequest(outcome)
		if outcome.AuthorizationRetry != nil {
			body["authorization_retry"] = outcome.AuthorizationRetry
		}
		desktopwire.WriteJSON(writer, http.StatusConflict, body)
	case toolkitcalltoolapp.RunStatusUnsupportedToolkit, toolkitcalltoolapp.RunStatusUnknownTool:
		body["error"] = "remote_tool_unsupported"
		body["reason"] = string(outcome.Status)
		body["message"] = outcome.ErrorMessage
		desktopwire.WriteJSON(writer, http.StatusUnprocessableEntity, body)
	case toolkitcalltoolapp.RunStatusEffectRefused, toolkitcalltoolapp.RunStatusPolicyRefused, toolkitcalltoolapp.RunStatusSensitiveRefused:
		// The worker's typed refusal of the tool (API_CONTRACT: 422
		// worker_refused, the read-only sentence). Before the typed statuses
		// this arrived as an UNKNOWN_TOOL result and read "unknown_tool".
		body["error"] = "remote_tool_unsupported"
		body["reason"] = "worker_refused"
		body["message"] = h.workerRefusalSentence(outcome.ToolName)
		desktopwire.WriteJSON(writer, http.StatusUnprocessableEntity, body)
	default:
		switch {
		case outcome.WorkerCannotRunTool():
			// UNSUPPORTED_CAPABILITY: the worker cannot run the tool here
			// (the documented worker_refused answer; an older Rust worker's
			// effect refusal arrived this way).
			body["error"] = "remote_tool_unsupported"
			body["reason"] = "worker_refused"
			body["message"] = h.workerRefusalSentence(outcome.ToolName)
			desktopwire.WriteJSON(writer, http.StatusUnprocessableEntity, body)
		default:
			body["error"] = "remote_toolkit_failed"
			body["message"] = outcome.ErrorMessage
			desktopwire.WriteJSON(writer, http.StatusBadGateway, body)
		}
	}
}

func (h *remoteToolkitHandler) workerRefusalSentence(toolName string) string {
	if h.worker == workerRust {
		return "This deployment's agent worker runs only read-only, non-sensitive tools in a remote toolkit call, " +
			"and refused " + strconv.Quote(toolName) + "."
	}
	return "This deployment's agent worker refused to run " + strconv.Quote(toolName) + " in a remote toolkit call."
}

// clientAuthorizationRequest renders the challenge in the fields of
// ClientFrameMcpAuthorizationRequest, the shape a chat stream's
// `mcp_authorization_required` frame already carries.
func clientAuthorizationRequest(outcome toolkitcalltoolapp.RunOutcome) map[string]any {
	request := map[string]any{"tool_name": outcome.ToolName}
	if challenge := outcome.AuthorizationRequired; challenge != nil {
		request["toolkit_name"] = challenge.ToolkitName
		request["toolkit_type"] = challenge.ToolkitType
		request["toolkit_id"] = challenge.ToolkitID
		request["server_url"] = challenge.ServerURL
		if challenge.ResourceMetadataURL != "" {
			request["resource_metadata_url"] = challenge.ResourceMetadataURL
		}
		if len(challenge.ResourceMetadata) > 0 && json.Valid(challenge.ResourceMetadata) {
			request["resource_metadata"] = challenge.ResourceMetadata
		}
	}
	return request
}

func (h *remoteToolkitHandler) writeRunError(ctx context.Context, writer http.ResponseWriter, toolkitID objectids.ToolkitID, err error) {
	if writeSafetyRefusal(writer, err) {
		return
	}
	var pending *toolkitcalltoolapp.PendingRun
	switch {
	case errors.As(err, &pending) && pending.Replayed:
		// A retry of a key whose run another attempt admitted and is still
		// running: nothing was started again.
		desktopwire.WriteJSON(writer, http.StatusConflict, map[string]any{
			"ok": false, "error": "remote_toolkit_in_progress", "task_id": pending.ExecutionID, "toolkit_id": toolkitField(toolkitID),
			"message": "The call with this Idempotency-Key is still running. Retry later with the same key and body; " +
				"the retry answers its result once it finishes. It never runs the tool again.",
		})
	case errors.As(err, &pending):
		desktopwire.WriteJSON(writer, http.StatusGatewayTimeout, map[string]any{
			"ok": false, "error": "remote_toolkit_timeout", "task_id": pending.ExecutionID, "toolkit_id": toolkitField(toolkitID),
			"message": "The tool did not finish within the bounded wait and is still running. Replay this request " +
				"with the SAME Idempotency-Key and body to receive its result; a new key would run the tool again.",
		})
	case errors.Is(err, executionapp.ErrDispatchRefused):
		// The run is already failed with this message (shared 0197): a
		// worker egress allowlist that cannot be assembled.
		refusal, _ := executionapp.AsDispatchRefusal(err)
		desktopwire.WriteJSON(writer, http.StatusUnprocessableEntity, map[string]any{
			"ok": false, "error": strings.ToLower(refusal.Code), "toolkit_id": toolkitField(toolkitID), "message": refusal.Message,
		})
	case errors.Is(err, toolkitcalltoolapp.ErrToolkitNotVisible):
		desktopwire.WriteError(writer, http.StatusNotFound, "toolkit_not_found", "The toolkit was not found in this project.")
	case errors.Is(err, executionapp.ErrIdempotencyConflict):
		desktopwire.WriteError(writer, http.StatusConflict, "idempotency_conflict",
			"This request key already belongs to a different tool input.")
	case errors.Is(err, toolkitcalltoolapp.ErrUnsupportedToolkitType):
		// The pre-admission verdict (the worker capability snapshot): nothing
		// was written and nothing ran.
		desktopwire.WriteJSON(writer, http.StatusUnprocessableEntity, map[string]any{
			"ok": false, "error": "remote_tool_unsupported", "reason": "unsupported_toolkit", "toolkit_id": toolkitField(toolkitID),
			"message": toolkitcalltoolapp.UnsupportedToolkitTypeSentence(err),
		})
	case errors.Is(err, toolkitcalltoolapp.ErrInvalidToolRun),
		errors.Is(err, toolkitcalltoolapp.ErrInvalidAuthoritativeToolRunInput):
		desktopwire.WriteError(writer, http.StatusBadRequest, "invalid_remote_toolkit_call", "Invalid remote toolkit call.")
	case errors.Is(err, toolkitcalltoolapp.ErrToolkitSettingsResolutionUnavailable),
		errors.Is(err, storage.ErrContentUnavailable):
		writer.Header().Set("Retry-After", "1")
		desktopwire.WriteError(writer, http.StatusServiceUnavailable, "remote_toolkit_unavailable_now",
			"The toolkit's settings could not be resolved right now. Retry.")
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		desktopwire.WriteError(writer, http.StatusServiceUnavailable, "remote_toolkit_unavailable_now", "The call was cancelled.")
	default:
		slog.ErrorContext(ctx, "remote toolkit call failed", "err", err)
		desktopwire.WriteError(writer, http.StatusInternalServerError, "remote_toolkit_failed", "The remote toolkit call failed.")
	}
}
