package repos

// The approval decision ledger (ADR-0041 decision 5, issue #1491; shared
// 0211).
//
// Every path that raises or decides an approval writes one
// elitea_runtime.approval_ledger row in the SAME transaction as its state
// change, and mirrors the row to the security audit outbox as
// ai.elitea.security.v1.agent.approval (action agent.approval.<outcome>).
// A failed append fails the change: an approval without its evidence does
// not happen.
//
//   - root pauses: the terminal projection of agent_hitl_interrupt writes
//     the pause rows beside meta.hitl_interrupts, which is the UI projection
//     of these rows; the HITL continuation writes the decision rows in the
//     admission transaction that consumes the pending set.
//   - per-interrupt cards (0157): the raise, the decide compare-and-set and
//     every close.
//   - desktop remote toolkit confirmations (0155): the confirmation that is
//     asked for and the one that is consumed.
//   - Stop, regenerate and a refused governed continuation close the open
//     pauses of their response.
//
// A row holds references and digests only. The arguments are digested
// (argument_digest), never stored; a comment, an answer or an edit is never
// stored.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/unattended"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/db/sqlcgen"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
)

// Ledger paths, phases and outcomes (0211's CHECKs).
const (
	approvalPathRoot      = "root"
	approvalPathInterrupt = "interrupt"
	approvalPathDesktop   = "desktop"

	approvalPhasePause    = "pause"
	approvalPhaseNotice   = "notice"
	approvalPhaseDecision = "decision"

	ApprovalOutcomePaused            = "paused"
	ApprovalOutcomeUnattendedWaiting = "unattended_waiting"
	ApprovalOutcomeApproved          = "approved"
	ApprovalOutcomeRejected          = "rejected"
	ApprovalOutcomeEdited            = "edited"
	ApprovalOutcomeAnswered          = "answered"
	ApprovalOutcomeOther             = "other"
	ApprovalOutcomeTimedOut          = "timed_out"
	ApprovalOutcomeCancelled         = "cancelled"
	ApprovalOutcomeSuperseded        = "superseded"
	ApprovalOutcomeUnattendedFailed  = "unattended_failed"
	ApprovalOutcomeUnattendedSkipped = "unattended_skipped"
)

// The typed reasons of the system outcomes.
const (
	// ApprovalRequiredUnattendedCode is the typed error of an unattended run
	// that needed an approval and was set to fail (or could not skip).
	ApprovalRequiredUnattendedCode = "approval_required_unattended"
	// ApprovalTooManyWaitingCode is the typed error of a webhook run that
	// needed an approval while its webhook already had as many runs waiting as
	// it may (ADR-0069 decision 11 and 14.4).
	ApprovalTooManyWaitingCode = "too_many_waiting"
	// ApprovalTimedOutCode is the typed error of an unattended run whose
	// owner did not answer before the wait expired.
	ApprovalTimedOutCode = "approval_timed_out"
	// approvalSkippedReason is the reason of an unattended skip.
	approvalSkippedReason = "approval_skipped_unattended"
	// approvalRunEndedReason closes a pause whose run ended.
	approvalRunEndedReason = "run_ended"
)

// approvalCall names the call a pause is about. Every field is optional:
// a review node or a question names no tool.
type approvalCall struct {
	GuardrailType  string
	ToolName       string
	ToolkitName    string
	ToolkitType    string
	ArgumentDigest string
	// ResolvedTarget is where the call goes, as the card shows it (for
	// example `github: acme/widgets`), where the tool has a target.
	ResolvedTarget string
}

// approvalEntry is one ledger row.
type approvalEntry struct {
	ProjectID         objectids.ProjectID
	ExecutionID       string
	ResponseMessageID string
	ConversationUUID  string
	InterruptID       string
	InterruptKey      string
	Path              string
	Phase             string
	Outcome           string
	Action            string
	// ActorUserID is the person who decided; 0 is Main (a system row).
	ActorUserID   objectids.UserID
	TriggerOrigin string
	Call          approvalCall
	Reason        string
	// GrantID is the unattended grant (ADR-0045) that answered the
	// approval: set only on a user decision with reason unattended_grant.
	GrantID string
	// WebhookID and CallTarget are set only with reason webhook_grant: the
	// inbound webhook whose grant answered the approval, and the target the
	// call acted on (a repository, a project) where the tool has one.
	WebhookID  string
	CallTarget string
	// SignalContract is the signal contract of the desktop commit that
	// carries the exchange (path desktop only; ADR-0058 E9.8b): at or above
	// localturn.SignalContractOutcomeKinds the audit event names it
	// (approvalSignalContractReason) and a rejection gives
	// tool.approval_rejected; 0 (a desktop from before) gives none. Not
	// stored in the ledger row.
	SignalContract int64
}

