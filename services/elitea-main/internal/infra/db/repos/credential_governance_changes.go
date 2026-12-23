package repos

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/credentialbroker/epoch"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/credentialgovernance/modechange"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/credentialgovernance/profile"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

// The actions of the security audit events of a mode change (ADR-0039
// Amendment 2, A2.6): one per transition of a request.
const (
	ActionGovernanceProposed  = "config.credential_governance.proposed"
	ActionGovernanceConfirmed = "config.credential_governance.confirmed"
	ActionGovernanceDeclined  = "config.credential_governance.declined"
	ActionGovernanceExpired   = "config.credential_governance.expired"
	ActionGovernanceCancelled = "config.credential_governance.cancelled"
)

// governanceSystemActor signs the expiry of a request nobody answered.
const governanceSystemActor = "system:credential_governance"

// CredentialGovernanceChanges is the PostgreSQL modechange.Store: the history
// of the mode and its pending request. Each transition is one transaction
// with its audit event (platform partition) and, for a change that applies,
// the state row, which its constraint trigger refuses to move without an
// applied history row of the same transaction. A lowering marks the event
// credential_governance_weakened, so the audit observer raises
// platform.control_disabled in the same transaction.
//
// With the flag off nothing constructs it.
type CredentialGovernanceChanges struct {
	pool     *pgxpool.Pool
	appender securityaudit.Appender
	records  recordAppender
	notify   epoch.Notifier
}

// recordAppender is the appender that answers the chained record: the chain
// position goes in the history row. *securityaudit.PostgresAppender has it.
type recordAppender interface {
	AppendRecord(ctx context.Context, tx pgx.Tx, e securityaudit.SecurityEvent) (securityaudit.Record, error)
}

var _ modechange.Store = (*CredentialGovernanceChanges)(nil)

// NewCredentialGovernanceChanges builds the store. notify, when set, is told
// after each applied change so that every replica reads the mode again.
func NewCredentialGovernanceChanges(pool *pgxpool.Pool, appender securityaudit.Appender, notify epoch.Notifier) (*CredentialGovernanceChanges, error) {
	if pool == nil {
		return nil, errors.New("credential governance changes database is required")
	}
	records, ok := appender.(recordAppender)
	if appender == nil || !ok {
		return nil, errors.New("credential governance changes need an appender that returns the chained record")
	}
	return &CredentialGovernanceChanges{pool: pool, appender: appender, records: records, notify: notify}, nil
}

const governanceChangeColumns = `id::text, seq, COALESCE(from_mode, ''), to_mode, COALESCE(from_revision_id, ''), to_revision_id,
change_note, proposed_by, COALESCE(confirmed_by, ''), source, state, boot_generation, preflight_digest,
COALESCE(preflight_summary, ''), acknowledged_would_deny_count, audit_chain_position, proposed_at, decided_at, expires_at`

func scanGovernanceChange(row pgx.Row) (modechange.Change, error) {
	var (
		change         modechange.Change
		fromMode, mode string
	)
	if err := row.Scan(&change.ID, &change.Seq, &fromMode, &mode, &change.FromRevisionID, &change.ToRevisionID,
		&change.Note, &change.ProposedBy, &change.ConfirmedBy, &change.Source, &change.State, &change.BootGeneration,
		&change.PreflightDigest, &change.PreflightSummary, &change.AcknowledgedWouldDeny, &change.AuditChainPosition,
		&change.ProposedAt, &change.DecidedAt, &change.ExpiresAt); err != nil {
		return modechange.Change{}, err
	}
	change.FromMode, change.ToMode = profile.Mode(fromMode), profile.Mode(mode)
	return change, nil
}

// ModeState reads the one state row.
func (s *CredentialGovernanceChanges) ModeState(ctx context.Context) (profile.ModeState, error) {
	return readModeState(ctx, s.pool.QueryRow)
}

// Pending reads the waiting request.
func (s *CredentialGovernanceChanges) Pending(ctx context.Context) (modechange.Change, bool, error) {
	change, err := scanGovernanceChange(s.pool.QueryRow(ctx,
		`SELECT `+governanceChangeColumns+` FROM elitea_runtime.credential_governance_changes WHERE state = 'pending'`))
	if errors.Is(err, pgx.ErrNoRows) {
		return modechange.Change{}, false, nil
	}
	if err != nil {
		return modechange.Change{}, false, fmt.Errorf("read the waiting credential governance change: %w", err)
	}
	return change, true, nil
}

