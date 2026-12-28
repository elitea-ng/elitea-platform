package plans

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/accesssignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/slots"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/steprunner"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/consoleaddr"
)

// Config wires a Service.
type Config struct {
	Pool *pgxpool.Pool
	// Resolver resolves the standing administration set of a person.
	Resolver auth.PermissionResolver
	// Grants reads the hash of the grant a plan was made under.
	Grants GrantReader
	// Runner runs each step, so each step passes the admission function and
	// writes its audit row.
	Runner *steprunner.Runner
	// Kinds are the step kinds the plan tools use.
	Kinds *Kinds
	// Settings reads the section now; nil is agenticadmin.Settings. Absence is
	// off.
	Settings func(ctx context.Context) agenticadmin.State
	// Slots seals the secrets that wait for a step. Nil refuses a plan that needs
	// one.
	Slots *slots.Vault
	// ConsoleURL answers the page of a plan in the console.
	ConsoleURL func(planID string) string
	// SlotURL answers the page of a slot in the console.
	SlotURL func(planID string, step int) string
	// Signal raises a security signal; nil is accesssignal.Emit.
	Signal func(ctx context.Context, refusal accesssignal.Refusal)
	Log    *slog.Logger
	// LeaseTTL is how long a lease holds without renewal; zero is LeaseTTL.
	LeaseTTL time.Duration
	// FingerprintKey keys the fingerprint of a plan, which the record keeps. Every
	// server of a deployment must hold the same key, or two servers would not
	// find each other's plan for the same input. Empty is a random key of this
	// process: the idempotency then holds per server only, and nothing weaker is
	// ever stored.
	FingerprintKey []byte
}

// Service is the plan store with its rules.
type Service struct{ cfg Config }

// NewService builds the service. A service that lacks what a rule needs is
// refused: a missing resolver or grant reader would read as "nothing changed".
func NewService(cfg Config) (*Service, error) {
	switch {
	case cfg.Pool == nil:
		return nil, errors.New("plans: no database")
	case cfg.Resolver == nil || cfg.Grants == nil:
		return nil, errors.New("plans: no resolver or no grant reader to check a plan against")
	case cfg.Runner == nil:
		return nil, errors.New("plans: no step runner")
	}
	if cfg.Kinds == nil {
		cfg.Kinds = &Kinds{byName: map[string]Kind{}}
	}
	if cfg.Settings == nil {
		cfg.Settings = agenticadmin.Settings
	}
	if cfg.ConsoleURL == nil {
		cfg.ConsoleURL = func(id string) string { return consoleaddr.UIPath("/plans/" + id) }
	}
	if cfg.SlotURL == nil {
		cfg.SlotURL = func(id string, step int) string { return cfg.ConsoleURL(id) + "/slots/" + strconv.Itoa(step) }
	}
	if cfg.Signal == nil {
		cfg.Signal = accesssignal.Emit
	}
	if cfg.Log == nil {
		cfg.Log = slog.Default()
	}
	if cfg.LeaseTTL <= 0 {
		cfg.LeaseTTL = LeaseTTL
	}
	if len(cfg.FingerprintKey) == 0 {
		cfg.FingerprintKey = make([]byte, 32)
		if _, err := rand.Read(cfg.FingerprintKey); err != nil {
			return nil, fmt.Errorf("plans: make a fingerprint key: %w", err)
		}
	}
	return &Service{cfg: cfg}, nil
}

func (s *Service) finish(plan Plan) Plan {
	plan.ConsoleURL = s.cfg.ConsoleURL(plan.ID)
	for i := range plan.Slots {
		plan.Slots[i].URL = s.cfg.SlotURL(plan.ID, plan.Slots[i].Step)
	}
	return plan
}

// clientKind is a credential of an external client or of the assistant, as
// against the console's own (a browser session, a form, a sealed session).
func clientKind(kind auth.CredentialKind) bool {
	return kind == auth.CredentialKindMCP || kind == auth.CredentialKindRun
}

