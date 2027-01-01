package pipelinetriggers

// The ONE admission path both entry points use.
//
// It is the chat composer's path, assembled the way the MCP server's
// `tools/call` assembles it: a conversation, a user participant for the acting
// identity, an agent participant pinned to the version through the MAPPING's
// `entity_settings.version_id`, and then `StartCurrentApplication`. Everything
// downstream — the frozen version snapshot, the runtime outbox row, budget and
// governance attribution, the message-trace machinery, cancel — is therefore
// identical to a run a person started by typing. A test in this package asserts
// that equality on the dispatch request itself rather than trusting this
// sentence.
//
// Why not admit with no chat rows at all: the seam does not offer it.
// `CurrentApplicationStartRequest.Validate` requires a conversation uuid and a
// participant id, and `ResolveCurrentApplication` re-resolves the target by
// joining `chat_participant_mapping` → `chat_participants` →
// `application_versions`. Reaching past the use case would mean assembling the
// runtime input a second time. See internal/api/v2/mcp/execute.go, which
// records the same decision at length.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/pipelineruns"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/runmandate"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/safety"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/credentialgovernance/profile"
	executiondomain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/execution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/runtime/securitycontext"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

// TriggerConversationSource marks the conversations this package creates.
//
// It is a new `chat_conversations.source` value beside `elitea`, `support` and
// `mcp`. The column is free text with no enumeration to extend, and the chat
// listing filters on `source` only when a caller asks for one — so an
// unattended run appears in the ordinary chat list, which is the whole point:
// a run nobody watched must still be findable by the person who owns the
// pipeline.
const TriggerConversationSource = "pipeline_trigger"

// The two participant entity names the turn resolver matches on, as literals.
const (
	applicationEntityName = "application"
	userEntityName        = "user"
)

// maxRunInput bounds the text an inbound caller may put in front of the
// pipeline. It is far below the use case's own 256 KiB ceiling because this is
// a webhook payload summary and not a chat message; a caller with more to say
// should put it behind a URL the pipeline fetches.
const maxRunInput = 16 * 1024

// maxRunConversationName bounds the list entry a person reads.
const maxRunConversationName = 120

var (
	// ErrRuntimeUnavailable is "this deployment cannot run anything".
	ErrRuntimeUnavailable = errors.New("pipelinetriggers: no agent runtime on this deployment")
	// ErrRunForbidden is "the identity this run would use may not run agents
	// in this project any more".
	ErrRunForbidden = errors.New("pipelinetriggers: the run identity lacks the run permission")
	// ErrVersionNotRunnable is "the version is gone, or is not a kind this
	// entry point may start".
	ErrVersionNotRunnable = errors.New("pipelinetriggers: the version cannot be run")
	// ErrAgentInputRequired is an AGENT trigger call that carries no text:
	// no `input` and no payload. A pipeline runs from its entry node on an
	// empty input; an agent has nothing to answer.
	ErrAgentInputRequired = errors.New("pipelinetriggers: an agent run needs input")
	// ErrTriggerKindChanged is a trigger whose version is no longer the kind
	// the credential was issued for (0142 `target_kind`). The inbound route
	// answers it with the one 401 refusal; a rotation re-issues the trigger.
	ErrTriggerKindChanged = errors.New("pipelinetriggers: the version changed kind since the trigger was issued")
	// ErrRunLimited is an AGENT trigger that already has too many runs in
	// flight, or started too many in the recent window (agentTriggerAdmissible),
	// and a webhook that has reached one of its limits (webhook_limits.go).
	ErrRunLimited = errors.New("pipelinetriggers: the trigger has reached its run limit")
	// ErrInputTooLarge is a body this package refuses before touching storage.
	ErrInputTooLarge = errors.New("pipelinetriggers: run input is too large")
	// ErrInvalidInput is an `input` the run cannot carry: text that is not
	// UTF-8, or that holds a NUL character. It is refused before anything is
	// written, and the inbound route answers it 422 naming `input`. It used to
	// reach the start use case's own validation and come back as an opaque
	// 503 "the pipeline run could not be started" (regression UI-PD-3).
	ErrInvalidInput = errors.New("pipelinetriggers: run input is not valid text")
)

// runTarget is the stored description of what a run starts. Every field comes
// from the DATABASE. Nothing here is read from a request.
type runTarget struct {
	ApplicationID objectids.ApplicationID
	VersionID     objectids.ApplicationVersionID
	Name          string
	// IsPipeline is `agent_type = 'pipeline'`. Every other version is an
	// ordinary AGENT (legacy issue 6656), which only the inbound trigger may
	// start: see targetKinds.
	IsPipeline bool
	// DeclaredVariables are the names the version declares, read the way
	// agent_chat.sql reads them: the `application_variables` rows, and the
	// `meta.variables` mirror only for a version with no rows. An agent run
	// may re-value these and nothing else (agentrun.go).
	DeclaredVariables []string
}

