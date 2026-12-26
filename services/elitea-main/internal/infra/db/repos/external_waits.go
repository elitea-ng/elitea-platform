package repos

// A run that waits for an external condition (ADR-0045 Amendment 1, issues
// 4120 and 4121): the wait rows, the shared poll targets, the rate budgets,
// the condition card on the 0157 ledger and the condition_resume wake.
//
// Lock order, the ledger's (execution_interrupts.go): the chat_message_group
// response row, then the execution_interrupt_responses row, then the wait,
// wake and card rows. Every write is READ COMMITTED behind those locks.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/conditionwait"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/unattended"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth/userref"
	executiondomain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/execution"
	domain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/executioninterrupt"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/externalwait"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/githubci"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
)

// ExternalWaitChains ends a chain for a wait (RunChainsRepository).
type ExternalWaitChains interface {
	EndChain(ctx context.Context, root, state, limit string) (bool, error)
	EndRefusedChain(ctx context.Context, root string, refusal *unattended.ChainLimitError) error
}

// ExternalWaitRepository is the durable side of conditionwait.Service and
// agentexecution.ConditionResumeAdmitter.
type ExternalWaitRepository struct {
	pool       *pgxpool.Pool
	interrupts *ExecutionInterruptRepository
	chains     ExternalWaitChains
}

// NewExternalWaitRepository builds the repository on the interrupt ledger.
func NewExternalWaitRepository(pool *pgxpool.Pool, interrupts *ExecutionInterruptRepository) (*ExternalWaitRepository, error) {
	if pool == nil || interrupts == nil {
		return nil, errors.New("external wait repository dependencies are required")
	}
	return &ExternalWaitRepository{pool: pool, interrupts: interrupts}, nil
}

// SetChains installs the chain ender (composition order).
func (r *ExternalWaitRepository) SetChains(chains ExternalWaitChains) {
	if r != nil {
		r.chains = chains
	}
}

var (
	_ conditionwait.Store                  = (*ExternalWaitRepository)(nil)
	_ agentexecutionapp.ConditionWakeStore = (*ExternalWaitRepository)(nil)
)

const externalWaitAckJSON = `{"schema":"elitea.runtime.condition-resume-ack.v1"}`

// externalWaitAudit writes one run.external_wait.* event on tx.
type externalWaitAudit struct {
	ProjectID      objectids.ProjectID
	Event          string
	WaitID         string
	ExecutionID    string
	OwnerUserID    objectids.UserID
	ConversationID string
	ToolkitID      objectids.ToolkitID
	ConditionType  string
	Repository     string
	SHA            string
	Status         string
	Reason         string
	ResumedBy      string
	PersonID       objectids.UserID
}

// recordExternalWaitEvent mirrors one wait step into the security audit
// chain, in the caller's transaction (A1.6 audit). Never a token or check
// text: names, ids, a commit and bounded codes.
func recordExternalWaitEvent(ctx context.Context, executor sqlExecutor, event externalWaitAudit) error {
	if skipApprovalLedger(executor) {
		return nil
	}
	tx, err := approvalTx(executor)
	if err != nil {
		return err
	}
	appender, err := approvalAuditAppender()
	if err != nil {
		return err
	}
	id, err := uuid.NewV7()
	if err != nil {
		return fmt.Errorf("external wait event id: %w", err)
	}
	reasons := []string{"condition:" + firstNonEmpty(event.ConditionType, externalwait.ConditionCIChecksCompleted)}
	add := func(prefix, value string) {
		value = strings.ToLower(strings.ReplaceAll(value, "/", ":"))
		if value != "" && len(prefix)+len(value) <= 128 {
			reasons = append(reasons, prefix+value)
		}
	}
	add("repository:", event.Repository)
	add("sha:", event.SHA)
	add("status:", event.Status)
	add("reason:", event.Reason)
	add("resumed_by:", event.ResumedBy)
	add("conversation:", event.ConversationID)
	if event.ToolkitID.Valid() {
		add("toolkit:", event.ToolkitID.String())
	}
	if event.PersonID.Valid() {
		add("person:", event.PersonID.String())
	}
	principal := ""
	if event.OwnerUserID.Valid() {
		principal = userref.Ref(event.OwnerUserID)
	}
	resourceID := event.WaitID
	if resourceID == "" {
		resourceID = event.ExecutionID
	}
	if err := appender.Append(ctx, tx, securityaudit.SecurityEvent{
		ID:           id.String(),
		Type:         securityaudit.TypeRunExternalWait,
		Action:       "run.external_wait." + event.Event,
		Reasons:      reasons,
		PrincipalRef: principal,
		ExecutionID:  auditText(event.ExecutionID),
		ResourceType: "external_wait",
		ResourceID:   auditText(resourceID),
		ToolName:     "wait_for_ci",
	}.InProject(uuid.UUID(event.ProjectID))); err != nil {
		return fmt.Errorf("external wait audit: %w", err)
	}
	return nil
}

// WaitLimitRefusal answers the cheap refusals of an admission (one wait per
// response, waits per project) without writing: a caller that must not spend
// anything before it knows the wait can be stored asks first. InsertWait keeps
// its own check under the project's lock.
func (r *ExternalWaitRepository) WaitLimitRefusal(ctx context.Context, run conditionwait.RunContext, maxPerProject int) (string, error) {
	var open, sameResponse int
	if err := r.pool.QueryRow(ctx, `
SELECT count(*), count(*) FILTER (WHERE root_response_id = $2::uuid)
FROM elitea_runtime.external_waits WHERE project_id = $1 AND state IN ('WAITING', 'DECIDED')`,
		run.ProjectID, run.ResponseMessageID).Scan(&open, &sameResponse); err != nil {
		return "", err
	}
	switch {
	case sameResponse > 0:
		return externalwait.RefusalOneWaitPerResponse, nil
	case open >= maxPerProject:
		return externalwait.RefusalTooManyWaits, nil
	}
	return "", nil
}

