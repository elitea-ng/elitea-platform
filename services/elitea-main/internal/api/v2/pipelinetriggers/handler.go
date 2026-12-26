// Package pipelinetriggers is the two unattended ways to start a pipeline:
// an inbound signed trigger (issue 192) and a cron schedule (issue 193).
//
// Legacy had both — `elitea_core/api/v2/pipeline_trigger.py` and
// `elitea_core/rpc/pipeline_scheduling.py`. The Go stack had neither. The three
// `/pipeline_trigger/` routes that used to exist here were the API surface of
// the legacy subsystem, they were gated behind a nil `PipelineRunner`, they
// 404ed in every deployment, and they were deleted with issue 126. This package
// is the capability, rebuilt on the runtime this service actually has.
//
// # THIS IS AN ENTRY POINT, NOT AN EXECUTION ENGINE
//
// Running a pipeline is already solved: the Python worker runs one through the
// agent-execution path and emits `pipeline_finish`. So both halves below end in
// the SAME call the chat composer makes — `StartCurrentApplication` — over the
// SAME conversation-and-participant shape the MCP server's `tools/call` builds
// (internal/api/v2/mcp/execute.go, whose decision record applies here verbatim
// and is not repeated). One admission path, one set of budget, governance and
// trace attribution, one transcript a person can open afterwards.
//
// That is also why `run.go` is shared rather than duplicated per entry point.
// A second assembler for one contract is the failure the support assistant
// refused to build and the failure MCP refused to build; a third refusal is
// this one.
//
// # AGENTS, NOT ONLY PIPELINES (legacy issue 6656)
//
// The inbound trigger also starts an ordinary AGENT version. The credential,
// the signature modes, the replay dedupe, the run identity and every refusal
// are the pipeline's. What differs — the agent's input and its variables — is
// in agentrun.go. What an agent trigger admits — the kind it was issued for,
// the provider events, the variable opt-in and the run limit — is in
// controls.go and run.go. The schedule half stays pipeline-only. The package
// keeps its name and its routes, because a sender's URL must not change.
//
// # THE AUTH STORY, WHICH IS THE WHOLE RISK
//
// The inbound trigger is the one shape in this service where getting
// authorization wrong is worst: an entry point into EXECUTION that is
// unauthenticated by session and authenticated by a credential somebody else
// holds. Issue 11 in this repository was exactly that class — a guard that did
// not cover the credential-backed path, so an unverified header selected any
// tenant's data. Four rules answer it, and each has a test that fails if it is
// removed:
//
//  1. NOTHING THE CALLER SENDS SELECTS A TENANT. The project id is a path
//     segment, but it only says WHERE TO LOOK. What is run comes out of the
//     stored row: `application_id`, `version_id` and `created_by` are read from
//     the database and never from the request. A caller who guesses another
//     project's id finds no row with their token's hash in it and gets the same
//     401 as a caller who guessed nothing. There is no header, body field or
//     query parameter this package reads to decide whose pipeline runs.
//
//  2. THE SECRET IS COMPARED IN CONSTANT TIME, against a SHA-256 stored beside
//     the row. `subtle.ConstantTimeCompare` on two 32-byte digests, never
//     `==` on the secret and never a vault read on this path. Hashing first is
//     what makes the comparison fixed-width, which is what makes it constant
//     time at all.
//
//  3. EVERY REFUSAL IS THE SAME REFUSAL. Unknown token, wrong secret, revoked
//     trigger, wrong project, deleted version — one status, one body, no
//     timing branch before the compare. A refusal that says WHICH of those it
//     was is an oracle for enumerating a deployment's pipelines.
//
//  4. A TRIGGER GRANTS NO MORE THAN ITS CREATOR HAS. The run executes as
//     `created_by`, and that user's project permission is RE-RESOLVED on every
//     inbound call. A token issued by someone who has since lost access stops
//     working, without anybody having to remember to revoke it. This is the
//     same rule the schedule half applies, for the same reason: a credential
//     that outlives its holder's access is a standing privilege escalation.
//
// # WHO A SCHEDULED RUN EXECUTES AS, AND THE OTHER TWO HARD QUESTIONS
//
// Issue 193 names three things that are hard about scheduled execution and are
// not the cron parsing. Answered here, on the record:
//
//   - WHO. The schedule's AUTHOR — `pipeline_schedules.author_id`, the user who
//     saved the schedule — re-validated at FIRE TIME, not at save time. A fire
//     resolves the author's permissions in the project exactly as an HTTP
//     request would and refuses if `models.chat.messages.create` is gone. There
//     is no platform principal and no implicit admin: a scheduled run can do
//     precisely what its author could do at the moment it fired.
//   - OVERLAP. SKIP. If the previous run of the same schedule has not settled,
//     the tick does not start a second one, does not stamp `last_run`, and
//     records `last_result = 'skipped_overlap'`. Queuing would let a pipeline
//     slower than its own cron build an unbounded backlog behind a schedule
//     nobody is watching, which is the failure mode a schedule is least able to
//     report.
//   - FAILURE VISIBILITY. Both, and they answer different questions. An audit
//     event answers "what happened on this platform" and is what an operator
//     reads. `pipeline_schedules.last_result` answers "is MY schedule working"
//     and is what the pipeline's own settings tab shows the person who made it.
//     An audit trail alone would leave the tenant with no answer at all.
//
// # WHERE THE SCHEDULE TICK RUNS, AND WHY NOT IN services/elitea-scheduler
//
// The recorded decision on issue 193 says scheduled pipelines "ride
// elitea-scheduler ... with the maintenance gate, and no catch-up storm on
// resume". The two BEHAVIOURS are honoured exactly, and are the reason this
// paragraph exists rather than a silent deviation on placement.
//
// elitea-scheduler's only dispatch primitive was a Redis PUBLISH of an
// `rpc_func` name onto the arbiter channel, which had no consumer in a Go stack
// (issue 305); it has since been deleted and the daemon dispatches nothing.
// Admitting a pipeline run means freezing a version
// snapshot and writing chat rows and the runtime outbox in ONE transaction,
// which is elitea-main's, and which has no remote entry point. So firing from
// that daemon would need a NEW service credential and a NEW inbound route whose
// only caller is the scheduler — a second door into execution, built for
// exactly the risk rule 1 above exists to close, and reachable by anyone who
// obtains one shared secret rather than one pipeline's.
//
// The tick therefore runs on elitea-main's own platform scheduler
// (internal/application/scheduling), which already leases occurrences across
// replicas and already carries one tenant-facing recurring job —
// `index.schedule.scan.v1`. That is the direction the platform has already
// taken: elitea-main's own `index.schedule.scan.v1` replaced the daemon's
// `index_scheduling` row.
//
// What moved with it, so nothing is lost:
//
//   - THE MAINTENANCE GATE. `schedulerun.go` reads the same two
//     `centry.platform_config` coordinates elitea-scheduler reads
//     (`maintenance` / `maintenance_enabled`) and suppresses DISPATCH ONLY,
//     once per tick, failing PERMISSIVE. elitea-main's platform scheduler had
//     no such gate before this package; the tenant workload is the first job on
//     it for which a closed platform must mean "start nothing".
//   - NO CATCH-UP STORM. A suppressed or skipped tick does not stamp
//     `last_run`, and due-ness is `next(last_run) <= now`, so a schedule that
//     missed six slots is due exactly ONCE when the window lifts. Both rules
//     are elitea-scheduler's, quoted in maintenance.go, and both are pinned by
//     tests here.
package pipelinetriggers

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"sync/atomic"

	"github.com/jackc/pgx/v5/pgxpool"

	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/pipelineruns"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/runmandate"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