// targetKinds says which versions an entry point may start.
type targetKinds int

const (
	// pipelinesOnly is the SCHEDULE half. A schedule is a pipeline facility,
	// and an agent has no entry node to run from an empty input.
	pipelinesOnly targetKinds = iota
	// pipelinesAndAgents is the INBOUND TRIGGER (legacy issue 6656). An agent
	// webhook was a shipped legacy capability; the trigger credential, the
	// signature modes and the replay dedupe are the same for both kinds.
	pipelinesAndAgents
)

// resolveRunTarget confirms the version exists in this project and is a kind
// the entry point may start.
//
// The kind check is not decoration. A schedule row that outlived a version
// edited from a pipeline into an ordinary agent would otherwise become an
// unattended way to run something its author never scheduled as one.
//
// `agent_type` is NOT immutable: a version update may change it
// (applications/handler.go). So the inbound trigger, which admits both
// kinds, checks one more thing in admit: that the version is still the kind
// the trigger row was ISSUED for (`target_kind`, 0142). Without it a trigger
// minted for a pipeline would start an agent once an editor converted the
// version, with the sender's payload as the prompt and no credential ever
// issued for an agent.
func (h *Handler) resolveRunTarget(
	ctx context.Context, schema string, versionID objectids.ApplicationVersionID, kinds targetKinds,
) (runTarget, error) {
	var target runTarget
	var variables string
	// THE DECLARED NAMES COME FROM THE AUTHORITATIVE STORE.
	// `application_variables` is where a version's variables live; the
	// `meta.variables` array is a MIRROR that only some write paths keep
	// (agent_chat.sql states the whole argument). A legacy-migrated,
	// imported or forked agent has the rows and no mirror, so reading the
	// mirror alone declared nothing for it, and every `variables` value a
	// sender wrote was dropped without a word. The mirror is the fallback,
	// type-gated to an array, exactly as that projection reads it.
	err := h.pool.QueryRow(ctx, fmt.Sprintf(`
SELECT version.application_id, version.id, COALESCE(application.name, version.name),
       version.agent_type = 'pipeline',
       COALESCE(
           (
               SELECT jsonb_agg(jsonb_build_object('name', declared.name) ORDER BY declared.id)
                 FROM %[1]s.application_variables AS declared
                WHERE declared.application_version_id = version.id
           ),
           CASE
               WHEN jsonb_typeof(version.meta::jsonb -> 'variables') = 'array'
               THEN version.meta::jsonb -> 'variables'
               ELSE '[]'::jsonb
           END
       )::text
  FROM %[1]s.application_versions AS version
  JOIN %[1]s.applications AS application ON application.id = version.application_id
 WHERE version.id = $1
   AND COALESCE(application.meta->>'system', '') = ''`, schema), versionID,
	).Scan(&target.ApplicationID, &target.VersionID, &target.Name, &target.IsPipeline, &variables)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return runTarget{}, ErrVersionNotRunnable
		}
		return runTarget{}, err
	}
	if !target.IsPipeline && kinds != pipelinesAndAgents {
		return runTarget{}, ErrVersionNotRunnable
	}
	target.DeclaredVariables = declaredVariableNames([]byte(variables))
	return target, nil
}

// authorizeRunIdentity RE-RESOLVES the run identity's permission in the
// project, at fire time.
//
// This is rule 4 of the package doc and the answer to "who does a scheduled run
// execute as". It is called on EVERY inbound trigger and EVERY schedule fire,
// never once at save time: a credential or a cron that keeps working after its
// owner lost access is a standing privilege escalation that nobody would see,
// because there is no interactive session to fail.
//
// FAIL CLOSED. No resolver means no decision, and no decision must not mean
// "allowed" for the one capability here that spends money and drives tools.
func (h *Handler) authorizeRunIdentity(ctx context.Context, projectID objectids.ProjectID, userID objectids.UserID) error {
	allowed, err := HoldsRunPermission(ctx, h.permissions, projectID, userID)
	if err != nil || !allowed {
		return ErrRunForbidden
	}
	return nil
}

// ErrNoRunPermissionResolver is HoldsRunPermission's answer without a
// resolver: no decision, never a refusal.
var ErrNoRunPermissionResolver = errors.New("pipeline triggers: no permission resolver")

// HoldsRunPermission resolves whether userID holds RunPermission in projectID,
// in RunPermissionMode. It is the one run-identity check: a trigger, a
// schedule fire and an agent heartbeat act (#1868) all call it, so they
// cannot drift apart. No resolver is no decision, as a resolver error is:
// both are returned as errors, and each caller decides what no decision
// means (a trigger refuses, a heartbeat act fails).
func HoldsRunPermission(ctx context.Context, permissions auth.PermissionResolver, projectID objectids.ProjectID, userID objectids.UserID) (bool, error) {
	return holdsPermission(ctx, permissions, projectID, userID, RunPermission)
}