// InsertWait writes an admitted wait and joins or creates its target, under
// the project's advisory lock, so two admissions cannot both take the last
// slot of the project's cap.
func (r *ExternalWaitRepository) InsertWait(ctx context.Context, wait conditionwait.NewWait) (string, error) {
	spec, err := wait.Spec.Encode()
	if err != nil {
		return "", err
	}
	etags, err := json.Marshal(nonNilETags(wait.Target.ETags))
	if err != nil {
		return "", err
	}
	var lastState []byte
	if wait.Target.LastState != nil {
		if lastState, err = json.Marshal(wait.Target.LastState); err != nil {
			return "", err
		}
		if len(lastState) > maxStoredStateBytes {
			lastState = nil
		}
	}
	refusal := ""
	err = pgx.BeginTxFunc(ctx, r.pool, interruptWriteTx, func(tx pgx.Tx) error {
		refusal = ""
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('elitea.external_waits:' || $1::uuid::text, 0))`,
			wait.Run.ProjectID); err != nil {
			return err
		}
		var open, sameResponse int
		if err := tx.QueryRow(ctx, `
SELECT count(*), count(*) FILTER (WHERE root_response_id = $2::uuid)
FROM elitea_runtime.external_waits WHERE project_id = $1 AND state IN ('WAITING', 'DECIDED')`,
			wait.Run.ProjectID, wait.Run.ResponseMessageID).Scan(&open, &sameResponse); err != nil {
			return err
		}
		switch {
		case sameResponse > 0:
			refusal = externalwait.RefusalOneWaitPerResponse
			return nil
		case open >= wait.MaxPerProject:
			refusal = externalwait.RefusalTooManyWaits
			return nil
		}
		var targetID string
		var created bool
		target := wait.Target
		var firstSeen any
		if target.CheckSeen {
			firstSeen = time.Now().UTC()
		}
		if err := tx.QueryRow(ctx, `
INSERT INTO elitea_runtime.external_condition_targets (
    provider, host, api_path, repository, sha, credential_key, project_id, toolkit_id, governed,
    next_poll_at, poll_count, etags, last_state, last_polled_at, first_check_seen_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, 1, $11::jsonb, $12::jsonb, clock_timestamp(), $13)
ON CONFLICT ON CONSTRAINT external_condition_targets_key
DO UPDATE SET updated_at = clock_timestamp()
RETURNING target_id::text, (xmax = 0)`,
			target.Provider, target.Host, target.APIPath, target.Repository, target.SHA, target.CredentialKey,
			wait.Run.ProjectID, wait.ToolkitID, wait.Run.Governed, target.NextPollAt.UTC(), etags,
			nullableJSON(lastState), firstSeen).Scan(&targetID, &created); err != nil {
			return err
		}
		// The admission's poll counts against the credential's share, and
		// never resets another target's count or block.
		if err := mergeRateBudget(ctx, tx, target.CredentialKey, target.Budget, 1); err != nil {
			return err
		}
		var application any
		if wait.Run.ApplicationID.Valid() {
			application = wait.Run.ApplicationID
		}
		var chainRoot any
		if wait.Run.ChainRoot != "" {
			chainRoot = wait.Run.ChainRoot
		}
		if _, err := tx.Exec(ctx, `
INSERT INTO elitea_runtime.external_waits (
    wait_id, project_id, conversation_uuid, root_response_id, parked_execution_id, parked_generation,
    chain_root_execution_id, actor_user_id, application_id, toolkit_id, toolkit_type, tool_call_id,
    condition_type, spec, target_id, governed, wait_until, timeout_lowered, state, poll_count, last_checked_at)
VALUES ($1::uuid, $2, $3::uuid, $4::uuid, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14::jsonb, $15::uuid, $16, $17,
        $18, 'WAITING', 1, clock_timestamp())`,
			wait.WaitID, wait.Run.ProjectID, wait.Run.ConversationUUID, wait.Run.ResponseMessageID,
			wait.Run.ExecutionID, wait.Run.Generation, chainRoot, wait.Run.ActorUserID, application, wait.ToolkitID,
			wait.ToolkitType, wait.ToolCallID, wait.ConditionType, string(spec), targetID, wait.Run.Governed,
			wait.WaitUntil.UTC(), wait.TimeoutLowered); err != nil {
			var pgErr *pgconn.PgError
			if errors.As(err, &pgErr) && pgErr.Code == "23505" {
				refusal = externalwait.RefusalOneWaitPerResponse
				return errRollbackRefusal
			}
			return err
		}
		return recordExternalWaitEvent(ctx, pgxExecutor{queryer: tx}, externalWaitAudit{
			ProjectID: wait.Run.ProjectID, Event: "admitted", WaitID: wait.WaitID, ExecutionID: wait.Run.ExecutionID,
			OwnerUserID: wait.Run.ActorUserID, ConversationID: wait.Run.ConversationUUID, ToolkitID: wait.ToolkitID,
			ConditionType: wait.ConditionType, Repository: wait.Spec.Repository, SHA: target.SHA,
		})
	})
	if errors.Is(err, errRollbackRefusal) {
		return refusal, nil
	}
	if err != nil {
		return "", fmt.Errorf("insert external wait: %w", err)
	}
	return refusal, nil
}

var errRollbackRefusal = errors.New("external wait refused")

// The columns' CHECKs measure jsonb's spaced text form, longer than the
// compact encoding measured here: keep a quarter of margin.
const (
	maxStoredStateBytes = 65536 * 3 / 4
	maxStoredETagBytes  = 4096 * 3 / 4
)

func nonNilETags(etags githubci.ETags) githubci.ETags {
	out := githubci.ETags{}
	for key, value := range etags {
		if value != "" {
			out[key] = value
		}
	}
	return out
}

func nullableTime(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t.UTC()
}

// mergeRateBudget adds one write to a credential's shared budget row,
// relative to what is stored, so targets of one credential (and admissions)
// never overwrite each other: polls_used grows by charged within the hour
// window (a new window restarts it), the rate headers are taken only when
// this write observed them, and blocked_until only moves later.
func mergeRateBudget(ctx context.Context, tx pgx.Tx, key string, budget externalwait.Budget, charged int) error {
	key = externalwait.BudgetKey(key)
	var limit, remaining any
	var reset any
	if budget.Known {
		limit, remaining = budget.Limit, budget.Remaining
		reset = nullableTime(budget.WindowResetAt)
	}
	_, err := tx.Exec(ctx, `
INSERT INTO elitea_runtime.external_condition_rate_budgets AS b (
    credential_key, window_started_at, window_reset_at, rate_limit, remaining, polls_used, blocked_until)
VALUES ($1, clock_timestamp(), COALESCE($2::timestamptz, clock_timestamp() + interval '1 hour'),
        COALESCE($3::integer, 0), COALESCE($4::integer, 0), $5, $6)
ON CONFLICT (credential_key) DO UPDATE SET
    window_started_at = CASE WHEN b.window_started_at + interval '1 hour' <= clock_timestamp()
                             THEN clock_timestamp() ELSE b.window_started_at END,
    polls_used = CASE WHEN b.window_started_at + interval '1 hour' <= clock_timestamp()
                      THEN $5 ELSE b.polls_used + $5 END,
    rate_limit = COALESCE($3::integer, b.rate_limit),
    remaining = COALESCE($4::integer, b.remaining),
    window_reset_at = COALESCE($2::timestamptz, b.window_reset_at),
    blocked_until = GREATEST(b.blocked_until, $6),
    updated_at = clock_timestamp()`,
		key, reset, limit, remaining, max(charged, 0), nullableTime(budget.BlockedUntil))
	return err
}

// ReadBudget reads one credential's shared rate budget.
func (r *ExternalWaitRepository) ReadBudget(ctx context.Context, credentialKey string) (externalwait.Budget, error) {
	return readRateBudget(ctx, r.pool, credentialKey)
}

// PollerRunning reports whether an operator left the poller job switched on
// (elitea_runtime.platform_routines). A routine with no row has not
// registered yet; its runner registers it, switched on, at its first pass.
func (r *ExternalWaitRepository) PollerRunning(ctx context.Context) (bool, error) {
	var enabled bool
	err := r.pool.QueryRow(ctx, `SELECT enabled FROM elitea_runtime.platform_routines WHERE id = $1`,
		conditionwait.JobID).Scan(&enabled)
	if errors.Is(err, pgx.ErrNoRows) {
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("read the poller routine: %w", err)
	}
	return enabled, nil
}

// RecordRefusal writes the run.external_wait.refused event.
func (r *ExternalWaitRepository) RecordRefusal(ctx context.Context, run conditionwait.RunContext, toolkitID objectids.ToolkitID,
	conditionType, repository, reason string) error {
	if !run.ProjectID.Valid() {
		return nil
	}
	return pgx.BeginTxFunc(ctx, r.pool, interruptWriteTx, func(tx pgx.Tx) error {
		return recordExternalWaitEvent(ctx, pgxExecutor{queryer: tx}, externalWaitAudit{
			ProjectID: run.ProjectID, Event: "refused", ExecutionID: run.ExecutionID, OwnerUserID: run.ActorUserID,
			ConversationID: run.ConversationUUID, ToolkitID: toolkitID, ConditionType: conditionType,
			Repository: repository, Reason: reason,
		})
	})
}

// externalConditionPause is the one external_condition interrupt of a
// PAUSED_HITL terminal, as the worker reports it.
type externalConditionPause struct {
	WaitID      string              `json:"wait_id"`
	InterruptID string              `json:"interrupt_id"`
	ToolCallID  string              `json:"tool_call_id"`
	ToolName    string              `json:"tool_name"`
	ToolkitName string              `json:"toolkit_name"`
	ToolkitID   objectids.ToolkitID `json:"toolkit_id"`
	Guardrail   string              `json:"guardrail_type"`
	// The hierarchy of a nested agent's wait (C0 #4112): the agent that
	// called the waiting child, its call and the path from the root. A root
	// wait has none.
	ParentAgentName   *string           `json:"parent_agent_name"`
	ParentAgentCallID *string           `json:"parent_agent_call_id"`
	ParentAgentPath   []json.RawMessage `json:"parent_agent_path"`
}

// hierarchy is the card's parent_agent_* members: null/null/[] for a root
// wait, the nested agent's path otherwise (at most six tiers of name and
// call_id).
func (p externalConditionPause) hierarchy() (any, any, []map[string]any, bool) {
	if len(p.ParentAgentPath) == 0 {
		return nil, nil, []map[string]any{}, p.ParentAgentName == nil && p.ParentAgentCallID == nil
	}
	if p.ParentAgentName == nil || p.ParentAgentCallID == nil || len(p.ParentAgentPath) > 6 {
		return nil, nil, nil, false
	}
	path := make([]map[string]any, 0, len(p.ParentAgentPath))
	for _, raw := range p.ParentAgentPath {
		var tier struct {
			Name           string `json:"name"`
			CallID         string `json:"call_id"`
			SiblingOrdinal *int64 `json:"sibling_ordinal"`
		}
		if json.Unmarshal(raw, &tier) != nil || tier.Name == "" || tier.CallID == "" {
			return nil, nil, nil, false
		}
		entry := map[string]any{"name": tier.Name, "call_id": tier.CallID}
		if tier.SiblingOrdinal != nil {
			entry["sibling_ordinal"] = *tier.SiblingOrdinal
		}
		path = append(path, entry)
	}
	if path[len(path)-1]["call_id"] != *p.ParentAgentCallID {
		return nil, nil, nil, false
	}
	return *p.ParentAgentName, *p.ParentAgentCallID, path, true
}

// decodeExternalConditionPause reports whether the pause's interrupts are
// exactly one external_condition interrupt.
func decodeExternalConditionPause(interrupts json.RawMessage) (externalConditionPause, bool) {
	var list []externalConditionPause
	if json.Unmarshal(interrupts, &list) != nil || len(list) != 1 || list[0].Guardrail != string(domain.KindExternalCondition) {
		return externalConditionPause{}, false
	}
	pause := list[0]
	if _, _, _, ok := pause.hierarchy(); !ok {
		return externalConditionPause{}, false
	}
	if !canonicalUUIDText(pause.WaitID) || pause.InterruptID == "" || len(pause.InterruptID) > 512 || pause.ToolCallID == "" ||
		len(pause.ToolCallID) > 512 {
		return externalConditionPause{}, false
	}
	return pause, true
}

func canonicalUUIDText(value string) bool {
	_, ok := objectids.Param[objectids.ObjectID](value)
	return ok
}

// armExternalWait runs in the terminal transaction of a run that paused on
// wait_for_ci (agent_execution_results.go): it raises the external_condition
// card on the 0157 ledger with the run's claim, parks the response, stores
// the run's counters, and arms the wait for the poller. A wait that is no
// longer WAITING (stopped while the run settled) arms nothing.
func armExternalWait(ctx context.Context, tx sqlExecutor, expected executionIdentity, threadID string,
	pause externalConditionPause, runCaps json.RawMessage) error {
	var projectID objectids.ProjectID
	var toolkitID objectids.ToolkitID
	var responseID string
	err := tx.QueryRow(ctx, `
SELECT project_id, root_response_id::text, toolkit_id FROM elitea_runtime.external_waits
WHERE wait_id = $1::uuid AND parked_execution_id = $2 AND parked_generation = $3 AND state = 'WAITING'
  AND armed_at IS NULL AND tool_call_id = $4
FOR UPDATE`, pause.WaitID, expected.ExecutionID, expected.Generation, pause.ToolCallID).Scan(&projectID, &responseID, &toolkitID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("arm external wait: %w", err)
	}
	if responseID != expected.ResponseMessageID {
		return domain.ErrLedgerFault
	}
	var claimID string
	if err := tx.QueryRow(ctx, `SELECT claim_id FROM elitea_runtime.execution_claims
WHERE execution_id = $1 AND generation = $2 ORDER BY claimed_at DESC, claim_id DESC LIMIT 1`,
		expected.ExecutionID, expected.Generation).Scan(&claimID); err != nil {
		return fmt.Errorf("arm external wait: the run's claim: %w", err)
	}
	card, key, err := externalConditionCard(pause, toolkitID)
	if err != nil {
		return err
	}
	if threadID == "" || len(threadID) > domain.MaxChildThreadBytes {
		threadID = "root"
	}
	if _, err := raiseExecutionInterrupt(ctx, tx, domain.RaiseInput{
		ProjectID: projectID, RootResponseID: responseID, ExecutionID: expected.ExecutionID,
		Generation: expected.Generation, SourceEventID: "external-wait:" + pause.WaitID, SourceClaimID: claimID,
		Frontier: domain.Frontier{ChildThread: threadID}, Card: card,
	}); err != nil {
		return fmt.Errorf("arm external wait: raise the card: %w", err)
	}
	if _, err := tx.Exec(ctx, `
UPDATE elitea_runtime.execution_interrupt_responses
SET parked_execution_id = $2, parked_generation = $3, parked_revision_seen = decision_revision,
    parked_at = clock_timestamp(), updated_at = clock_timestamp()
WHERE root_response_id = $1::uuid`, responseID, expected.ExecutionID, expected.Generation); err != nil {
		return fmt.Errorf("arm external wait: park the response: %w", err)
	}
	caps := boundedRunCaps(runCaps)
	if _, err := tx.Exec(ctx, `
UPDATE elitea_runtime.external_waits
SET interrupt_key = $2, interrupt_id = $3, armed_at = clock_timestamp(), run_caps_carried = $4::jsonb,
    updated_at = clock_timestamp()
WHERE wait_id = $1::uuid`, pause.WaitID, key, pause.InterruptID, nullableJSON(caps)); err != nil {
		return fmt.Errorf("arm external wait: %w", err)
	}
	return nil
}

// executionIdentity names the settling execution and its response.
type executionIdentity struct {
	ExecutionID       string
	Generation        int64
	ResponseMessageID string
}

// boundedRunCaps keeps the three counters only.
func boundedRunCaps(raw json.RawMessage) []byte {
	var caps struct {
		ToolCalls   *uint32 `json:"tool_calls"`
		ModelTurns  *uint32 `json:"model_turns"`
		RecordsRead *uint64 `json:"records_read"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &caps) != nil || caps.ToolCalls == nil || caps.ModelTurns == nil ||
		caps.RecordsRead == nil {
		return nil
	}
	encoded, err := json.Marshal(map[string]uint64{"tool_calls": uint64(*caps.ToolCalls),
		"model_turns": uint64(*caps.ModelTurns), "records_read": *caps.RecordsRead})
	if err != nil {
		return nil
	}
	return encoded
}

