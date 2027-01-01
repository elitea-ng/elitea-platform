package repos

// What a person allowed in one chat for the tools that the model found itself
// (ADR-0080, issue 5040; tenant 0291).
//
// Main answers each call, and Main writes each answer of a person. The worker
// names the call and nothing else. A question that is asked is written down
// first (conversation_discovery_asks), and an answer for the chat is written from
// that row, in the transaction that records the person's decision: so the tool,
// the toolkit, the fingerprint and what may be allowed never come from the text
// of a client or of a worker.

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	discoveryclearancesapi "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/discoveryclearances"
	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/discoveryclearance"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/tenantschema"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

// discoveryInterruptPrefix starts the ledger id of a call that ran on an answer
// for the chat.
const discoveryInterruptPrefix = "discovery_clearance_"

// DiscoveryClearanceStore answers the calls of found tools.
type DiscoveryClearanceStore struct {
	pool  *pgxpool.Pool
	world DiscoveryClearanceWorld
}

// NewDiscoveryClearanceStore builds the store.
func NewDiscoveryClearanceStore(pool *pgxpool.Pool, world DiscoveryClearanceWorld) (*DiscoveryClearanceStore, error) {
	if pool == nil || !world.valid() {
		return nil, errors.New("repos: every read behind a discovery clearance is required")
	}
	return &DiscoveryClearanceStore{pool: pool, world: world}, nil
}

// JudgeDiscoveryCall implements storage.DiscoveryClearanceJudge.
func (s *DiscoveryClearanceStore) JudgeDiscoveryCall(
	ctx context.Context, call storage.DiscoveryClearanceCall,
) (discoveryclearance.Answer, error) {
	// The reads use the pool and come before the transaction: a read of the pool
	// inside one waits for a connection that parallel calls hold.
	turn, err := discoveryTurnOf(ctx, s.pool, call.ExecutionID, call.Generation)
	if err != nil {
		return discoveryclearance.Answer{}, err
	}
	item, facts, err := s.factsOf(ctx, turn, call)
	if err != nil {
		return discoveryclearance.Answer{}, err
	}
	var answer discoveryclearance.Answer
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var judgeErr error
		answer, judgeErr = judgeDiscoveryCallTx(ctx, tx, turn, item, facts, call)
		return judgeErr
	})
	return answer, err
}

func judgeDiscoveryCallTx(
	ctx context.Context, tx pgx.Tx, turn discoveryTurn, item discoveryItem, facts discoveryclearance.Facts,
	call storage.DiscoveryClearanceCall,
) (discoveryclearance.Answer, error) {
	key := discoveryclearance.CallKey(call.CallID, call.ToolkitName, call.CallName, call.ArgumentDigest)
	if err := readDiscoveryAnswers(ctx, tx, turn, item, call.ToolName, &facts); err != nil {
		return discoveryclearance.Answer{}, err
	}
	if call.Phase == storage.DiscoveryPhaseDispatch {
		if refusal, refused := facts.Refused(); refused {
			return discoveryclearance.Answer{Verdict: discoveryclearance.Refuse, Refusal: refusal}, nil
		}
		return discoveryclearance.Answer{Verdict: discoveryclearance.Run}, nil
	}
	err := tx.QueryRow(ctx, fmt.Sprintf(`
SELECT decided_at IS NOT NULL FROM %s.conversation_discovery_asks
WHERE response_message_id = $1::uuid AND call_key = $2 FOR UPDATE`, turn.schema), turn.response, key).Scan(&facts.Answered)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return discoveryclearance.Answer{}, fmt.Errorf("read the question of a found tool: %w", err)
	}
	answer := discoveryclearance.Judge(facts)
	switch {
	case answer.Verdict == discoveryclearance.Ask:
		// A turn that no person started has nobody whose answer could be kept.
		if !turn.person.Valid() {
			return answer, nil
		}
		return answer, writeDiscoveryAsk(ctx, tx, turn, item, call, key, answer)
	case facts.Answered:
		return answer, nil
	}
	// The call needs no question any more, for example because the person allowed
	// the tool with the card of another call.
	if _, err := tx.Exec(ctx, fmt.Sprintf(`
DELETE FROM %s.conversation_discovery_asks
WHERE response_message_id = $1::uuid AND call_key = $2 AND decided_at IS NULL`, turn.schema), turn.response, key); err != nil {
		return discoveryclearance.Answer{}, fmt.Errorf("close the question of a found tool: %w", err)
	}
	if answer.Cleared {
		return answer, recordClearedCall(ctx, tx, turn, item, call, key)
	}
	return answer, nil
}

