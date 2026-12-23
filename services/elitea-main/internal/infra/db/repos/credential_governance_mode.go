package repos

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/credentialbroker/epoch"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/credentialgovernance/profile"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
)

// modeBootActor is the proposer of a change boot applies: the operator who
// holds the deployment configuration. It is not a person's id.
const modeBootActor = "boot"

// modeStateLockKey is the advisory lock that serialises the boot reconcile of
// replicas that start together (two transactions of the same plan would both
// pass the version check otherwise).
const modeStateLockKey int64 = 0x4332_0404

// CredentialGovernanceModeStore is the PostgreSQL profile.ModeBootStore: the
// stored runtime mode of credential governance (ADR-0039 Amendment 2, A2.3).
//
// With the flag off nothing constructs it, so no mode row is read or written.
type CredentialGovernanceModeStore struct {
	pool     *pgxpool.Pool
	appender securityaudit.Appender
	notify   epoch.Notifier
}

// NewCredentialGovernanceModeStore builds the store. appender writes the
// audit event of each boot change in its transaction; notify, when set, is
// told after commit so that other replicas read the mode again.
func NewCredentialGovernanceModeStore(pool *pgxpool.Pool, appender securityaudit.Appender, notify epoch.Notifier) (*CredentialGovernanceModeStore, error) {
	if pool == nil {
		return nil, errors.New("credential governance mode database is required")
	}
	if appender == nil {
		return nil, errors.New("credential governance mode security audit appender is required")
	}
	return &CredentialGovernanceModeStore{pool: pool, appender: appender, notify: notify}, nil
}

var (
	_ profile.ModeBootStore = (*CredentialGovernanceModeStore)(nil)
	_ profile.ModeSource    = (*CredentialGovernanceModeStore)(nil)
)

// ReadModeState reads the one state row. profile.ErrNoModeState when there is
// none.
func (s *CredentialGovernanceModeStore) ReadModeState(ctx context.Context) (profile.ModeState, error) {
	return readModeState(ctx, s.pool.QueryRow)
}

type rowQuery func(ctx context.Context, sql string, args ...any) pgx.Row

func readModeState(ctx context.Context, query rowQuery) (profile.ModeState, error) {
	var (
		state profile.ModeState
		mode  string
	)
	err := query(ctx, `
SELECT mode, policy_revision_id, version, last_change_id::text, boot_generation
FROM elitea_runtime.credential_governance_state`).Scan(
		&mode, &state.PolicyRevisionID, &state.Version, &state.LastChangeID, &state.BootGeneration)
	if errors.Is(err, pgx.ErrNoRows) {
		return profile.ModeState{}, profile.ErrNoModeState
	}
	if err != nil {
		return profile.ModeState{}, fmt.Errorf("read credential governance mode state: %w", err)
	}
	// An unknown value is passed on as it is: the cached reader reads it as
	// Enforce and reports it.
	state.Mode = profile.Mode(mode)
	return state, nil
}

// ModeHistory answers whether any history row exists and the highest boot
// generation the rows record.
func (s *CredentialGovernanceModeStore) ModeHistory(ctx context.Context) (bool, int64, error) {
	var (
		count      int64
		generation int64
	)
	if err := s.pool.QueryRow(ctx, `
SELECT count(*), COALESCE(max(boot_generation), 0)
FROM elitea_runtime.credential_governance_changes`).Scan(&count, &generation); err != nil {
		return false, 0, fmt.Errorf("read credential governance history: %w", err)
	}
	return count > 0, generation, nil
}

