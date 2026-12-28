package plans

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"strings"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/approvals"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/slots"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/steprunner"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
)

// ApplyInput is a call to apply a plan, from a client or from the console
// (ApplyInConsole).
type ApplyInput struct {
	// Person is the caller: the `mcp` credential that calls apply_plan, or the
	// browser session of the plan page.
	Person steprunner.Person
	PlanID string
	// Reason, SignedInRecently and Via are what the step runner's gates decide
	// on for each step, as for a REST call: the reason of a dangerous or
	// critical write, the recent sign-in of a browser session, and the audit
	// `via` of a step whose credential kind does not say it.
	Reason           adminaccess.ReasonInput
	SignedInRecently func() bool
	Via              string
	// digest is the content the person of a console apply saw; the lease is given
	// only while the plan still has it. A client's apply has none: its
	// confirmation carries it.
	digest string
	// consumed is the approval of a critical plan that the lease of this apply
	// consumed (consumeApproval). Only that makes one; resumed is true when an
	// earlier lease of the same apply consumed it.
	consumed *approvals.Consumed
	resumed  bool
}

// errReceiptTaken is a step another apply started, or already finished.
var errReceiptTaken = errors.New("plans: the step has a receipt already")

// errStateMoved is a plan that another call moved while this one took its
// lease.
var errStateMoved = errors.New("plans: the plan moved")

// Apply runs a plan of the person, once. A client must hold the grant the plan
// was made under. A plan that needs a confirmation is applied by a client only
// when the store holds the confirmation of its person, for this grant and this
// content (confirm.go); the reason given there goes on every step. A critical
// plan and one with a `console_only` step are never applied by a client: only a
// browser session gets past beforeLease, and only through ApplyInConsole.
//
//  1. It takes the lease of the plan, and counts the apply against the applies
//     of the hour (once per plan: a retry after a lost lease is not another
//     apply). Two applies at once: one holds the lease, the other is refused.
//  2. It reads the standing set, the grant and the state of the steps again.
//     A difference expires the plan and the answer is ErrStale.
//  3. For each step, in order: a step with a `committed` receipt is skipped; a
//     step with a `started` receipt that no lease finished has an outcome nobody
//     knows, and the plan stops as `partially_applied` without running it. Else
//     it renews the lease, reads the settings, the standing set, the grant and
//     the step's state hash again, writes the `started` receipt, runs the step
//     through the step runner (admission, the step, the audit row), and writes
//     the `committed` or `failed` receipt.
//  4. The first failure stops the apply: `failed` when no step committed,
//     `partially_applied` when one did. Either is final.
//
// A second apply of an `applied` plan answers the first result and changes
// nothing. The answer for every other end of the apply is the plan itself, in
// its final state with its code and result: an error is returned only when the
// apply did not start or its lease was lost.
func (s *Service) Apply(ctx context.Context, in ApplyInput) (Plan, error) {
	if !s.cfg.Settings(ctx).WritesEnabled {
		return Plan{}, ErrWritesDisabled
	}
	plan, err := load(ctx, s.cfg.Pool, in.PlanID, in.Person.UserID)
	if err != nil {
		return Plan{}, err
	}
	for range 2 {
		if early, done, err := s.beforeLease(plan, in); done {
			return early, err
		}
		if plan.ConsoleApply() && !isConsole(in.Person) {
			if err := s.guardCritical(ctx, plan, in); err != nil {
				return Plan{}, err
			}
		}
		var lease string
		lease, err = s.takeLease(ctx, plan, &in)
		var refusal *ApprovalError
		if errors.As(err, &refusal) {
			return Plan{}, s.refuseApply(ctx, in, plan, refusal)
		}
		if errors.Is(err, errStateMoved) {
			if plan, err = load(ctx, s.cfg.Pool, in.PlanID, in.Person.UserID); err != nil {
				return Plan{}, err
			}
			continue
		}
		if err != nil {
			return Plan{}, err
		}
		s.raiseCriticalApplied(ctx, plan, in)
		return s.run(ctx, in, lease)
	}
	return Plan{}, ErrApplying
}