// externalConditionCard builds the card Main raises: kind
// external_condition, action continue, the display of a waiting card.
func externalConditionCard(pause externalConditionPause, toolkitID objectids.ToolkitID) ([]byte, string, error) {
	keySum := sha256.Sum256([]byte("elitea.external-condition.v1\x00" + pause.WaitID))
	key := hex.EncodeToString(keySum[:])
	display := map[string]any{
		"message":        "Waiting for CI to finish.",
		"guardrail_type": string(domain.KindExternalCondition),
		"tool_name":      "wait_for_ci",
		"toolkit_type":   externalwait.ToolkitTypeGitHub,
		"tool_call_id":   pause.ToolCallID,
	}
	if toolkitID.Valid() {
		display["toolkit_id"] = toolkitID
	}
	if name := strings.TrimSpace(pause.ToolkitName); name != "" && len(name) <= 512 && !strings.ContainsAny(name, "\x00\r\n\t") {
		display["toolkit_name"] = name
	}
	payload, err := json.Marshal(display)
	if err != nil {
		return nil, "", err
	}
	payloadSum := sha256.Sum256(payload)
	// A nested agent's wait (C0 #4112) parks the whole run; its card names
	// the agent hierarchy, as the transcript shows it inside the child.
	parentName, parentCall, path, ok := pause.hierarchy()
	if !ok {
		return nil, "", domain.ErrInvalidCard
	}
	card, err := json.Marshal(map[string]any{
		"schema": "elitea.pipeline.fanout-interrupt-card.v1", "interrupt_key": key, "interrupt_id": pause.InterruptID,
		"kind": string(domain.KindExternalCondition), "available_actions": []string{string(domain.ActionContinue)},
		"payload_sha256": hex.EncodeToString(payloadSum[:]), "display": display,
		"parent_agent_name": parentName, "parent_agent_call_id": parentCall, "parent_agent_path": path, "fanout_v1": nil,
	})
	if err != nil {
		return nil, "", err
	}
	return card, key, nil
}

// consumeConditionCards runs in the terminal transaction of every agent
// execution: when it is a condition_resume continuation, its wake is DONE
// and the condition card it answered is CONSUMED by this run's claim.
func consumeConditionCards(ctx context.Context, tx sqlExecutor, executionID string, generation int64) error {
	if !domain.ValidExecutionID(executionID) || generation < 1 {
		return nil // not a durable execution (a projection without a job)
	}
	var responseID, key string
	err := tx.QueryRow(ctx, `
UPDATE elitea_runtime.execution_interrupt_wakes wake
SET state = 'DONE', updated_at = clock_timestamp()
FROM elitea_runtime.external_waits wait
WHERE wake.kind = 'condition_resume' AND wake.wake_execution_id = $1 AND wake.state = 'ADMITTED'
  AND wait.wait_id = wake.wait_id
RETURNING wake.root_response_id::text, wait.interrupt_key`, executionID).Scan(&responseID, &key)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("consume condition card: %w", err)
	}
	var claimID string
	if err := tx.QueryRow(ctx, `SELECT claim_id FROM elitea_runtime.execution_claims
WHERE execution_id = $1 AND generation = $2 ORDER BY claimed_at DESC, claim_id DESC LIMIT 1`,
		executionID, generation).Scan(&claimID); err != nil {
		return fmt.Errorf("consume condition card: the run's claim: %w", err)
	}
	_, err = tx.Exec(ctx, `
WITH consumed AS (
  UPDATE elitea_runtime.execution_interrupts
  SET state = 'CONSUMED', revision = 3, consumed_claim_id = $3, consumed_checkpoint_id = 'condition-resume',
      consumed_at = clock_timestamp(), ack_json = $4, updated_at = clock_timestamp()
  WHERE root_response_id = $1::uuid AND interrupt_key = $2 AND state = 'DECIDED' AND kind = 'external_condition'
  RETURNING root_response_id, interrupt_key
)
INSERT INTO elitea_runtime.execution_interrupt_audit (root_response_id, interrupt_key, transition, revision, claim_id)
SELECT root_response_id, interrupt_key, 'CONSUMED', 3, $3 FROM consumed`,
		responseID, key, claimID, []byte(externalWaitAckJSON))
	if err != nil {
		return fmt.Errorf("consume condition card: %w", err)
	}
	return nil
}

