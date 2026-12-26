package repos

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agentmonitoring"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth/userref"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/tenantschema"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
)

// Audit actions of monitoring reads (ADR-0040 A1.7). The events carry ids and
// reason codes, never content.
const (
	ActionHistoryRead = "monitoring.history.read"
	ActionTurnViewed  = "monitoring.turn.viewed"
	// ActionAnalysisRead is an Analyze with AI that read the stored readings of
	// a run (A1.10).
	ActionAnalysisRead = "monitoring.analysis.read"
)

// eraseMonitoringText erases the chat-derived text of monitoring results whose
// source is being deleted, inside the deleting transaction (ADR-0040 A1.7, row
// first). groupColumn is "conversation_id" (ids are conversations) or "id"
// (ids are message groups, a question and the response that answers it). The
// score and the references stay. A project without the monitoring tables has
// nothing to erase. ids is the bind value of ANY($1): a []objectids.ConversationID
// for "conversation_id", a []objectids.MessageID for "id".
func eraseMonitoringText(ctx context.Context, tx pgx.Tx, projectID, groupColumn string, ids any) error {
	s := schema(projectID)
	var present bool
	if err := tx.QueryRow(ctx, fmt.Sprintf(`SELECT to_regclass('%s.monitoring_turn_results') IS NOT NULL`, s)).Scan(&present); err != nil {
		return fmt.Errorf("monitoring evidence: table lookup: %w", err)
	}
	if !present {
		return nil
	}
	var where string
	switch groupColumn {
	case "conversation_id":
		where = `conversation_id = ANY($1)`
	case "id":
		where = `(question_group_uuid = ANY($1) OR response_group_uuid = ANY($1))`
	default:
		return fmt.Errorf("monitoring evidence: %q is not a source column", groupColumn)
	}
	if _, err := tx.Exec(ctx, fmt.Sprintf(`UPDATE %s.monitoring_turn_results
SET rationale = NULL, rationale_erased_at = now()
WHERE rationale IS NOT NULL AND %s`, s, where), ids); err != nil {
		return fmt.Errorf("monitoring evidence: erase the text of the deleted source: %w", err)
	}
	return nil
}

// eraseMonitoringTextOfAnswer erases the text kept from one answer that a
// regenerate replaces, by the answer's message group uuid. The score stays.
func eraseMonitoringTextOfAnswer(ctx context.Context, tx pgx.Tx, projectID objectids.ProjectID, responseUUID string) error {
	s := schema(projectID.String())
	var present bool
	if err := tx.QueryRow(ctx, fmt.Sprintf(`SELECT to_regclass('%s.monitoring_turn_results') IS NOT NULL`, s)).Scan(&present); err != nil {
		return fmt.Errorf("monitoring evidence: table lookup: %w", err)
	}
	if !present {
		return nil
	}
	if _, err := tx.Exec(ctx, fmt.Sprintf(`UPDATE %s.monitoring_turn_results
SET rationale = NULL, rationale_erased_at = now()
WHERE rationale IS NOT NULL AND response_group_uuid = $1::uuid`, s), responseUUID); err != nil {
		return fmt.Errorf("monitoring evidence: erase the text of the replaced answer: %w", err)
	}
	return nil
}

// MonitoringEvidence is the store of the evidence sweeper and the audit of
// monitoring reads.
type MonitoringEvidence struct {
	pool  *pgxpool.Pool
	audit *securityaudit.PostgresAppender
}

// NewMonitoringEvidence returns the store.
func NewMonitoringEvidence(pool *pgxpool.Pool) (*MonitoringEvidence, error) {
	if pool == nil {
		return nil, errors.New("monitoring evidence: a pool is required")
	}
	audit, err := securityaudit.NewPostgresAppender("elitea-main")
	if err != nil {
		return nil, fmt.Errorf("monitoring evidence: the audit appender: %w", err)
	}
	return &MonitoringEvidence{pool: pool, audit: audit}, nil
}

var (
	_ agentmonitoring.EvidenceStore   = (*MonitoringEvidence)(nil)
	_ agentmonitoring.Auditor         = (*MonitoringEvidence)(nil)
	_ agentmonitoring.AnalysisAuditor = (*MonitoringEvidence)(nil)
)