// beforeLease decides what needs no lease: the answer of a plan that ended, and
// the refusals of a plan that cannot be applied by this caller.
func (s *Service) beforeLease(plan Plan, in ApplyInput) (Plan, bool, error) {
	switch plan.State {
	case StateApplied:
		return s.finish(plan), true, nil
	case StateExpired:
		return Plan{}, true, ErrStale
	case StatePartiallyApplied, StateFailed, StateDiscarded:
		return Plan{}, true, ErrTerminal
	case StatePendingSlots:
		return Plan{}, true, ErrNotReady
	}
	if isConsole(in.Person) {
		if !plan.ConsoleApply() || in.digest == "" {
			return Plan{}, true, ErrNotConfirmable
		}
		return plan, false, nil
	}
	if !madeBy(in.Person, plan) {
		return Plan{}, true, ErrOtherClient
	}
	// A critical plan is applied by its client only on an approval, which the
	// lease consumes (guardCritical, consumeApproval).
	// A plan that needs a confirmation is checked for one under the lock of the
	// lease (takeLease).
	return plan, false, nil
}

// takeLease moves a ready plan to `applying` under a new lease, or takes over
// the lease of an applying plan whose lease ran out. The row is locked for the
// decision, so of two applies one gets it. The confirmation of the person, or
// the content they saw on the plan page, is checked under the same lock: a slot
// that is filled again in between voids it.
func (s *Service) takeLease(ctx context.Context, plan Plan, in *ApplyInput) (string, error) {
	lease := newLease()
	tx, err := s.cfg.Pool.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	var (
		state State
		due   bool
		live  bool
	)
	err = tx.QueryRow(ctx, `
		SELECT state, expires_at <= now(), COALESCE(lease_until > now(), false)
		  FROM elitea_auth.admin_plans WHERE id = $1 AND person_id = $2 FOR UPDATE`, plan.ID, plan.PersonID).Scan(&state, &due, &live)
	if err != nil {
		return "", err
	}
	if state == StateReady && !due || state == StateApplying {
		if err := s.authorizeLease(ctx, tx, plan, in, state == StateApplying); err != nil {
			return "", err
		}
	}
	switch state {
	case StateReady:
		if due {
			if _, err := tx.Exec(ctx, `
				UPDATE elitea_auth.admin_plans SET state = 'expired', outcome = 'expired', outcome_code = $2, closed_at = now()
				 WHERE id = $1`, plan.ID, CodePlanExpired); err != nil {
				return "", err
			}
			if _, err := tx.Exec(ctx, `DELETE FROM elitea_auth.admin_plan_payloads WHERE plan_id = $1`, plan.ID); err != nil {
				return "", err
			}
			if err := tx.Commit(ctx); err != nil {
				return "", err
			}
			return "", ErrStale
		}
		if err := lockTx(ctx, tx, lockApply, plan.PersonID, plan.ClientID); err != nil {
			return "", err
		}
		if err := s.checkRate(ctx, tx, plan.PersonID, plan.ClientID, s.cfg.Settings(ctx).RateLimits.AppliesPerHour, LimitApplies); err != nil {
			return "", err
		}
		if _, err := tx.Exec(ctx, `
			UPDATE elitea_auth.admin_plans
			   SET state = 'applying', lease_id = $2::uuid, lease_until = now() + make_interval(secs => $3),
			       apply_attempts = 1, apply_started_at = now()
			 WHERE id = $1`, plan.ID, lease, s.cfg.LeaseTTL.Seconds()); err != nil {
			return "", err
		}
	case StateApplying:
		if live {
			return "", ErrApplying
		}
		if _, err := tx.Exec(ctx, `
			UPDATE elitea_auth.admin_plans
			   SET lease_id = $2::uuid, lease_until = now() + make_interval(secs => $3), apply_attempts = apply_attempts + 1
			 WHERE id = $1`, plan.ID, lease, s.cfg.LeaseTTL.Seconds()); err != nil {
			return "", err
		}
	default:
		return "", errStateMoved
	}
	return lease, tx.Commit(ctx)
}

