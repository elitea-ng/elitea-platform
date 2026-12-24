package repos

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
)

// ActionCredentialWouldDeny is the action of the decision event of a
// would-deny group (ADR-0039 Amendment 2, A2.2). Its effect is allow, because
// the use went on; a consumer filters on the action.
const ActionCredentialWouldDeny = "credential.would_deny"

// WouldDenyEventInterval is how often one group writes its audit event.
const WouldDenyEventInterval = 24 * time.Hour

// WouldDeny is one thing Enforce would have refused, seen at an Audit only
// admission. ToolkitID is 0 for a would-deny of the run and not of one
// toolkit. Reasons are stable codes.
type WouldDeny struct {
	TenantProjectID      objectids.ProjectID
	ApplicationVersionID objectids.ApplicationVersionID
	ToolkitID            objectids.ToolkitID
	Reasons              []string
	ExecutionID          string
}

// reasonKey sorts and joins the reasons: the key of the aggregate.
func (w WouldDeny) reasonKey() string {
	reasons := append([]string(nil), w.Reasons...)
	sort.Strings(reasons)
	return strings.Join(reasons, ",")
}

// CredentialWouldDenyStore records and reads the would-deny aggregate of the
// Audit only mode. With the flag off nothing constructs it and the table stays
// empty.
type CredentialWouldDenyStore struct {
	pool     *pgxpool.Pool
	appender securityaudit.Appender
	now      func() time.Time
}

// NewCredentialWouldDenyStore builds the store.
func NewCredentialWouldDenyStore(pool *pgxpool.Pool, appender securityaudit.Appender) (*CredentialWouldDenyStore, error) {
	if pool == nil {
		return nil, errors.New("credential would-deny database is required")
	}
	if appender == nil {
		return nil, errors.New("credential would-deny security audit appender is required")
	}
	return &CredentialWouldDenyStore{pool: pool, appender: appender, now: func() time.Time { return time.Now().UTC() }}, nil
}