// approvalSignalContractReason is the reason code prefix that names a
// desktop commit's signal contract on its approval events (the signal
// producer keeps the same prefix; a test holds them equal).
const approvalSignalContractReason = "signal_contract:"

var (
	approvalAppenderOnce sync.Once
	approvalAppender     securityaudit.Appender
	approvalAppenderErr  error

	argumentDigestShape = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	approvalActionShape = regexp.MustCompile(`^[a-z_]{1,32}$`)
)

// approvalAuditAppender is the PostgresAppender every approval row is
// mirrored with.
func approvalAuditAppender() (securityaudit.Appender, error) {
	approvalAppenderOnce.Do(func() {
		approvalAppender, approvalAppenderErr = securityaudit.NewPostgresAppender("elitea-main")
	})
	return approvalAppender, approvalAppenderErr
}

// approvalTx returns the pgx transaction under a repository executor. The
// audit appender writes through it, so the row and its event commit
// together. A caller with no real transaction cannot record an approval, and
// the change it records fails with it.
// approvalLedgerless is implemented ONLY by unit-test executors that script
// a fixed query sequence and carry no ledger. Every production executor is a
// pgx transaction, and the ledger writes there or the caller fails.
type approvalLedgerless interface{ approvalLedgerless() }

// skipApprovalLedger reports whether executor is a test double without a
// ledger.
func skipApprovalLedger(executor sqlExecutor) bool {
	_, ok := executor.(approvalLedgerless)
	return ok
}

func approvalTx(executor sqlExecutor) (pgx.Tx, error) {
	if wrapped, ok := executor.(pgxExecutor); ok {
		if tx, ok := wrapped.queryer.(pgx.Tx); ok {
			return tx, nil
		}
	}
	return nil, errors.New("approval ledger requires a database transaction")
}