// readDiscoveryAnswers fills in what this person answered in this conversation.
// An allow and a consent are valid for the state they were given for. A no stays
// a no when the item changes: the person can take it back in the list.
func readDiscoveryAnswers(
	ctx context.Context, tx pgx.Tx, turn discoveryTurn, item discoveryItem, tool string, facts *discoveryclearance.Facts,
) error {
	if !item.resolved() || !turn.person.Valid() {
		return nil
	}
	err := tx.QueryRow(ctx, fmt.Sprintf(`
SELECT COALESCE(bool_or(decision IN ('allow_tool', 'allow_agent') AND fingerprint = $7), false),
       COALESCE(bool_or(decision = 'consent' AND fingerprint = $8), false),
       COALESCE(bool_or(decision = 'deny'), false)
FROM %s.conversation_discovery_clearances
WHERE conversation_id = $1 AND person_id = $2
  AND ((kind = 'toolkit' AND toolkit_id = $3 AND (tool_name = '' OR (tool_name = $4 AND $5 = 'toolkit')))
    OR (kind = 'agent' AND $5 = 'agent' AND version_id = $6))`, turn.schema),
		turn.conversation, turn.person, item.toolkitID, tool, string(item.kind), nullableVersion(item.versionID),
		item.fingerprint, item.toolkitFingerprint).Scan(&facts.Allowed, &facts.Consented, &facts.Denied)
	if err != nil {
		return fmt.Errorf("read the answers of a person in a chat: %w", err)
	}
	return nil
}

func nullableVersion(id objectids.ApplicationVersionID) *objectids.ApplicationVersionID {
	if !id.Valid() {
		return nil
	}
	return &id
}

func nullableToolkit(id objectids.ToolkitID) *objectids.ToolkitID {
	if !id.Valid() {
		return nil
	}
	return &id
}

// writeDiscoveryAsk records the question of a call. The same call asked again
// updates its open question. A call with the same key that is about another
// toolkit or another version cannot be told apart on the card, so nothing can be
// allowed with it.
func writeDiscoveryAsk(
	ctx context.Context, tx pgx.Tx, turn discoveryTurn, item discoveryItem, call storage.DiscoveryClearanceCall,
	key string, answer discoveryclearance.Answer,
) error {
	signIn := ""
	if answer.NeedsConsent {
		signIn = boundedText(item.signIn, 512)
	}
	_, err := tx.Exec(ctx, fmt.Sprintf(`
INSERT INTO %s.conversation_discovery_asks AS ask (
    conversation_id, person_id, response_message_id, execution_id, call_key, call_id, kind, toolkit_id, version_id,
    toolkit_name, tool_name, fingerprint, toolkit_fingerprint, sign_in_name, may_allow, needs_consent)
VALUES ($1, $2, $3::uuid, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16)
ON CONFLICT (response_message_id, call_key) DO UPDATE
SET fingerprint = EXCLUDED.fingerprint, toolkit_fingerprint = EXCLUDED.toolkit_fingerprint,
    sign_in_name = EXCLUDED.sign_in_name, execution_id = EXCLUDED.execution_id,
    may_allow = EXCLUDED.may_allow AND ask.toolkit_id IS NOT DISTINCT FROM EXCLUDED.toolkit_id
        AND ask.version_id IS NOT DISTINCT FROM EXCLUDED.version_id,
    needs_consent = EXCLUDED.needs_consent AND ask.toolkit_id IS NOT DISTINCT FROM EXCLUDED.toolkit_id
WHERE ask.decided_at IS NULL`, turn.schema),
		turn.conversation, turn.person, turn.response, call.ExecutionID, key, call.CallID, string(item.kind),
		nullableToolkit(item.toolkitID), nullableVersion(item.versionID), call.ToolkitName, call.ToolName,
		item.fingerprint, item.toolkitFingerprint, signIn, answer.MayAllow, answer.NeedsConsent)
	if err != nil {
		return fmt.Errorf("write the question of a found tool: %w", err)
	}
	return nil
}