// HoldsPermissionNow is HoldsRunPermission for another permission: the live
// check of one call of a running turn (ADR-0080).
func HoldsPermissionNow(
	ctx context.Context, permissions auth.PermissionResolver, projectID objectids.ProjectID,
	userID objectids.UserID, permission string,
) (bool, error) {
	return holdsPermission(ctx, permissions, projectID, userID, permission)
}

// holdsPermission resolves whether userID holds permission in projectID, in
// RunPermissionMode.
func holdsPermission(
	ctx context.Context, permissions auth.PermissionResolver, projectID objectids.ProjectID,
	userID objectids.UserID, permission string,
) (bool, error) {
	if permissions == nil {
		return false, ErrNoRunPermissionResolver
	}
	id := userID.String()
	resolution, err := permissions.ResolvePermissions(ctx, auth.User{ID: id, UserID: id},
		RunPermissionMode, projectID.String())
	if err != nil {
		return false, err
	}
	for _, held := range resolution.Permissions {
		if held == permission {
			return true, nil
		}
	}
	return false, nil
}

// authorizeRun checks the run identity, and for a governed run writes the
// mandate into the security context. A delegated_background mandate runs as
// its subject, re-checked here as any run identity is; an autonomous one has
// no subject, and ActorUserID is attribution only.
func (h *Handler) authorizeRun(ctx context.Context, request runRequest) (context.Context, runRequest, error) {
	if request.Resolution != nil {
		// The mode this run's mandate check was made under: the admission is
		// judged by the same one (ADR-0039 Amendment 2).
		ctx = profile.WithResolution(ctx, *request.Resolution)
	}
	if request.Authority != nil {
		ctx = securitycontext.WithRunAuthority(ctx, *request.Authority)
		if request.Authority.SubjectUserID.Valid() {
			request.ActorUserID = request.Authority.SubjectUserID
			if err := h.authorizeRunIdentity(ctx, request.ProjectID, request.ActorUserID); err != nil {
				return ctx, request, err
			}
		}
		return ctx, request, nil
	}
	return ctx, request, h.authorizeRunIdentity(ctx, request.ProjectID, request.ActorUserID)
}

// runOutcome is what an admitted run reports back.
type runOutcome struct {
	ExecutionID       string
	ConversationUUID  string
	ResponseMessageID string
	ApplicationID     objectids.ApplicationID
	// VersionID is the version the run executed, and ReleaseID the release,
	// zero when the run executed none (ADR-0069 decision 8).
	VersionID objectids.ApplicationVersionID
	ReleaseID objectids.ReleaseID
	// InputSource is `input` or `payload` for an agent run, and empty for a
	// pipeline run. The inbound audit row records it.
	InputSource string
}

// runRequest is one unattended start.
type runRequest struct {
	ProjectID objectids.ProjectID
	// ActorUserID is the identity the run executes as: the trigger's creator,
	// or the schedule's author. Never a value from the request.
	ActorUserID objectids.UserID
	VersionID   objectids.ApplicationVersionID
	// Input is the text placed in front of the pipeline. It may be empty; a
	// pipeline started with no input runs its graph from its own entry node,
	// which is what a webhook with no body means.
	Input string
	// TimeZone is the IANA zone the date of the run is in (issue 4932): a
	// schedule's own zone. Empty is UTC, as for a webhook.
	TimeZone string
	// Origin names the entry point in the conversation name and meta, so a
	// person opening the chat list can tell a webhook run from a cron run
	// without opening either.
	Origin string
	// Kinds is which versions this entry point may start. The zero value is
	// pipelinesOnly, so a new caller has to opt in to agents.
	Kinds targetKinds
	// Payload is the raw request body of an inbound call. It is read only
	// for an AGENT version whose body carries no `input` (agentrun.go).
	Payload []byte
	// PayloadSource labels the payload's envelope (agentrun.go).
	PayloadSource payloadSource
	// Variables are the caller's values for the agent's declared variables.
	// Only names the version declares are used. The inbound route passes
	// them only for a trigger that opts in (controls.go).
	Variables map[string]json.RawMessage
	// TriggerID is the inbound trigger row that admitted this run, and is
	// zero for a schedule. It is stamped on the conversation, and it is what
	// the agent run limit counts (agentTriggerAdmissible).
	TriggerID objectids.ObjectID
	// WebhookID is the id of the inbound webhook that admitted this run, and
	// is empty for a legacy trigger and for a schedule. It takes the place of
	// TriggerID in the conversation meta and in the run limit.
	WebhookID string
	// WebhookOverrides are the limits the webhook sets for itself; the zero
	// value takes the platform defaults (webhook_limits.go).
	WebhookOverrides platformconfig.WebhookOverrides
	// OnApprovalRequired is the webhook's own action at an approval; empty
	// takes the platform default. A legacy trigger and a schedule leave it
	// empty and are read from elitea_runtime.unattended_approval_settings.
	OnApprovalRequired string
	// TriggerKind is the kind the inbound trigger was issued for. When it is
	// set, a version of another kind is refused with ErrTriggerKindChanged.
	TriggerKind string
	// ScheduleID stamps the conversation with the schedule that started it, and
	// is zero for an inbound trigger. It is what the OVERLAP check reads: "is
	// this schedule's previous run still streaming" is answerable from the
	// transcript alone, so no extra column has to be kept in step with the
	// runtime's own state.
	ScheduleID objectids.ObjectID
	// Authority is the mandate a governed run runs under (governed.go); nil
	// with credential governance off. Its subject, when it has one, is the
	// run identity in place of ActorUserID.
	Authority *securitycontext.RunAuthority
	// MandateTarget is what Authority's fire-time check read: a refusal the
	// start makes later (a thread's agent at another version) is recorded
	// against it (governed.go). Set with Authority.
	MandateTarget runmandate.Target
	// Resolution is the credential governance mode the mandate check was
	// made under; nil with credential governance off.
	Resolution *profile.Resolution
}

