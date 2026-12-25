package repos

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agentmonitoring"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/foldervisibility"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/tenantschema"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
)

// MonitoringWatch is the consent record and the watch list of project
// monitoring (shared/0410, ADR-0040 Amendment 1). It holds no chat content:
// the consent rows carry a state and an optional short note, the watch rows an
// agent id and a mode.
type MonitoringWatch struct {
	pool  *pgxpool.Pool
	audit consentAuditor
}

// consentAuditor appends one event to the security audit chain inside the
// caller's transaction (*securityaudit.PostgresAppender).
type consentAuditor interface {
	AppendRecord(ctx context.Context, tx pgx.Tx, e securityaudit.SecurityEvent) (securityaudit.Record, error)
}

// NewMonitoringWatch returns the store.
func NewMonitoringWatch(pool *pgxpool.Pool) (*MonitoringWatch, error) {
	if pool == nil {
		return nil, errors.New("monitoring watch: a pool is required")
	}
	audit, err := securityaudit.NewPostgresAppender("elitea-main")
	if err != nil {
		return nil, fmt.Errorf("monitoring watch: the audit appender: %w", err)
	}
	return &MonitoringWatch{pool: pool, audit: audit}, nil
}

var _ agentmonitoring.ConsentSource = (*MonitoringWatch)(nil)

