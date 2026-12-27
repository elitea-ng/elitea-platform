package repos

// The check of a granted call while the run is going (ADR-0069 decision 14.2a,
// issue 4588).
//
// The worker asks here at EVERY call that the grant of a webhook would let run
// without asking. One transaction answers: the chain of the execution carries
// this grant, the grant row is active and not past its end, the switches are
// on, the tool is named, the spend of the day has room, and ONE conditional
// increment takes a place of the day's uses. The ledger row of the use is
// written in the same transaction, and it is taken back with the same
// savepoint when the increment finds the limit. So a use is never allowed
// without its row, and a use that the limit refuses leaves no row and no count.
//
// An answer of "no" is a pause, not a stop: the worker asks a person at that
// call, and the run goes on after the answer. Nothing here stops a run.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/notifications"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/unattended"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
)

// The reasons a granted call is not let through. The worker shows none of them
// to the model; the call asks a person.
const (
	WebhookGrantUseNoGrant        = "no_grant"
	WebhookGrantUseEnded          = "grant_ended"
	WebhookGrantUseExpired        = "grant_expired"
	WebhookGrantUseSwitchOff      = "switch_off"
	WebhookGrantUseToolNotGranted = "tool_not_granted"
	WebhookGrantUseChainEnded     = "run_ended"
	WebhookGrantUseLimit          = "limit_reached"
	// WebhookGrantUseCallChanged: the interrupt id was used for another call
	// (another tool, toolkit or arguments) in this run.
	WebhookGrantUseCallChanged = "call_changed"
)

// WebhookGrantCall is one call the worker asks about.
type WebhookGrantCall struct {
	ProjectID   objectids.ProjectID
	ExecutionID string
	// InterruptID is the id of the call; the worker derives it from the id the
	// model gave the call, so an ask that is repeated names the same row.
	InterruptID    string
	ToolkitName    string
	ToolkitType    string
	ToolName       string
	ArgumentDigest string
	// Target is what the call acts on, as the worker resolved it; may be empty.
	Target string
}

// WebhookGrantUseAnswer is the answer to one ask.
type WebhookGrantUseAnswer struct {
	Allowed bool
	// Reason is one of the WebhookGrantUse constants when Allowed is false.
	Reason string
	// Limit names the limit that stopped the call, when Reason is limit_reached.
	Limit string
	// NotifyOwner is true for the one ask of the period that finds the limit
	// first.
	NotifyOwner bool
	// Grant is the grant the call was judged under, for the notice.
	Grant WebhookGrant
}

// errGrantUseRefused rolls the savepoint back, which takes the ledger row away.
var errGrantUseRefused = errors.New("repos: the use of the grant is refused")

// errGrantCallChanged is an interrupt id that the ledger holds for another call.
var errGrantCallChanged = errors.New("repos: the interrupt id belongs to another call")

// UseGrantedCall answers one ask and, on a yes, has written the row and taken
// the place. A database error is an error, never a yes.
func (s *WebhookGrantStore) UseGrantedCall(ctx context.Context, call WebhookGrantCall) (WebhookGrantUseAnswer, error) {
	if s == nil || s.pool == nil {
		return WebhookGrantUseAnswer{}, errors.New("repos: no grant store")
	}
	if !call.ProjectID.Valid() || call.ExecutionID == "" || call.InterruptID == "" ||
		(call.ArgumentDigest != "" && !argumentDigestShape.MatchString(call.ArgumentDigest)) ||
		len(call.Target) > 512 {
		return WebhookGrantUseAnswer{}, errors.New("repos: the ask of a granted call is incomplete")
	}
	schema, err := currentProjectSchema(call.ProjectID)
	if err != nil {
		return WebhookGrantUseAnswer{}, err
	}
	// The switches are read BEFORE the transaction: they use the pool, and a
	// read of the pool inside a transaction waits for a connection that
	// parallel asks hold, which can use them all up.
	off, err := s.switchesOff(ctx, call.ProjectID)
	if err != nil {
		return WebhookGrantUseAnswer{}, err
	}
	// The world is judged BEFORE the transaction too, for the same reason: the
	// reads use the pool. Only a call that would otherwise be let through is
	// judged, so a refusal keeps its own reason.
	if reason, err := s.judgeWorld(ctx, schema, call, off); err != nil || reason != "" {
		return WebhookGrantUseAnswer{Reason: reason}, err
	}
	var answer WebhookGrantUseAnswer
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var useErr error
		answer, useErr = s.useGrantedCallTx(ctx, tx, schema, call, off)
		return useErr
	})
	if grantTableAbsent(err) {
		return WebhookGrantUseAnswer{Reason: WebhookGrantUseNoGrant}, nil
	}
	return answer, err
}