// triggerRef is what the conversation of the run and the run limit know the
// trigger by: the GUID of a legacy trigger, or the GUID of a webhook. Empty
// for a schedule.
func (r runRequest) triggerRef() string {
	if r.WebhookID != "" {
		return r.WebhookID
	}
	if r.TriggerID.Valid() {
		return r.TriggerID.String()
	}
	return ""
}

// checkRunInput is the check of a run's caller or stored input, before
// anything else: at most maxRunInput bytes (ErrInputTooLarge), UTF-8 text
// without NUL characters (ErrInvalidInput). admit and admitThread share it.
func checkRunInput(input string) error {
	if len(input) > maxRunInput {
		return ErrInputTooLarge
	}
	if !utf8.ValidString(input) || strings.ContainsRune(input, '\x00') {
		return ErrInvalidInput
	}
	return nil
}

// admit runs the whole sequence: authorize, resolve, create the transcript,
// start.
func (h *Handler) admit(ctx context.Context, schema string, request runRequest) (runOutcome, error) {
	if h.pool == nil || h.start == nil {
		return runOutcome{}, ErrRuntimeUnavailable
	}
	if err := checkRunInput(request.Input); err != nil {
		return runOutcome{}, err
	}
	ctx, request, err := h.authorizeRun(ctx, request)
	if err != nil {
		return runOutcome{}, err
	}
	target, err := h.resolveRunTarget(ctx, schema, request.VersionID, request.Kinds)
	if err != nil {
		return runOutcome{}, err
	}
	if request.TriggerKind != "" && request.TriggerKind != targetKindOf(target) {
		return runOutcome{}, ErrTriggerKindChanged
	}
	// The limits of a webhook (webhook_limits.go): a pipeline has them too.
	if request.WebhookID != "" {
		if err := h.webhookAdmissible(ctx, schema, request); err != nil {
			return runOutcome{}, err
		}
	}
	var variables []agentVariable
	inputSource := ""
	if !target.IsPipeline {
		// An AGENT runs on the text it is given (legacy issue 6656). It has
		// no entry node to start from, so an empty input is refused here,
		// before any row is written.
		var fromPayload bool
		request.Input, fromPayload, err = agentRunInput(request.Input, request.Payload, request.PayloadSource)
		if err != nil {
			return runOutcome{}, err
		}
		inputSource = inputSourceInput
		if fromPayload {
			inputSource = inputSourcePayload
		}
		variables = agentVariables(target.DeclaredVariables, request.Variables)
		// A webhook has its own limits, for both kinds (below); the limit of an
		// agent trigger stays for the old triggers.
		if ref := request.triggerRef(); ref != "" && request.WebhookID == "" {
			if err := h.agentTriggerAdmissible(ctx, schema, ref); err != nil {
				return runOutcome{}, err
			}
		}
	} else if isWebhookOrigin(request.Origin) {
		var fromPayload bool
		request.Input, fromPayload = pipelineWebhookInput(request.Input, request.Payload, request.PayloadSource)
		if fromPayload {
			inputSource = inputSourcePayload
		}
	}

	conversationUUID, participantID, err := h.prepareRunConversation(ctx, schema, request, target, variables, inputSource)
	if err != nil {
		return runOutcome{}, err
	}
	// ADR-0041 decision 5 (#1491): the run's on_approval_required snapshot
	// is written before the run can pause.
	if err := h.recordRunApprovalPolicy(ctx, request, conversationUUID); err != nil {
		h.discardRunConversation(ctx, schema, conversationUUID)
		return runOutcome{}, err
	}

	startRequest := agentexecutionapp.CurrentApplicationStartRequest{
		ProjectID:           request.ProjectID,
		ActorUserID:         request.ActorUserID,
		ConversationUUID:    conversationUUID,
		TargetParticipantID: participantID,
		QuestionID:          uuid.NewString(),
		UserInput:           request.Input,
		TimeZone:            request.TimeZone,
		// Both origins this package serves are unattended. For a PIPELINE a
		// webhook with no body and a schedule with no input are both
		// ordinary, and both run the graph from its entry node (UI-PD-3). An
		// AGENT's input is never empty here: agentRunInput refused it, so the
		// use case keeps its own refusal of an empty agent turn.
		AllowEmptyUserInput: target.IsPipeline,
		// Stamped on the execution row (shared 0140), so the analytics
		// active-user reads do not count ActorUserID as active because this
		// unattended run executed under their name (legacy issue 6802).
		TriggerOrigin: executionTriggerOrigin(request.Origin),
	}
	// The grant of the webhook (webhook_grant_admit.go): the run does not ask
	// only if the stored grant still holds against the world as it is now.
	// The start admits it again with the frozen toolkits of this very run.
	var giveBackRun func()
	startRequest.WebhookGrant, giveBackRun = h.webhookGrantFor(ctx, schema, request, target)
	// The place the delivery took in the hour is given back when the run does not
	// start, or starts without the grant, so a sender that retries is not counted
	// twice.
	defer func() {
		if giveBackRun != nil && (startRequest.WebhookGrant == nil || err != nil) {
			giveBackRun()
		}
	}()
	outcome, err := h.start.StartCurrentApplication(ctx, startRequest)
	if reason, refused := grantRefusalLapse(err); refused && startRequest.WebhookGrant != nil {
		// The grant, not the run, was refused. It ends, and the run starts
		// again as a run that asks.
		if reason != "" {
			if voidErr := h.VoidWebhookGrants(ctx, request.ProjectID, uuid.MustParse(request.WebhookID), reason); voidErr != nil {
				h.log().Error("pipelinetriggers: the grant of a webhook could not be lapsed", "reason", reason, "err", voidErr)
			}
		}
		startRequest.WebhookGrant = nil
		outcome, err = h.start.StartCurrentApplication(ctx, startRequest)
	} else if errors.Is(err, safety.ErrExecutionSuspended) && startRequest.WebhookGrant != nil {
		if voidErr := h.VoidWebhookGrants(ctx, request.ProjectID, uuid.MustParse(request.WebhookID), repos.WebhookGrantLapseAgentSuspended); voidErr != nil {
			h.log().Error("pipelinetriggers: the grant of a webhook could not be lapsed", "err", voidErr)
		}
	}
	if err != nil {
		// NOT relabelled as ErrInvalidInput, even when the use case answers
		// ErrInvalidCurrentAgentStart. Every input refusal that use case can
		// make is made above first (size, UTF-8, NUL; empty input is allowed
		// through AllowEmptyUserInput), so an ErrInvalidCurrentAgentStart that
		// still arrives here has a cause the caller did not write: a stored
		// row the freezer or the context policy refused, or a request this
		// package assembled wrongly. Relabelling it answered 422 "`input` is
		// not valid" — telling a sender to fix a body that was fine — and
		// skipped the caller's error log. It is our fault, reported as one.
		//
		// The turn was never admitted, so the conversation created a moment ago
		// holds nothing and never will. Left behind, a misconfigured webhook
		// retried by its sender fills the chat list with empty transcripts.
		h.discardRunConversation(ctx, schema, conversationUUID)
		return runOutcome{}, fmt.Errorf("pipelinetriggers: start pipeline run: %w", err)
	}

	// #876's second half: pipeline.run.started fires for BOTH entry points
	// (this is the one admission path both use), and schedule.fired
	// additionally fires when a schedule — not an inbound trigger — is what
	// admitted this run. Both are "admitted", not "finished" — see
	// internal/events.EventPipelineRunSucceeded's doc comment for why this
	// package does not also emit the run's eventual outcome.
	//
	// An AGENT run emits neither and records no pipeline run below. Both
	// events and the run row are the PIPELINE vocabulary of the webhook
	// catalogue; an agent run reported as "pipeline.run.started" would be a
	// false statement to every subscriber.
	if h.events != nil && target.IsPipeline {
		projectID := request.ProjectID.String()
		h.events.Emit(ctx, projectID, "pipeline.run.started", map[string]any{
			"execution_id":      outcome.ExecutionID,
			"conversation_uuid": conversationUUID,
			"application_id":    target.ApplicationID,
			"version_id":        target.VersionID,
			"origin":            request.Origin,
		})
		if request.ScheduleID.Valid() {
			h.events.Emit(ctx, projectID, "schedule.fired", map[string]any{
				"schedule_id":       request.ScheduleID,
				"execution_id":      outcome.ExecutionID,
				"conversation_uuid": conversationUUID,
				"application_id":    target.ApplicationID,
				"version_id":        target.VersionID,
			})
		}
	}

	// The write half of pipeline.run.succeeded/failed (the SSRF-hardening
	// wave's follow-up to #876's second half): a row this run's EVENTUAL
	// settlement hook (internal/application/pipelineruns.NewSettlementHook)
	// looks up by execution id once the claim-fence machinery decides this
	// run's outcome, minutes from now on a worker's own schedule. Best
	// effort and independent of h.events above: a webhook subscriber only
	// needs THIS row to exist by the time settlement happens, not for the
	// admission events to also be wired.
	if h.runTracker != nil && target.IsPipeline {
		if err := h.runTracker.RecordRunStart(ctx, pipelineruns.Run{
			ExecutionID:      outcome.ExecutionID,
			ProjectID:        request.ProjectID.String(),
			ApplicationID:    target.ApplicationID,
			VersionID:        target.VersionID,
			ConversationUUID: conversationUUID,
			// request.Origin is already OriginWebhook or OriginSchedule
			// (triggers.go) — the same value the conversation name and meta
			// are stamped with, so a person reading either surface sees one
			// vocabulary.
			Origin: request.Origin,
		}); err != nil {
			// A failure here means the run's EVENTUAL outcome cannot be
			// reported as a webhook event — not that the run itself is in
			// any doubt. The run was already admitted (StartCurrentApplication
			// above succeeded) and this is a secondary, best-effort signal;
			// logging and continuing is the same "degraded, not wrong" choice
			// webhook.NewDispatcher's own doc comment makes for its absent
			// delivery log.
			slog.Error("pipelinetriggers: record pipeline run start", "err", err, "execution_id", outcome.ExecutionID)
		}
	}

	// The version the run executed: the start says so, and the target is what
	// the caller asked for when it does not (a rollback to an earlier release
	// makes the two differ).
	executed := outcome.VersionID
	if !executed.Valid() {
		executed = target.VersionID
	}
	return runOutcome{
		ExecutionID:       outcome.ExecutionID,
		ConversationUUID:  conversationUUID,
		ResponseMessageID: outcome.ResponseMessageID,
		ApplicationID:     target.ApplicationID,
		VersionID:         executed,
		ReleaseID:         outcome.ReleaseID,
		InputSource:       inputSource,
	}, nil
}