// RunPermission is what a caller must hold in the project for a pipeline to
// start. It is `models.chat.messages.create` — the permission the chat composer
// itself requires — and not a new one, so neither entry point is a way around
// the gate on the interactive path. MCP's `tools/call` made the same choice for
// the same reason.
const RunPermission = "models.chat.messages.create"

// RunPermissionMode is the RBAC mode the run permission is resolved in.
const RunPermissionMode = auth.PermissionModeDefault

// ReadPermission and WritePermission gate the SETTINGS routes. They are the
// permissions the pipeline version's own read and update already use, so a
// person who may edit a pipeline may configure how it is started, and a person
// who may only look at one may only look at this too. No new permission is
// introduced, which is what keeps this package out of the shared RBAC corpus
// and off the "new grants need a new migration AND a manifest head bump" path.
const (
	ReadPermission  = "models.applications.version.details"
	WritePermission = "models.applications.version.update"
)

// AgentStartUseCase is the one execution entry point this package uses. It is
// deliberately the narrowest possible slice of the chat start use case: this
// package admits turns and never regenerates, continues or cancels one.
type AgentStartUseCase interface {
	StartCurrentApplication(
		context.Context,
		agentexecutionapp.CurrentApplicationStartRequest,
	) (agentexecutionapp.CurrentApplicationStartOutcome, error)
}