func projectLock(ctx context.Context, tx pgx.Tx, table string, projectID objectids.ProjectID) error {
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`,
		"elitea_lifecycle."+table+":"+projectID.String())
	return err
}

// LatestConsent returns the newest consent row of the project. A project with no
// row, or a database without the table, has no consent: found is false and the
// answer is "not granted", never an error that a caller could read as open.
func (m *MonitoringWatch) LatestConsent(ctx context.Context, tenantProjectID objectids.ProjectID) (agentmonitoring.ConsentRecord, bool, error) {
	record, found, err := latestConsent(ctx, m.pool, tenantProjectID)
	if undefinedTable(err) {
		return agentmonitoring.ConsentRecord{}, false, nil
	}
	return record, found, err
}

type consentQuerier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

func latestConsent(ctx context.Context, q consentQuerier, projectID objectids.ProjectID) (agentmonitoring.ConsentRecord, bool, error) {
	var record agentmonitoring.ConsentRecord
	var note *string
	err := q.QueryRow(ctx, `
SELECT id, state, decided_by, decided_at, note
FROM elitea_lifecycle.monitoring_consents
WHERE tenant_project_id = $1
ORDER BY seq DESC
LIMIT 1`, projectID).Scan(&record.ID, &record.State, &record.DecidedBy, &record.DecidedAt, &note)
	if errors.Is(err, pgx.ErrNoRows) {
		return agentmonitoring.ConsentRecord{}, false, nil
	}
	if err != nil {
		return agentmonitoring.ConsentRecord{}, false, err
	}
	if note != nil {
		record.Note = *note
	}
	return record, true, nil
}

// Consent actions of the security audit chain (ADR-0040 A1.2). The reasons are
// codes; the note is never put in the event.
const (
	ActionConsentGranted = "config.agent_monitoring.consent_granted"
	ActionConsentRevoked = "config.agent_monitoring.consent_revoked"
)

// AppendConsent writes one consent row and its security audit event in one
// transaction. A request for the state the project is already in changes
// nothing and returns the newest row with changed false. The rows of a project
// are written one at a time under a lock.
//
// since is when the platform switch was last turned on. A grant that is the
// newest row but was written at or before since no longer counts (A1.2: turning
// the switch off and on again revives nothing), so it is NOT "the state the
// project is already in": asking to grant again writes a new row, the one that
// counts. Without that the project administrator would be shown a granted
// consent that reads nothing and could not renew it.
func (m *MonitoringWatch) AppendConsent(ctx context.Context, tenantProjectID objectids.ProjectID, state string, decidedBy objectids.UserID, note string, since time.Time) (agentmonitoring.ConsentRecord, bool, error) {
	if !tenantProjectID.Valid() || !decidedBy.Valid() || (state != "granted" && state != "revoked") {
		return agentmonitoring.ConsentRecord{}, false, errors.New("monitoring watch: the consent names no project, user or state")
	}
	tx, err := m.pool.Begin(ctx)
	if err != nil {
		return agentmonitoring.ConsentRecord{}, false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := projectLock(ctx, tx, "monitoring_consents", tenantProjectID); err != nil {
		return agentmonitoring.ConsentRecord{}, false, err
	}
	current, found, err := latestConsent(ctx, tx, tenantProjectID)
	if err != nil {
		return agentmonitoring.ConsentRecord{}, false, err
	}
	if found && current.State == state && (state != "granted" || current.DecidedAt.After(since)) {
		return current, false, nil
	}
	if !found && state == "revoked" {
		return agentmonitoring.ConsentRecord{}, false, nil
	}
	var noteArg *string
	if trimmed := strings.TrimSpace(note); trimmed != "" {
		noteArg = &trimmed
	}
	var record agentmonitoring.ConsentRecord
	if err := tx.QueryRow(ctx, `
INSERT INTO elitea_lifecycle.monitoring_consents (tenant_project_id, state, decided_by, note)
VALUES ($1, $2, $3, $4)
RETURNING id, state, decided_by, decided_at`, tenantProjectID, state, decidedBy, noteArg).
		Scan(&record.ID, &record.State, &record.DecidedBy, &record.DecidedAt); err != nil {
		return agentmonitoring.ConsentRecord{}, false, err
	}
	// A grant is fail closed: it is not made unless its event is written. A
	// withdrawal is the opposite: reading has to stop whatever happens to the
	// audit chain, so the row commits even when the event cannot be appended in
	// the same transaction. The event is then kept as a retry row (in the same
	// transaction) and written by the evidence sweeper's next passes.
	if state == "granted" {
		if _, err := m.audit.AppendRecord(ctx, tx, consentEvent(record.ID, state, tenantProjectID, decidedBy)); err != nil {
			return agentmonitoring.ConsentRecord{}, false, fmt.Errorf("monitoring watch: append the audit event: %w", err)
		}
	} else {
		attempt, err := tx.Begin(ctx)
		if err != nil {
			return agentmonitoring.ConsentRecord{}, false, err
		}
		if _, err := m.audit.AppendRecord(ctx, attempt, consentEvent(record.ID, state, tenantProjectID, decidedBy)); err != nil {
			if rollbackErr := attempt.Rollback(ctx); rollbackErr != nil {
				return agentmonitoring.ConsentRecord{}, false, rollbackErr
			}
			if _, err := tx.Exec(ctx, `INSERT INTO elitea_lifecycle.monitoring_audit_retries (consent_id, tenant_project_id, decided_by)
VALUES ($1, $2, $3)`, record.ID, tenantProjectID, decidedBy); err != nil {
				return agentmonitoring.ConsentRecord{}, false, err
			}
		} else if err := attempt.Commit(ctx); err != nil {
			return agentmonitoring.ConsentRecord{}, false, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return agentmonitoring.ConsentRecord{}, false, err
	}
	return record, true, nil
}

// consentEvent is the audit event of one consent row. It names ids and the
// state, never the note.
func consentEvent(consentID objectids.ObjectID, state string, tenantProjectID objectids.ProjectID, decidedBy objectids.UserID) securityaudit.SecurityEvent {
	action := ActionConsentGranted
	if state == "revoked" {
		action = ActionConsentRevoked
	}
	return securityaudit.SecurityEvent{
		Type:         securityaudit.TypeConfigChanged,
		Action:       action,
		Effect:       securityaudit.EffectAllow,
		Reasons:      []string{"state:" + state, "consent:" + consentID.String()},
		PrincipalRef: decidedBy.String(),
		ResourceType: "agent_monitoring_consent",
		ResourceID:   "agent_monitoring_consent:" + tenantProjectID.String(),
	}.InProject(uuid.UUID(tenantProjectID))
}

// DrainConsentAudit writes the events of withdrawals whose event could not be
// appended with the withdrawal, one transaction per event, and removes each
// retry row with it. A table that does not exist has nothing to drain.
func (m *MonitoringWatch) DrainConsentAudit(ctx context.Context) (int, error) {
	drained := 0
	for {
		done, err := m.drainOne(ctx)
		if err != nil {
			return drained, err
		}
		if !done {
			return drained, nil
		}
		drained++
	}
}

func (m *MonitoringWatch) drainOne(ctx context.Context) (bool, error) {
	tx, err := m.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var (
		consentID objectids.ObjectID
		by        objectids.UserID
		project   objectids.ProjectID
	)
	err = tx.QueryRow(ctx, `SELECT consent_id, tenant_project_id, decided_by FROM elitea_lifecycle.monitoring_audit_retries
ORDER BY consent_id LIMIT 1 FOR UPDATE SKIP LOCKED`).Scan(&consentID, &project, &by)
	if errors.Is(err, pgx.ErrNoRows) || undefinedTable(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if _, err := m.audit.AppendRecord(ctx, tx, consentEvent(consentID, "revoked", project, by)); err != nil {
		return false, fmt.Errorf("monitoring watch: append the retried audit event: %w", err)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM elitea_lifecycle.monitoring_audit_retries WHERE consent_id = $1`, consentID); err != nil {
		return false, err
	}
	return true, tx.Commit(ctx)
}