// Record adds one occurrence to the group's aggregate row and, when the
// group has written no event for 24 hours, appends its decision event, both
// in one transaction. An occurrence with no reason is not recorded.
func (s *CredentialWouldDenyStore) Record(ctx context.Context, denied WouldDeny) error {
	key := denied.reasonKey()
	if key == "" || denied.TenantProjectID <= 0 {
		return nil
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin a would-deny record: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	now := s.now()
	var lastEvent *time.Time
	err = tx.QueryRow(ctx, `
INSERT INTO elitea_runtime.credential_would_deny
    (id, tenant_project_id, application_version_id, toolkit_id, reason_key, first_seen, last_seen, occurrences, last_execution_id)
VALUES ($1::uuid, $2, $3, $4, $5, $6, $6, 1, NULLIF($7, ''))
ON CONFLICT (tenant_project_id, application_version_id, toolkit_id, reason_key) DO UPDATE SET
    last_seen = EXCLUDED.last_seen,
    occurrences = credential_would_deny.occurrences + 1,
    last_execution_id = COALESCE(EXCLUDED.last_execution_id, credential_would_deny.last_execution_id)
RETURNING last_event_at`,
		uuid.NewString(), denied.TenantProjectID, denied.ApplicationVersionID, denied.ToolkitID, key, now, denied.ExecutionID,
	).Scan(&lastEvent)
	if err != nil {
		return fmt.Errorf("record a would-deny: %w", err)
	}
	if lastEvent == nil || now.Sub(*lastEvent) >= WouldDenyEventInterval {
		if err := s.appendEvent(ctx, tx, denied, key); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE elitea_runtime.credential_would_deny SET last_event_at = $5
WHERE tenant_project_id = $1 AND application_version_id = $2 AND toolkit_id = $3 AND reason_key = $4`,
			denied.TenantProjectID, denied.ApplicationVersionID, denied.ToolkitID, key, now); err != nil {
			return fmt.Errorf("stamp the would-deny event time: %w", err)
		}
	}
	return tx.Commit(ctx)
}

func (s *CredentialWouldDenyStore) appendEvent(ctx context.Context, tx pgx.Tx, denied WouldDeny, key string) error {
	reasons := []string{"audit_only"}
	for _, reason := range strings.Split(key, ",") {
		if reason != "" {
			reasons = append(reasons, reason)
		}
	}
	if len(reasons) > 31 {
		reasons = reasons[:31]
	}
	event := securityaudit.SecurityEvent{
		Type: securityaudit.TypeDecision, TenantProjectID: denied.TenantProjectID, Action: ActionCredentialWouldDeny,
		Effect: securityaudit.EffectAllow, Reasons: reasons, PrincipalRef: "system:credential_governance",
		ResourceType: "agent_version", ResourceID: strconv.FormatInt(denied.ApplicationVersionID.Int64(), 10) + ":" + strconv.FormatInt(denied.ToolkitID.Int64(), 10),
		ExecutionID: denied.ExecutionID,
	}
	if err := s.appender.Append(ctx, tx, event); err != nil {
		return fmt.Errorf("append the would-deny event: %w", err)
	}
	return nil
}

// WouldDenyFilter narrows the list.
type WouldDenyFilter struct {
	TenantProjectID      objectids.ProjectID
	ApplicationVersionID objectids.ApplicationVersionID
	ToolkitID            objectids.ToolkitID
	Reason               string
	Since                time.Time
	Limit, Offset        int
}

// WouldDenyRow is one aggregate row.
type WouldDenyRow struct {
	TenantProjectID      objectids.ProjectID
	ApplicationVersionID objectids.ApplicationVersionID
	ToolkitID            objectids.ToolkitID
	Reasons              []string
	FirstSeen, LastSeen  time.Time
	Occurrences          int64
	LastExecutionID      string
}

// WouldDenyPage is a page of rows with the total of the filter and the count
// of rows per reason across the whole filter.
type WouldDenyPage struct {
	Rows        []WouldDenyRow
	Total       int64
	ReasonCount map[string]int64
}

func (f WouldDenyFilter) where() (string, []any) {
	clauses := []string{"true"}
	var args []any
	add := func(clause string, value any) {
		args = append(args, value)
		clauses = append(clauses, strings.ReplaceAll(clause, "?", "$"+strconv.Itoa(len(args))))
	}
	if f.TenantProjectID > 0 {
		add("tenant_project_id = ?", f.TenantProjectID)
	}
	if f.ApplicationVersionID > 0 {
		add("application_version_id = ?", f.ApplicationVersionID)
	}
	if f.ToolkitID > 0 {
		add("toolkit_id = ?", f.ToolkitID)
	}
	if f.Reason != "" {
		add("? = ANY (string_to_array(reason_key, ','))", f.Reason)
	}
	if !f.Since.IsZero() {
		add("last_seen >= ?", f.Since)
	}
	return strings.Join(clauses, " AND "), args
}

// List reads the aggregate rows, newest first.
func (s *CredentialWouldDenyStore) List(ctx context.Context, filter WouldDenyFilter) (WouldDenyPage, error) {
	where, args := filter.where()
	page := WouldDenyPage{Rows: []WouldDenyRow{}, ReasonCount: map[string]int64{}}
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM elitea_runtime.credential_would_deny WHERE `+where, args...).Scan(&page.Total); err != nil {
		return WouldDenyPage{}, fmt.Errorf("count the would-deny rows: %w", err)
	}
	counts, err := s.pool.Query(ctx, `SELECT reason, count(*) FROM elitea_runtime.credential_would_deny,
LATERAL unnest(string_to_array(reason_key, ',')) AS reason WHERE `+where+` GROUP BY reason`, args...)
	if err != nil {
		return WouldDenyPage{}, fmt.Errorf("count the would-deny reasons: %w", err)
	}
	for counts.Next() {
		var reason string
		var n int64
		if err := counts.Scan(&reason, &n); err != nil {
			counts.Close()
			return WouldDenyPage{}, err
		}
		page.ReasonCount[reason] = n
	}
	counts.Close()
	if err := counts.Err(); err != nil {
		return WouldDenyPage{}, err
	}
	args = append(args, filter.Limit, filter.Offset)
	rows, err := s.pool.Query(ctx, `SELECT tenant_project_id, application_version_id, toolkit_id, reason_key, first_seen, last_seen,
occurrences, COALESCE(last_execution_id, '') FROM elitea_runtime.credential_would_deny WHERE `+where+
		` ORDER BY last_seen DESC, id LIMIT $`+strconv.Itoa(len(args)-1)+` OFFSET $`+strconv.Itoa(len(args)), args...)
	if err != nil {
		return WouldDenyPage{}, fmt.Errorf("list the would-deny rows: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var row WouldDenyRow
		var key string
		if err := rows.Scan(&row.TenantProjectID, &row.ApplicationVersionID, &row.ToolkitID, &key, &row.FirstSeen, &row.LastSeen,
			&row.Occurrences, &row.LastExecutionID); err != nil {
			return WouldDenyPage{}, err
		}
		row.Reasons = strings.Split(key, ",")
		page.Rows = append(page.Rows, row)
	}
	return page, rows.Err()
}

// CountSince counts the groups last seen since the time: the number a rise to
// Enforce must acknowledge.
func (s *CredentialWouldDenyStore) CountSince(ctx context.Context, since time.Time) (int64, error) {
	var n int64
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM elitea_runtime.credential_would_deny WHERE last_seen >= $1`, since).Scan(&n); err != nil {
		return 0, fmt.Errorf("count the recent would-deny groups: %w", err)
	}
	return n, nil
}

// CredentialGovernanceFacts answers the counts the preflight shows.
type CredentialGovernanceFacts struct{ pool *pgxpool.Pool }

// NewCredentialGovernanceFacts builds the reader.
func NewCredentialGovernanceFacts(pool *pgxpool.Pool) (*CredentialGovernanceFacts, error) {
	if pool == nil {
		return nil, errors.New("credential governance facts database is required")
	}
	return &CredentialGovernanceFacts{pool: pool}, nil
}

func (f *CredentialGovernanceFacts) count(ctx context.Context, what, query string) (int64, error) {
	var n int64
	if err := f.pool.QueryRow(ctx, query).Scan(&n); err != nil {
		return 0, fmt.Errorf("count %s: %w", what, err)
	}
	return n, nil
}

// ActiveBindings counts the active agent identity bindings.
func (f *CredentialGovernanceFacts) ActiveBindings(ctx context.Context) (int64, error) {
	return f.count(ctx, "the active agent identity bindings",
		`SELECT count(*) FROM elitea_identity.agent_identity_bindings WHERE state = 'active'`)
}

// GovernedRunsInFlight counts the governed runs that have not ended and the
// governed runs that wait for an answer: the two drain queries of the runbook.
func (f *CredentialGovernanceFacts) GovernedRunsInFlight(ctx context.Context) (int64, error) {
	return f.count(ctx, "the governed runs in flight", `
SELECT (SELECT count(*) FROM elitea_runtime.execution_jobs j
        JOIN elitea_runtime.execution_admission_profiles p USING (execution_id)
        WHERE p.profile = 'elitea.credential-profile.governed.v1'
          AND j.state IN ('PENDING', 'DISPATCHED', 'CLAIMED', 'RUNNING', 'SETTLING'))
     + (SELECT count(*) FROM elitea_runtime.execution_interrupts i
        JOIN elitea_runtime.execution_admission_profiles p USING (execution_id)
        WHERE p.profile = 'elitea.credential-profile.governed.v1' AND i.state IN ('PENDING', 'DECIDED'))`)
}

// PausedLegacyRuns counts the runs that wait for a human answer and were
// admitted on the legacy path: after a rise to Enforce their resume is a new
// admission, pinned governed, and can be refused.
func (f *CredentialGovernanceFacts) PausedLegacyRuns(ctx context.Context) (int64, error) {
	return f.count(ctx, "the paused legacy runs", `
SELECT count(*) FROM elitea_runtime.execution_interrupts i
LEFT JOIN elitea_runtime.execution_admission_profiles p USING (execution_id)
WHERE i.state IN ('PENDING', 'DECIDED')
  AND (p.execution_id IS NULL OR p.profile = 'elitea.credential-profile.legacy.v1')`)
}