// waitRow is the part of a wait row the decision and close paths read.
type waitRow struct {
	WaitID           string
	ProjectID        objectids.ProjectID
	ConversationUUID string
	ResponseID       string
	ParkedExecution  string
	ParkedGeneration int64
	ChainRoot        string
	ActorUserID      objectids.UserID
	ToolkitID        objectids.ToolkitID
	ConditionType    string
	Repository       string
	SHA              string
	State            string
	InterruptKey     string
	InterruptID      string
}

const waitRowSelect = `
SELECT w.wait_id::text, w.project_id, w.conversation_uuid::text, w.root_response_id::text, w.parked_execution_id,
       w.parked_generation, COALESCE(w.chain_root_execution_id, ''), w.actor_user_id, w.toolkit_id, w.condition_type,
       w.spec ->> 'repository', COALESCE(t.sha, ''), w.state, COALESCE(w.interrupt_key, ''), COALESCE(w.interrupt_id, '')
FROM elitea_runtime.external_waits w
LEFT JOIN elitea_runtime.external_condition_targets t ON t.target_id = w.target_id
WHERE w.wait_id = $1::uuid`

func scanWaitRow(row pgx.Row) (waitRow, error) {
	var w waitRow
	err := row.Scan(&w.WaitID, &w.ProjectID, &w.ConversationUUID, &w.ResponseID, &w.ParkedExecution,
		&w.ParkedGeneration, &w.ChainRoot, &w.ActorUserID, &w.ToolkitID, &w.ConditionType, &w.Repository, &w.SHA,
		&w.State, &w.InterruptKey, &w.InterruptID)
	return w, err
}

// lockWaitResponse takes the ledger's locks for a wait's response, in
// order, and re-reads the wait under them.
func lockWaitResponse(ctx context.Context, tx sqlExecutor, wait waitRow) (waitRow, bool, error) {
	if err := tx.QueryRow(ctx, `SELECT id FROM chat_message_group WHERE id = $1::uuid FOR UPDATE`,
		wait.ResponseID).Scan(new(objectids.MessageID)); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return waitRow{}, false, err
	}
	if err := tx.QueryRow(ctx, `SELECT 1 FROM elitea_runtime.execution_interrupt_responses
WHERE root_response_id = $1::uuid FOR UPDATE`, wait.ResponseID).Scan(new(int)); err != nil &&
		!errors.Is(err, pgx.ErrNoRows) {
		return waitRow{}, false, err
	}
	locked, err := scanWaitRow(tx.QueryRow(ctx, waitRowSelect+` FOR UPDATE OF w`, wait.WaitID))
	if errors.Is(err, pgx.ErrNoRows) {
		return waitRow{}, false, nil
	}
	return locked, err == nil, err
}

func (r *ExternalWaitRepository) readWait(ctx context.Context, waitID string) (waitRow, bool, error) {
	wait, err := scanWaitRow(r.pool.QueryRow(ctx, waitRowSelect, waitID))
	if errors.Is(err, pgx.ErrNoRows) {
		return waitRow{}, false, nil
	}
	return wait, err == nil, err
}