// authorizeLease decides, with the plan row locked, whether the person agreed to
// what the plan is now. For a client that is the recorded confirmation, whose
// reason the steps then carry; for the console it is the content the page showed.
func (s *Service) authorizeLease(ctx context.Context, q querier, plan Plan, in *ApplyInput, resume bool) error {
	if !isConsole(in.Person) && plan.ConsoleApply() {
		// A critical plan: the approval, consumed here, in the transaction that takes
		// the lease.
		return s.consumeApproval(ctx, q, plan, in, resume)
	}
	if !isConsole(in.Person) && !plan.NeedsConfirmation() {
		return nil
	}
	// A slot write locks the plan row before it changes the fingerprints, so what
	// is read here cannot change before the lease is taken.
	open, err := readOpen(ctx, q, plan)
	if err != nil {
		return err
	}
	if isConsole(in.Person) {
		if in.digest != open.digest {
			return ErrChanged
		}
		return nil
	}
	if open.confirmation == nil {
		return ErrConfirmationRequired
	}
	in.Reason = open.reason
	return nil
}

// run applies the plan under the lease it holds.
func (s *Service) run(ctx context.Context, in ApplyInput, lease string) (Plan, error) {
	plan, err := load(ctx, s.cfg.Pool, in.PlanID, in.Person.UserID)
	if err != nil {
		return Plan{}, err
	}
	// Everything that decides whether the plan may run is read again, now that
	// the lease is held, and before any step.
	if code, err := s.preflight(ctx, plan); err != nil {
		s.release(ctx, plan.ID, lease)
		return Plan{}, err
	} else if code != "" {
		return s.conclude(ctx, plan, lease, StateExpired, code)
	}
	steps, err := loadPayload(ctx, s.cfg.Pool, plan.ID)
	if err != nil {
		s.release(ctx, plan.ID, lease)
		return Plan{}, fmt.Errorf("read the inputs of plan %s: %w", plan.ID, err)
	}
	if len(steps) != len(plan.Steps) {
		return s.conclude(ctx, plan, lease, StateFailed, string(faults.AdminMcpPlanStepFailed))
	}
	stepCtx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	stop := s.heartbeat(stepCtx, cancel, plan.ID, lease)
	defer stop()

	byStep := map[int]Receipt{}
	results := &earlierResults{ids: map[int]string{}}
	for _, receipt := range plan.Receipts {
		byStep[receipt.Step] = receipt
		if receipt.Status == ReceiptCommitted {
			results.ids[receipt.Step] = receipt.ID
		}
	}
	// What the earlier steps made, for the steps that depend on them: read from
	// the receipts, so a step finds the object by the id the receipt holds and
	// never by looking up a name.
	stepCtx = context.WithValue(stepCtx, earlierKey{}, results)
	for i, step := range steps {
		receipt, has := byStep[i]
		switch {
		case has && receipt.Status == ReceiptCommitted:
			continue
		case has && receipt.Status == ReceiptStarted:
			// A step that started and was never finished: it may have run.
			return s.conclude(ctx, plan, lease, StatePartiallyApplied, string(faults.AdminMcpPlanOutcomeUnknown))
		case has:
			code, _, _ := strings.Cut(receipt.ErrorCode, ":")
			return s.conclude(ctx, plan, lease, StateFailed, code)
		}
		if renewed, err := s.renew(stepCtx, plan.ID, lease); err != nil || !renewed {
			// The lease is another apply's now, or cannot be told: nothing more
			// runs here, and the plan is left to whoever holds it.
			return Plan{}, ErrApplying
		}
		if state, code, err := s.beforeStep(stepCtx, plan, step); err != nil {
			s.release(ctx, plan.ID, lease)
			return Plan{}, err
		} else if code != "" {
			return s.conclude(ctx, plan, lease, state, code)
		}
		failure, err := s.runStep(stepCtx, in, plan, lease, i, step)
		if err != nil {
			return Plan{}, err
		}
		if failure != "" {
			return s.conclude(ctx, plan, lease, StateFailed, failure)
		}
	}
	return s.conclude(ctx, plan, lease, StateApplied, "")
}