// SaveAgent adds an agent to the watch list or changes its mode. The cap is
// counted in the same transaction that adds the row, under a project lock, so
// two adds at the same time cannot both take the last place. limit is the
// effective cap (the platform value, at most 25). It answers ErrAgentNotFound
// for an application that is not an application of this project's schema, and
// for one the person saving may not see (a folder that denies them access): the
// answer does not tell the two apart, and the name is never returned.
func (m *MonitoringWatch) SaveAgent(ctx context.Context, tenantProjectID objectids.ProjectID, applicationID objectids.ApplicationID, mode string, by objectids.UserID, limit int) (agentmonitoring.Watched, bool, error) {
	if !agentmonitoring.ValidMode(mode) || !applicationID.Valid() || !by.Valid() || limit < 1 {
		return agentmonitoring.Watched{}, false, errors.New("monitoring watch: the request names no agent, mode, user or limit")
	}
	schema, err := tenantschema.Quote(tenantProjectID.String())
	if err != nil {
		return agentmonitoring.Watched{}, false, err
	}
	// Read on the pool BEFORE the transaction takes its connection: inside it,
	// every concurrent add would hold one connection and wait for a second, and
	// the pool would starve.
	hidden, err := m.hiddenFrom(ctx, schema, by, applicationID)
	if err != nil {
		return agentmonitoring.Watched{}, false, err
	}
	if hidden {
		return agentmonitoring.Watched{}, false, agentmonitoring.ErrAgentNotFound
	}
	tx, err := m.pool.Begin(ctx)
	if err != nil {
		return agentmonitoring.Watched{}, false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := projectLock(ctx, tx, "monitored_agents", tenantProjectID); err != nil {
		return agentmonitoring.Watched{}, false, err
	}
	var name string
	if err := tx.QueryRow(ctx, fmt.Sprintf(`SELECT a.name FROM %s.applications AS a WHERE a.id = $1 AND %s`,
		schema, NotSystemApplicationSQL("a")), applicationID).Scan(&name); err != nil {
		if errors.Is(err, pgx.ErrNoRows) || undefinedTable(err) {
			return agentmonitoring.Watched{}, false, agentmonitoring.ErrAgentNotFound
		}
		return agentmonitoring.Watched{}, false, err
	}

	// A pipeline is not an agent: it answers no chat turn the judge can score,
	// and the picker offers agents only. The server refuses it the same way it
	// refuses an id that is no agent of the project.
	var pipeline bool
	if err := tx.QueryRow(ctx, fmt.Sprintf(`SELECT %s FROM %s.applications AS a WHERE a.id = $1`,
		applicationIsPipelineSQL(schema, "a"), schema), applicationID).Scan(&pipeline); err != nil {
		return agentmonitoring.Watched{}, false, err
	}
	if pipeline {
		return agentmonitoring.Watched{}, false, agentmonitoring.ErrAgentNotFound
	}
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM elitea_lifecycle.monitored_agents
WHERE tenant_project_id = $1 AND application_id = $2)`, tenantProjectID, applicationID).Scan(&exists); err != nil {
		return agentmonitoring.Watched{}, false, err
	}
	if !exists {
		// An agent that no longer exists does not count against the cap.
		var count int
		if err := tx.QueryRow(ctx, fmt.Sprintf(`SELECT count(*) FROM elitea_lifecycle.monitored_agents AS w
JOIN %s.applications AS a ON a.id = w.application_id
WHERE w.tenant_project_id = $1`, schema), tenantProjectID).Scan(&count); err != nil {
			return agentmonitoring.Watched{}, false, err
		}
		if count >= limit {
			return agentmonitoring.Watched{}, false, agentmonitoring.ErrCapReached
		}
	}
	watched := agentmonitoring.Watched{ApplicationID: applicationID, Name: name}
	var reason *string
	if err := tx.QueryRow(ctx, `
INSERT INTO elitea_lifecycle.monitored_agents (tenant_project_id, application_id, mode, added_by, updated_by)
VALUES ($1, $2, $3, $4, $4)
ON CONFLICT (tenant_project_id, application_id) DO UPDATE
   SET mode = EXCLUDED.mode, updated_by = EXCLUDED.updated_by, updated_at = clock_timestamp(),
       not_evaluated_reason = CASE WHEN monitored_agents.mode = EXCLUDED.mode
                                   THEN monitored_agents.not_evaluated_reason ELSE NULL END
RETURNING mode, added_at, updated_at, not_evaluated_reason`,
		tenantProjectID, applicationID, mode, by).Scan(&watched.Mode, &watched.AddedAt, &watched.UpdatedAt, &reason); err != nil {
		return agentmonitoring.Watched{}, false, err
	}
	if reason != nil {
		watched.NotEvaluatedReason = *reason
	}
	if err := tx.Commit(ctx); err != nil {
		return agentmonitoring.Watched{}, false, err
	}
	return watched, !exists, nil
}

// RemoveAgent takes an agent off the watch list. It reports whether a row went.
// An agent the person may not see (a folder that denies them access) is not
// theirs to take off: the answer is the one for an agent that is not watched.
func (m *MonitoringWatch) RemoveAgent(ctx context.Context, tenantProjectID objectids.ProjectID, applicationID objectids.ApplicationID, by objectids.UserID) (bool, error) {
	schema, err := tenantschema.Quote(tenantProjectID.String())
	if err != nil {
		return false, err
	}
	hidden, err := m.hiddenFrom(ctx, schema, by, applicationID)
	if err != nil {
		return false, err
	}
	if hidden {
		return false, nil
	}
	tag, err := m.pool.Exec(ctx, `DELETE FROM elitea_lifecycle.monitored_agents
WHERE tenant_project_id = $1 AND application_id = $2`, tenantProjectID, applicationID)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

// SetNotEvaluatedReason records why the last attempt made no run and when, or clears it
// with "". The run starter calls it (story 3); the list reads it.
func (m *MonitoringWatch) SetNotEvaluatedReason(ctx context.Context, tenantProjectID objectids.ProjectID, applicationID objectids.ApplicationID, reason string) error {
	if reason != "" && !agentmonitoring.ValidReason(reason) {
		return fmt.Errorf("monitoring watch: %q is not a reason of the closed list", reason)
	}
	var arg *string
	if reason != "" {
		arg = &reason
	}
	_, err := m.pool.Exec(ctx, `UPDATE elitea_lifecycle.monitored_agents SET not_evaluated_reason = $3,
       not_evaluated_at = CASE WHEN $3::text IS NULL THEN NULL ELSE clock_timestamp() END
WHERE tenant_project_id = $1 AND application_id = $2`, tenantProjectID, applicationID, arg)
	return err
}

// ListWatched returns the watch list of a project, agents that still exist
// only, by name. Only this project's rows are read: the key carries the project
// and the names come from the project's own schema. It is the server's view,
// for the run starter: it shows every agent. A request lists with
// ListWatchedFor.
func (m *MonitoringWatch) ListWatched(ctx context.Context, tenantProjectID objectids.ProjectID) ([]agentmonitoring.Watched, error) {
	return m.listWatched(ctx, tenantProjectID, objectids.UserID{})
}

// ListWatchedFor is ListWatched for a person: an agent whose folder denies that
// person access is left out, with its name and score (ADR-0040 A1.10: the row
// shows an agent only to a person who may read it). viewer must be a user id.
func (m *MonitoringWatch) ListWatchedFor(ctx context.Context, tenantProjectID objectids.ProjectID, viewer objectids.UserID) ([]agentmonitoring.Watched, error) {
	if !viewer.Valid() {
		return nil, errors.New("monitoring watch: the list for a person names no person")
	}
	return m.listWatched(ctx, tenantProjectID, viewer)
}

// hiddenFrom reports whether the person may not see the application: a folder
// that holds it denies them access. False for an application that does not
// exist, and for a project with no folder access projection.
func (m *MonitoringWatch) hiddenFrom(ctx context.Context, schema string, viewer objectids.UserID, applicationID objectids.ApplicationID) (bool, error) {
	access, err := foldervisibility.ResolveFor(ctx, m.pool, schema, viewer)
	if err != nil {
		return false, fmt.Errorf("monitoring watch: folder access: %w", err)
	}
	if !access.FolderRestrictions {
		return false, nil
	}
	var hidden bool
	err = m.pool.QueryRow(ctx, fmt.Sprintf(`SELECT NOT (%s) FROM %s.applications AS a WHERE a.id = $1`,
		foldervisibility.ExclusionSQL(schema, "a.id", "$2", "$3"), schema),
		applicationID, []string{"agent", "pipeline"}, viewer).Scan(&hidden)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return hidden, err
}

func (m *MonitoringWatch) listWatched(ctx context.Context, tenantProjectID objectids.ProjectID, viewer objectids.UserID) ([]agentmonitoring.Watched, error) {
	schema, err := tenantschema.Quote(tenantProjectID.String())
	if err != nil {
		return nil, err
	}
	visible, args := "", []any{tenantProjectID}
	if viewer.Valid() {
		access, err := foldervisibility.ResolveFor(ctx, m.pool, schema, viewer)
		if err != nil {
			return nil, fmt.Errorf("monitoring watch: folder access: %w", err)
		}
		if access.FolderRestrictions {
			visible = " AND " + foldervisibility.ExclusionSQL(schema, "a.id", "$2", "$3")
			args = append(args, []string{"agent", "pipeline"}, viewer)
		}
	}
	rows, err := m.pool.Query(ctx, fmt.Sprintf(`
SELECT w.application_id, a.name, w.mode, w.added_at, w.updated_at, w.not_evaluated_reason
FROM elitea_lifecycle.monitored_agents AS w
JOIN %s.applications AS a ON a.id = w.application_id
WHERE w.tenant_project_id = $1%s
ORDER BY lower(a.name), w.application_id`, schema, visible), args...)
	if err != nil {
		if undefinedTable(err) {
			return nil, nil
		}
		return nil, err
	}
	defer rows.Close()
	var out []agentmonitoring.Watched
	for rows.Next() {
		var w agentmonitoring.Watched
		var reason *string
		if err := rows.Scan(&w.ApplicationID, &w.Name, &w.Mode, &w.AddedAt, &w.UpdatedAt, &reason); err != nil {
			return nil, err
		}
		if reason != nil {
			w.NotEvaluatedReason = *reason
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

// Targets lists every watched agent of every project, with the user who last
// saved the project's watch list: the newest save of any row of an agent that
// still exists (ADR-0040 A1.8, "the user who last saved the watch list"), the
// actor of the model calls of every run of the project. The row of a deleted
// agent is left out and does not count: it is not on the list anyone sees, and
// its saver would otherwise stay the actor of the agents that are. A deployment
// without the table has none.
func (m *MonitoringWatch) Targets(ctx context.Context) ([]agentmonitoring.Target, error) {
	rows, err := m.pool.Query(ctx, `
SELECT tenant_project_id, application_id, mode, COALESCE(updated_by, added_by, '00000000-0000-0000-0000-000000000000'::uuid)
FROM elitea_lifecycle.monitored_agents
ORDER BY tenant_project_id, updated_at DESC, application_id DESC`)
	if err != nil {
		if undefinedTable(err) {
			return nil, nil
		}
		return nil, err
	}
	defer rows.Close()
	// Rows come newest first within a project.
	byProject := map[objectids.ProjectID][]agentmonitoring.Target{}
	var order []objectids.ProjectID
	for rows.Next() {
		var t agentmonitoring.Target
		if err := rows.Scan(&t.ProjectID, &t.ApplicationID, &t.Mode, &t.Actor); err != nil {
			return nil, err
		}
		if _, seen := byProject[t.ProjectID]; !seen {
			order = append(order, t.ProjectID)
		}
		byProject[t.ProjectID] = append(byProject[t.ProjectID], t)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	var out []agentmonitoring.Target
	for _, project := range order {
		saved := byProject[project]
		ids := make([]objectids.ApplicationID, 0, len(saved))
		for _, t := range saved {
			ids = append(ids, t.ApplicationID)
		}
		existing, err := m.existingApplications(ctx, project, ids)
		if err != nil {
			return nil, err
		}
		var live []agentmonitoring.Target
		for _, t := range saved {
			if existing[t.ApplicationID] {
				live = append(live, t)
			}
		}
		if len(live) == 0 {
			continue
		}
		// The actor is the newest save; the other people who saved, newest
		// first, are who a run may act for when the actor can no longer open
		// the agent (the scheduler decides at every start).
		actor := live[0].Actor
		var fallbacks []objectids.UserID
		seenSavers := map[objectids.UserID]bool{actor: true}
		for _, t := range live[1:] {
			if t.Actor.Valid() && !seenSavers[t.Actor] {
				seenSavers[t.Actor] = true
				fallbacks = append(fallbacks, t.Actor)
			}
		}
		for i := range live {
			live[i].Actor = actor
			live[i].Fallbacks = fallbacks
		}
		sort.Slice(live, func(i, j int) bool { return live[i].ApplicationID.Compare(live[j].ApplicationID) < 0 })
		out = append(out, live...)
	}
	return out, nil
}

// HiddenAgents lists the watched agents of the project that a folder denies to
// the person: the rule of ListWatchedFor and the rest of the platform
// (foldervisibility), asked once for the whole project. A project with no
// folder access projection, or without the tables, hides nothing.
func (m *MonitoringWatch) HiddenAgents(ctx context.Context, projectID objectids.ProjectID, userID objectids.UserID) (map[objectids.ApplicationID]bool, error) {
	schema, err := tenantschema.Quote(projectID.String())
	if err != nil {
		return nil, err
	}
	access, err := foldervisibility.ResolveFor(ctx, m.pool, schema, userID)
	if err != nil {
		return nil, fmt.Errorf("monitoring watch: folder access: %w", err)
	}
	hidden := map[objectids.ApplicationID]bool{}
	if !access.FolderRestrictions {
		return hidden, nil
	}
	rows, err := m.pool.Query(ctx, fmt.Sprintf(`SELECT a.id FROM %[1]s.applications AS a
WHERE a.id IN (SELECT application_id FROM elitea_lifecycle.monitored_agents WHERE tenant_project_id = $1)
  AND NOT (%[2]s)`, schema, foldervisibility.ExclusionSQL(schema, "a.id", "$2", "$3")),
		projectID, []string{"agent", "pipeline"}, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id objectids.ApplicationID
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		hidden[id] = true
	}
	return hidden, rows.Err()
}

// existingApplications answers which of the ids are applications of the project.
// A project whose schema or table is gone has none.
func (m *MonitoringWatch) existingApplications(ctx context.Context, projectID objectids.ProjectID, ids []objectids.ApplicationID) (map[objectids.ApplicationID]bool, error) {
	schema, err := tenantschema.Quote(projectID.String())
	if err != nil {
		return nil, err
	}
	found := map[objectids.ApplicationID]bool{}
	rows, err := m.pool.Query(ctx, fmt.Sprintf(`SELECT id FROM %s.applications WHERE id = ANY($1)`, schema), ids)
	if err != nil {
		var pgErr *pgconn.PgError
		if undefinedTable(err) || (errors.As(err, &pgErr) && pgErr.Code == "3F000") {
			return found, nil
		}
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id objectids.ApplicationID
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		found[id] = true
	}
	return found, rows.Err()
}

var _ agentmonitoring.Roster = (*MonitoringWatch)(nil)

// RecentRuns returns, per agent, its newest monitoring runs (at most limit),
// newest first. Figures and codes only. A project without the monitoring
// tables has no runs.
func (m *MonitoringWatch) RecentRuns(ctx context.Context, tenantProjectID objectids.ProjectID, applicationIDs []objectids.ApplicationID, limit int) (map[objectids.ApplicationID][]agentmonitoring.RunSummary, error) {
	out := map[objectids.ApplicationID][]agentmonitoring.RunSummary{}
	if len(applicationIDs) == 0 {
		return out, nil
	}
	schema, err := tenantschema.Quote(tenantProjectID.String())
	if err != nil {
		return nil, err
	}
	rows, err := m.pool.Query(ctx, fmt.Sprintf(`
SELECT application_id, id, mode, trigger, status, outcome, headline_score, judged_count, sampled_count,
       fallback, reason, error_code, finished_at, created_at
FROM (SELECT r.*, row_number() OVER (PARTITION BY r.application_id ORDER BY r.seq DESC) AS rn
      FROM %s.monitoring_runs AS r
      WHERE r.application_id = ANY($1)) AS ranked
WHERE rn <= $2
ORDER BY application_id, seq DESC`, schema), applicationIDs, limit)
	if err != nil {
		if undefinedTable(err) {
			return out, nil
		}
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var applicationID objectids.ApplicationID
		var run agentmonitoring.RunSummary
		var outcome, fallback, reason, errorCode *string
		if err := rows.Scan(&applicationID, &run.ID, &run.Mode, &run.Trigger, &run.Status, &outcome, &run.Headline,
			&run.Judged, &run.Sampled, &fallback, &reason, &errorCode, &run.FinishedAt, &run.CreatedAt); err != nil {
			return nil, err
		}
		run.Outcome, run.Fallback = derefString(outcome), derefString(fallback)
		run.Reason, run.ErrorCode = derefString(reason), derefString(errorCode)
		out[applicationID] = append(out[applicationID], run)
	}
	return out, rows.Err()
}

// RunDetail reads one run of an agent with the figures of its turns. It never
// selects the rationale: the text has its own read (TurnText). A run of another
// agent, or of another project, is not found.
func (m *MonitoringWatch) RunDetail(ctx context.Context, tenantProjectID objectids.ProjectID, applicationID objectids.ApplicationID, runID objectids.ObjectID) (agentmonitoring.RunDetail, error) {
	schema, err := tenantschema.Quote(tenantProjectID.String())
	if err != nil {
		return agentmonitoring.RunDetail{}, err
	}
	var detail agentmonitoring.RunDetail
	var outcome, fallback, reason, errorCode *string
	err = m.pool.QueryRow(ctx, fmt.Sprintf(`
SELECT id, mode, trigger, status, outcome, headline_score, judged_count, sampled_count,
       fallback, reason, error_code, finished_at, created_at
FROM %s.monitoring_runs WHERE id = $1 AND application_id = $2`, schema), runID, applicationID).Scan(
		&detail.Run.ID, &detail.Run.Mode, &detail.Run.Trigger, &detail.Run.Status, &outcome, &detail.Run.Headline,
		&detail.Run.Judged, &detail.Run.Sampled, &fallback, &reason, &errorCode, &detail.Run.FinishedAt, &detail.Run.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) || undefinedTable(err) {
		return agentmonitoring.RunDetail{}, agentmonitoring.ErrRunNotFound
	}
	if err != nil {
		return agentmonitoring.RunDetail{}, err
	}
	detail.Run.Outcome, detail.Run.Fallback = derefString(outcome), derefString(fallback)
	detail.Run.Reason, detail.Run.ErrorCode = derefString(reason), derefString(errorCode)
	rows, err := m.pool.Query(ctx, fmt.Sprintf(`
SELECT id, label, status, reason, score, dimension_scores::text, rationale IS NOT NULL
FROM %s.monitoring_turn_results WHERE run_id = $1 ORDER BY seq`, schema), runID)
	if err != nil {
		return agentmonitoring.RunDetail{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var turn agentmonitoring.TurnFigure
		var reason *string
		var dims string
		if err := rows.Scan(&turn.ID, &turn.Label, &turn.Status, &reason, &turn.Score, &dims, &turn.HasText); err != nil {
			return agentmonitoring.RunDetail{}, err
		}
		turn.Reason = derefString(reason)
		if json.Unmarshal([]byte(dims), &turn.DimensionScores) != nil {
			turn.DimensionScores = nil
		}
		detail.Turns = append(detail.Turns, turn)
	}
	return detail, rows.Err()
}

// TurnText reads the masked text of one turn of an agent's run, only when the
// run was made under the consent that counts now (consentID): the text of a run
// under a consent that was withdrawn is not served again because the project
// agreed anew. Nothing is returned for a turn whose text is erased, or for a conversation under a legal
// hold's erase (the hold keeps it, the read still stops with consent: the
// handler checks that).
func (m *MonitoringWatch) TurnText(ctx context.Context, tenantProjectID objectids.ProjectID, applicationID objectids.ApplicationID, runID, turnID objectids.ObjectID, consentID objectids.ObjectID) (agentmonitoring.TurnText, error) {
	schema, err := tenantschema.Quote(tenantProjectID.String())
	if err != nil {
		return agentmonitoring.TurnText{}, err
	}
	out := agentmonitoring.TurnText{RunID: runID, TurnID: turnID}
	var rationale *string
	err = m.pool.QueryRow(ctx, fmt.Sprintf(`
SELECT t.conversation_uuid::text, t.rationale
FROM %[1]s.monitoring_turn_results t JOIN %[1]s.monitoring_runs r ON r.id = t.run_id
WHERE t.id = $1 AND t.run_id = $2 AND r.application_id = $3 AND r.consent_id = $4`, schema), turnID, runID, applicationID, consentID).Scan(&out.ConversationUUID, &rationale)
	if errors.Is(err, pgx.ErrNoRows) || undefinedTable(err) {
		return agentmonitoring.TurnText{}, agentmonitoring.ErrRunNotFound
	}
	if err != nil {
		return agentmonitoring.TurnText{}, err
	}
	out.Rationale = derefString(rationale)
	return out, nil
}

// RunNowRefusal is the answer the Run now route gives before it accepts: nil
// when a run may start, else ErrRunInProgress or ErrRunTooSoon. The same guard
// runs again under the project lock when the run is recorded, so two servers
// that both pass here still make one run.
func (m *MonitoringWatch) RunNowRefusal(ctx context.Context, projectID objectids.ProjectID, applicationID objectids.ApplicationID) error {
	schema, err := tenantschema.Quote(projectID.String())
	if err != nil {
		return err
	}
	err = runNowGuard(ctx, m.pool, schema, applicationID)
	if undefinedTable(err) {
		return nil
	}
	return err
}