// recordClearedCall writes the ledger row of a call that runs on an answer that
// the person gave before. A check that is repeated names the same row.
func recordClearedCall(
	ctx context.Context, tx pgx.Tx, turn discoveryTurn, item discoveryItem, call storage.DiscoveryClearanceCall, key string,
) error {
	_, err := recordApproval(ctx, pgxExecutor{queryer: tx}, approvalEntry{
		ProjectID: turn.project, ExecutionID: call.ExecutionID, ResponseMessageID: turn.response,
		ConversationUUID: turn.conversation.String(), InterruptID: discoveryInterruptID(key), Path: approvalPathRoot,
		Phase: approvalPhaseDecision, Outcome: ApprovalOutcomeApproved, Action: "approve", ActorUserID: turn.person,
		TriggerOrigin: turn.origin, Reason: discoveryclearance.LedgerReason,
		Call: approvalCall{
			GuardrailType: "sensitive_tool", ToolName: call.ToolName, ToolkitName: call.ToolkitName,
			ToolkitType: item.toolkitType, ArgumentDigest: call.ArgumentDigest,
		},
	})
	if err != nil {
		return fmt.Errorf("record a call on an answer for the chat: %w", err)
	}
	return nil
}

func discoveryInterruptID(key string) string {
	return discoveryInterruptPrefix + key[len("sha256:"):]
}

// discoveryDecision is a person's decision on one card.
type discoveryDecision struct {
	projectID objectids.ProjectID
	response  string
	actor     objectids.UserID
	action    string
	inChat    bool
	// callID and call are of the pause that Main stored.
	callID string
	call   approvalCall
	// executionID and interruptID name the ledger row of the decision.
	executionID, interruptID string
}

// pauseCallID is the id that the model gave the call of a pause.
func pauseCallID(pause map[string]any) string {
	if display, ok := pause["display"].(map[string]any); ok {
		if id, _ := display["tool_call_id"].(string); id != "" {
			return id
		}
	}
	id, _ := pause["tool_call_id"].(string)
	return id
}