// preflight is the check before the first step, with the lease held: the time
// of the plan, the person's standing set, the grant and the state of every step
// that does not depend on an earlier one. It answers the code of what changed.
func (s *Service) preflight(ctx context.Context, plan Plan) (string, error) {
	if code, err := s.changed(ctx, plan); err != nil || code != "" {
		return code, err
	}
	return s.stateChanged(ctx, plan, 0)
}

// beforeStep is the check before each step: the settings, the standing set, the
// grant and the state of the step, read now. When something changed it answers
// the code, and the state `expired`, which conclude turns into
// `partially_applied` once a step ran.
func (s *Service) beforeStep(ctx context.Context, plan Plan, step payload) (State, string, error) {
	if !s.cfg.Settings(ctx).WritesEnabled {
		return StateExpired, CodeWritesSwitchedOff, nil
	}
	if code, err := s.changed(ctx, plan); err != nil || code != "" {
		return StateExpired, code, err
	}
	changed, err := s.stepChanged(ctx, plan, step)
	if err != nil {
		return "", "", err
	}
	if changed {
		return StateExpired, CodeStaleState, nil
	}
	return "", "", nil
}

// runStep runs one step through the step runner and writes its receipts. It
// answers the registered code of a failure, "" when the step committed. An
// error is a lost lease or a store that cannot answer, and ends the apply
// without a conclusion: the lease runs out and the next apply decides, from
// the receipts.
func (s *Service) runStep(ctx context.Context, in ApplyInput, plan Plan, lease string, i int, step payload) (string, error) {
	info := plan.Steps[i]
	runner, kind, ok := s.runnerStep(in, plan, i, step)
	if !ok {
		return string(faults.AdminMcpPlanStepFailed), nil
	}
	var (
		ran      bool
		started  bool
		result   StepResult
		stepErr  error
		auditRef string
	)
	_, runErr := s.cfg.Runner.Run(ctx, in.Person, runner, func(ctx context.Context, facts steprunner.Facts) (steprunner.Outcome, error) {
		auditRef = facts.RequestID
		var value *slots.Value
		if info.Slot != nil {
			// Before the receipt: a secret that does not open is a step that did not
			// start.
			opened, err := s.openSlot(ctx, plan, i, *kind.Slot)
			if err != nil {
				return steprunner.Outcome{}, err
			}
			value = &opened
		}
		if err := s.startReceipt(ctx, plan.ID, i, lease); err != nil {
			return steprunner.Outcome{}, err
		}
		started = true
		// From here the step may change the platform: whatever happens next, the
		// receipt says that it started.
		ran = true
		if kind.Slot != nil {
			result, stepErr = kind.RunSlot(ctx, facts, step.Params, value)
		} else {
			result, stepErr = kind.Run(ctx, facts, step.Params)
		}
		if stepErr != nil {
			return steprunner.Outcome{}, stepErr
		}
		return steprunner.Outcome{Count: 1}, nil
	})
	finishCtx := context.WithoutCancel(ctx)
	switch {
	case !started && errors.Is(runErr, errReceiptTaken):
		return "", ErrApplying
	case !started:
		// Refused by the admission function, or the audit trail was down before
		// the step: nothing ran, and the registered code of the refusal ends the
		// plan.
		return refusalCode(runErr), nil
	case ran && stepErr != nil && ctx.Err() != nil:
		// The step was cut short by its context (the client went away, or the
		// lease was lost) and an error that follows a cut-off says nothing about
		// whether the step's own commit got through. The receipt stays `started`:
		// an outcome nobody knows, never `failed`, which would tell the person
		// that nothing changed and invite a second plan for the same change.
		if errors.Is(context.Cause(ctx), ErrApplying) {
			return "", ErrApplying
		}
		return string(faults.AdminMcpPlanOutcomeUnknown), nil
	case ran && stepErr != nil:
		code := stepErrorCode(stepErr)
		s.cfg.Log.ErrorContext(ctx, "a plan step failed", "plan", plan.ID, "step", i, "kind", info.Kind, "code", code,
			"error_type", fmt.Sprintf("%T", stepErr))
		receiptCode := code
		if reason := stepReasonOf(stepErr); reason != "" {
			// The receipt says which code the route refused with, so the person
			// sees why the step failed.
			receiptCode = code + ":" + reason
			if len(receiptCode) > maxReceiptCode {
				receiptCode = receiptCode[:maxReceiptCode]
			}
		}
		if err := s.finishReceipt(finishCtx, plan.ID, i, lease, ReceiptFailed, "", auditRef, receiptCode); err != nil {
			return "", err
		}
		return code, nil
	}
	// The step committed. Its receipt says so even when the audit row of the
	// step could not be written: then the apply stops after it, with that code.
	if err := s.finishReceipt(finishCtx, plan.ID, i, lease, ReceiptCommitted, result.ID, auditRef, ""); err != nil {
		return "", err
	}
	if results, ok := ctx.Value(earlierKey{}).(*earlierResults); ok {
		results.ids[i] = result.ID
	}
	if runErr != nil {
		return refusalCode(runErr), nil
	}
	return "", nil
}