// recordApproval writes one ledger row and its audit event. It answers false,
// and writes nothing, when the wait already has a row of this phase: a
// replayed write is a no-op, and a second decision is the caller's conflict.
func recordApproval(ctx context.Context, executor sqlExecutor, entry approvalEntry) (bool, error) {
	if !entry.ProjectID.Valid() || entry.ExecutionID == "" || entry.InterruptID == "" ||
		entry.Path == "" || entry.Phase == "" || entry.Outcome == "" {
		return false, errors.New("approval ledger entry is incomplete")
	}
	tx, err := approvalTx(executor)
	if err != nil {
		return false, err
	}
	// A stream id that is not a conversation uuid (a test or a foreign
	// client) is stored as NULL rather than refusing the projection.
	if _, parseErr := uuid.Parse(entry.ConversationUUID); parseErr != nil {
		entry.ConversationUUID = ""
	}
	appender, err := approvalAuditAppender()
	if err != nil {
		return false, err
	}
	eventID, err := uuid.NewV7()
	if err != nil {
		return false, fmt.Errorf("approval ledger event id: %w", err)
	}
	origin := entry.TriggerOrigin
	if origin == "" {
		origin = "manual"
	}
	actorKind := "user"
	var actor any
	if entry.ActorUserID.Valid() {
		actor = entry.ActorUserID
	} else {
		actorKind = "system"
	}
	action := entry.Action
	if !approvalActionShape.MatchString(action) {
		action = ""
	}
	digest := entry.Call.ArgumentDigest
	if !argumentDigestShape.MatchString(digest) {
		digest = ""
	}
	var id int64
	err = tx.QueryRow(ctx, `
INSERT INTO elitea_runtime.approval_ledger (
    project_id, execution_id, response_message_id, conversation_uuid, interrupt_id, interrupt_key,
    path, phase, outcome, action, actor_kind, actor_user_guid, trigger_origin, guardrail_type,
    tool_name, toolkit_name, toolkit_type, argument_digest, reason, audit_event_id, grant_id,
    webhook_id, call_target, resolved_target)
VALUES ($1, $2, NULLIF($3, ''), NULLIF($4, '')::uuid, $5, NULLIF($6, ''),
        $7, $8, $9, NULLIF($10, ''), $11, $12, $13, NULLIF($14, ''),
        NULLIF($15, ''), NULLIF($16, ''), NULLIF($17, ''), NULLIF($18, ''), NULLIF($19, ''), $20::uuid,
        NULLIF($21, '')::uuid, NULLIF($22, '')::uuid, NULLIF($23, ''), NULLIF($24, ''))
ON CONFLICT (execution_id, interrupt_id, phase) DO NOTHING
RETURNING id`,
		entry.ProjectID, entry.ExecutionID, entry.ResponseMessageID, entry.ConversationUUID,
		entry.InterruptID, entry.InterruptKey, entry.Path, entry.Phase, entry.Outcome, action,
		actorKind, actor, origin, boundedText(entry.Call.GuardrailType, 64),
		boundedText(entry.Call.ToolName, 512), boundedText(entry.Call.ToolkitName, 512),
		boundedText(entry.Call.ToolkitType, 128), digest, entry.Reason, eventID.String(), entry.GrantID,
		entry.WebhookID, boundedText(entry.CallTarget, 512), boundedText(entry.Call.ResolvedTarget, 512)).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("record approval: %w", err)
	}
	principal := "system:elitea-main"
	fidelity := securityaudit.FidelityNone
	if entry.ActorUserID.Valid() {
		principal = auditUserRef(entry.ActorUserID.String())
		fidelity = securityaudit.FidelityAttributed
	}
	reasons := []string{"path:" + entry.Path, "origin:" + origin}
	if guardrail := reasonPart(entry.Call.GuardrailType); guardrail != "" {
		reasons = append(reasons, "guardrail:"+guardrail)
	}
	if action != "" {
		reasons = append(reasons, "action:"+action)
	}
	if entry.Reason != "" {
		reasons = append(reasons, entry.Reason)
	}
	if entry.GrantID != "" {
		reasons = append(reasons, "grant:"+entry.GrantID)
	}
	if entry.Path == approvalPathDesktop && entry.SignalContract > 0 {
		reasons = append(reasons, approvalSignalContractReason+strconv.FormatInt(entry.SignalContract, 10))
	}
	responseRef := entry.ResponseMessageID
	resourceType := "chat_message"
	if responseRef == "" {
		responseRef, resourceType = entry.ExecutionID, "local_turn"
	}
	if err := appender.Append(ctx, tx, securityaudit.SecurityEvent{
		ID:              eventID.String(),
		Type:            securityaudit.TypeAgentApproval,
		Action:          "agent.approval." + entry.Outcome,
		Effect:          approvalEffect(entry.Outcome),
		Reasons:         reasons,
		PrincipalRef:    principal,
		ActorFidelity:   fidelity,
		ExecutionID:     auditText(entry.ExecutionID),
		InvocationID:    auditText(entry.InterruptID),
		DecisionID:      strconv.FormatInt(id, 10),
		ResourceType:    resourceType,
		ResourceID:      auditText(responseRef),
		ToolName:        auditText(entry.Call.ToolName),
		ToolkitName:     auditText(firstNonEmpty(entry.Call.ToolkitName, entry.Call.ToolkitType)),
		ArgumentsDigest: digest,
	}.InProject(uuid.UUID(entry.ProjectID))); err != nil {
		return false, fmt.Errorf("mirror approval to the security audit outbox: %w", err)
	}
	return true, nil
}

// approvalEffect is the event effect of an outcome: allow when the call may
// run, deny when it may not, none for a wait.
func approvalEffect(outcome string) securityaudit.Effect {
	switch outcome {
	case ApprovalOutcomeApproved, ApprovalOutcomeEdited, ApprovalOutcomeAnswered:
		return securityaudit.EffectAllow
	case ApprovalOutcomeRejected, ApprovalOutcomeTimedOut, ApprovalOutcomeCancelled, ApprovalOutcomeSuperseded,
		ApprovalOutcomeUnattendedFailed, ApprovalOutcomeUnattendedSkipped:
		return securityaudit.EffectDeny
	default:
		return ""
	}
}