// Get reads one change.
func (s *CredentialGovernanceChanges) Get(ctx context.Context, id string) (modechange.Change, error) {
	if _, err := uuid.Parse(id); err != nil {
		return modechange.Change{}, modechange.ErrNotFound
	}
	change, err := scanGovernanceChange(s.pool.QueryRow(ctx,
		`SELECT `+governanceChangeColumns+` FROM elitea_runtime.credential_governance_changes WHERE id = $1::uuid`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return modechange.Change{}, modechange.ErrNotFound
	}
	if err != nil {
		return modechange.Change{}, fmt.Errorf("read a credential governance change: %w", err)
	}
	return change, nil
}

// List reads the history newest first, with its total.
func (s *CredentialGovernanceChanges) List(ctx context.Context, limit, offset int) ([]modechange.Change, int64, error) {
	var total int64
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM elitea_runtime.credential_governance_changes`).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("count the credential governance history: %w", err)
	}
	rows, err := s.pool.Query(ctx, `SELECT `+governanceChangeColumns+`
FROM elitea_runtime.credential_governance_changes ORDER BY seq DESC LIMIT $1 OFFSET $2`, limit, offset)
	if err != nil {
		return nil, 0, fmt.Errorf("list the credential governance history: %w", err)
	}
	defer rows.Close()
	changes := []modechange.Change{}
	for rows.Next() {
		change, err := scanGovernanceChange(rows)
		if err != nil {
			return nil, 0, err
		}
		changes = append(changes, change)
	}
	return changes, total, rows.Err()
}

func (s *CredentialGovernanceChanges) begin(ctx context.Context) (pgx.Tx, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin a credential governance change: %w", err)
	}
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, modeStateLockKey); err != nil {
		_ = tx.Rollback(context.WithoutCancel(ctx))
		return nil, fmt.Errorf("lock credential governance mode state: %w", err)
	}
	return tx, nil
}

// ExpireStale ends the waiting request whose time ran out.
func (s *CredentialGovernanceChanges) ExpireStale(ctx context.Context, now time.Time) error {
	var stale int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM elitea_runtime.credential_governance_changes
WHERE state = 'pending' AND expires_at IS NOT NULL AND expires_at <= $1`, now).Scan(&stale); err != nil {
		return fmt.Errorf("read the stale credential governance change: %w", err)
	}
	if stale == 0 {
		return nil
	}
	tx, err := s.begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	change, err := scanGovernanceChange(tx.QueryRow(ctx, `SELECT `+governanceChangeColumns+`
FROM elitea_runtime.credential_governance_changes
WHERE state = 'pending' AND expires_at IS NOT NULL AND expires_at <= $1 FOR UPDATE`, now))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("lock the stale credential governance change: %w", err)
	}
	if _, err := s.finishTx(ctx, tx, change, "expired", "", governanceSystemActor, ActionGovernanceExpired); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// Create records a request, and applies it in the same transaction when it