func (h *Handler) prepareRunConversation(
	ctx context.Context, schema string, request runRequest, target runTarget, variables []agentVariable,
	inputSource string,
) (string, objectids.ParticipantID, error) {
	transaction, err := h.pool.Begin(ctx)
	if err != nil {
		return "", objectids.ParticipantID{}, fmt.Errorf("pipelinetriggers: begin run conversation: %w", err)
	}
	defer func() { _ = transaction.Rollback(ctx) }()

	metaFields := map[string]any{
		"conversation_type": TriggerConversationSource,
		"trigger_origin":    request.Origin,
		"started_at":        time.Now().UTC().Format(time.RFC3339),
	}
	if request.ScheduleID.Valid() {
		// The text of the GUID: the overlap check compares it with `->>`.
		metaFields["schedule_id"] = request.ScheduleID.String()
	}
	if ref := request.triggerRef(); ref != "" {
		// The text of the GUID of the trigger or of the webhook: the agent run
		// limit compares it with `->>`.
		metaFields["trigger_id"] = ref
	}
	if inputSource != "" {
		// A person opening the transcript can tell a sender's payload (data
		// from outside) from text the trigger holder wrote.
		metaFields["input_source"] = inputSource
	}
	meta, err := json.Marshal(metaFields)
	if err != nil {
		return "", objectids.ParticipantID{}, err
	}

	var conversationID objectids.ConversationID
	var conversationUUID string
	if err := transaction.QueryRow(ctx, fmt.Sprintf(`
INSERT INTO %s.chat_conversations (name, is_private, author_id, meta, source, created_at)
VALUES ($1, TRUE, $2, $3::jsonb, $4, now() AT TIME ZONE 'UTC')
RETURNING id, id::text`, schema),
		runConversationName(request.Origin, target.Name), request.ActorUserID,
		string(meta), TriggerConversationSource,
	).Scan(&conversationID, &conversationUUID); err != nil {
		return "", objectids.ParticipantID{}, fmt.Errorf("pipelinetriggers: create run conversation: %w", err)
	}

	authorMeta, err := json.Marshal(map[string]any{"id": request.ActorUserID})
	if err != nil {
		return "", objectids.ParticipantID{}, err
	}
	authorParticipantID, err := findOrCreateParticipant(ctx, transaction, schema, userEntityName, authorMeta)
	if err != nil {
		return "", objectids.ParticipantID{}, err
	}
	if err := mapParticipant(ctx, transaction, schema, conversationID, authorParticipantID, []byte(`{}`)); err != nil {
		return "", objectids.ParticipantID{}, err
	}

	agentMeta, err := json.Marshal(map[string]any{
		"id":         target.ApplicationID,
		"project_id": request.ProjectID,
	})
	if err != nil {
		return "", objectids.ParticipantID{}, err
	}
	agentParticipantID, err := findOrCreateParticipant(ctx, transaction, schema, applicationEntityName, agentMeta)
	if err != nil {
		return "", objectids.ParticipantID{}, err
	}
	// `version_id` goes on the MAPPING, not on the participant: the participant
	// is shared across conversations, while the version this run is pinned to
	// belongs to this conversation. ResolveCurrentApplicationTurn reads it from
	// exactly here, which is what makes a revoked-and-reissued trigger against
	// a NEW version run the new one.
	//
	// An agent's `variables` go there too: that is the request-level list
	// ResolveCurrentApplicationTurn reads as `application_variables_json`,
	// and the runtime re-values the version's declared variables from it.
	settings := map[string]any{"version_id": target.VersionID}
	if len(variables) > 0 {
		settings["variables"] = variables
	}
	agentSettings, err := json.Marshal(settings)
	if err != nil {
		return "", objectids.ParticipantID{}, err
	}
	if err := mapParticipant(ctx, transaction, schema, conversationID, agentParticipantID, agentSettings); err != nil {
		return "", objectids.ParticipantID{}, err
	}

	if err := transaction.Commit(ctx); err != nil {
		return "", objectids.ParticipantID{}, fmt.Errorf("pipelinetriggers: commit run conversation: %w", err)
	}
	return conversationUUID, agentParticipantID, nil
}