// runnerStep is one step of the plan as the step runner takes it. ok is false for
// a kind or an entry this build does not have.
func (s *Service) runnerStep(in ApplyInput, plan Plan, i int, step payload) (steprunner.Step, Kind, bool) {
	info := plan.Steps[i]
	kind, known := s.cfg.Kinds.lookup(info.Kind)
	entries, listed := entriesOf(info)
	if !known || !listed || info.Slot != nil && kind.Slot == nil {
		return steprunner.Step{}, Kind{}, false
	}
	ref := &steprunner.PlanRef{ID: plan.ID, Op: steprunner.OpStep, Index: i, Kind: info.Kind}
	if plan.Level == LevelCritical && isConsole(in.Person) {
		ref.CriticalApply = audit.CriticalApplyConsole
	}
	if in.consumed.Valid() {
		ref.ApprovalID, ref.CriticalApply = in.consumed.ID(), audit.CriticalApplyClient
	}
	runner := steprunner.Step{
		Tool: plan.Tool, View: info.Kind, Route: entries[0].Pattern, Method: entries[0].Method, Entries: entries,
		Reason: in.Reason, SignedInRecently: in.SignedInRecently, Via: in.Via, Ref: ref, Approval: in.consumed,
	}
	if kind.Classify != nil {
		runner.Classify = kind.Classify(step.Params)
	}
	if kind.Project != nil {
		runner.ProjectID = kind.Project(step.Params)
	}
	return runner, kind, true
}

// refusalCode is the registered code of an error of the step runner.
func refusalCode(err error) string {
	var refused *steprunner.Refused
	if errors.As(err, &refused) {
		return refused.Code
	}
	return string(faults.AdminMcpPlanStepFailed)
}

// stepErrorCode is the registered code a step's error carries, never its text.
func stepErrorCode(err error) string {
	var coded *faults.Error
	if errors.As(err, &coded) {
		return string(coded.Code())
	}
	var status interface{ HTTPStatus() int }
	if errors.As(err, &status) && status.HTTPStatus() == http.StatusForbidden {
		return string(faults.AdminPermissionNotHeld)
	}
	return string(faults.AdminMcpPlanStepFailed)
}

// stepReasonOf is the route's own code for a refusal that failed a step, when
// the error carries one: a plain code, never the text of an answer.
func stepReasonOf(err error) string {
	var carrier interface{ RouteReason() string }
	if errors.As(err, &carrier) {
		return carrier.RouteReason()
	}
	return ""
}