// approvalOutcomeOfAction maps a decided action to its outcome.
func approvalOutcomeOfAction(action string) string {
	switch action {
	case "approve", "continue", "authorize":
		return ApprovalOutcomeApproved
	case "reject", "block_with_comment", "skip":
		return ApprovalOutcomeRejected
	case "edit":
		return ApprovalOutcomeEdited
	case "answer":
		return ApprovalOutcomeAnswered
	default:
		return ApprovalOutcomeOther
	}
}

// approvalCallOf reads the call of a pause: a root interrupt carries the
// fields at the top level and its arguments as `tool_args`; a 0157 card
// carries them under `display` and its arguments as `tool_args_json`.
func approvalCallOf(pause map[string]any) approvalCall {
	source := pause
	if display, ok := pause["display"].(map[string]any); ok {
		source = display
	}
	text := func(key string) string {
		value, _ := source[key].(string)
		if value == "" {
			value, _ = pause[key].(string)
		}
		return value
	}
	call := approvalCall{
		GuardrailType: text("guardrail_type"),
		ToolName:      text("tool_name"),
		ToolkitName:   text("toolkit_name"),
		ToolkitType:   text("toolkit_type"),
		// The worker names it on the card; the ledger keeps the same text.
		ResolvedTarget: plainTarget(strings.TrimSpace(text("resolved_target"))),
	}
	// Only the worker can digest the arguments: it has them before masking.
	// The `tool_args` (or `tool_args_json`) of a pause are the arguments the
	// person sees, with sensitive values masked and long values cut, so a
	// digest of them is not evidence of the call. Without the worker's
	// digest (a worker from an earlier release) the row records no digest
	// (NULL). A 0157 card carries it as display.argument_digest.
	if digest := text("argument_digest"); argumentDigestShape.MatchString(digest) {
		call.ArgumentDigest = digest
	}
	return call
}