// The agent run limit (review finding on unattended spend). Every signed
// provider event is a distinct delivery, so replay dedupe does not bound how
// many runs a busy or abused repository starts, and each agent run is a model
// call billed to the project. Two bounds apply to an AGENT trigger:
//
//   - at most agentTriggerMaxInFlight runs still streaming, the inbound
//     twin of the schedule overlap rule; a run stuck streaming for longer
//     than agentTriggerInFlightHorizon no longer counts, so one wedged run
//     cannot close the trigger for good;
//   - at most agentTriggerMaxPerWindow runs started in agentTriggerWindow.
//
// Both are read from the transcript, as the overlap check is, so no counter
// has to be kept in step with the runtime. They are not a lock: deliveries
// that arrive in the same instant can each pass the check. The bound that
// holds is "about the limit plus the senders' own concurrency", not
// "unbounded". The gateway budget still applies to every run admitted: the
// run goes through the chat composer's own start use case.
const (
	agentTriggerMaxInFlight     = 4
	agentTriggerInFlightHorizon = "1 hour"
	agentTriggerMaxPerWindow    = 30
	agentTriggerWindow          = "10 minutes"
	// agentTriggerRetryAfterSeconds is the Retry-After a limited call gets.
	agentTriggerRetryAfterSeconds = "60"
)

