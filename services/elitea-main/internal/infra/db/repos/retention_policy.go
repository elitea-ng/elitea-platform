package repos

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"sync"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/retention"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

// RetentionPolicyRepo stores elitea_runtime.retention_policy and
// elitea_runtime.legal_holds (shared 0195, issue #1495).
type RetentionPolicyRepo struct {
	pool *pgxpool.Pool
	// auditPolicyOwner writes as the database OWNER (issues 3579, 3673): the
	// platform admin_audit and security_audit rows go through it, because
	// shared 0389 and 0391 refuse those rows to every other role. nil: the
	// rows are written on pool, which works when pool is the owner (one role
	// for everything).
	auditPolicyOwner AuditPolicyOwner
}

// AuditPolicyOwner is the one capability the store needs from the database
// owner (issues 3579, 3673): a transaction in which it writes the platform
// admin_audit or security_audit retention row. The composition root hands in its owner pool;
// the store never opens one, and names no owner DSN.
type AuditPolicyOwner interface {
	Begin(ctx context.Context) (pgx.Tx, error)
}

// NewRetentionPolicyRepo builds the store.
func NewRetentionPolicyRepo(pool *pgxpool.Pool) *RetentionPolicyRepo {
	return &RetentionPolicyRepo{pool: pool}
}

// WithAuditPolicyOwner writes the platform admin_audit and security_audit
// rows through owner. Shared 0389 and 0391 let only the owner write those
// rows, so the app role cannot shorten an audit retention window (issues
// 3579, 3673). Pass a
// non-nil owner only. TestOnlyTheProvisionerReachesTheOwnerPool
// (internal/api) lists the callers.
func (r *RetentionPolicyRepo) WithAuditPolicyOwner(owner AuditPolicyOwner) *RetentionPolicyRepo {
	r.auditPolicyOwner = owner
	return r
}

// ownerOnlyClass reports whether the database lets only the owner write the
// platform row of class (shared 0389: admin_audit; 0391: security_audit).
func ownerOnlyClass(class retention.DataClass) bool {
	return class == retention.ClassAdminAudit || class == retention.ClassSecurityAudit
}

// platformWriter begins the transaction a platform write of class runs in.
func (r *RetentionPolicyRepo) platformWriter(class retention.DataClass) AuditPolicyOwner {
	if ownerOnlyClass(class) && r.auditPolicyOwner != nil {
		return r.auditPolicyOwner
	}
	return r.pool
}

// errAuditPolicyOwnerOnly is the answer when the database refused the
// admin_audit or security_audit row to the app role: this replica has no
// owner pool.
var errAuditPolicyOwnerOnly = apierr.Conflict("the audit retention policies (admin_audit, security_audit) are saved by the database owner role, " +
	"and this deployment gives elitea-main no owner connection. Configure it, " +
	"or save the policy as the owner in SQL")

// auditPolicyRefused maps the database's refusal of the admin_audit or
// security_audit row (shared 0389, 0391; SQLSTATE 42501) to
// errAuditPolicyOwnerOnly, only when the write ran on the app pool because
// no owner was handed in. A refusal on the
// owner capability (a DSN that is not really the owner) keeps the database's
// own error, so the operator sees what is wrong.
func (r *RetentionPolicyRepo) auditPolicyRefused(class retention.DataClass, err error) error {
	var pgErr *pgconn.PgError
	if ownerOnlyClass(class) && r.auditPolicyOwner == nil &&
		errors.As(err, &pgErr) && pgErr.Code == "42501" {
		return errAuditPolicyOwnerOnly
	}
	return nil
}

const retentionPolicyColumns = `data_class, project_id, min_age_days, max_age_days,
	allow_project_override, updated_by, updated_at`

func scanRetentionPolicy(row pgx.Row) (retention.Policy, error) {
	var p retention.Policy
	var class string
	err := row.Scan(&class, &p.ProjectID, &p.MinAgeDays, &p.MaxAgeDays, &p.AllowProjectOverride, &p.UpdatedBy, &p.UpdatedAt)
	p.Class = retention.DataClass(class)
	return p, err
}