// Decide decides a wait's card and queues its resume in one transaction
// (A1.1): the card DECIDED (Main as the system actor, or the person of a
// Continue now), the wait DECIDED, one condition_resume wake row.
func (r *ExternalWaitRepository) Decide(ctx context.Context, decision conditionwait.Decision) (bool, error) {
	if len(decision.Result) == 0 || len(decision.Result) > externalwait.MaxResultBytes ||
		(decision.ResumedBy == externalwait.ResumedByPerson) != (decision.PersonID.Valid()) {
		return false, errors.New("external wait decision is invalid")
	}
	wait, found, err := r.readWait(ctx, decision.WaitID)
	if err != nil || !found {
		return false, err
	}
	decided := false
	var notice resolvedNotice
	err = r.interrupts.projects.WithinProjectTx(ctx, wait.ProjectID, interruptWriteTx, func(tx sqlExecutor) error {
		decided, notice = false, resolvedNotice{}
		locked, ok, err := lockWaitResponse(ctx, tx, wait)
		if err != nil || !ok || locked.State != string(externalwait.StateWaiting) || locked.InterruptKey == "" {
			return err
		}
		requestSum := sha256.Sum256([]byte("elitea.external-condition-decision.v1\x00" + locked.WaitID))
		body, err := json.Marshal(map[string]any{"request_id": hex.EncodeToString(requestSum[:]), "expected_revision": 1,
			"action": string(domain.ActionContinue), "value": string(decision.Result)})
		if err != nil {
			return err
		}
		request, canonical, err := domain.ParseDecisionRequest(body)
		if err != nil {
			return err
		}
		var person, system any = nil, true
		if decision.PersonID.Valid() {
			person, system = decision.PersonID, false
		}
		var revision, responseRevision int64
		err = tx.QueryRow(ctx, `
WITH decided AS (
  UPDATE elitea_runtime.execution_interrupts
  SET state = 'DECIDED', revision = revision + 1, request_id = $3, decision_json = $4,
      decided_by = $5, decided_by_system = $6, decided_at = clock_timestamp(), updated_at = clock_timestamp()
  WHERE root_response_id = $1::uuid AND interrupt_key = $2 AND state = 'PENDING' AND revision = 1
    AND kind = 'external_condition'
  RETURNING root_response_id, interrupt_key, revision
), bumped AS (
  UPDATE elitea_runtime.execution_interrupt_responses response
  SET decision_revision = response.decision_revision + 1, updated_at = clock_timestamp()
  FROM decided WHERE response.root_response_id = decided.root_response_id
  RETURNING response.decision_revision
), audited AS (
  INSERT INTO elitea_runtime.execution_interrupt_audit (root_response_id, interrupt_key, transition, revision, actor_id, system_actor)
  SELECT root_response_id, interrupt_key, 'DECIDED', revision, $5, $6 FROM decided
)
SELECT decided.revision, bumped.decision_revision FROM decided, bumped`,
			locked.ResponseID, locked.InterruptKey, request.RequestID, canonical, person, system).Scan(&revision, &responseRevision)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil // decided, stopped or superseded meanwhile
		}
		if err != nil {
			return fmt.Errorf("decide the condition card: %w", err)
		}
		var personID any
		if decision.PersonID.Valid() {
			personID = decision.PersonID
		}
		if _, err := tx.Exec(ctx, `
UPDATE elitea_runtime.external_waits
SET state = 'DECIDED', result = $2, resumed_by = $3, resumed_by_user_id = $4, decided_at = clock_timestamp(),
    summary = COALESCE($5::jsonb, summary), last_checked_at = clock_timestamp(), updated_at = clock_timestamp()
WHERE wait_id = $1::uuid`, locked.WaitID, decision.Result, string(decision.ResumedBy), personID,
			nullableJSON(decision.Summary)); err != nil {
			return fmt.Errorf("decide the wait: %w", err)
		}
		if err := retireSettledWakes(ctx, tx, locked.ResponseID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
INSERT INTO elitea_runtime.execution_interrupt_wakes (
    root_response_id, decision_revision, project_id, parked_execution_id, parked_generation, idempotency_key,
    state, kind, wait_id)
VALUES ($1::uuid, $2, $3, $4, $5, $6, 'QUEUED', 'condition_resume', $7::uuid)`,
			locked.ResponseID, responseRevision, locked.ProjectID, locked.ParkedExecution, locked.ParkedGeneration,
			agentexecutionapp.ConditionResumeIdempotencyKey(locked.ResponseID, locked.WaitID), locked.WaitID); err != nil {
			return fmt.Errorf("queue the condition resume: %w", err)
		}
		action := domain.ActionContinue
		if notice, err = emitInterruptResolved(ctx, tx, locked.ProjectID, locked.ResponseID, []domain.Resolved{{
			InterruptKey: locked.InterruptKey, InterruptID: locked.InterruptID, State: domain.StateDecided,
			Revision: revision, Action: &action,
		}}); err != nil {
			return err
		}
		event := "resumed"
		if decision.ResumedBy == externalwait.ResumedByTimeout {
			event = "timed_out"
		}
		decided = true
		return recordExternalWaitEvent(ctx, tx, externalWaitAudit{
			ProjectID: locked.ProjectID, Event: event, WaitID: locked.WaitID, ExecutionID: locked.ParkedExecution,
			OwnerUserID: locked.ActorUserID, ConversationID: locked.ConversationUUID, ToolkitID: locked.ToolkitID,
			ConditionType: locked.ConditionType, Repository: locked.Repository, SHA: locked.SHA,
			Status: decision.Status, ResumedBy: string(decision.ResumedBy), PersonID: decision.PersonID,
		})
	})
	if err != nil {
		return false, fmt.Errorf("decide external wait: %w", err)
	}
	if decided {
		r.interrupts.signals.resolved(ctx, notice)
	}
	return decided, nil
}

// Cancel ends one open wait for good and closes its card (stop-equivalent:
// the parked run's claim closes it).
func (r *ExternalWaitRepository) Cancel(ctx context.Context, waitID, reason string) error {
	wait, found, err := r.readWait(ctx, waitID)
	if err != nil || !found {
		return err
	}
	return r.close(ctx, wait, reason, false)
}

// close ends a wait CANCELLED (or keeps an already-closed one) and closes
// its open card; for a suspension it ends the wait's chain cancelled.
func (r *ExternalWaitRepository) close(ctx context.Context, wait waitRow, reason string, alreadyClosed bool) error {
	var notice resolvedNotice
	closedNow := false
	err := r.interrupts.projects.WithinProjectTx(ctx, wait.ProjectID, interruptWriteTx, func(tx sqlExecutor) error {
		notice, closedNow = resolvedNotice{}, false
		locked, ok, err := lockWaitResponse(ctx, tx, wait)
		if err != nil || !ok {
			return err
		}
		if !alreadyClosed {
			tag, err := tx.Exec(ctx, `
UPDATE elitea_runtime.external_waits
SET state = 'CANCELLED', end_reason = $2, closed_at = clock_timestamp(), updated_at = clock_timestamp()
WHERE wait_id = $1::uuid AND state IN ('WAITING', 'DECIDED')`, locked.WaitID, reason)
			if err != nil {
				return err
			}
			closedNow = tag.RowsAffected() == 1
		}
		if locked.InterruptKey != "" {
			var claimID string
			err := tx.QueryRow(ctx, `SELECT claim_id FROM elitea_runtime.execution_claims
WHERE execution_id = $1 AND generation = $2 ORDER BY claimed_at DESC, claim_id DESC LIMIT 1`,
				locked.ParkedExecution, locked.ParkedGeneration).Scan(&claimID)
			switch {
			case errors.Is(err, pgx.ErrNoRows):
				// No claim to close the card with (a card is raised under
				// one, so this is a repaired or pruned row): the wait still
				// ends, and the stranded-card sweep closes the card.
			case err != nil:
				return fmt.Errorf("close external wait: the run's claim: %w", err)
			default:
				if _, notice, err = closeOpenCards(ctx, tx, locked.ResponseID, domain.StateCancelled,
					domain.StateCancelled, domain.Closer{ClaimID: claimID}); err != nil {
					return err
				}
			}
		}
		if !closedNow && !alreadyClosed {
			return nil
		}
		return recordExternalWaitEvent(ctx, tx, externalWaitAudit{
			ProjectID: locked.ProjectID, Event: "cancelled", WaitID: locked.WaitID, ExecutionID: locked.ParkedExecution,
			OwnerUserID: locked.ActorUserID, ConversationID: locked.ConversationUUID, ToolkitID: locked.ToolkitID,
			ConditionType: locked.ConditionType, Repository: locked.Repository, SHA: locked.SHA, Reason: reason,
		})
	})
	if err != nil {
		return fmt.Errorf("close external wait: %w", err)
	}
	r.interrupts.signals.resolved(ctx, notice)
	if reason == externalwait.EndSuspended && wait.ChainRoot != "" && r.chains != nil {
		// A1.8: a wait a suspension ended ends its chain cancelled, with its
		// run_finished row, because no person chose to stop it.
		if _, err := r.chains.EndChain(ctx, wait.ChainRoot, unattended.EndCancelled, ""); err != nil {
			return err
		}
	}
	return nil
}

// EndChainAtDeadline ends a chain whose deadline came before its wait.
func (r *ExternalWaitRepository) EndChainAtDeadline(ctx context.Context, chainRoot string) error {
	if r.chains == nil || chainRoot == "" {
		return nil
	}
	return r.chains.EndRefusedChain(ctx, chainRoot, &unattended.ChainLimitError{Limit: unattended.LimitDeadline})
}

// Sweep closes the waits that can no longer resume and answers the ones
// past their deadline:
//   - a wait whose run settled without parking on it (it failed, was
//     stopped before it paused, or paused on something else): CANCELLED
//     not_parked;
//   - a wait a suspension closed in the suspension's transaction whose card
//     is still open: the card is closed;
//   - an armed wait past wait_until: answered for the timeout decision, or
//     flagged when the chain's deadline came first.
func (r *ExternalWaitRepository) Sweep(ctx context.Context, now time.Time, limit int) ([]conditionwait.TimedOut, error) {
	rows, err := r.pool.Query(ctx, `
SELECT w.wait_id::text
FROM elitea_runtime.external_waits w
JOIN elitea_runtime.execution_jobs j ON j.execution_id = w.parked_execution_id AND j.generation = w.parked_generation
WHERE w.state = 'WAITING' AND w.armed_at IS NULL AND w.created_at < $1::timestamptz - interval '1 minute'
  AND j.state IN ('SUCCEEDED', 'FAILED', 'CANCELLED', 'QUARANTINED')
LIMIT $2`, now.UTC(), limit)
	if err != nil {
		return nil, fmt.Errorf("sweep external waits: %w", err)
	}
	stale, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("sweep external waits: %w", err)
	}
	// One wait that cannot be closed never stops the others (nor the
	// polls): it is logged and retried on the next pass.
	for _, waitID := range stale {
		if err := r.Cancel(ctx, waitID, externalwait.EndNotParked); err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			slog.WarnContext(ctx, "external wait close deferred", "reason", "unavailable", "stage", "not_parked")
		}
	}
	rows, err = r.pool.Query(ctx, `
SELECT w.wait_id::text, w.end_reason
FROM elitea_runtime.external_waits w
JOIN elitea_runtime.execution_interrupts card
  ON card.root_response_id = w.root_response_id AND card.interrupt_key = w.interrupt_key
WHERE w.state = 'CANCELLED' AND card.state IN ('PENDING', 'DECIDED')
LIMIT $1`, limit)
	if err != nil {
		return nil, fmt.Errorf("sweep external waits: %w", err)
	}
	type closedWait struct {
		id, reason string
	}
	closedWaits, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (closedWait, error) {
		var c closedWait
		return c, row.Scan(&c.id, &c.reason)
	})
	if err != nil {
		return nil, fmt.Errorf("sweep external waits: %w", err)
	}
	for _, c := range closedWaits {
		wait, found, err := r.readWait(ctx, c.id)
		if err != nil {
			slog.WarnContext(ctx, "external wait close deferred", "reason", "unavailable", "stage", "read")
			continue
		}
		if found {
			if err := r.close(ctx, wait, c.reason, true); err != nil {
				if ctx.Err() != nil {
					return nil, ctx.Err()
				}
				slog.WarnContext(ctx, "external wait close deferred", "reason", "unavailable", "stage", "card")
			}
		}
	}
	rows, err = r.pool.Query(ctx, `
SELECT `+targetWaitColumns+`, t.repository, t.sha, t.host, t.last_state, t.last_polled_at,
       COALESCE(c.deadline <= $1::timestamptz, FALSE), COALESCE(w.chain_root_execution_id, '')
FROM elitea_runtime.external_waits w
LEFT JOIN elitea_runtime.external_condition_targets t ON t.target_id = w.target_id
LEFT JOIN elitea_runtime.run_chains c ON c.root_execution_id = w.chain_root_execution_id
WHERE w.state = 'WAITING' AND w.armed_at IS NOT NULL AND w.wait_until <= $1::timestamptz
ORDER BY w.wait_until
LIMIT $2`, now.UTC(), limit)
	if err != nil {
		return nil, fmt.Errorf("sweep external waits: %w", err)
	}
	collected, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (*conditionwait.TimedOut, error) {
		var out conditionwait.TimedOut
		var repository, sha, host *string
		var lastState []byte
		var lastPolled *time.Time
		var spec string
		dest := append(targetWaitDest(&out.Wait, &spec), &repository, &sha, &host, &lastState, &lastPolled,
			&out.ChainDeadline, &out.ChainRoot)
		if err := row.Scan(dest...); err != nil {
			return nil, err
		}
		if err := decodeTargetWaitSpec(&out.Wait, spec); err != nil {
			// An unreadable spec skips this wait, never the sweep.
			slog.WarnContext(ctx, "external wait skipped", "reason", "invalid_spec")
			return nil, nil
		}
		out.Repository, out.SHA, out.Host = derefString(repository), derefString(sha), derefString(host)
		if lastPolled != nil {
			out.LastPolled = *lastPolled
		}
		if len(lastState) > 0 {
			var snapshot externalwait.Snapshot
			if json.Unmarshal(lastState, &snapshot) == nil {
				out.LastState = &snapshot
			}
		}
		return &out, nil
	})
	if err != nil {
		return nil, fmt.Errorf("sweep external waits: %w", err)
	}
	timedOut := make([]conditionwait.TimedOut, 0, len(collected))
	for _, out := range collected {
		if out != nil {
			timedOut = append(timedOut, *out)
		}
	}
	return timedOut, nil
}

func derefString(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

const targetWaitColumns = `w.wait_id::text, w.project_id, COALESCE(w.application_id, '00000000-0000-0000-0000-000000000000'::uuid), w.actor_user_id, w.spec::text,
       w.created_at, w.wait_until, w.timeout_lowered, w.governed, w.toolkit_id,
       w.parked_execution_id, w.parked_generation`

func targetWaitDest(wait *conditionwait.TargetWait, spec *string) []any {
	return []any{&wait.WaitID, &wait.ProjectID, &wait.ApplicationID, &wait.ActorUserID, spec, &wait.CreatedAt,
		&wait.WaitUntil, &wait.TimeoutLowered, &wait.Governed, &wait.ToolkitID, &wait.ExecutionID, &wait.Generation}
}

func decodeTargetWaitSpec(wait *conditionwait.TargetWait, spec string) error {
	decoded, err := externalwait.DecodeSpec([]byte(spec))
	if err != nil {
		return err
	}
	wait.Spec = decoded
	return nil
}

// ClaimTargets deletes targets with no open wait, then claims due targets
// with an armed open wait (FOR UPDATE SKIP LOCKED, a lease so another
// replica's pass skips them), with their waits and credential budget.
func (r *ExternalWaitRepository) ClaimTargets(ctx context.Context, now time.Time, limit int, lease time.Duration) ([]conditionwait.Target, error) {
	if _, err := r.pool.Exec(ctx, `
DELETE FROM elitea_runtime.external_condition_targets t
WHERE NOT EXISTS (SELECT 1 FROM elitea_runtime.external_waits w WHERE w.target_id = t.target_id AND w.state = 'WAITING')
  AND (t.leased_until IS NULL OR t.leased_until < $1::timestamptz)
  AND t.created_at < $1::timestamptz - interval '1 minute'`, now.UTC()); err != nil {
		return nil, fmt.Errorf("delete idle poll targets: %w", err)
	}
	return r.claimTargets(ctx, now, limit, lease, "")
}

// ClaimTargetForWait claims the one target of an armed open wait for a poll
// now (Check now, A1.8). False when another pass holds the target's lease:
// that pass polls it, and the request already moved its next poll to now.
func (r *ExternalWaitRepository) ClaimTargetForWait(ctx context.Context, waitID string, now time.Time, lease time.Duration) (conditionwait.Target, bool, error) {
	targets, err := r.claimTargets(ctx, now, 1, lease, waitID)
	if err != nil || len(targets) == 0 {
		return conditionwait.Target{}, false, err
	}
	return targets[0], true, nil
}

// claimTargets claims due targets, or with onlyWait the one target of that
// wait whether or not it is due.
func (r *ExternalWaitRepository) claimTargets(ctx context.Context, now time.Time, limit int, lease time.Duration, onlyWait string) ([]conditionwait.Target, error) {
	rows, err := r.pool.Query(ctx, `
WITH due AS (
  SELECT t.target_id FROM elitea_runtime.external_condition_targets t
  WHERE ((NULLIF($4::text, '') IS NULL AND t.next_poll_at <= $1::timestamptz)
         OR t.target_id = (SELECT w.target_id FROM elitea_runtime.external_waits w
                           WHERE w.wait_id = NULLIF($4::text, '')::uuid AND w.state = 'WAITING'))
    AND (t.leased_until IS NULL OR t.leased_until < $1::timestamptz)
    AND EXISTS (SELECT 1 FROM elitea_runtime.external_waits w
                WHERE w.target_id = t.target_id AND w.state = 'WAITING' AND w.armed_at IS NOT NULL)
  ORDER BY t.next_poll_at
  LIMIT $2
  FOR UPDATE SKIP LOCKED
)
UPDATE elitea_runtime.external_condition_targets t
SET leased_until = $1::timestamptz + make_interval(secs => $3::double precision), updated_at = clock_timestamp()
FROM due WHERE t.target_id = due.target_id
RETURNING t.target_id::text, t.provider, t.host, t.api_path, t.repository, t.sha, t.credential_key, t.project_id, t.toolkit_id,
          t.governed, t.poll_count, COALESCE(t.error_kind, ''), t.error_streak, t.transient_streak, t.etags::text,
          t.last_state, t.first_check_seen_at, t.last_polled_at`, now.UTC(), limit, lease.Seconds(), onlyWait)
	if err != nil {
		return nil, fmt.Errorf("claim poll targets: %w", err)
	}
	targets, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (conditionwait.Target, error) {
		var t conditionwait.Target
		var etags string
		var lastState []byte
		var firstSeen, lastPolled *time.Time
		if err := row.Scan(&t.ID, &t.Provider, &t.Host, &t.APIPath, &t.Repository, &t.SHA, &t.CredentialKey, &t.ProjectID,
			&t.ToolkitID, &t.Governed, &t.PollCount, &t.ErrorKind, &t.ErrorStreak, &t.TransientStreak, &etags,
			&lastState, &firstSeen, &lastPolled); err != nil {
			return t, err
		}
		t.ETags = githubci.ETags{}
		_ = json.Unmarshal([]byte(etags), &t.ETags)
		if len(lastState) > 0 {
			var snapshot externalwait.Snapshot
			if json.Unmarshal(lastState, &snapshot) == nil {
				t.LastState = &snapshot
			}
		}
		if firstSeen != nil {
			t.FirstCheckSeenAt = *firstSeen
		}
		if lastPolled != nil {
			t.LastPolledAt = *lastPolled
		}
		return t, nil
	})
	if err != nil {
		return nil, fmt.Errorf("claim poll targets: %w", err)
	}
	for index := range targets {
		target := &targets[index]
		rows, err := r.pool.Query(ctx, `SELECT `+targetWaitColumns+`
FROM elitea_runtime.external_waits w
WHERE w.target_id = $1::uuid AND w.state = 'WAITING' AND w.armed_at IS NOT NULL
ORDER BY w.created_at`, target.ID)
		if err != nil {
			return nil, fmt.Errorf("claim poll targets: waits: %w", err)
		}
		collected, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (*conditionwait.TargetWait, error) {
			var wait conditionwait.TargetWait
			var spec string
			if err := row.Scan(targetWaitDest(&wait, &spec)...); err != nil {
				return nil, err
			}
			if decodeTargetWaitSpec(&wait, spec) != nil {
				slog.WarnContext(ctx, "external wait skipped", "reason", "invalid_spec")
				return nil, nil
			}
			return &wait, nil
		})
		if err != nil {
			return nil, fmt.Errorf("claim poll targets: waits: %w", err)
		}
		waits := make([]conditionwait.TargetWait, 0, len(collected))
		for _, wait := range collected {
			if wait != nil {
				waits = append(waits, *wait)
			}
		}
		target.Waits = waits
		if target.Budget, err = readRateBudget(ctx, r.pool, target.CredentialKey); err != nil {
			return nil, err
		}
	}
	return targets, nil
}

func readRateBudget(ctx context.Context, queryer rowQueryer, key string) (externalwait.Budget, error) {
	key = externalwait.BudgetKey(key)
	var budget externalwait.Budget
	var blocked *time.Time
	err := queryer.QueryRow(ctx, `
SELECT window_started_at, window_reset_at, rate_limit, remaining, polls_used, blocked_until
FROM elitea_runtime.external_condition_rate_budgets WHERE credential_key = $1`, key).Scan(
		&budget.WindowStartedAt, &budget.WindowResetAt, &budget.Limit, &budget.Remaining, &budget.PollsUsed, &blocked)
	if errors.Is(err, pgx.ErrNoRows) {
		return externalwait.Budget{}, nil
	}
	if err != nil {
		return externalwait.Budget{}, fmt.Errorf("read rate budget: %w", err)
	}
	budget.Known = budget.Limit > 0
	if blocked != nil {
		budget.BlockedUntil = *blocked
	}
	return budget, nil
}

// RecordPoll writes one poll's outcome, the waits' counts and the
// credential's budget, and releases the target's lease.
func (r *ExternalWaitRepository) RecordPoll(ctx context.Context, record conditionwait.PollRecord) error {
	etags, err := json.Marshal(nonNilETags(record.ETags))
	if err != nil {
		return err
	}
	if len(etags) > maxStoredETagBytes {
		etags = []byte(`{}`)
	}
	var lastState []byte
	if record.LastState != nil {
		if lastState, err = json.Marshal(record.LastState); err != nil {
			return err
		}
		if len(lastState) > maxStoredStateBytes {
			lastState = nil
		}
	}
	polled := 0
	if record.Polled {
		polled = 1
	}
	var errorKind any
	if record.ErrorKind != "" {
		errorKind = record.ErrorKind
	}
	err = pgx.BeginTxFunc(ctx, r.pool, interruptWriteTx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
UPDATE elitea_runtime.external_condition_targets
SET next_poll_at = $2, etags = $3::jsonb, last_state = COALESCE($4::jsonb, last_state),
    poll_count = poll_count + $5, last_polled_at = CASE WHEN $5 = 1 THEN clock_timestamp() ELSE last_polled_at END,
    first_check_seen_at = COALESCE(first_check_seen_at, CASE WHEN $6 THEN clock_timestamp() END),
    error_kind = $7, error_streak = LEAST($8, 1000), transient_streak = LEAST($9, 1000),
    leased_until = NULL, updated_at = clock_timestamp()
WHERE target_id = $1::uuid`, record.TargetID, record.NextPollAt.UTC(), string(etags), nullableJSON(lastState),
			polled, record.CheckSeen, errorKind, record.ErrorStreak, record.TransientStreak); err != nil {
			return fmt.Errorf("record poll: %w", err)
		}
		if record.Polled {
			if _, err := tx.Exec(ctx, `
UPDATE elitea_runtime.external_waits
SET poll_count = poll_count + 1, last_checked_at = clock_timestamp(), updated_at = clock_timestamp()
WHERE target_id = $1::uuid AND state = 'WAITING' AND armed_at IS NOT NULL`, record.TargetID); err != nil {
				return fmt.Errorf("record poll: waits: %w", err)
			}
		}
		for waitID, summary := range record.Summaries {
			if _, err := tx.Exec(ctx, `
UPDATE elitea_runtime.external_waits SET summary = $2::jsonb WHERE wait_id = $1::uuid AND state = 'WAITING'`,
				waitID, string(summary)); err != nil {
				return fmt.Errorf("record poll: summary: %w", err)
			}
		}
		if record.CredentialKey != "" {
			return mergeRateBudget(ctx, tx, record.CredentialKey, record.Budget, record.Charged)
		}
		return nil
	})
	if err != nil {
		return err
	}
	// At most one event per wait per poll, after the commit (A1.8). It is
	// advisory: a failure costs the card a refresh, never the poll.
	if record.Polled && len(record.Summaries) > 0 && r.interrupts.signals != nil && r.interrupts.signals.Live != nil {
		notices, noticeErr := r.waitUpdatedNotices(ctx, record.Summaries)
		if noticeErr != nil {
			slog.WarnContext(ctx, "external wait update event not published", "reason", "unavailable")
		}
		r.interrupts.signals.resolved(ctx, notices...)
	}
	return nil
}