// needs no second person.
func (s *CredentialGovernanceChanges) Create(ctx context.Context, in modechange.NewChange) (modechange.Change, error) {
	tx, err := s.begin(ctx)
	if err != nil {
		return modechange.Change{}, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	id := uuid.NewString()
	var generation int64
	current, err := readModeState(ctx, tx.QueryRow)
	switch {
	case errors.Is(err, profile.ErrNoModeState):
	case err != nil:
		return modechange.Change{}, err
	default:
		generation = current.BootGeneration
	}
	// The mode this request was judged against must still be the mode: it was
	// read before this transaction took the lock, and a change applied since
	// (a boot change, a request that applied just before) would make a
	// one-person Off to Audit only a lowering of Enforce.
	if in.FromMode != storedEffectiveMode(current, err) {
		return modechange.Change{}, modechange.ErrPreflightChanged
	}
	_, err = tx.Exec(ctx, `
INSERT INTO elitea_runtime.credential_governance_changes (
    id, from_mode, to_mode, from_revision_id, to_revision_id, change_note, proposed_by, source, state,
    boot_generation, preflight_digest, preflight_summary, acknowledged_would_deny_count, expires_at)
VALUES ($1::uuid, $2, $3, $4, $5, $6, $7, 'console', 'pending', $8, $9, $10, $11, $12)`,
		id, string(in.FromMode), string(in.ToMode), in.FromRevisionID, in.ToRevisionID, in.Note, in.Proposer,
		generation, in.PreflightDigest[:], in.PreflightSummary, in.AcknowledgedWouldDeny, in.ExpiresAt.UTC())
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.ConstraintName == "credential_governance_changes_one_pending" {
		return modechange.Change{}, modechange.ErrPendingExists
	}
	if err != nil {
		return modechange.Change{}, fmt.Errorf("record a credential governance change: %w", err)
	}
	change, err := scanGovernanceChange(tx.QueryRow(ctx,
		`SELECT `+governanceChangeColumns+` FROM elitea_runtime.credential_governance_changes WHERE id = $1::uuid`, id))
	if err != nil {
		return modechange.Change{}, fmt.Errorf("read the recorded credential governance change: %w", err)
	}
	if _, err := s.appendEvent(ctx, tx, ActionGovernanceProposed, in.Proposer, change, in.ToMode, false); err != nil {
		return modechange.Change{}, err
	}
	if in.ApplyNow {
		// Off to Audit only refuses nothing and has no second person: it is
		// applied by the transaction that records it, with no confirmer.
		if change, err = s.finishTx(ctx, tx, change, "applied", "", in.Proposer, ActionGovernanceConfirmed); err != nil {
			return modechange.Change{}, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return modechange.Change{}, fmt.Errorf("commit a credential governance change: %w", err)
	}
	if in.ApplyNow {
		s.notifyApplied(ctx, change)
	}
	return change, nil
}

// storedEffectiveMode is the mode the state row names, or Enforce when none
// is readable (A2.3): the rule the service applies to the same row.
func storedEffectiveMode(state profile.ModeState, err error) profile.Mode {
	if err != nil || !state.Mode.Valid() {
		return profile.ModeEnforce
	}
	return state.Mode
}

// Decide ends a waiting request.
func (s *CredentialGovernanceChanges) Decide(ctx context.Context, decision modechange.Decision) (modechange.Change, error) {
	tx, err := s.begin(ctx)
	if err != nil {
		return modechange.Change{}, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	change, err := scanGovernanceChange(tx.QueryRow(ctx, `SELECT `+governanceChangeColumns+`
FROM elitea_runtime.credential_governance_changes WHERE id = $1::uuid FOR UPDATE`, decision.ID))
	if errors.Is(err, pgx.ErrNoRows) {
		return modechange.Change{}, modechange.ErrNotFound
	}
	if err != nil {
		return modechange.Change{}, fmt.Errorf("lock a credential governance change: %w", err)
	}
	if change.State != "pending" {
		return modechange.Change{}, modechange.ErrNotPending
	}
	if change.ExpiresAt != nil && !change.ExpiresAt.After(time.Now()) {
		return modechange.Change{}, modechange.ErrExpired
	}
	switch decision.Outcome {
	case modechange.OutcomeApplied, modechange.OutcomeDeclined:
		if change.ProposedBy == decision.Actor {
			return modechange.Change{}, modechange.ErrSamePerson
		}
	case modechange.OutcomeCancelled:
		if change.ProposedBy != decision.Actor {
			return modechange.Change{}, modechange.ErrProposerOnly
		}
	default:
		return modechange.Change{}, fmt.Errorf("unknown credential governance outcome %q", decision.Outcome)
	}
	if decision.Outcome == modechange.OutcomeApplied && change.FromMode != "" {
		// The mode must still be the one the request moves from: the service
		// read it before this transaction took the lock.
		current, err := readModeState(ctx, tx.QueryRow)
		if change.FromMode != storedEffectiveMode(current, err) {
			return modechange.Change{}, modechange.ErrPreflightChanged
		}
	}
	switch decision.Outcome {
	case modechange.OutcomeApplied:
		if _, err := tx.Exec(ctx, `UPDATE elitea_runtime.credential_governance_changes
SET preflight_digest = $2, preflight_summary = $3, acknowledged_would_deny_count = $4 WHERE id = $1::uuid`,
			change.ID, decision.PreflightDigest[:], decision.PreflightSummary, decision.AcknowledgedWouldDeny); err != nil {
			return modechange.Change{}, fmt.Errorf("record the confirmation preflight: %w", err)
		}
		if change, err = s.finishTx(ctx, tx, change, "applied", decision.Actor, decision.Actor, ActionGovernanceConfirmed); err != nil {
			return modechange.Change{}, err
		}
	case modechange.OutcomeDeclined:
		if change, err = s.finishTx(ctx, tx, change, "declined", decision.Actor, decision.Actor, ActionGovernanceDeclined); err != nil {
			return modechange.Change{}, err
		}
	case modechange.OutcomeCancelled:
		if change, err = s.finishTx(ctx, tx, change, "cancelled", "", decision.Actor, ActionGovernanceCancelled); err != nil {
			return modechange.Change{}, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return modechange.Change{}, fmt.Errorf("commit a credential governance decision: %w", err)
	}
	if decision.Outcome == modechange.OutcomeApplied {
		s.notifyApplied(ctx, change)
	}
	return change, nil
}

// finishTx ends a waiting request in one UPDATE: its audit event is appended
// first, so the row records the chain position of its own event. An applied
// request then moves the state row, whose constraint trigger accepts the move
// because the row it names is applied in this transaction. A lowering marks
// the event credential_governance_weakened. confirmedBy is the second person
// (empty for a cancel, an expiry and Off to Audit only).
func (s *CredentialGovernanceChanges) finishTx(ctx context.Context, tx pgx.Tx, change modechange.Change, state, confirmedBy, actor, action string) (modechange.Change, error) {
	weakening := state == "applied" && change.FromMode != "" && change.FromMode.Weaker(change.ToMode)
	position, err := s.appendEvent(ctx, tx, action, actor, change, change.ToMode, weakening)
	if err != nil {
		return modechange.Change{}, err
	}
	var by any
	if confirmedBy != "" {
		by = confirmedBy
	}
	if _, err := tx.Exec(ctx, `UPDATE elitea_runtime.credential_governance_changes
SET state = $2, confirmed_by = $3, decided_at = clock_timestamp(), audit_chain_position = $4 WHERE id = $1::uuid`,
		change.ID, state, by, position); err != nil {
		return modechange.Change{}, mapGovernanceChangeError(err)
	}
	if state == "applied" {
		var generation int64
		if err := tx.QueryRow(ctx, `SELECT COALESCE((SELECT boot_generation FROM elitea_runtime.credential_governance_state), 0)`).Scan(&generation); err != nil {
			return modechange.Change{}, fmt.Errorf("read the boot generation: %w", err)
		}
		if _, err := tx.Exec(ctx, `
INSERT INTO elitea_runtime.credential_governance_state (mode, policy_revision_id, version, last_change_id, boot_generation)
VALUES ($1, $2, 1, $3::uuid, $4)
ON CONFLICT (id) DO UPDATE SET
    mode = EXCLUDED.mode,
    policy_revision_id = EXCLUDED.policy_revision_id,
    version = credential_governance_state.version + 1,
    last_change_id = EXCLUDED.last_change_id,
    updated_at = clock_timestamp()`, string(change.ToMode), change.ToRevisionID, change.ID, generation); err != nil {
			return modechange.Change{}, fmt.Errorf("move the credential governance state: %w", err)
		}
	}
	return scanGovernanceChange(tx.QueryRow(ctx,
		`SELECT `+governanceChangeColumns+` FROM elitea_runtime.credential_governance_changes WHERE id = $1::uuid`, change.ID))
}

// appendEvent writes the change's audit event to the platform partition. The
// reasons are codes; the note is never in an event, only its SHA-256 and the
// row's id.
func (s *CredentialGovernanceChanges) appendEvent(ctx context.Context, tx pgx.Tx, action, actor string, change modechange.Change, to profile.Mode, weakening bool) (int64, error) {
	noteDigest := sha256.Sum256([]byte(change.Note))
	reasons := []string{"to:" + string(to), "source:" + change.Source, "note_sha256:" + hex.EncodeToString(noteDigest[:])}
	if change.FromMode != "" {
		reasons = append([]string{"from:" + string(change.FromMode)}, reasons...)
	}
	if change.PreflightSummary != "" {
		reasons = append(reasons, "preflight:"+governanceReasonPart(change.PreflightSummary))
	}
	event := securityaudit.SecurityEvent{
		Type: securityaudit.TypeConfigChanged, Action: action, Effect: securityaudit.EffectAllow,
		Reasons: reasons, PrincipalRef: actor,
		ResourceType: "credential_governance_change", ResourceID: change.ID, PolicyRevisionID: change.ToRevisionID,
	}
	if weakening {
		securityaudit.MarkControlDisabled(&event, securitysignal.ChangeCredentialGovernanceWeakened)
	}
	record, err := s.records.AppendRecord(ctx, tx, event)
	if err != nil {
		return 0, fmt.Errorf("append the credential governance audit event: %w", err)
	}
	return record.PartitionSeq, nil
}

// governanceReasonPart makes a preflight summary a valid reason part.
func governanceReasonPart(summary string) string {
	out := make([]byte, 0, len(summary))
	for _, c := range []byte(summary) {
		switch {
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9', c == '_', c == '.', c == ':', c == '-':
			out = append(out, c)
		case c == ',':
			out = append(out, '.')
		}
	}
	if len(out) > 100 {
		out = out[:100]
	}
	if len(out) == 0 {
		return "none"
	}
	return string(out)
}

func (s *CredentialGovernanceChanges) notifyApplied(ctx context.Context, change modechange.Change) {
	if s.notify == nil {
		return
	}
	state, err := readModeState(context.WithoutCancel(ctx), s.pool.QueryRow)
	if err != nil {
		return
	}
	s.notify.Notify(context.WithoutCancel(ctx), epoch.Change{Epoch: epoch.SecurityEpoch{
		Kind: epoch.KindGovernanceMode, ID: epoch.GovernanceModeID, Value: state.Version,
	}})
}

// mapGovernanceChangeError turns the table's second person CHECK into the
// refusal of the code.
func mapGovernanceChangeError(err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.ConstraintName == "credential_governance_changes_second_person" {
		return modechange.ErrSamePerson
	}
	return fmt.Errorf("write a credential governance change: %w", err)
}