// Show answers a plan of the person, and expires it first when it ran out of
// time or when who the person is, the grant or the state it rests on is no
// longer as when the plan was made: the answer is then the expired plan. A plan
// that is being applied is shown as it stands.
func (s *Service) Show(ctx context.Context, person steprunner.Person, id string) (Plan, error) {
	plan, err := load(ctx, s.cfg.Pool, id, person.UserID)
	if err != nil {
		return Plan{}, err
	}
	if plan.State == StatePendingSlots || plan.State == StateReady {
		if _, err := s.revalidate(ctx, plan, true); err != nil && !errors.Is(err, ErrStale) {
			return Plan{}, err
		}
		if plan, err = load(ctx, s.cfg.Pool, id, person.UserID); err != nil {
			return Plan{}, err
		}
	}
	if plan.State.Open() {
		recorded := plan.Diff
		if err := loadOpen(ctx, s.cfg.Pool, &plan); err != nil {
			return Plan{}, err
		}
		// The open form of the diff holds names and addresses. The page of the
		// person (a browser session or the answer of a form) reads it; a client
		// reads it only when it may be shown personal data, by the decision of the
		// read tools, and otherwise the recorded form.
		if clientKind(person.Kind) &&
			adminaccess.DecidePersonalData(person.Scopes, s.cfg.Settings(ctx).PersonalDataExternal) != adminaccess.PersonalDataShown {
			plan.Diff = recorded
		}
		if plan.State == StateReady && plan.Level == LevelCritical && auth.CredentialKind(plan.CredentialKind) == auth.CredentialKindMCP {
			state, err := s.approvalState(ctx, plan)
			if err != nil {
				return Plan{}, err
			}
			plan.Approval = state
		}
	}
	return s.finish(plan), nil
}

// revalidate checks an open plan against the world: its time, the person's
// standing set, the grant and, when states is true, the state of every step
// that does not depend on an earlier one. A difference expires the plan (its
// payload goes with it) and answers ErrStale. This check is the invalidation of
// a role change, a suspension or a revoked grant; it is complete on its own.
func (s *Service) revalidate(ctx context.Context, plan Plan, states bool) (string, error) {
	if plan.due && plan.State != StateApplying {
		return CodePlanExpired, s.expire(ctx, plan, CodePlanExpired)
	}
	if code, err := s.changed(ctx, plan); err != nil || code != "" {
		if err != nil {
			return "", err
		}
		return code, s.expire(ctx, plan, code)
	}
	if states {
		code, err := s.stateChanged(ctx, plan, 0)
		if err != nil || code != "" {
			if err != nil {
				return "", err
			}
			return code, s.expire(ctx, plan, code)
		}
	}
	return "", nil
}

// changed answers the code of what changed in who the person is or in the
// grant, "" when neither did. It reads both hashes again, from the live data.
func (s *Service) changed(ctx context.Context, plan Plan) (string, error) {
	person := plan.personOf()
	standing, err := s.standing(ctx, person)
	if err != nil {
		return "", err
	}
	if standing != plan.StandingHash {
		return CodeStaleStandingSet, nil
	}
	grant, err := s.grant(ctx, person)
	if err != nil {
		return "", err
	}
	if grant != plan.GrantHash {
		return CodeStaleGrant, nil
	}
	return "", nil
}