// cancelWaitsForSuspension runs in a new suspension's transaction (A1.6):
// every open wait it covers ends CANCELLED (suspended) and its queued
// condition wake FAILED; the poller's sweep then closes the cards and the
// chains. The suspension gate in the resume admission is the hard
// guarantee; this only stops the waiting.
func cancelWaitsForSuspension(ctx context.Context, tx pgx.Tx, scope, toolkitType string, projectID objectids.ProjectID, applicationID objectids.ApplicationID) (int, error) {
	var predicate string
	var args []any
	switch scope {
	case "platform":
		predicate = `TRUE`
	case "project":
		predicate, args = `w.project_id = $1`, []any{projectID}
	case "agent":
		predicate, args = `w.project_id = $1 AND w.application_id = $2`, []any{projectID, applicationID}
	case "toolkit_type":
		if toolkitType != externalwait.ToolkitTypeGitHub {
			return 0, nil
		}
		predicate = `w.toolkit_type = 'github'`
	default:
		return 0, nil
	}
	tag, err := tx.Exec(ctx, `
WITH cancelled AS (
  UPDATE elitea_runtime.external_waits w
  SET state = 'CANCELLED', end_reason = 'suspended', closed_at = clock_timestamp(), updated_at = clock_timestamp()
  WHERE w.state IN ('WAITING', 'DECIDED') AND `+predicate+`
  RETURNING w.wait_id
)
UPDATE elitea_runtime.execution_interrupt_wakes wake
SET state = 'FAILED', failure_code = 'suspended', updated_at = clock_timestamp()
FROM cancelled WHERE wake.wait_id = cancelled.wait_id AND wake.state = 'QUEUED'`, args...)
	if err != nil {
		return 0, fmt.Errorf("cancel the waits the suspension covers: %w", err)
	}
	return int(tag.RowsAffected()), nil
}