func entriesOf(info StepInfo) ([]adminaccess.Action, bool) {
	entries := make([]adminaccess.Action, 0, len(info.Entries))
	for _, ref := range info.Entries {
		entry, ok := adminaccess.ActionTable().Lookup(ref.Method, ref.Pattern, ref.Name)
		if !ok {
			return nil, false
		}
		entries = append(entries, entry)
	}
	return entries, len(entries) > 0
}

// startReceipt writes the `started` receipt of a step under the lease. The
// primary key admits one per step, and the lease must still be the caller's, so
// two applies cannot both start a step.
func (s *Service) startReceipt(ctx context.Context, id string, step int, lease string) error {
	tag, err := s.cfg.Pool.Exec(ctx, `
		INSERT INTO elitea_auth.admin_plan_receipts (plan_id, step_index, status, lease_id)
		SELECT p.id, $2, 'started', p.lease_id FROM elitea_auth.admin_plans AS p
		 WHERE p.id = $1 AND p.lease_id = $3::uuid AND p.state = 'applying'
		ON CONFLICT (plan_id, step_index) DO NOTHING`, id, step, lease)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return errReceiptTaken
	}
	return nil
}

// finishReceipt completes the receipt that the same lease started, while that
// lease is still the plan's. A server that lost its lease while the step ran
// leaves the receipt `started`: whoever took the plan over has read it as an
// outcome nobody knows, and the record must say the same.
func (s *Service) finishReceipt(ctx context.Context, id string, step int, lease, status, createdID, auditRef, code string) error {
	tx, err := s.cfg.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	tag, err := tx.Exec(ctx, `
		UPDATE elitea_auth.admin_plan_receipts AS r
		   SET status = $4, created_id = $5, audit_ref = $6, error_code = $7, finished_at = now()
		  FROM elitea_auth.admin_plans AS p
		 WHERE r.plan_id = $1 AND r.step_index = $2 AND r.lease_id = $3::uuid AND r.status = 'started'
		   AND p.id = r.plan_id AND p.lease_id = $3::uuid AND p.state = 'applying'`,
		id, step, lease, status, truncate(createdID, 128), truncate(auditRef, 64), truncate(code, 128))
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrApplying
	}
	if status == ReceiptCommitted {
		// The setting has the secret: the staged one ends with the receipt.
		if _, err := tx.Exec(ctx, promoteSQL, id, step); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

// release gives the lease up without ending the plan, so the next apply takes
// it at once: a store that could not answer is no reason to hold the plan for a
// lease's time. Best effort: a lease that cannot be given up runs out.
func (s *Service) release(ctx context.Context, id, lease string) {
	_, _ = s.cfg.Pool.Exec(context.WithoutCancel(ctx), `
		UPDATE elitea_auth.admin_plans SET lease_until = now()
		 WHERE id = $1 AND lease_id = $2::uuid AND state = 'applying'`, id, lease)
}

// heartbeat renews the lease while a step runs, so that a slow step (an outside
// system, a probe) does not lose it. When the lease is another apply's, the
// step's context is cancelled. The returned function stops it.
func (s *Service) heartbeat(ctx context.Context, cancel context.CancelCauseFunc, id, lease string) func() {
	done := make(chan struct{})
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		ticker := time.NewTicker(s.cfg.LeaseTTL / 3)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-ctx.Done():
				return
			case <-ticker.C:
				renewed, err := s.renew(ctx, id, lease)
				if err == nil && !renewed {
					cancel(ErrApplying)
					return
				}
			}
		}
	}()
	return func() { close(done); <-stopped }
}