// Projects lists the projects whose tenant schema holds the monitoring result
// table, in id order.
func (m *MonitoringEvidence) Projects(ctx context.Context) ([]objectids.ProjectID, error) {
	rows, err := m.pool.Query(ctx, `
SELECT `+tenantschema.SQLProjectID("namespace.nspname")+`
FROM pg_class AS relation
JOIN pg_namespace AS namespace ON namespace.oid = relation.relnamespace
WHERE relation.relname = 'monitoring_turn_results' AND relation.relkind = 'r'
  AND `+tenantschema.SQLIsSchema("namespace.nspname")+`
ORDER BY 1`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []objectids.ProjectID
	for rows.Next() {
		var id objectids.ProjectID
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// heldClause is true for a result row whose conversation an active legal hold
// covers. A deployment without the hold table has none; a conversation that no
// longer exists is held by nothing.
func (m *MonitoringEvidence) heldClause(ctx context.Context, s string) (string, error) {
	present, err := legalHoldsPresent(ctx, m.pool)
	if err != nil {
		return "", err
	}
	if !present {
		return "$1::bigint < 0", nil
	}
	return fmt.Sprintf(`COALESCE((SELECT `+conversationHeldSQL+` FROM %[1]s.chat_conversations c WHERE c.id = r.conversation_id), false)`, s), nil
}

// EraseText erases the rationale of every result of the project that no legal
// hold covers (the consent was withdrawn or the platform switch went off),
// except the results of runs made under the consent keepConsentID. It returns
// the number of rows erased. Held rows are erased by a later pass, once the
// hold is released.
func (m *MonitoringEvidence) EraseText(ctx context.Context, projectID objectids.ProjectID, keepConsentID objectids.ObjectID) (int, error) {
	s, err := tenantschema.Quote(projectID.String())
	if err != nil {
		return 0, err
	}
	held, err := m.heldClause(ctx, s)
	if err != nil {
		return 0, err
	}
	tag, err := m.pool.Exec(ctx, fmt.Sprintf(`UPDATE %[1]s.monitoring_turn_results AS r
SET rationale = NULL, rationale_erased_at = now()
WHERE r.rationale IS NOT NULL AND NOT (%[2]s)
  AND NOT EXISTS (SELECT 1 FROM %[1]s.monitoring_runs AS run WHERE run.id = r.run_id AND run.consent_id = $2)`, s, held), projectID, keepConsentID)
	if err != nil {
		return 0, err
	}
	return int(tag.RowsAffected()), nil
}

// DeleteOlderThan deletes the result rows created before the cutoff that no
// legal hold covers. The aggregate figures stay with the run.
func (m *MonitoringEvidence) DeleteOlderThan(ctx context.Context, projectID objectids.ProjectID, cutoff time.Time) (int, error) {
	s, err := tenantschema.Quote(projectID.String())
	if err != nil {
		return 0, err
	}
	held, err := m.heldClause(ctx, s)
	if err != nil {
		return 0, err
	}
	tag, err := m.pool.Exec(ctx, fmt.Sprintf(`DELETE FROM %[1]s.monitoring_turn_results AS r
WHERE r.created_at < $2 AND NOT (%[2]s)`, s, held), projectID, cutoff)
	if err != nil {
		return 0, err
	}
	return int(tag.RowsAffected()), nil
}

// RunRead writes the one evidence-read event of a monitoring run: the run id as
// resource, the project, the actor, and the mode and the consent as reasons.
func (m *MonitoringEvidence) RunRead(ctx context.Context, e agentmonitoring.RunReadEvent) error {
	return m.append(ctx, securityaudit.SecurityEvent{
		Type: securityaudit.TypeEvidenceRead, Action: ActionHistoryRead, Effect: securityaudit.EffectAllow,
		Reasons:      []string{"mode:" + e.Mode, "consent:" + e.ConsentID.String()},
		PrincipalRef: userref.Ref(e.Actor),
		ResourceType: "monitoring_run",
		ResourceID:   "monitoring_run:" + e.RunID.String(),
	}.InProject(uuid.UUID(e.ProjectID)))
}

// TurnViewed writes the event of a person opening a cited turn: the viewer as
// actor, the conversation and the run as references.
func (m *MonitoringEvidence) TurnViewed(ctx context.Context, e agentmonitoring.TurnViewEvent) error {
	return m.append(ctx, securityaudit.SecurityEvent{
		Type: securityaudit.TypeEvidenceRead, Action: ActionTurnViewed, Effect: securityaudit.EffectAllow,
		Reasons:      []string{"run:" + e.RunID.String(), "conversation:" + e.ConversationUUID},
		PrincipalRef: userref.Ref(e.Viewer),
		ResourceType: "monitoring_turn",
		ResourceID:   "monitoring_run:" + e.RunID.String(),
	}.InProject(uuid.UUID(e.ProjectID)))
}

// AnalysisRead writes the event of an analysis that read the stored readings of
// a run: the person who asked, the run and the consent, never a word of text.
func (m *MonitoringEvidence) AnalysisRead(ctx context.Context, e agentmonitoring.AnalysisReadEvent) error {
	return m.append(ctx, securityaudit.SecurityEvent{
		Type: securityaudit.TypeEvidenceRead, Action: ActionAnalysisRead, Effect: securityaudit.EffectAllow,
		Reasons:      []string{"consent:" + e.ConsentID.String(), fmt.Sprintf("turns:%d", e.Turns)},
		PrincipalRef: userref.Ref(e.Actor),
		ResourceType: "monitoring_run",
		ResourceID:   "monitoring_run:" + e.RunID.String(),
	}.InProject(uuid.UUID(e.ProjectID)))
}

func (m *MonitoringEvidence) append(ctx context.Context, event securityaudit.SecurityEvent) error {
	tx, err := m.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := m.audit.AppendRecord(ctx, tx, event); err != nil {
		return fmt.Errorf("monitoring evidence: append the audit event: %w", err)
	}
	return tx.Commit(ctx)
}