// stateChanged compares the state hash of every step from index `from` with the
// live state. A step that depends on an earlier one is not compared before the
// apply reaches it.
func (s *Service) stateChanged(ctx context.Context, plan Plan, from int) (string, error) {
	steps, err := loadPayload(ctx, s.cfg.Pool, plan.ID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	for _, step := range steps {
		if step.Index < from || step.DependsOnEarlier {
			continue
		}
		changed, err := s.stepChanged(ctx, plan, step)
		if err != nil || changed {
			if err != nil {
				return "", err
			}
			return CodeStaleState, nil
		}
	}
	return "", nil
}

func (s *Service) stepChanged(ctx context.Context, plan Plan, step payload) (bool, error) {
	if step.Index < 0 || step.Index >= len(plan.Steps) {
		return false, fmt.Errorf("plan %s: payload step %d is outside the plan", plan.ID, step.Index)
	}
	kind, ok := s.cfg.Kinds.lookup(plan.Steps[step.Index].Kind)
	if !ok {
		// A kind this build does not have (after a downgrade) cannot be checked
		// and cannot be run: the plan is stale.
		return true, nil
	}
	hash, err := kind.State(ctx, step.Params)
	if err != nil {
		return false, fmt.Errorf("read the state of step %d of plan %s: %w", step.Index, plan.ID, err)
	}
	return hash != step.StateHash, nil
}

// expire closes an open plan that has not started to apply as expired, and
// deletes its payload, in one transaction. A plan that is already closed, or
// that another call took into an apply, is left as it is.
func (s *Service) expire(ctx context.Context, plan Plan, code string) error {
	_, err := s.cfg.Pool.Exec(ctx, `
		WITH expired AS (
		    UPDATE elitea_auth.admin_plans
		       SET state = 'expired', outcome = 'expired', outcome_code = $2, closed_at = now()
		     WHERE id = $1 AND state IN ('pending_slots', 'ready')
		    RETURNING id
		)
		DELETE FROM elitea_auth.admin_plan_payloads d USING expired WHERE d.plan_id = expired.id`, plan.ID, code)
	if err == nil && plan.hasSlots() {
		s.writeSlotRows(ctx)
	}
	return err
}

// Discard ends a plan that has not started to apply, and deletes its payload.
// Discarding a discarded plan answers it again; a plan that ended otherwise
// cannot be discarded; a plan that is being applied cannot either. It works with
// `writes_enabled` off too: it only deletes.
func (s *Service) Discard(ctx context.Context, person steprunner.Person, id string) (Plan, error) {
	// The run of the console assistant never ends a plan: its person does, on
	// the plan page, in a browser session.
	if person.Kind == auth.CredentialKindRun {
		return Plan{}, ErrNotConfirmable
	}
	tx, err := s.cfg.Pool.Begin(ctx)
	if err != nil {
		return Plan{}, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	var state State
	err = tx.QueryRow(ctx, `SELECT state FROM elitea_auth.admin_plans WHERE id = $1 AND person_id = $2 FOR UPDATE`, id, person.UserID).Scan(&state)
	if errors.Is(err, pgx.ErrNoRows) {
		return Plan{}, ErrNotFound
	}
	if err != nil {
		return Plan{}, err
	}
	switch state {
	case StatePendingSlots, StateReady:
		if _, err := tx.Exec(ctx, `
			UPDATE elitea_auth.admin_plans SET state = 'discarded', outcome = 'discarded', outcome_code = $2, closed_at = now()
			 WHERE id = $1`, id, CodeDiscarded); err != nil {
			return Plan{}, err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM elitea_auth.admin_plan_payloads WHERE plan_id = $1`, id); err != nil {
			return Plan{}, err
		}
	case StateDiscarded:
	case StateApplying:
		return Plan{}, ErrApplying
	default:
		return Plan{}, ErrTerminal
	}
	plan, err := load(ctx, tx, id, person.UserID)
	if err != nil {
		return Plan{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Plan{}, err
	}
	if plan.hasSlots() {
		s.writeSlotRows(ctx)
	}
	return s.finish(plan), nil
}

// leaseSQL renews the lease of an apply. It answers a row only while the lease
// is still the caller's: a lease that another apply took over is lost.
const renewSQL = `
	UPDATE elitea_auth.admin_plans SET lease_until = now() + make_interval(secs => $3)
	 WHERE id = $1 AND lease_id = $2::uuid AND state = 'applying'`

func (s *Service) renew(ctx context.Context, id, lease string) (bool, error) {
	tag, err := s.cfg.Pool.Exec(ctx, renewSQL, id, lease, s.cfg.LeaseTTL.Seconds())
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

// ExpireOnSwitchOff is the kill-switch subscriber of agenticadmin (story F.5):
// `enabled` off expires every open plan, and deletes their payloads. It is a
// cleanup, never the only guard: every apply reads the settings again.
func ExpireOnSwitchOff(pool *pgxpool.Pool, log *slog.Logger) agenticadmin.Hook {
	return func(ctx context.Context, narrowing agenticadmin.Narrowing) error {
		if pool == nil || !narrowing.EnabledOff {
			return nil
		}
		expired, err := ExpireOpen(ctx, pool, CodeKillSwitch)
		if err != nil {
			return fmt.Errorf("expire the open plans: %w", err)
		}
		if log != nil {
			log.InfoContext(ctx, "agentic administration was switched off; its open plans are expired", "plans", expired)
		}
		return nil
	}
}

// ExpireOnSwitchOn is the EnableHook that expires what a failed switch-off left,
// inside the save that turns the surface on, so that no plan of before a
// switch-off works again.
func ExpireOnSwitchOn(ctx context.Context, tx pgx.Tx) error {
	_, err := ExpireOpen(ctx, tx, CodeKillSwitch)
	return err
}

// newLease makes a lease id.
func newLease() string { return uuid.NewString() }

// resultJSON is the stored answer of an apply.
func resultJSON(r Result) []byte {
	encoded, _ := json.Marshal(r)
	return encoded
}