// recordDiscoveryDecision keeps what a decision means for the chat, in the
// transaction that records the decision. A decision on a call without a question
// of a found tool changes nothing, and it cannot carry an answer for the chat.
//
// Only the person who started the turn decides on such a call: an answer, and a
// consent for a personal sign-in, belong to that person.
func recordDiscoveryDecision(ctx context.Context, tx sqlExecutor, decision discoveryDecision) error {
	schema, err := currentProjectSchema(decision.projectID)
	if err != nil {
		return err
	}
	key := discoveryclearance.CallKey(decision.callID, decision.call.ToolkitName, decision.call.ToolName, decision.call.ArgumentDigest)
	var (
		ask                     uuid.UUID
		person                  objectids.UserID
		mayAllow, needsConsent  bool
		approved                = decision.action == "approve"
		rejected                = decision.action == "reject" || decision.action == "block_with_comment"
		fingerprint, consentFor string
		kind                    discoveryclearance.Kind
	)
	err = tx.QueryRow(ctx, fmt.Sprintf(`
UPDATE %s.conversation_discovery_asks SET decided_at = COALESCE(decided_at, now())
WHERE response_message_id = $1::uuid AND call_key = $2
RETURNING id, person_id, may_allow, needs_consent, kind, fingerprint, toolkit_fingerprint`, schema), decision.response, key).
		Scan(&ask, &person, &mayAllow, &needsConsent, &kind, &fingerprint, &consentFor)
	if errors.Is(err, pgx.ErrNoRows) {
		if decision.inChat {
			return agentexecutionapp.ErrDiscoveryAnswerNotOffered
		}
		return nil
	}
	if err != nil {
		return fmt.Errorf("read the question that a person answered: %w", err)
	}
	if person != decision.actor {
		return agentexecutionapp.ErrDiscoveryAnswerOfAnotherPerson
	}
	if approved && needsConsent {
		if err := keepDiscoveryAnswer(ctx, tx, schema, ask, discoveryclearance.Consent, decision); err != nil {
			return err
		}
	}
	switch {
	case !decision.inChat:
		return nil
	case approved && mayAllow && kind == discoveryclearance.KindToolkit:
		return keepDiscoveryAnswer(ctx, tx, schema, ask, discoveryclearance.AllowTool, decision)
	case approved && mayAllow && kind == discoveryclearance.KindAgent:
		return keepDiscoveryAnswer(ctx, tx, schema, ask, discoveryclearance.AllowAgent, decision)
	case rejected && kind != discoveryclearance.KindPlatform:
		return keepDiscoveryAnswer(ctx, tx, schema, ask, discoveryclearance.Deny, decision)
	}
	return agentexecutionapp.ErrDiscoveryAnswerNotOffered
}

// keepDiscoveryAnswer writes one answer from the question's own row. An answer
// for the same item replaces the one before.
func keepDiscoveryAnswer(
	ctx context.Context, tx sqlExecutor, schema string, ask uuid.UUID, answer discoveryclearance.Decision, decision discoveryDecision,
) error {
	// A consent is always about the toolkit, also when an agent makes the call.
	conflict := `(conversation_id, person_id, toolkit_id, tool_name) WHERE kind = 'toolkit'`
	values := `'toolkit', ask.toolkit_id, NULL, ask.tool_name, ask.fingerprint`
	if answer == discoveryclearance.Consent {
		values = `'toolkit', ask.toolkit_id, NULL, '', ask.toolkit_fingerprint`
	}
	insert := func(values, conflict, where string) (int64, error) {
		tag, err := tx.Exec(ctx, fmt.Sprintf(`
INSERT INTO %[1]s.conversation_discovery_clearances AS kept (
    conversation_id, person_id, kind, toolkit_id, version_id, tool_name, fingerprint, decision, ledger_row_id)
SELECT ask.conversation_id, ask.person_id, %[2]s, $2::text,
       (SELECT ledger.id FROM elitea_runtime.approval_ledger AS ledger
        WHERE ledger.execution_id = $3 AND ledger.interrupt_id = $4 AND ledger.phase = 'decision')
FROM %[1]s.conversation_discovery_asks AS ask
WHERE ask.id = $1 AND ask.fingerprint <> '' %[4]s
ON CONFLICT %[3]s DO UPDATE
SET fingerprint = EXCLUDED.fingerprint, decision = EXCLUDED.decision, ledger_row_id = EXCLUDED.ledger_row_id, decided_at = now()`,
			schema, values, conflict, where), ask, string(answer), decision.executionID, decision.interruptID)
		return tag.RowsAffected(), err
	}
	var written int64
	var err error
	if answer != discoveryclearance.Consent {
		written, err = insert(`'agent', NULL, ask.version_id, '', ask.fingerprint`,
			`(conversation_id, person_id, version_id) WHERE kind = 'agent'`, `AND ask.kind = 'agent'`)
	}
	if err == nil && written == 0 {
		written, err = insert(values, conflict, `AND ask.toolkit_id IS NOT NULL`)
	}
	if err != nil {
		return fmt.Errorf("keep an answer for a chat: %w", err)
	}
	if written == 0 {
		// The toolkit of this question is not known to Main.
		return agentexecutionapp.ErrDiscoveryAnswerNotOffered
	}
	return nil
}