// claimedConditionWake is one claimed condition wake row.
type claimedConditionWake struct {
	responseID       string
	decisionRevision int64
	projectID        objectids.ProjectID
	parkedExecution  string
	parkedGeneration int64
	waitID           string
	attempts         int
}

// ClaimConditionWakes claims QUEUED condition_resume wakes, oldest first,
// rechecks the actor and returns the rest with what their admission needs.
func (r *ExternalWaitRepository) ClaimConditionWakes(ctx context.Context, limit int, lease time.Duration, maxAttempts int) ([]agentexecutionapp.ConditionWakeTarget, error) {
	if limit < 1 || limit > agentexecutionapp.ConditionWakeSweepBatch || lease <= 0 || maxAttempts < 1 {
		return nil, errors.New("condition wake claim is invalid")
	}
	rows, err := r.pool.Query(ctx, `
WITH candidates AS (
  SELECT root_response_id, decision_revision
  FROM elitea_runtime.execution_interrupt_wakes
  WHERE state = 'QUEUED' AND kind = 'condition_resume'
    AND (admission_attempts = 0 OR updated_at <= clock_timestamp() - make_interval(secs => $2::double precision))
  ORDER BY created_at, root_response_id, decision_revision
  LIMIT $1
  FOR UPDATE SKIP LOCKED
)
UPDATE elitea_runtime.execution_interrupt_wakes wake
SET admission_attempts = LEAST(wake.admission_attempts + 1, 1000), updated_at = clock_timestamp()
FROM candidates
WHERE wake.root_response_id = candidates.root_response_id AND wake.decision_revision = candidates.decision_revision
RETURNING wake.root_response_id::text, wake.decision_revision, wake.project_id, wake.parked_execution_id,
          wake.parked_generation, wake.wait_id::text, wake.admission_attempts`, limit, lease.Seconds())
	if err != nil {
		return nil, fmt.Errorf("claim condition wakes: %w", err)
	}
	claimed, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (claimedConditionWake, error) {
		var w claimedConditionWake
		return w, row.Scan(&w.responseID, &w.decisionRevision, &w.projectID, &w.parkedExecution, &w.parkedGeneration,
			&w.waitID, &w.attempts)
	})
	if err != nil {
		return nil, fmt.Errorf("claim condition wakes: %w", err)
	}
	targets := make([]agentexecutionapp.ConditionWakeTarget, 0, len(claimed))
	for _, wake := range claimed {
		target, refused, err := r.loadConditionWakeTarget(ctx, wake)
		if err != nil {
			return nil, err
		}
		if wake.attempts > maxAttempts {
			refused = externalwait.EndAdmissionRefused
		}
		if refused != "" {
			if err := r.FailConditionWake(ctx, target, refused); err != nil {
				return nil, err
			}
			continue
		}
		targets = append(targets, target)
	}
	return targets, nil
}

func (r *ExternalWaitRepository) loadConditionWakeTarget(ctx context.Context, wake claimedConditionWake) (agentexecutionapp.ConditionWakeTarget, string, error) {
	target := agentexecutionapp.ConditionWakeTarget{ProjectID: wake.projectID, ResponseMessageID: wake.responseID}
	target.Turn.WaitID, target.Turn.DecisionRevision = wake.waitID, wake.decisionRevision
	var result []byte
	var resumedBy *string
	var caps []byte
	var triggerOrigin string
	err := r.pool.QueryRow(ctx, `
SELECT w.actor_user_id, w.conversation_uuid::text, COALESCE(w.interrupt_id, ''), w.tool_call_id, w.result,
       w.resumed_by, w.run_caps_carried, job.trigger_origin
FROM elitea_runtime.external_waits w
JOIN elitea_runtime.execution_jobs job ON job.execution_id = w.parked_execution_id AND job.generation = w.parked_generation
WHERE w.wait_id = $1::uuid AND w.state = 'DECIDED'`, wake.waitID).Scan(&target.ActorUserID, &target.ConversationUUID,
		&target.InterruptID, &target.ToolCallID, &result, &resumedBy, &caps, &triggerOrigin)
	if errors.Is(err, pgx.ErrNoRows) {
		return target, externalwait.EndNotParked, nil
	}
	if err != nil {
		return target, "", fmt.Errorf("load condition wake: %w", err)
	}
	target.Result = string(result)
	target.Turn.ResumedBy = derefString(resumedBy)
	target.TriggerOrigin = executiondomain.TriggerOrigin(triggerOrigin)
	if len(caps) > 0 {
		var counters struct {
			ToolCalls   uint32 `json:"tool_calls"`
			ModelTurns  uint32 `json:"model_turns"`
			RecordsRead uint64 `json:"records_read"`
		}
		if json.Unmarshal(caps, &counters) == nil {
			target.Turn.RunCaps = &runtimev1.RunCapsCarriedV1{ToolCalls: counters.ToolCalls,
				ModelTurns: counters.ModelTurns, RecordsRead: counters.RecordsRead}
		}
	}
	chain, found, err := readRunChainLink(ctx, r.pool, wake.parkedExecution)
	if err != nil {
		return target, "", err
	}
	if found && chain.EndState == "" {
		target.Chain = &chain
	}
	// The actor recheck (A1.6): the parked actor must still be a member
	// with the decision permission and own the response.
	refused := ""
	err = r.interrupts.projects.WithinProjectTx(ctx, wake.projectID, pgx.TxOptions{IsoLevel: pgx.ReadCommitted,
		AccessMode: pgx.ReadOnly}, func(tx sqlExecutor) error {
		var failure error
		turn := agentexecutionapp.CurrentFanoutWakeTurn{ProjectID: wake.projectID, ActorUserID: target.ActorUserID,
			ResponseMessageID: wake.responseID}
		if fanoutWakeActorRefused(ctx, tx, r.interrupts.permissions, turn, &failure) {
			refused = externalwait.EndActorNotAllowed
		}
		return failure
	})
	if err != nil {
		return target, "", fmt.Errorf("load condition wake: actor: %w", err)
	}
	return target, refused, nil
}