// agentTriggerAdmissibleSQL names the source as a literal for the partial index
// chat_conversations_pipeline_trigger_idx (tenant 0286); see previousRunActiveSQL.
const agentTriggerAdmissibleSQL = `
SELECT
    count(*) FILTER (WHERE conversation.created_at > (now() AT TIME ZONE 'UTC') - $2::interval),
    count(*) FILTER (WHERE EXISTS (
        SELECT 1 FROM %[1]s.chat_message_group AS response
         WHERE response.conversation_id = conversation.id
           AND response.is_streaming
    ))
  FROM %[1]s.chat_conversations AS conversation
 WHERE conversation.source = 'pipeline_trigger'
   AND conversation.meta ->> 'trigger_id' = $1
   AND conversation.created_at > (now() AT TIME ZONE 'UTC') - GREATEST($2::interval, $3::interval)`

// agentTriggerAdmissible applies the agent run limit to one trigger.
//
// chat_conversations.created_at is a `timestamp` WITHOUT time zone holding the
// UTC wall clock, so the window is cut from now() AT TIME ZONE 'UTC'. A bare
// now() would be cast through the session time zone and, west of UTC, count
// no run at all.
func (h *Handler) agentTriggerAdmissible(ctx context.Context, schema, triggerRef string) error {
	var recent, inFlight int
	err := h.pool.QueryRow(ctx, fmt.Sprintf(agentTriggerAdmissibleSQL, schema),
		triggerRef,
		agentTriggerWindow, agentTriggerInFlightHorizon,
	).Scan(&recent, &inFlight)
	if err != nil {
		return fmt.Errorf("pipelinetriggers: read the agent run limit: %w", err)
	}
	if recent >= agentTriggerMaxPerWindow || inFlight >= agentTriggerMaxInFlight {
		return ErrRunLimited
	}
	return nil
}