// decodeApprovalPauses reads the pauses of a root pause projection
// (meta.hitl_interrupts, else meta.hitl_interrupt) by interrupt id.
func decodeApprovalPauses(raw []byte) (map[string]map[string]any, []string) {
	var metadata struct {
		Interrupts []map[string]any `json:"hitl_interrupts"`
		Interrupt  map[string]any   `json:"hitl_interrupt"`
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if decoder.Decode(&metadata) != nil {
		return map[string]map[string]any{}, nil
	}
	pauses := metadata.Interrupts
	if len(pauses) == 0 && metadata.Interrupt != nil {
		pauses = []map[string]any{metadata.Interrupt}
	}
	byID := make(map[string]map[string]any, len(pauses))
	order := make([]string, 0, len(pauses))
	for _, pause := range pauses {
		id, _ := pause["interrupt_id"].(string)
		if id == "" {
			continue
		}
		if _, seen := byID[id]; !seen {
			order = append(order, id)
		}
		byID[id] = pause
	}
	return byID, order
}

// decodeApprovalPauseList reads a JSON array of root interrupts.
func decodeApprovalPauseList(raw []byte) (map[string]map[string]any, []string) {
	wrapped := append(append([]byte(`{"hitl_interrupts":`), raw...), '}')
	return decodeApprovalPauses(wrapped)
}

// executionTriggerOrigin reads how an execution started (shared 0140).
// An execution with no row is manual.
func executionTriggerOriginOf(ctx context.Context, tx sqlExecutor, executionID string) (string, error) {
	var origin string
	err := tx.QueryRow(ctx, `
SELECT trigger_origin FROM elitea_runtime.execution_jobs
WHERE execution_id = $1 ORDER BY generation DESC LIMIT 1`, executionID).Scan(&origin)
	if errors.Is(err, pgx.ErrNoRows) {
		return "manual", nil
	}
	if err != nil {
		return "", fmt.Errorf("read the run's trigger origin: %w", err)
	}
	return origin, nil
}

// closeApprovalPauses records how the open pauses of one response ended
// without a decision: a Stop (cancelled), a regenerate or a new turn
// (superseded), a run that ended. A pause that already has a decision is
// left as it is. actorUserID 0 is Main.
func closeApprovalPauses(ctx context.Context, tx sqlExecutor, responseMessageID, outcome string, actorUserID objectids.UserID, reason string) error {
	return closeApprovalPausesOn(ctx, tx, responseMessageID, "", outcome, actorUserID, reason)
}

// closeApprovalPausesOn is closeApprovalPauses for the pauses of one path
// only ("" is every path). The card ledger closes its own cards and never a
// root pause the response may also hold.
func closeApprovalPausesOn(ctx context.Context, tx sqlExecutor, responseMessageID, path, outcome string, actorUserID objectids.UserID, reason string) error {
	if responseMessageID == "" || skipApprovalLedger(tx) {
		return nil
	}
	rows, err := tx.Query(ctx, `
SELECT pause.project_id, pause.execution_id, COALESCE(pause.conversation_uuid::text, ''), pause.interrupt_id,
       COALESCE(pause.interrupt_key, ''), pause.path, pause.trigger_origin, COALESCE(pause.guardrail_type, ''),
       COALESCE(pause.tool_name, ''), COALESCE(pause.toolkit_name, ''), COALESCE(pause.toolkit_type, ''),
       COALESCE(pause.argument_digest, ''), COALESCE(pause.resolved_target, '')
FROM elitea_runtime.approval_ledger AS pause
WHERE pause.response_message_id = $1 AND pause.phase = 'pause' AND ($2::text = '' OR pause.path = $2::text)
  AND NOT EXISTS (
      SELECT 1 FROM elitea_runtime.approval_ledger AS decided
      WHERE decided.execution_id = pause.execution_id AND decided.interrupt_id = pause.interrupt_id
        AND decided.phase = 'decision')
ORDER BY pause.id`, responseMessageID, path)
	if err != nil {
		return fmt.Errorf("read open approval pauses: %w", err)
	}
	var open []approvalEntry
	for rows.Next() {
		entry := approvalEntry{ResponseMessageID: responseMessageID}
		if err := rows.Scan(&entry.ProjectID, &entry.ExecutionID, &entry.ConversationUUID, &entry.InterruptID,
			&entry.InterruptKey, &entry.Path, &entry.TriggerOrigin, &entry.Call.GuardrailType, &entry.Call.ToolName,
			&entry.Call.ToolkitName, &entry.Call.ToolkitType, &entry.Call.ArgumentDigest, &entry.Call.ResolvedTarget); err != nil {
			rows.Close()
			return fmt.Errorf("read open approval pauses: %w", err)
		}
		open = append(open, entry)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read open approval pauses: %w", err)
	}
	rows.Close()
	for _, entry := range open {
		entry.Phase, entry.Outcome, entry.ActorUserID, entry.Reason = approvalPhaseDecision, outcome, actorUserID, reason
		if _, err := recordApproval(ctx, tx, entry); err != nil {
			return err
		}
		if err := finishUnattendedAction(ctx, tx, entry.ExecutionID, entry.InterruptID, "DONE"); err != nil {
			return err
		}
	}
	return nil
}

// finishUnattendedAction ends the open unattended intent of one wait.
func finishUnattendedAction(ctx context.Context, tx sqlExecutor, executionID, interruptID, state string) error {
	if _, err := tx.Exec(ctx, `
UPDATE elitea_runtime.unattended_approval_actions
SET state = $3, updated_at = clock_timestamp()
WHERE execution_id = $1 AND interrupt_id = $2 AND state IN ('QUEUED', 'WAITING')`,
		executionID, interruptID, state); err != nil {
		return fmt.Errorf("finish the unattended approval action: %w", err)
	}
	return nil
}

// boundedText answers value when it fits the column, else "".
// plainTarget is the text of a card's target when a person can read it as it is
// written, else "": a control character, a line or paragraph separator, and a
// format character that reorders or hides text (bidirectional marks, zero-width
// characters, the soft hyphen, the byte order mark) are refused. The card and
// the approval stay; only the target is not recorded.
func plainTarget(value string) string {
	for _, r := range value {
		if unicode.IsControl(r) || unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp) {
			return ""
		}
	}
	return value
}