// judgeWorld reads the chain and the grant of the call from the pool and, when
// they would let the call through, judges the world as it is now. It answers
// "" for a call that the transaction refuses on its own (no grant, a run that
// ended, a tool not named, a grant that ended or expired, a switch that is
// off), so that the reason of that refusal is the one the worker gets.
func (s *WebhookGrantStore) judgeWorld(
	ctx context.Context, schema string, call WebhookGrantCall, switchOff string,
) (string, error) {
	if switchOff != "" {
		return "", nil
	}
	chain, found, err := readRunChainLink(ctx, s.pool, call.ExecutionID)
	if err != nil {
		return "", err
	}
	webhookGrantID := chain.Grant.WebhookGrantID
	if !found || chain.ProjectID != call.ProjectID || webhookGrantID == "" || chain.EndState != "" ||
		!chain.Grant.HasTool(call.ToolkitName, call.ToolName) {
		return "", nil
	}
	grantID, err := uuid.Parse(webhookGrantID)
	if err != nil {
		return "", nil
	}
	grant, err := scanWebhookGrant(s.pool.QueryRow(ctx, fmt.Sprintf(`
SELECT %s FROM %s.inbound_webhook_grants WHERE id = $1`, webhookGrantColumns, schema), grantID))
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if grant.WebhookID.String() != chain.Grant.WebhookID || !grant.Active(s.now()) {
		return "", nil
	}
	if s.world == nil {
		return "", errors.New("repos: no judge of the world of a webhook grant")
	}
	return s.world.Judge(ctx, call, grant)
}

func (s *WebhookGrantStore) useGrantedCallTx(
	ctx context.Context, tx pgx.Tx, schema string, call WebhookGrantCall, switchOff string,
) (WebhookGrantUseAnswer, error) {
	refuse := func(reason string) (WebhookGrantUseAnswer, error) {
		return WebhookGrantUseAnswer{Reason: reason}, nil
	}
	chain, found, err := readRunChainLink(ctx, sqlRowQueryer{executor: pgxExecutor{queryer: tx}}, call.ExecutionID)
	if err != nil {
		return WebhookGrantUseAnswer{}, err
	}
	webhookGrantID := chain.Grant.WebhookGrantID
	if !found || chain.ProjectID != call.ProjectID || webhookGrantID == "" {
		return refuse(WebhookGrantUseNoGrant)
	}
	if chain.EndState != "" {
		return refuse(WebhookGrantUseChainEnded)
	}
	if !chain.Grant.HasTool(call.ToolkitName, call.ToolName) {
		return refuse(WebhookGrantUseToolNotGranted)
	}
	grantID, err := uuid.Parse(webhookGrantID)
	if err != nil {
		return refuse(WebhookGrantUseNoGrant)
	}
	grant, err := scanWebhookGrant(tx.QueryRow(ctx, fmt.Sprintf(`
SELECT %s FROM %s.inbound_webhook_grants WHERE id = $1`, webhookGrantColumns, schema), grantID))
	if errors.Is(err, pgx.ErrNoRows) {
		return refuse(WebhookGrantUseNoGrant)
	}
	if err != nil {
		return WebhookGrantUseAnswer{}, err
	}
	if grant.WebhookID.String() != chain.Grant.WebhookID {
		return refuse(WebhookGrantUseNoGrant)
	}
	now := s.now()
	switch {
	case grant.State != WebhookGrantActive:
		return refuse(WebhookGrantUseEnded)
	case !now.Before(grant.ExpiresAt):
		return refuse(WebhookGrantUseExpired)
	}
	if switchOff != "" {
		return refuse(switchOff)
	}
	return s.takeGrantedUse(ctx, tx, schema, call, chain, grant, now)
}

// switchesOff reads the switches that end a grant for every call: the setting
// of the platform and the switch of the project. A switch that cannot be read
// is an error, which the worker reads as "ask".
func (s *WebhookGrantStore) switchesOff(ctx context.Context, projectID objectids.ProjectID) (string, error) {
	platform, err := s.PlatformSettings(ctx)
	if err != nil {
		return "", err
	}
	if !platform.Allowed {
		return WebhookGrantUseSwitchOff, nil
	}
	on, err := s.ProjectSwitch(ctx, projectID)
	if err != nil {
		return "", err
	}
	if !on {
		return WebhookGrantUseSwitchOff, nil
	}
	return "", nil
}