// ListPolicies returns every platform row and project override, platform rows
// first, in data class then project order.
func (r *RetentionPolicyRepo) ListPolicies(ctx context.Context) ([]retention.Policy, error) {
	rows, err := r.pool.Query(ctx, `SELECT `+retentionPolicyColumns+`
		FROM elitea_runtime.retention_policy
		ORDER BY (scope = 'project'), data_class, project_id`)
	if err != nil {
		return nil, fmt.Errorf("retention: list policies: %w", err)
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (retention.Policy, error) {
		return scanRetentionPolicy(row)
	})
}

// PlatformPolicy returns the platform row of class.
func (r *RetentionPolicyRepo) PlatformPolicy(ctx context.Context, class retention.DataClass) (retention.Policy, error) {
	p, err := scanRetentionPolicy(r.pool.QueryRow(ctx, `SELECT `+retentionPolicyColumns+`
		FROM elitea_runtime.retention_policy WHERE scope = 'platform' AND data_class = $1`, string(class)))
	if errors.Is(err, pgx.ErrNoRows) {
		return retention.Policy{}, apierr.NotFound("no platform retention policy for " + string(class))
	}
	if err != nil {
		return retention.Policy{}, fmt.Errorf("retention: platform policy: %w", err)
	}
	return p, nil
}

// ProjectOverrides returns the project overrides of class, keyed by project.
func (r *RetentionPolicyRepo) ProjectOverrides(ctx context.Context, class retention.DataClass) (map[objectids.ProjectID]retention.Policy, error) {
	rows, err := r.pool.Query(ctx, `SELECT `+retentionPolicyColumns+`
		FROM elitea_runtime.retention_policy WHERE scope = 'project' AND data_class = $1`, string(class))
	if err != nil {
		return nil, fmt.Errorf("retention: project overrides: %w", err)
	}
	list, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (retention.Policy, error) {
		return scanRetentionPolicy(row)
	})
	if err != nil {
		return nil, fmt.Errorf("retention: project overrides: %w", err)
	}
	out := make(map[objectids.ProjectID]retention.Policy, len(list))
	for _, p := range list {
		if p.ProjectID != nil {
			out[*p.ProjectID] = p
		}
	}
	return out, nil
}