// MarkAttachedByDiscovery records that Auto-discovery attached a toolkit to a
// conversation, so that its calls keep the questions of a found toolkit there. It
// reports whether the toolkit is attached.
func MarkAttachedByDiscovery(
	ctx context.Context, tx pgx.Tx, projectID objectids.ProjectID, conversation objectids.ConversationID, toolkit objectids.ToolkitID,
) (bool, error) {
	schema, err := currentProjectSchema(projectID)
	if err != nil {
		return false, err
	}
	tag, err := tx.Exec(ctx, fmt.Sprintf(`
UPDATE %[1]s.chat_participant_mapping AS mapping SET attached_by_discovery = true
FROM %[1]s.chat_participants AS participant
WHERE mapping.conversation_id = $1 AND participant.id = mapping.participant_id AND participant.entity_name = 'toolkit'
  AND participant.entity_meta ->> 'id' = $2 AND participant.entity_meta ->> 'project_id' = $3`, schema),
		conversation, toolkit.String(), projectID.String())
	if err != nil {
		return false, fmt.Errorf("mark a toolkit that Auto-discovery attached: %w", err)
	}
	return tag.RowsAffected() > 0, nil
}

// ToolkitsAttachedByDiscovery lists the marked toolkits of a conversation.
func (s *DiscoveryClearanceStore) ToolkitsAttachedByDiscovery(
	ctx context.Context, projectID objectids.ProjectID, conversation objectids.ConversationID,
) ([]objectids.ToolkitID, error) {
	return toolkitsAttachedByDiscovery(ctx, s.pool, projectID, conversation)
}