// takeGrantedUse writes the row and takes the place of the day, or refuses at
// the limit. The row and the place are one savepoint.
func (s *WebhookGrantStore) takeGrantedUse(
	ctx context.Context, tx pgx.Tx, schema string, call WebhookGrantCall, chain unattended.Chain,
	grant WebhookGrant, now time.Time,
) (WebhookGrantUseAnswer, error) {
	_, dayStart := usagePeriodStarts(now)
	limited := func(limit string) (WebhookGrantUseAnswer, error) {
		var admission GrantRunAdmission
		if err := stopForPeriod(ctx, tx, schema, grant.ID, grantUsagePeriodDay, dayStart, limit, &admission); err != nil {
			return WebhookGrantUseAnswer{}, err
		}
		return WebhookGrantUseAnswer{
			Reason: WebhookGrantUseLimit, Limit: limit, NotifyOwner: admission.NotifyOwner, Grant: grant,
		}, nil
	}
	if grant.MaxSpendPerDay > 0 {
		var spent float64
		if err := tx.QueryRow(ctx, webhookGrantSpendSQL,
			grant.ID.String(), dayStart).Scan(&spent); err != nil {
			return WebhookGrantUseAnswer{}, err
		}
		if spent >= grant.MaxSpendPerDay {
			return limited(GrantLimitSpendPerDay)
		}
	}
	savepoint, err := tx.Begin(ctx)
	if err != nil {
		return WebhookGrantUseAnswer{}, err
	}
	_, err = s.writeGrantedUse(ctx, savepoint, schema, call, chain, grant, dayStart)
	if err != nil {
		_ = savepoint.Rollback(ctx)
		if errors.Is(err, errGrantUseRefused) {
			return limited(GrantLimitUsesPerDay)
		}
		if errors.Is(err, errGrantCallChanged) {
			return WebhookGrantUseAnswer{Reason: WebhookGrantUseCallChanged, Grant: grant}, nil
		}
		return WebhookGrantUseAnswer{}, err
	}
	if err := savepoint.Commit(ctx); err != nil {
		return WebhookGrantUseAnswer{}, err
	}
	return WebhookGrantUseAnswer{Allowed: true, Grant: grant}, nil
}

// writeGrantedUse writes the ledger row and, when the row is new, the
// conditional increment of the day. A row that exists already is an ask that
// is repeated: it is let through and counts nothing more.
func (s *WebhookGrantStore) writeGrantedUse(
	ctx context.Context, tx pgx.Tx, schema string, call WebhookGrantCall, chain unattended.Chain,
	grant WebhookGrant, dayStart time.Time,
) (bool, error) {
	entry := approvalEntry{
		ProjectID: call.ProjectID, ExecutionID: call.ExecutionID, ResponseMessageID: chain.ResponseMessageID,
		ConversationUUID: chain.ConversationUUID, InterruptID: call.InterruptID, Path: approvalPathRoot,
		Phase: approvalPhaseDecision, Outcome: ApprovalOutcomeApproved, Action: "approve",
		ActorUserID: chain.OwnerUserID, TriggerOrigin: chain.TriggerOrigin,
		Reason: unattended.ReasonWebhookGrant, GrantID: grant.ID.String(),
		WebhookID: grant.WebhookID.String(), CallTarget: strings.TrimSpace(call.Target),
		Call: approvalCall{
			GuardrailType: "sensitive_tool", ToolName: call.ToolName, ToolkitName: call.ToolkitName,
			ToolkitType: call.ToolkitType, ArgumentDigest: call.ArgumentDigest,
		},
	}
	inserted, err := recordApproval(ctx, pgxExecutor{queryer: tx}, entry)
	if err != nil {
		return false, fmt.Errorf("record the use of a webhook grant: %w", err)
	}
	if !inserted {
		// The row exists. It is a repeat of the same call (a retry, a resume,
		// the dispatch after the check) only when it names the same tool,
		// toolkit and arguments; an id that comes back with another call, as a
		// provider's call_0 does in each response, is not a free pass.
		if err := sameGrantedCall(ctx, tx, call); err != nil {
			return false, err
		}
		return false, nil
	}
	var uses int
	err = tx.QueryRow(ctx, fmt.Sprintf(`
INSERT INTO %[1]s.inbound_webhook_grant_usage AS usage (grant_id, period, period_start, uses)
VALUES ($1, 'day', $2, 1)
ON CONFLICT (grant_id, period, period_start) DO UPDATE SET uses = usage.uses + 1
 WHERE usage.uses < $3
RETURNING uses`, schema), grant.ID, dayStart, grant.MaxUsesPerDay).Scan(&uses)
	if errors.Is(err, pgx.ErrNoRows) {
		return true, errGrantUseRefused
	}
	if err != nil {
		return false, fmt.Errorf("count the use of a webhook grant: %w", err)
	}
	return true, nil
}