// FailConditionWake ends a wake that can never run: the wake FAILED, the
// wait CANCELLED (a suspension or the chain's end) or FAILED (anything
// else), the card closed and the response's park dropped.
func (r *ExternalWaitRepository) FailConditionWake(ctx context.Context, target agentexecutionapp.ConditionWakeTarget, endReason string) error {
	wait, found, err := r.readWait(ctx, target.Turn.WaitID)
	if err != nil || !found {
		return err
	}
	state := "FAILED"
	if endReason == externalwait.EndSuspended || endReason == externalwait.EndChainDeadline {
		state = "CANCELLED"
	}
	var notice resolvedNotice
	err = r.interrupts.projects.WithinProjectTx(ctx, wait.ProjectID, interruptWriteTx, func(tx sqlExecutor) error {
		notice = resolvedNotice{}
		locked, ok, err := lockWaitResponse(ctx, tx, wait)
		if err != nil || !ok {
			return err
		}
		tag, err := tx.Exec(ctx, `
UPDATE elitea_runtime.execution_interrupt_wakes
SET state = 'FAILED', failure_code = $2, updated_at = clock_timestamp()
WHERE wait_id = $1::uuid AND state = 'QUEUED'`, locked.WaitID, endReason)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return nil // admitted elsewhere, or closed by stop, regenerate or a new turn
		}
		if _, err := tx.Exec(ctx, `
UPDATE elitea_runtime.external_waits
SET state = $2, end_reason = $3, closed_at = clock_timestamp(), updated_at = clock_timestamp()
WHERE wait_id = $1::uuid AND state IN ('WAITING', 'DECIDED')`, locked.WaitID, state, endReason); err != nil {
			return err
		}
		var claimID string
		if err := tx.QueryRow(ctx, `SELECT claim_id FROM elitea_runtime.execution_claims
WHERE execution_id = $1 AND generation = $2 ORDER BY claimed_at DESC, claim_id DESC LIMIT 1`,
			locked.ParkedExecution, locked.ParkedGeneration).Scan(&claimID); err != nil {
			return fmt.Errorf("fail condition wake: the run's claim: %w", err)
		}
		if _, notice, err = closeOpenCards(ctx, tx, locked.ResponseID, domain.StateCancelled, domain.StateSuperseded,
			domain.Closer{ClaimID: claimID}); err != nil {
			return err
		}
		return recordExternalWaitEvent(ctx, tx, externalWaitAudit{
			ProjectID: locked.ProjectID, Event: "cancelled", WaitID: locked.WaitID, ExecutionID: locked.ParkedExecution,
			OwnerUserID: locked.ActorUserID, ConversationID: locked.ConversationUUID, ToolkitID: locked.ToolkitID,
			ConditionType: locked.ConditionType, Repository: locked.Repository, SHA: locked.SHA, Reason: endReason,
		})
	})
	if err != nil {
		return fmt.Errorf("fail condition wake: %w", err)
	}
	r.interrupts.signals.resolved(ctx, notice)
	if endReason == externalwait.EndSuspended && wait.ChainRoot != "" && r.chains != nil {
		if _, err := r.chains.EndChain(ctx, wait.ChainRoot, unattended.EndCancelled, ""); err != nil {
			return err
		}
	}
	return nil
}

// DeferConditionWake gives a capacity-refused wake its attempt back.
func (r *ExternalWaitRepository) DeferConditionWake(ctx context.Context, target agentexecutionapp.ConditionWakeTarget) error {
	_, err := r.pool.Exec(ctx, `
UPDATE elitea_runtime.execution_interrupt_wakes
SET admission_attempts = GREATEST(admission_attempts - 1, 1)
WHERE wait_id = $1::uuid AND state = 'QUEUED'`, target.Turn.WaitID)
	return err
}

// admitConditionResumeRows runs inside the continuation's admission
// transaction (agent_execution_jobs.go), after the response resume: the
// wake QUEUED → ADMITTED with the job, the wait DECIDED → RESUMED, and the
// response's park dropped, so the job and RESUMED commit together or not at
// all. It rechecks the actor's permission under the locks.
func admitConditionResumeRows(ctx context.Context, tx sqlExecutor, executionID string, turn agentexecutionapp.CurrentContinueTurn) error {
	condition := turn.ConditionResume
	if condition == nil {
		return nil
	}
	if err := tx.QueryRow(ctx, `SELECT 1 FROM elitea_runtime.execution_interrupt_responses
WHERE root_response_id = $1::uuid AND project_id = $2 FOR UPDATE`, turn.ResponseMessageID, turn.ProjectID).Scan(new(int)); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return agentexecutionapp.ErrFanoutWakeTargetGone
		}
		return fmt.Errorf("lock condition resume response: %w", err)
	}
	var failure error
	fanoutTurn := agentexecutionapp.CurrentFanoutWakeTurn{ProjectID: turn.ProjectID, ActorUserID: turn.ActorUserID,
		ResponseMessageID: turn.ResponseMessageID}
	if fanoutWakeActorRefused(ctx, tx, checkInterruptPermission, fanoutTurn, &failure) {
		return agentexecutionapp.ErrFanoutWakeActorNotAllowed
	}
	if failure != nil {
		return fmt.Errorf("recheck condition resume actor: %w", failure)
	}
	tag, err := tx.Exec(ctx, `
UPDATE elitea_runtime.execution_interrupt_wakes
SET state = 'ADMITTED', wake_execution_id = $3, updated_at = clock_timestamp()
WHERE root_response_id = $1::uuid AND wait_id = $2::uuid AND kind = 'condition_resume' AND state = 'QUEUED'`,
		turn.ResponseMessageID, condition.WaitID, executionID)
	if err != nil {
		return fmt.Errorf("admit condition resume: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return agentexecutionapp.ErrFanoutWakeNotQueued
	}
	tag, err = tx.Exec(ctx, `
UPDATE elitea_runtime.external_waits
SET state = 'RESUMED', wake_execution_id = $2, closed_at = clock_timestamp(), updated_at = clock_timestamp()
WHERE wait_id = $1::uuid AND state = 'DECIDED'`, condition.WaitID, executionID)
	if err != nil {
		return fmt.Errorf("resume the wait: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return agentexecutionapp.ErrFanoutWakeNotQueued
	}
	if _, err = tx.Exec(ctx, `
UPDATE elitea_runtime.execution_interrupt_responses
SET parked_execution_id = NULL, parked_generation = NULL, parked_revision_seen = NULL, parked_at = NULL,
    updated_at = clock_timestamp()
WHERE root_response_id = $1::uuid`, turn.ResponseMessageID); err != nil {
		return err
	}
	return markExternalWaitResume(ctx, tx, turn.ResponseMessageID, condition.WaitID)
}

// closeWaitsWithCards ends the open waits of a response whose cards a stop,
// regenerate or new turn closes, in that transaction (A1.6).
func closeWaitsWithCards(ctx context.Context, tx sqlExecutor, rootResponseID string, state domain.State) error {
	reason := externalwait.EndStopped
	if state == domain.StateSuperseded {
		reason = externalwait.EndSuperseded
	}
	_, err := tx.Exec(ctx, `
UPDATE elitea_runtime.external_waits
SET state = 'CANCELLED', end_reason = $2, closed_at = clock_timestamp(), updated_at = clock_timestamp()
WHERE root_response_id = $1::uuid AND state IN ('WAITING', 'DECIDED')`, rootResponseID, reason)
	if err != nil {
		return fmt.Errorf("close the response's waits: %w", err)
	}
	return nil
}