func toolkitsAttachedByDiscovery(
	ctx context.Context, pool *pgxpool.Pool, projectID objectids.ProjectID, conversation objectids.ConversationID,
) ([]objectids.ToolkitID, error) {
	schema, err := currentProjectSchema(projectID)
	if err != nil {
		return nil, err
	}
	rows, err := pool.Query(ctx, fmt.Sprintf(`
SELECT (participant.entity_meta ->> 'id')::uuid
FROM %[1]s.chat_participant_mapping AS mapping
JOIN %[1]s.chat_participants AS participant ON participant.id = mapping.participant_id
WHERE mapping.conversation_id = $1 AND mapping.attached_by_discovery AND participant.entity_name = 'toolkit'
ORDER BY 1`, schema), conversation)
	if err != nil {
		return nil, fmt.Errorf("list the toolkits that Auto-discovery attached: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[objectids.ToolkitID])
	if err != nil {
		return nil, fmt.Errorf("list the toolkits that Auto-discovery attached: %w", err)
	}
	return ids, nil
}

// DiscoveryClearanceList serves the list of a chat to the person it belongs to.
type DiscoveryClearanceList struct{ pool *pgxpool.Pool }

// NewDiscoveryClearanceList builds the list.
func NewDiscoveryClearanceList(pool *pgxpool.Pool) *DiscoveryClearanceList {
	return &DiscoveryClearanceList{pool: pool}
}

var _ discoveryclearancesapi.Repository = (*DiscoveryClearanceList)(nil)

func (r *DiscoveryClearanceList) scope(
	ctx context.Context, projectID, conversationID string,
) (string, objectids.ConversationID, objectids.UserID, error) {
	person, ok := actorOf(ctx)
	if !ok {
		return "", objectids.ConversationID{}, objectids.UserID{}, apierr.Forbidden("the answers of a chat belong to a person")
	}
	conversation, ok := objectids.Param[objectids.ConversationID](conversationID)
	if !ok {
		return "", objectids.ConversationID{}, objectids.UserID{}, apierr.NotFound("conversation not found")
	}
	schema, err := tenantschema.Quote(projectID)
	if err != nil {
		return "", objectids.ConversationID{}, objectids.UserID{}, apierr.NotFound("project not found")
	}
	return schema, conversation, person, nil
}

// maxOpenDiscoveryQuestions bounds the open questions of a list, newest first.
const maxOpenDiscoveryQuestions = 50

// List answers the caller's own answers and open questions in one conversation.
func (r *DiscoveryClearanceList) List(
	ctx context.Context, projectID, conversationID string,
) (discoveryclearancesapi.List, error) {
	schema, conversation, person, err := r.scope(ctx, projectID, conversationID)
	if err != nil {
		return discoveryclearancesapi.List{}, err
	}
	rows, err := r.pool.Query(ctx, fmt.Sprintf(`
SELECT kept.id, kept.decision, kept.kind, kept.toolkit_id, kept.version_id, kept.tool_name, kept.decided_at,
       COALESCE(tool.name, application.name, '')
FROM %[1]s.conversation_discovery_clearances AS kept
LEFT JOIN %[1]s.elitea_tools AS tool ON tool.id = kept.toolkit_id
LEFT JOIN %[1]s.application_versions AS version ON version.id = kept.version_id
LEFT JOIN %[1]s.applications AS application ON application.id = version.application_id
WHERE kept.conversation_id = $1 AND kept.person_id = $2
ORDER BY kept.decided_at, kept.id`, schema), conversation, person)
	if err != nil {
		return discoveryclearancesapi.List{}, fmt.Errorf("list the answers of a chat: %w", err)
	}
	answers, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (discoveryclearancesapi.Answer, error) {
		var answer discoveryclearancesapi.Answer
		var decidedAt time.Time
		err := row.Scan(&answer.ID, &answer.Decision, &answer.Kind, &answer.ToolkitID, &answer.VersionID,
			&answer.ToolName, &decidedAt, &answer.Name)
		answer.DecidedAt = decidedAt.UTC()
		return answer, err
	})
	if err != nil {
		return discoveryclearancesapi.List{}, fmt.Errorf("list the answers of a chat: %w", err)
	}
	rows, err = r.pool.Query(ctx, fmt.Sprintf(`
SELECT ask.response_message_id, ask.call_id, ask.toolkit_name, ask.tool_name, ask.may_allow, ask.sign_in_name, ask.place
FROM (SELECT asked.*, row_number() OVER (PARTITION BY asked.response_message_id ORDER BY asked.asked_at, asked.id) AS place
      FROM %s.conversation_discovery_asks AS asked WHERE asked.conversation_id = $1 AND asked.person_id = $2) AS ask
WHERE ask.decided_at IS NULL
ORDER BY ask.asked_at DESC, ask.id
LIMIT $3`, schema), conversation, person, maxOpenDiscoveryQuestions)
	if err != nil {
		return discoveryclearancesapi.List{}, fmt.Errorf("list the questions of a chat: %w", err)
	}
	questions, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (discoveryclearancesapi.Question, error) {
		var question discoveryclearancesapi.Question
		var place int64
		err := row.Scan(&question.ResponseMessageID, &question.ToolCallID, &question.ToolkitName, &question.ToolName,
			&question.AllowInChat, &question.SignIn, &place)
		question.OfferStop = place >= discoveryclearance.StopOfferedFrom
		return question, err
	})
	if err != nil {
		return discoveryclearancesapi.List{}, fmt.Errorf("list the questions of a chat: %w", err)
	}
	return discoveryclearancesapi.List{Answers: answers, Questions: questions}, nil
}

// Delete takes one of the caller's own answers back.
func (r *DiscoveryClearanceList) Delete(ctx context.Context, projectID, conversationID string, id objectids.ObjectID) error {
	schema, conversation, person, err := r.scope(ctx, projectID, conversationID)
	if err != nil {
		return err
	}
	tag, err := r.pool.Exec(ctx, fmt.Sprintf(`
DELETE FROM %s.conversation_discovery_clearances WHERE id = $1 AND conversation_id = $2 AND person_id = $3`, schema),
		id, conversation, person)
	if err != nil {
		return fmt.Errorf("delete an answer of a chat: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return apierr.NotFound("answer not found")
	}
	return nil
}