// conclude ends the apply: it records the state, the code and the result, and
// deletes the payload, under the lease. A lease that is not the caller's any
// more leaves the plan as it is.
func (s *Service) conclude(ctx context.Context, plan Plan, lease string, state State, code string) (Plan, error) {
	ctx = context.WithoutCancel(ctx)
	tx, err := s.cfg.Pool.Begin(ctx)
	if err != nil {
		return Plan{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	list, err := receipts(ctx, tx, plan.ID)
	if err != nil {
		return Plan{}, err
	}
	state = endState(state, list)
	result := resultOf(plan, state, code, list)
	tag, err := tx.Exec(ctx, `
		UPDATE elitea_auth.admin_plans
		   SET state = $3, outcome = $3, outcome_code = NULLIF($4, ''), result = $5, closed_at = now(),
		       lease_id = NULL, lease_until = NULL
		 WHERE id = $1 AND lease_id = $2::uuid AND state = 'applying'`, plan.ID, lease, string(state), code, resultJSON(result))
	if err != nil {
		return Plan{}, err
	}
	if tag.RowsAffected() != 1 {
		return Plan{}, ErrApplying
	}
	if _, err := tx.Exec(ctx, `DELETE FROM elitea_auth.admin_plan_payloads WHERE plan_id = $1`, plan.ID); err != nil {
		return Plan{}, err
	}
	final, err := load(ctx, tx, plan.ID, plan.PersonID)
	if err != nil {
		return Plan{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Plan{}, err
	}
	if final.hasSlots() {
		s.writeSlotRows(ctx)
	}
	return s.finish(final), nil
}

// endState is the state an apply ends in. `expired` is for a plan that was
// stopped before anything started; a failure with a step that committed or that
// may have run is `partially_applied`, and one with none is `failed`.
func endState(state State, list []Receipt) State {
	ran := false
	for _, receipt := range list {
		ran = ran || receipt.Status == ReceiptCommitted || receipt.Status == ReceiptStarted
	}
	switch state {
	case StateApplied:
		return StateApplied
	case StateExpired:
		if len(list) == 0 {
			return StateExpired
		}
		fallthrough
	case StatePartiallyApplied, StateFailed:
		if ran {
			return StatePartiallyApplied
		}
		return StateFailed
	}
	return state
}

// StepStatus is what a receipt says about its step. A step that started and has
// no end may have run.
func StepStatus(receipt string) string {
	switch receipt {
	case ReceiptCommitted:
		return StepCommitted
	case ReceiptFailed:
		return StepFailed
	}
	return StepUnknown
}

// resultOf is what the apply answers, from the receipts: every step, with what
// it did.
func resultOf(plan Plan, state State, code string, list []Receipt) Result {
	byStep := map[int]Receipt{}
	for _, receipt := range list {
		byStep[receipt.Step] = receipt
	}
	result := Result{State: state, Code: code, Steps: make([]StepOutcome, 0, len(plan.Steps))}
	for _, step := range plan.Steps {
		outcome := StepOutcome{Index: step.Index, Kind: step.Kind, Status: StepNotRun}
		if receipt, ok := byStep[step.Index]; ok {
			outcome.Status = StepStatus(receipt.Status)
			if receipt.Status == ReceiptCommitted {
				outcome.ID = receipt.ID
			}
		}
		result.Steps = append(result.Steps, outcome)
	}
	return result
}

type earlierKey struct{}

// earlierResults are the ids that the committed steps of the plan made, by step
// index. The steps of one apply run one after the other, so it needs no lock.
type earlierResults struct{ ids map[int]string }

// EarlierResult is what the committed step with this index made (the id its
// receipt holds), for a step that depends on it. ok is false when that step did
// not commit, which a step answers as a plan that is no longer what it was.
func EarlierResult(ctx context.Context, step int) (string, bool) {
	results, ok := ctx.Value(earlierKey{}).(*earlierResults)
	if !ok {
		return "", false
	}
	id, found := results.ids[step]
	return id, found && id != ""
}

// WithEarlierResults is the context a step runs with when the committed steps
// before it made these ids (by step index). The service builds it from the
// receipts; a test of a step kind uses it to run the step on its own.
func WithEarlierResults(ctx context.Context, ids map[int]string) context.Context {
	return context.WithValue(ctx, earlierKey{}, &earlierResults{ids: maps.Clone(ids)})
}

// maxReceiptCode is the length the receipt's error_code column allows.
const maxReceiptCode = 128