// SetPlatformPolicy validates and stores a platform row. Existing overrides
// are left as they are: retention.Effective clamps one that the new bounds
// exclude, so a tightened maximum applies at once.
//
// check is called with the stored row and the new one, the stored row read
// under a row lock in the write's transaction, so the move it judges is the
// move the write makes.
func (r *RetentionPolicyRepo) SetPlatformPolicy(
	ctx context.Context, p retention.Policy, actor objectids.UserID, check retention.WriteCheck,
) (retention.Policy, error) {
	if err := retention.ValidatePlatform(p); err != nil {
		return retention.Policy{}, apierr.BadRequest(err.Error())
	}
	tx, err := r.platformWriter(p.Class).Begin(ctx)
	if err != nil {
		return retention.Policy{}, fmt.Errorf("retention: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var stored *retention.Policy
	current, err := scanRetentionPolicy(tx.QueryRow(ctx, `SELECT `+retentionPolicyColumns+`
		FROM elitea_runtime.retention_policy WHERE scope = 'platform' AND data_class = $1
		FOR UPDATE`, string(p.Class)))
	switch {
	case err == nil:
		stored = &current
	case !errors.Is(err, pgx.ErrNoRows):
		return retention.Policy{}, fmt.Errorf("retention: platform policy: %w", err)
	}
	if err := check.Run(retention.PlatformChange(stored, p)); err != nil {
		return retention.Policy{}, err
	}
	saved, err := scanRetentionPolicy(tx.QueryRow(ctx, `
		INSERT INTO elitea_runtime.retention_policy
		    (data_class, scope, min_age_days, max_age_days, allow_project_override, updated_by, updated_at)
		VALUES ($1, 'platform', $2, $3, $4, $5, now())
		ON CONFLICT (data_class) WHERE scope = 'platform' DO UPDATE
		   SET min_age_days = EXCLUDED.min_age_days,
		       max_age_days = EXCLUDED.max_age_days,
		       allow_project_override = EXCLUDED.allow_project_override,
		       updated_by = EXCLUDED.updated_by,
		       updated_at = now()
		RETURNING `+retentionPolicyColumns,
		string(p.Class), p.MinAgeDays, p.MaxAgeDays, p.AllowProjectOverride, actor))
	if refused := r.auditPolicyRefused(p.Class, err); refused != nil {
		return retention.Policy{}, refused
	}
	if err != nil {
		return retention.Policy{}, fmt.Errorf("retention: store platform policy: %w", err)
	}
	if err := recordDetectionRetentionTx(ctx, tx, stored, saved, actor); err != nil {
		return retention.Policy{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return retention.Policy{}, fmt.Errorf("retention: commit platform policy: %w", err)
	}
	return saved, nil
}

// changeRetentionShortened is securitysignal.ChangeRetentionShortened, the
// change kind of platform.control_disabled for a shortened retention
// (ADR-0058 decision 8). This package cannot import securitysignal (it is
// reachable from the internal listeners); a test keeps the two equal.
const changeRetentionShortened = "retention_shortened"

// detectionRetentionClasses are the classes whose retention bounds what the
// platform detects: the signal ledger, and the request log that the
// reconcile window rebuilds missing signals from (ADR-0058 decision 8).
var detectionRetentionClasses = []retention.DataClass{retention.ClassSecuritySignal, retention.ClassGatewayRequestLog}

var (
	retentionAuditOnce     sync.Once
	retentionAuditAppender securityaudit.Appender
	retentionAuditErr      error
)

// recordDetectionRetentionTx appends the config.changed security audit event
// of a platform write of a detection class, in the write's transaction, and
// marks it retention_shortened when the maximum went down (a finite maximum
// below the stored one, or any finite maximum where data was kept forever);
// the audit observer raises platform.control_disabled with it. A longer
// maximum or keep-forever raises nothing. Other classes append nothing here.
func recordDetectionRetentionTx(ctx context.Context, tx pgx.Tx, stored *retention.Policy, saved retention.Policy, actor objectids.UserID) error {
	if !slices.Contains(detectionRetentionClasses, saved.Class) {
		return nil
	}
	retentionAuditOnce.Do(func() {
		retentionAuditAppender, retentionAuditErr = securityaudit.NewPostgresAppender("elitea-main")
	})
	if retentionAuditErr != nil {
		return fmt.Errorf("retention: the audit appender: %w", retentionAuditErr)
	}
	before, after := retention.PlatformChange(stored, saved)
	event := securityaudit.SecurityEvent{
		Type:         securityaudit.TypeConfigChanged,
		Action:       "config.retention.platform.changed",
		Effect:       securityaudit.EffectAllow,
		Reasons:      []string{"class:" + string(saved.Class), "max:" + retentionMaxReason(after.MaxAgeDays)},
		PrincipalRef: auditUserRef(actor.String()),
		ResourceType: "retention_policy",
		ResourceID:   string(saved.Class),
	}
	if retentionShortened(before.MaxAgeDays, after.MaxAgeDays) {
		securityaudit.MarkControlDisabled(&event, changeRetentionShortened)
	}
	if err := retentionAuditAppender.Append(ctx, tx, event); err != nil {
		return fmt.Errorf("retention: append the audit event: %w", err)
	}
	return nil
}

// retentionShortened reports whether a maximum went down; nil keeps forever.
func retentionShortened(before, after *int) bool {
	return after != nil && (before == nil || *after < *before)
}

func retentionMaxReason(days *int) string {
	if days == nil {
		return "forever"
	}
	return strconv.Itoa(*days)
}

// lockedPlatformPolicy reads the platform row of class under a share lock in
// tx, so a concurrent platform edit cannot slip between a check and a write.
// found is false when the class has no platform row.
func lockedPlatformPolicy(ctx context.Context, tx pgx.Tx, class retention.DataClass) (retention.Policy, bool, error) {
	platform, err := scanRetentionPolicy(tx.QueryRow(ctx, `SELECT `+retentionPolicyColumns+`
		FROM elitea_runtime.retention_policy WHERE scope = 'platform' AND data_class = $1
		FOR SHARE`, string(class)))
	if errors.Is(err, pgx.ErrNoRows) {
		return retention.Policy{Class: class}, false, nil
	}
	if err != nil {
		return retention.Policy{}, false, fmt.Errorf("retention: platform policy: %w", err)
	}
	return platform, true, nil
}

// lockedOverride reads the override of (class, project) under a row lock in
// tx; nil when there is none.
func lockedOverride(ctx context.Context, tx pgx.Tx, class retention.DataClass, projectID objectids.ProjectID) (*retention.Policy, error) {
	override, err := scanRetentionPolicy(tx.QueryRow(ctx, `SELECT `+retentionPolicyColumns+`
		FROM elitea_runtime.retention_policy
		WHERE scope = 'project' AND data_class = $1 AND project_id = $2
		FOR UPDATE`, string(class), projectID))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("retention: project override: %w", err)
	}
	return &override, nil
}

// SetProjectOverride validates an override against the platform row, read
// under a share lock in the same transaction so a concurrent platform edit
// cannot slip between the check and the write, and stores it. check is
// called with the maximum that applies to the project before and after, the
// stored override read under a row lock.
func (r *RetentionPolicyRepo) SetProjectOverride(
	ctx context.Context, p retention.Policy, actor objectids.UserID, check retention.WriteCheck,
) (retention.Policy, error) {
	if !retention.Known(p.Class) {
		return retention.Policy{}, apierr.BadRequest("unknown data class " + string(p.Class))
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return retention.Policy{}, fmt.Errorf("retention: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	platform, found, err := lockedPlatformPolicy(ctx, tx, p.Class)
	if err != nil {
		return retention.Policy{}, err
	}
	if !found {
		return retention.Policy{}, apierr.NotFound("no platform retention policy for " + string(p.Class))
	}
	if err := retention.ValidateOverride(platform, p); err != nil {
		return retention.Policy{}, apierr.BadRequest(err.Error())
	}
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM centry.project WHERE id = $1)`, *p.ProjectID).Scan(&exists); err != nil {
		return retention.Policy{}, fmt.Errorf("retention: project lookup: %w", err)
	}
	if !exists {
		return retention.Policy{}, apierr.NotFound("project not found")
	}
	stored, err := lockedOverride(ctx, tx, p.Class, *p.ProjectID)
	if err != nil {
		return retention.Policy{}, err
	}
	if err := check.Run(retention.OverrideChange(platform, stored, p)); err != nil {
		return retention.Policy{}, err
	}
	saved, err := scanRetentionPolicy(tx.QueryRow(ctx, `
		INSERT INTO elitea_runtime.retention_policy
		    (data_class, scope, project_id, max_age_days, updated_by, updated_at)
		VALUES ($1, 'project', $2, $3, $4, now())
		ON CONFLICT (data_class, project_id) WHERE scope = 'project' DO UPDATE
		   SET max_age_days = EXCLUDED.max_age_days,
		       updated_by = EXCLUDED.updated_by,
		       updated_at = now()
		RETURNING `+retentionPolicyColumns,
		string(p.Class), *p.ProjectID, p.MaxAgeDays, actor))
	if err != nil {
		return retention.Policy{}, fmt.Errorf("retention: store override: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return retention.Policy{}, fmt.Errorf("retention: commit override: %w", err)
	}
	return saved, nil
}

// DeleteProjectOverride removes an override; the platform value applies
// again. check is called with the maximum the override gives the project and
// the platform maximum it falls back to, both read under locks.
func (r *RetentionPolicyRepo) DeleteProjectOverride(
	ctx context.Context, class retention.DataClass, projectID objectids.ProjectID, check retention.WriteCheck,
) error {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("retention: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// The platform row first, in the order SetProjectOverride takes them. A
	// class with no platform row falls back to keeping data forever.
	platform, _, err := lockedPlatformPolicy(ctx, tx, class)
	if err != nil {
		return err
	}
	stored, err := lockedOverride(ctx, tx, class, projectID)
	if err != nil {
		return err
	}
	if stored == nil {
		return apierr.NotFound("no override for this project and data class")
	}
	if err := check.Run(retention.OverrideDelete(platform, *stored)); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM elitea_runtime.retention_policy
		WHERE scope = 'project' AND data_class = $1 AND project_id = $2`, string(class), projectID); err != nil {
		return fmt.Errorf("retention: delete override: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("retention: commit override delete: %w", err)
	}
	return nil
}

// A hold keeps the old number of its project, agent or person (project_id,
// agent_id, user_id) only when it was made before the switch to GUIDs: evidence of the old
// numbers. A new hold names its object by GUID alone.
const legalHoldColumns = `id, scope, project_id, agent_id, project_guid, agent_guid, user_id, user_guid, reason, created_by, created_at,
	released_by, released_at, release_reason`

func scanLegalHold(row pgx.Row) (retention.Hold, error) {
	var h retention.Hold
	var scope string
	err := row.Scan(&h.ID, &scope, &h.ProjectNumber, &h.AgentNumber, &h.ProjectID, &h.AgentID, &h.UserNumber, &h.UserID, &h.Reason, &h.CreatedBy, &h.CreatedAt,
		&h.ReleasedBy, &h.ReleasedAt, &h.ReleaseReason)
	h.Scope = retention.HoldScope(scope)
	return h, err
}

// ListHolds returns holds newest first; activeOnly drops released ones.
func (r *RetentionPolicyRepo) ListHolds(ctx context.Context, activeOnly bool) ([]retention.Hold, error) {
	rows, err := r.pool.Query(ctx, `SELECT `+legalHoldColumns+`
		FROM elitea_runtime.legal_holds
		WHERE NOT $1 OR released_at IS NULL
		ORDER BY created_at DESC, seq DESC
		LIMIT 1000`, activeOnly)
	if err != nil {
		return nil, fmt.Errorf("retention: list holds: %w", err)
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (retention.Hold, error) {
		return scanLegalHold(row)
	})
}

// CreateHold validates and stores a hold.
func (r *RetentionPolicyRepo) CreateHold(ctx context.Context, h retention.Hold) (retention.Hold, error) {
	if err := retention.ValidateHold(h); err != nil {
		return retention.Hold{}, apierr.BadRequest(err.Error())
	}
	if !h.CreatedBy.Valid() {
		return retention.Hold{}, apierr.BadRequest("a hold needs a creating user")
	}
	stored, err := scanLegalHold(r.pool.QueryRow(ctx, `
		INSERT INTO elitea_runtime.legal_holds (scope, project_id, agent_id, project_guid, agent_guid, user_id, user_guid, reason, created_by)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		RETURNING `+legalHoldColumns,
		string(h.Scope), h.ProjectNumber, h.AgentNumber, h.ProjectID, h.AgentID, h.UserNumber, h.UserID, h.Reason, h.CreatedBy))
	if err != nil {
		return retention.Hold{}, fmt.Errorf("retention: create hold: %w", err)
	}
	return stored, nil
}

// ReleaseHold stamps a release. A released hold cannot be released again: the
// first release is the record.
func (r *RetentionPolicyRepo) ReleaseHold(ctx context.Context, id objectids.ObjectID, actor objectids.UserID, reason string) (retention.Hold, error) {
	if !actor.Valid() {
		return retention.Hold{}, apierr.BadRequest("a release needs a releasing user")
	}
	if len(reason) > 2000 {
		return retention.Hold{}, apierr.BadRequest("release reason is longer than 2000 characters")
	}
	var releaseReason *string
	if reason != "" {
		releaseReason = &reason
	}
	// One transaction: the release and the audit erasure it lets through
	// (ADR-0058 E11.1c, issue 2710) commit or fail together, so a released
	// `user` hold never leaves a deleted person's email behind.
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return retention.Hold{}, fmt.Errorf("retention: release hold: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	stored, err := scanLegalHold(tx.QueryRow(ctx, `
		UPDATE elitea_runtime.legal_holds
		   SET released_by = $2, released_at = now(), release_reason = $3
		 WHERE id = $1 AND released_at IS NULL
		RETURNING `+legalHoldColumns, id, actor, releaseReason))
	if err == nil && stored.Scope == retention.HoldUser && stored.UserID != nil {
		// The person's account may be gone and their audit rows pending; a
		// no-op when nothing is pending or another hold still names them.
		if _, eraseErr := audit.FinishErasure(ctx, tx, *stored.UserID); eraseErr != nil {
			return retention.Hold{}, fmt.Errorf("retention: release hold: %w", eraseErr)
		}
	}
	if err == nil {
		if commitErr := tx.Commit(ctx); commitErr != nil {
			return retention.Hold{}, fmt.Errorf("retention: commit hold release: %w", commitErr)
		}
	}
	if errors.Is(err, pgx.ErrNoRows) {
		var exists bool
		if lookupErr := r.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM elitea_runtime.legal_holds WHERE id = $1)`, id).Scan(&exists); lookupErr != nil {
			return retention.Hold{}, fmt.Errorf("retention: release hold: %w", lookupErr)
		}
		if exists {
			return retention.Hold{}, apierr.Conflict("legal hold is already released")
		}
		return retention.Hold{}, apierr.NotFound("legal hold not found")
	}
	if err != nil {
		return retention.Hold{}, fmt.Errorf("retention: release hold: %w", err)
	}
	return stored, nil
}