// discardRunConversation removes a conversation whose turn was never admitted,
// through [repos.DiscardUnadmittedConversation]: guarded on `source` (a bug
// here cannot reach a person's own chat) and on the conversation holding no
// message group (one that somehow received a turn is never removed under it),
// and its participant mappings go first in the same transaction, because
// chat_participant_mapping's key does not cascade (#1429). The caller is
// already answering an error, so a failure is logged rather than returned.
func (h *Handler) discardRunConversation(ctx context.Context, schema, conversationUUID string) {
	if h.pool == nil || conversationUUID == "" {
		return
	}
	// The request context may already be dead (the client hung up on the very
	// error being reported). Cleanup belongs to the row, not to the request.
	if _, err := repos.DiscardUnadmittedConversation(context.WithoutCancel(ctx), h.pool, schema,
		conversationUUID, TriggerConversationSource); err != nil {
		slog.Default().WarnContext(ctx, "pipelinetriggers: discard run conversation failed",
			"event", "pipeline.trigger.discard_failed", "conversation_uuid", conversationUUID, "err", err)
	}
}

// findOrCreateParticipant is find-then-create. `chat_participants` has no
// unique key on (entity_name, entity_meta), so an INSERT cannot conflict and a
// create-first shape would make a second participant on every run.
func findOrCreateParticipant(
	ctx context.Context, transaction pgx.Tx, schema, entityName string, entityMeta []byte,
) (objectids.ParticipantID, error) {
	var participantID objectids.ParticipantID
	err := transaction.QueryRow(ctx, fmt.Sprintf(`
SELECT id FROM %s.chat_participants
WHERE entity_name = $1::text
  AND entity_meta ->> 'id' IS NOT DISTINCT FROM $2::jsonb ->> 'id'
  AND entity_meta ->> 'project_id' IS NOT DISTINCT FROM $2::jsonb ->> 'project_id'
ORDER BY seq
LIMIT 1`, schema), entityName, entityMeta).Scan(&participantID)
	if err == nil {
		return participantID, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return objectids.ParticipantID{}, fmt.Errorf("pipelinetriggers: look up %s participant: %w", entityName, err)
	}
	if err := transaction.QueryRow(ctx, fmt.Sprintf(`
INSERT INTO %s.chat_participants (id, entity_name, entity_meta, meta)
VALUES (gen_random_uuid(), $1, $2::jsonb, '{}'::json)
RETURNING id`, schema), entityName, entityMeta).Scan(&participantID); err != nil {
		return objectids.ParticipantID{}, fmt.Errorf("pipelinetriggers: create %s participant: %w", entityName, err)
	}
	return participantID, nil
}

// mapParticipant attaches a participant to the conversation. ON CONFLICT names
// the COLUMNS and not the constraint, for the reason in repos/conversations.go.
func mapParticipant(
	ctx context.Context, transaction pgx.Tx, schema string, conversationID objectids.ConversationID, participantID objectids.ParticipantID, settings []byte,
) error {
	if _, err := transaction.Exec(ctx, fmt.Sprintf(`
INSERT INTO %s.chat_participant_mapping (conversation_id, participant_id, entity_settings, created_at)
VALUES ($1, $2, $3::jsonb, now() AT TIME ZONE 'UTC')
ON CONFLICT (participant_id, conversation_id) DO NOTHING`, schema),
		conversationID, participantID, settings); err != nil {
		return fmt.Errorf("pipelinetriggers: map participant: %w", err)
	}
	return nil
}

func runConversationName(origin, pipelineName string) string {
	name := origin + ": " + pipelineName
	if utf8.RuneCountInString(name) <= maxRunConversationName {
		return name
	}
	return string([]rune(name)[:maxRunConversationName])
}

// executionTriggerOrigin maps this package's display origin to the execution
// row's trigger_origin. Every run this package admits is unattended, so an
// unknown value maps to webhook rather than to manual: counting an unattended
// run as a person's activity is the defect the column exists to stop.
func executionTriggerOrigin(origin string) executiondomain.TriggerOrigin {
	if origin == OriginSchedule {
		return executiondomain.TriggerOriginSchedule
	}
	return executiondomain.TriggerOriginWebhook
}