// HiddenVault is the global vault's HIDDEN bucket, as
// internal/api/v2/secrets/admin_hidden.go exposes it.
//
// The plaintext trigger secret lives there and nowhere else. The bucket is
// excluded from the `{{secret.<name>}}` merge every project workload resolves
// against, so a running agent cannot read another pipeline's trigger secret by
// interpolating a guessable name — which the regular bucket would permit,
// because the names here are derived from ids that appear in URLs.
type HiddenVault interface {
	StoreAdminHiddenSecret(ctx context.Context, name, value string) error
	LookupAdminHiddenSecret(ctx context.Context, name string) (string, error)
	DeleteAdminHiddenSecret(ctx context.Context, name string) error
}

// Handler serves the settings routes and the inbound trigger.
type Handler struct {
	// executionJobsSeen remembers that the shared execution jobs table exists
	// (lastrun.go), so a settings read does not probe for it every time.
	executionJobsSeen atomic.Bool
	// legacySecretsRetired remembers that a pass over the vault entries of the
	// legacy triggers ended with nothing left and nothing failed
	// (legacy_secrets.go), so the sweep does not repeat the deletes for ever.
	legacySecretsRetired atomic.Bool
	pool                 *pgxpool.Pool
	start                AgentStartUseCase
	vault                HiddenVault
	permissions          auth.PermissionResolver
	recorder             audit.Recorder
	logger               *slog.Logger
	events               EventEmitter
	runTracker           RunTracker
	// governed makes every unattended run mandate-bound (governed.go). Nil
	// with credential governance off.
	governed *runmandate.Service
	// threads starts the turns of `workspace_thread` targets
	// (workspacethread.go). Nil when no cloud executor is composed.
	threads ThreadRuns
	// rechecks and rechecksEnabled are the webhook accelerator's effect and
	// its live setting (recheck.go); nil where it is not composed.
	rechecks        ExternalConditionRechecker
	rechecksEnabled func(context.Context) (bool, error)
	recheckLimiter  recheckLimiter
	// connections checks that the owner's connections of a version work
	// before a webhook is made, moved or accepted (webhook_connections.go).
	// Nil where it is not composed.
	connections ConnectionChecker
	// grants voids the grants of a webhook when its owner changes
	// (webhook_owner.go). Nil until the grant store is composed.
	grants GrantVoider
	// grantStore is the store of the grants of "run without asking"
	// (webhook_grants.go). It is made from the pool, so every composition of
	// the handler has it.
	grantStore *repos.WebhookGrantStore
}

// EventEmitter is the seam to internal/events.Publisher, declared locally so
// this package does not import internal/events and close a cycle.
// *events.Publisher satisfies this structurally.
type EventEmitter interface {
	Emit(ctx context.Context, projectID, eventType string, payload any)
}

// RunTracker is the WRITE half of pipelineruns.Tracker — this package
// already imports internal/application/agentexecution and other
// application-layer packages directly (see run.go), so there is no cycle
// concern importing internal/application/pipelineruns too.
//
// admit() calls RecordRunStart, best-effort, in the SAME request that
// admits the run, so a LATER execution.AfterSettleHook
// (pipelineruns.NewSettlementHook) can look this execution id up once its
// outcome settles — see that package's doc comment for the full sequencing
// story.
type RunTracker interface {
	RecordRunStart(ctx context.Context, run pipelineruns.Run) error
}

// Option configures a Handler.
type Option func(*Handler)