// sameGrantedCall compares the call with the row the ledger holds under its
// interrupt id. It returns errGrantCallChanged when the tool, the toolkit or
// the digest of the arguments differ.
func sameGrantedCall(ctx context.Context, tx pgx.Tx, call WebhookGrantCall) error {
	var tool, toolkit, digest string
	err := tx.QueryRow(ctx, `
SELECT COALESCE(tool_name, ''), COALESCE(toolkit_name, ''), COALESCE(argument_digest, '')
  FROM elitea_runtime.approval_ledger
 WHERE execution_id = $1 AND interrupt_id = $2 AND phase = $3`,
		call.ExecutionID, call.InterruptID, approvalPhaseDecision).Scan(&tool, &toolkit, &digest)
	if err != nil {
		return fmt.Errorf("read the use of a webhook grant: %w", err)
	}
	wantDigest := call.ArgumentDigest
	if !argumentDigestShape.MatchString(wantDigest) {
		wantDigest = ""
	}
	if tool != boundedText(call.ToolName, 512) || toolkit != boundedText(call.ToolkitName, 512) || digest != wantDigest {
		return errGrantCallChanged
	}
	return nil
}

var grantLimitNoticeText = map[string]string{
	GrantLimitUsesPerDay:  "the number of tool uses it allows in one day",
	GrantLimitSpendPerDay: "the spend it allows in one day",
}

// UseWebhookGrant is the sink of the content route (storage.WebhookGrantUseSink).
// It answers one ask and, for the first ask of the day that finds a limit, tells
// the owner once. The notice is best effort: it never changes the answer.
func (s *WebhookGrantStore) UseWebhookGrant(
	ctx context.Context, call storage.WebhookGrantUseCall,
) (bool, string, error) {
	answer, err := s.UseGrantedCall(ctx, WebhookGrantCall{
		ProjectID: call.ProjectID, ExecutionID: call.ExecutionID, InterruptID: call.InterruptID,
		ToolkitName: call.ToolkitName, ToolkitType: call.ToolkitType, ToolName: call.ToolName,
		ArgumentDigest: call.ArgumentDigest, Target: call.Target,
	})
	if err != nil {
		return false, "", err
	}
	if answer.NotifyOwner {
		s.noticeGrantLimit(context.WithoutCancel(ctx), call.ProjectID, answer.Grant, answer.Limit)
	}
	return answer.Allowed, answer.Reason, nil
}

func (s *WebhookGrantStore) noticeGrantLimit(
	ctx context.Context, projectID objectids.ProjectID, grant WebhookGrant, limit string,
) {
	schema, err := currentProjectSchema(projectID)
	if err != nil {
		return
	}
	var name string
	_ = s.pool.QueryRow(ctx, fmt.Sprintf(
		`SELECT name FROM %s.inbound_webhooks WHERE id = $1::uuid`, schema), grant.WebhookID.String()).Scan(&name)
	raw, err := json.Marshal(map[string]any{
		"message": "The webhook " + name + " reached " + grantLimitNoticeText[limit] +
			". Its runs ask for approval until the period ends.",
		"webhook_id": grant.WebhookID.String(), "webhook_name": name, "limit": limit,
	})
	if err != nil {
		return
	}
	_, _ = s.pool.Exec(ctx, `
INSERT INTO centry.notifications (id, is_seen, project_id, user_id, meta, event_type, created_at, updated_at)
VALUES (gen_random_uuid(), FALSE, $1::uuid, $2, $3::jsonb, $4, now(), now())`,
		projectID, grant.OwnerID, string(raw), string(notifications.EventTypeInboundWebhookGrantLimit))
}