func boundedText(value string, limit int) string {
	if len(value) > limit || !utf8.ValidString(value) || strings.ContainsAny(value, "\x00") {
		return ""
	}
	return value
}

// auditText fits value into a security audit string field. A value the
// audit validator refuses (too long, not UTF-8, a control character, or the
// shape of a credential such as a JWT or a bearer value) is its digest, so a
// strange tool or interrupt name can never fail the approval transaction.
// The check is the validator's own predicate.
func auditText(value string) string {
	if value == "" || securityaudit.AcceptsString(value) {
		return value
	}
	sum := sha256.Sum256([]byte(value))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// reasonPart lower-cases value into a reason code fragment, or "".
func reasonPart(value string) string {
	value = strings.ToLower(value)
	if value == "" || len(value) > 64 {
		return ""
	}
	for _, r := range value {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '_' && r != '.' && r != '-' {
			return ""
		}
	}
	return value
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

// recordRootApprovalDecisions writes the decision rows of a root HITL
// continuation in its admission transaction, after the statement that
// consumed the pending set. A decision whose wait already has one is the
// racing approver that lost: the whole admission is refused with the typed
// conflict, and nothing of it commits.
//
// A continuation Main admitted for an unattended skip carries the run's
// automated trigger origin (a person's carries manual or api): its rows name
// Main and the outcome unattended_skipped.
func recordRootApprovalDecisions(
	ctx context.Context, tx sqlExecutor, turn agentexecutionapp.CurrentContinueTurn,
	row sqlcgen.ResumeCurrentAgentHITLRow, triggerOrigin string,
) error {
	var decisions []agentexecutionapp.CurrentHITLDecision
	if err := json.Unmarshal(turn.HITLDecisions, &decisions); err != nil {
		return fmt.Errorf("read the HITL decisions: %w", err)
	}
	pauses, _ := decodeApprovalPauses([]byte(row.PreviousMetadataJson))
	pausedExecution := ""
	if row.PreviousTaskID != nil {
		pausedExecution = *row.PreviousTaskID
	}
	if pausedExecution == "" {
		pausedExecution = "response:" + turn.ResponseMessageID
	}
	origin, err := executionTriggerOriginOf(ctx, tx, pausedExecution)
	if err != nil {
		return err
	}
	system := unattended.IsSystemTrigger(triggerOrigin)
	for _, decision := range decisions {
		entry := approvalEntry{
			ProjectID: turn.ProjectID, ExecutionID: pausedExecution, ResponseMessageID: turn.ResponseMessageID,
			ConversationUUID: turn.ConversationUUID, InterruptID: decision.InterruptID, Path: approvalPathRoot,
			Phase: approvalPhaseDecision, Outcome: approvalOutcomeOfAction(decision.Action),
			Action: decision.Action, ActorUserID: turn.ActorUserID, TriggerOrigin: origin,
			Call: approvalCallOf(pauses[decision.InterruptID]),
		}
		if system {
			entry.Outcome, entry.ActorUserID, entry.Reason = ApprovalOutcomeUnattendedSkipped, objectids.UserID{}, approvalSkippedReason
		}
		inserted, err := recordApproval(ctx, tx, entry)
		if err != nil {
			return err
		}
		if !inserted {
			return agentexecutionapp.ErrCurrentAgentHITLAlreadyResolved
		}
		if err := finishUnattendedAction(ctx, tx, pausedExecution, decision.InterruptID, "DONE"); err != nil {
			return err
		}
		if system || skipApprovalLedger(tx) {
			continue // no person answered
		}
		if err := recordDiscoveryDecision(ctx, tx, discoveryDecision{
			projectID: turn.ProjectID, response: turn.ResponseMessageID, actor: turn.ActorUserID,
			action: decision.Action, inChat: decision.InThisChat,
			callID: pauseCallID(pauses[decision.InterruptID]), call: entry.Call,
			executionID: pausedExecution, interruptID: decision.InterruptID,
		}); err != nil {
			return err
		}
	}
	return nil
}