// WithEvents wires the pipeline.run.started and schedule.fired producers
// (#876's second half) — both emitted from admit() in run.go, the ONE
// admission path both the inbound trigger and the schedule tick call. Left
// nil, admit() runs exactly as before.
//
// Guarded by present(), the same "typed nil boxed as a non-nil interface"
// check job.go's WithAgentStart uses: the composition root passes a
// *events.Publisher THROUGH this interface-typed parameter, and a nil
// *events.Publisher would otherwise become a non-nil EventEmitter that
// panics the first time admit() calls Emit on it.
func WithEvents(emitter EventEmitter) Option {
	return func(h *Handler) {
		if present(emitter) {
			h.events = emitter
		}
	}
}

// WithRunTracker wires admit()'s best-effort write to public.pipeline_runs
// (RunTracker's own doc comment). Left nil, admit() runs exactly as before —
// pipeline.run.started and schedule.fired still fire, but no LATER
// pipeline.run.succeeded/failed can ever be emitted for that run, since
// nothing recorded it as one. Same present() guard WithEvents and
// WithAgentStart use, for the same #86 typed-nil reason.
func WithRunTracker(tracker RunTracker) Option {
	return func(h *Handler) {
		if present(tracker) {
			h.runTracker = tracker
		}
	}
}

// WithAgentStart supplies the execution use case.
//
// Without it the inbound trigger and every scheduled fire refuse with 503 and
// say so. That is the honest degrade: a deployment with `runtime.enabled` off
// has no way to run a pipeline, and answering 202 with an execution id it never
// created would be the "route answers 200, nothing behind it" defect this
// repository keeps rediscovering.
func WithAgentStart(start AgentStartUseCase) Option {
	return func(h *Handler) { h.start = start }
}

// WithVault supplies the hidden-bucket vault. Without it a trigger cannot be
// created or revealed; the settings read and the schedule half still work.
func WithVault(vault HiddenVault) Option { return func(h *Handler) { h.vault = vault } }

// WithPermissions supplies the resolver used to RE-VALIDATE the trigger
// creator's and the schedule author's access at fire time.
//
// Without it every unattended run refuses. FAIL CLOSED: a handler that cannot
// decide must not decide "allowed" for the one capability here that spends
// money and drives tools. MCP's run path makes the same choice.
func WithPermissions(resolver auth.PermissionResolver) Option {
	return func(h *Handler) { h.permissions = resolver }
}

// WithAuditRecorder supplies the `centry.audit_events` writer.
//
// The inbound trigger is mounted ABOVE the Auth group, so the audit MIDDLEWARE
// never sees it — the middleware is inside that group by design, because a row
// built above authentication has no principal to file itself under. This
// package therefore writes its own row rather than inheriting one, and issue
// 192 asks for exactly that.
func WithAuditRecorder(recorder audit.Recorder) Option {
	return func(h *Handler) { h.recorder = recorder }
}

// WithLogger supplies the logger. A nil logger is replaced by the default.
func WithLogger(logger *slog.Logger) Option {
	return func(h *Handler) {
		if logger != nil {
			h.logger = logger
		}
	}
}

// NewHandler builds the handler. A nil pool is permitted: every route then
// answers its own "not available on this deployment" refusal instead of
// panicking, which is what keeps a composition without a database mountable.
func NewHandler(pool *pgxpool.Pool, options ...Option) *Handler {
	handler := &Handler{pool: pool, logger: slog.Default()}
	if pool != nil {
		handler.grantStore = repos.NewWebhookGrantStore(pool, platformconfig.WebhookGrantSettingsSource{Pool: pool})
		// The handler is its own voider: a void ends the grant, writes the
		// audit row and tells the owner (webhook_grants.go).
		handler.grants = handler
	}
	for _, option := range options {
		option(handler)
	}
	return handler
}

func (h *Handler) log() *slog.Logger {
	if h == nil || h.logger == nil {
		return slog.Default()
	}
	return h.logger
}

func writeJSON(w http.ResponseWriter, code int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(value)
}

// writeCodedError is writeError with the machine-readable `code` a client keys
// its message on.
func writeCodedError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, map[string]any{"error": message, "code": code})
}

func writeError(w http.ResponseWriter, code int, message string) {
	writeJSON(w, code, map[string]any{"error": message})
}