// ApplyBoot writes plan in one transaction: one applied history row and one
// audit event per step, then the state row. The state row's trigger refuses a
// move that no applied history row of this transaction backs.
func (s *CredentialGovernanceModeStore) ApplyBoot(ctx context.Context, plan profile.BootPlan) (profile.ModeState, error) {
	if !plan.Changes() {
		return profile.ModeState{}, errors.New("credential governance boot plan has no step")
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return profile.ModeState{}, fmt.Errorf("begin credential governance boot change: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, modeStateLockKey); err != nil {
		return profile.ModeState{}, fmt.Errorf("lock credential governance mode state: %w", err)
	}
	current, err := readModeState(ctx, tx.QueryRow)
	switch {
	case errors.Is(err, profile.ErrNoModeState):
		current = profile.ModeState{}
	case err != nil:
		return profile.ModeState{}, err
	}
	if current.Version != plan.ExpectedVersion {
		return profile.ModeState{}, profile.ErrModeStateMoved
	}
	var lastID string
	for _, step := range plan.Steps {
		if lastID, err = s.writeBootStep(ctx, tx, step); err != nil {
			return profile.ModeState{}, err
		}
	}
	last := plan.Steps[len(plan.Steps)-1]
	var state profile.ModeState
	var mode string
	if err := tx.QueryRow(ctx, `
INSERT INTO elitea_runtime.credential_governance_state
    (mode, policy_revision_id, version, last_change_id, boot_generation)
VALUES ($1, $2, 1, $3::uuid, $4)
ON CONFLICT (id) DO UPDATE SET
    mode = EXCLUDED.mode,
    policy_revision_id = EXCLUDED.policy_revision_id,
    version = credential_governance_state.version + 1,
    last_change_id = EXCLUDED.last_change_id,
    boot_generation = EXCLUDED.boot_generation,
    updated_at = clock_timestamp()
RETURNING mode, policy_revision_id, version, last_change_id::text, boot_generation`,
		string(last.ToMode), last.ToRevisionID, lastID, plan.Generation,
	).Scan(&mode, &state.PolicyRevisionID, &state.Version, &state.LastChangeID, &state.BootGeneration); err != nil {
		return profile.ModeState{}, fmt.Errorf("write credential governance mode state: %w", err)
	}
	state.Mode = profile.Mode(mode)
	if err := tx.Commit(ctx); err != nil {
		return profile.ModeState{}, fmt.Errorf("commit credential governance boot change: %w", err)
	}
	if s.notify != nil {
		s.notify.Notify(ctx, epoch.Change{Epoch: epoch.SecurityEpoch{
			Kind: epoch.KindGovernanceMode, ID: epoch.GovernanceModeID, Value: state.Version,
		}})
	}
	return state, nil
}

// writeBootStep inserts one applied history row and appends its audit event,
// in tx. It answers the new row's id.
func (s *CredentialGovernanceModeStore) writeBootStep(ctx context.Context, tx pgx.Tx, step profile.BootStep) (string, error) {
	id := uuid.NewString()
	var fromMode, fromRevision any
	if !step.Seed() {
		fromMode, fromRevision = string(step.FromMode), step.FromRevisionID
	}
	if _, err := tx.Exec(ctx, `
INSERT INTO elitea_runtime.credential_governance_changes (
    id, from_mode, to_mode, from_revision_id, to_revision_id, change_note,
    proposed_by, source, state, boot_generation, decided_at)
VALUES ($1::uuid, $2, $3, $4, $5, $6, $7, 'boot', 'applied', $8, clock_timestamp())`,
		id, fromMode, string(step.ToMode), fromRevision, step.ToRevisionID,
		profile.BootChangeNote, modeBootActor, step.BootGeneration,
	); err != nil {
		return "", fmt.Errorf("write credential governance history: %w", err)
	}
	noteDigest := sha256.Sum256([]byte(profile.BootChangeNote))
	reasons := []string{"to:" + string(step.ToMode), "source:boot", "note_sha256:" + hex.EncodeToString(noteDigest[:])}
	if !step.Seed() {
		reasons = append([]string{"from:" + string(step.FromMode)}, reasons...)
	}
	event := securityaudit.SecurityEvent{
		Type:             securityaudit.TypeConfigChanged,
		Action:           ActionGovernanceConfirmed,
		Effect:           securityaudit.EffectAllow,
		Reasons:          reasons,
		PrincipalRef:     modeBootActor,
		ResourceType:     "credential_governance_change",
		ResourceID:       id,
		PolicyRevisionID: step.ToRevisionID,
	}
	// A boot that lowers the mode weakens a control as much as a console
	// change does: the same platform.control_disabled signal, in this
	// transaction.
	if step.Weakens() {
		securityaudit.MarkControlDisabled(&event, changeCredentialGovernanceWeakened)
	}
	if err := s.appender.Append(ctx, tx, event); err != nil {
		return "", fmt.Errorf("append credential governance audit event: %w", err)
	}
	return id, nil
}

// changeCredentialGovernanceWeakened is
// securitysignal.ChangeCredentialGovernanceWeakened, the change kind of
// platform.control_disabled for a lowered mode (ADR-0039 A2.6). This package
// cannot import securitysignal (it is reachable from the internal
// listeners); a test keeps the two equal.
const changeCredentialGovernanceWeakened = "credential_governance_weakened"
