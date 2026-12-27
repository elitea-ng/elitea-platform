package plans

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/accesssignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/steprunner"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

// The confirmation of a plan and the apply from the console (ADR-0064 section 5,
// "Confirmation"; story M1.2, issue 3821).
//
// A client never says that its person agreed: the store reads the confirmation
// it recorded. The record names the plan, the grant the plan was made under and
// the digest of what the person saw, and it is read again under the lock that
// takes the apply lease. It is deleted with the payload of the plan.

// ReasonNameMismatch is the reason of access.agent_admin_refused for a typed name
// that is not the target's.
const ReasonNameMismatch = "confirmation_name_mismatch"

// digestSQL is the digest of what a person confirms, computed by the database
// from the rows it guards, so the page, the confirmation and the lease compare
// one value. The text of a jsonb value is canonical and holds no raw control
// character, so the separator cannot appear in a part.
const digestSQL = `encode(sha256(convert_to(concat_ws(chr(31), p.id, p.level, p.console_only::text, p.steps::text, p.fingerprints::text,
	d.steps::text, d.diff::text, to_jsonb(d.target_name)::text, d.people_reached::text, d.projects_reached::text), 'UTF8')), 'hex')`

// openPlan is what goes with the payload of an open plan.
type openPlan struct {
	diff         []byte
	target       Target
	digest       string
	confirmation *Confirmation
	reason       adminaccess.ReasonInput
}

// readOpen reads the open part of a plan. A confirmation is answered only when
// it was given for the plan's own grant, on the content the plan has now, by a
// method that counts for its level.
func readOpen(ctx context.Context, q querier, plan Plan) (openPlan, error) {
	var (
		open                       openPlan
		method, reasonCode, reason *string
		confirmed                  *time.Time
	)
	err := q.QueryRow(ctx, `
		SELECT d.diff, d.target_name, d.people_reached, d.projects_reached, `+digestSQL+`,
		       c.method, c.confirmed_at, c.reason_code, c.reason
		  FROM elitea_auth.admin_plans AS p
		  JOIN elitea_auth.admin_plan_payloads AS d ON d.plan_id = p.id
		  LEFT JOIN elitea_auth.admin_plan_confirmations AS c
		         ON c.plan_id = p.id AND c.person_id = p.person_id AND c.client_id = p.client_id AND c.token_id = p.token_id
		        AND c.plan_digest = `+digestSQL+`
		 WHERE p.id = $1`, plan.ID).Scan(&open.diff, &open.target.Name, &open.target.People, &open.target.Projects, &open.digest,
		&method, &confirmed, &reasonCode, &reason)
	if err != nil || method == nil {
		return open, err
	}
	confirmation := Confirmation{}
	confirmation.Method, confirmation.At = ConfirmationMethod(*method), *confirmed
	if !plan.confirmableBy(confirmation.Method) {
		return open, nil
	}
	open.confirmation = &confirmation
	open.reason = adminaccess.ReasonInput{Code: *reasonCode, Text: *reason}
	return open, nil
}

// loadOpen puts the open part on the plan. A plan with no payload has none.
func loadOpen(ctx context.Context, q querier, plan *Plan) error {
	open, err := readOpen(ctx, q, *plan)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	plan.Diff, plan.Target, plan.Digest, plan.Confirmation = open.diff, open.target, open.digest, open.confirmation
	plan.Slots, err = slotStates(ctx, q, *plan)
	return err
}

// confirmableBy reports whether a confirmation of the method counts for the
// plan. A form is answered by the client, so it never counts for a plan that
// grants access or adds an outside endpoint, and nothing recorded counts for a
// plan that only the console applies.
func (p Plan) confirmableBy(method ConfirmationMethod) bool {
	switch method {
	case ConfirmedOnPage:
		return p.NeedsConfirmation()
	case ConfirmedInForm:
		return p.NeedsConfirmation() && p.Level == LevelDangerous
	}
	return false
}

// ConfirmInput is a person's confirmation of a plan.
type ConfirmInput struct {
	// Person is the browser session on the plan page, or the client that brought
	// the answer of a form.
	Person steprunner.Person
	PlanID string
	Method ConfirmationMethod
	// Digest is the content the person saw.
	Digest string
	// TypedName is what the person typed for the target.
	TypedName string
	Reason    adminaccess.ReasonInput
}

// Confirm records the confirmation of a plan and changes nothing else: the
// client applies the plan with its next call. The typed name is compared here,
// and a wrong one raises access.agent_admin_refused. A person who could not do
// the steps themselves now (an elevation, a permission that is gone) is refused
// by the gates of the steps.
func (s *Service) Confirm(ctx context.Context, in ConfirmInput) (Plan, error) {
	plan, err := s.confirmable(ctx, in.Person, in.PlanID, in.Digest)
	if err != nil {
		return Plan{}, err
	}
	page := isConsole(in.Person)
	if !plan.confirmableBy(in.Method) || page != (in.Method == ConfirmedOnPage) || (!page && !madeBy(in.Person, plan)) {
		return Plan{}, ErrNotConfirmable
	}
	if err := s.checkName(ctx, plan, in.TypedName); err != nil {
		return Plan{}, err
	}
	if verdict := adminaccess.ReasonGate(dangerousEntry, in.Reason); verdict.Refusal != nil {
		return Plan{}, &steprunner.Refused{
			Code: verdict.Refusal.Code, Message: verdict.Refusal.Message, Reason: steprunner.ReasonOf(verdict.Refusal.Code),
			Status: verdict.Refusal.HTTPStatus(),
		}
	}
	if page {
		if err := s.admitSteps(ctx, in.Person, plan, in.Reason, nil); err != nil {
			return Plan{}, err
		}
	}
	tag, err := s.cfg.Pool.Exec(ctx, `
		WITH open AS (
		    SELECT p.id, p.person_id, p.client_id, p.token_id, `+digestSQL+` AS digest
		      FROM elitea_auth.admin_plans AS p JOIN elitea_auth.admin_plan_payloads AS d ON d.plan_id = p.id
		     WHERE p.id = $1 AND p.person_id = $2 AND p.state = 'ready' AND p.expires_at > now()
		       FOR UPDATE OF p, d
		)
		INSERT INTO elitea_auth.admin_plan_confirmations (plan_id, person_id, client_id, token_id, method, plan_digest, reason_code, reason)
		SELECT id, person_id, client_id, token_id, $4, digest, $5, $6 FROM open WHERE digest = $3
		ON CONFLICT (plan_id) DO UPDATE
		   SET person_id = EXCLUDED.person_id, client_id = EXCLUDED.client_id, token_id = EXCLUDED.token_id, method = EXCLUDED.method,
		       plan_digest = EXCLUDED.plan_digest, reason_code = EXCLUDED.reason_code, reason = EXCLUDED.reason, confirmed_at = now()`,
		plan.ID, plan.PersonID, in.Digest, string(in.Method), in.Reason.Code, in.Reason.Text)
	if err != nil {
		return Plan{}, err
	}
	if tag.RowsAffected() != 1 {
		return Plan{}, ErrChanged
	}
	return s.Show(ctx, in.Person, in.PlanID)
}

// dangerousEntry stands for "this needs a reason", which is all the reason gate
// reads of an entry.
var dangerousEntry = []adminaccess.Action{{Method: "POST", Danger: adminaccess.DangerDangerous, Reason: true}}

// confirmable is an open plan of the person as they saw it, that waits for
// nothing but them.
func (s *Service) confirmable(ctx context.Context, person steprunner.Person, id, digest string) (Plan, error) {
	if !s.cfg.Settings(ctx).WritesEnabled {
		return Plan{}, ErrWritesDisabled
	}
	plan, err := s.Show(ctx, person, id)
	if err != nil {
		return Plan{}, err
	}
	switch plan.State {
	case StateReady:
	case StateExpired:
		return Plan{}, ErrStale
	case StatePendingSlots:
		return Plan{}, ErrNotReady
	case StateApplying:
		return Plan{}, ErrApplying
	default:
		return Plan{}, ErrTerminal
	}
	if digest == "" || digest != plan.Digest {
		return Plan{}, ErrChanged
	}
	return plan, nil
}

// checkName compares the typed name with the name of the plan's target, as it is
// written: the outer spaces of what was typed do not count, everything else does.
func (s *Service) checkName(ctx context.Context, plan Plan, typed string) error {
	if plan.Target.Name != "" && strings.TrimSpace(typed) == plan.Target.Name {
		return nil
	}
	s.cfg.Signal(ctx, accesssignal.Refusal{
		Kind: accesssignal.KindAgentAdminRefused, Reason: ReasonNameMismatch, UserGUID: plan.PersonID,
		EntityKind: accesssignal.EntityMCPClient, EntityID: plan.ClientID,
	})
	return ErrNameMismatch
}

// Decline ends a plan its person said no to: it is discarded, and
// access.agent_admin_confirmation_declined is raised when the plan waited for
// them.
func (s *Service) Decline(ctx context.Context, person steprunner.Person, id string) (Plan, error) {
	before, err := load(ctx, s.cfg.Pool, id, person.UserID)
	if err != nil {
		return Plan{}, err
	}
	plan, err := s.Discard(ctx, person, id)
	if err != nil {
		return Plan{}, err
	}
	if before.State.Open() && (before.NeedsConfirmation() || before.ConsoleApply()) {
		s.SignalDeclined(ctx, before)
	}
	return plan, nil
}

// SignalDeclined raises access.agent_admin_confirmation_declined for a plan.
func (s *Service) SignalDeclined(ctx context.Context, plan Plan) {
	s.cfg.Signal(ctx, accesssignal.Refusal{
		Kind: accesssignal.KindAgentAdminConfirmationDeclined, UserGUID: plan.PersonID,
		EntityKind: accesssignal.EntityMCPClient, EntityID: plan.ClientID,
	})
}

// ConsoleApplyInput is an apply from the plan page.
type ConsoleApplyInput struct {
	// Person is the browser session of the plan's person.
	Person    steprunner.Person
	PlanID    string
	Digest    string
	TypedName string
	Reason    adminaccess.ReasonInput
	// SignedInRecently is what the recent sign-in check of the request answered.
	SignedInRecently bool
}

// ApplyInConsole applies a plan that only a person applies: a critical plan, or
// one with a `console_only` step. The person's browser session runs each step
// under the normal rules of a console action. Every rule that refuses is asked
// BEFORE the lease is taken, so that a missing sign-in, reason or name leaves the
// plan as it was; the step runner asks them again for each step.
func (s *Service) ApplyInConsole(ctx context.Context, in ConsoleApplyInput) (Plan, error) {
	if !isConsole(in.Person) {
		return Plan{}, ErrNotConfirmable
	}
	if !s.cfg.Settings(ctx).WritesEnabled {
		return Plan{}, ErrWritesDisabled
	}
	plan, err := s.Show(ctx, in.Person, in.PlanID)
	if err != nil {
		return Plan{}, err
	}
	switch {
	case plan.State == StateApplied:
		return plan, nil
	case plan.State.Open() && !plan.ConsoleApply():
		return Plan{}, ErrNotConfirmable
	case plan.State.Open() && plan.State != StatePendingSlots:
		if in.Digest == "" || in.Digest != plan.Digest {
			return Plan{}, ErrChanged
		}
		// A plan that asks for no confirmation and names no target (only the
		// assistant's can) is applied by the press of the button.
		if plan.Target.Name != "" || plan.Level != LevelNone {
			if err := s.checkName(ctx, plan, in.TypedName); err != nil {
				return Plan{}, err
			}
		}
		if err := s.admitSteps(ctx, in.Person, plan, in.Reason, in.recent()); err != nil {
			return Plan{}, err
		}
	}
	// The rows of a console apply carry the client that made the plan.
	person := in.Person
	person.ClientID = plan.ClientID
	return s.Apply(ctx, ApplyInput{
		Person: person, PlanID: in.PlanID, Reason: in.Reason, SignedInRecently: in.recent(), Via: plan.via(), digest: in.Digest,
	})
}

// recent is one answer for the whole apply: a sign-in that was recent when the
// person pressed the button is recent for every step of it.
func (in ConsoleApplyInput) recent() func() bool {
	return func() bool { return in.SignedInRecently }
}

// admitSteps asks the admission gates of every step for the person, and runs
// none. The first refusal is audited and raised by the step runner, and answered.
func (s *Service) admitSteps(ctx context.Context, person steprunner.Person, plan Plan, reason adminaccess.ReasonInput, recent func() bool) error {
	steps, err := loadPayload(ctx, s.cfg.Pool, plan.ID)
	if err != nil {
		return fmt.Errorf("read the inputs of plan %s: %w", plan.ID, err)
	}
	person.ClientID = plan.ClientID
	for i, step := range steps {
		if i >= len(plan.Steps) {
			return ErrInvalid
		}
		runner, _, ok := s.runnerStep(ApplyInput{Person: person, Reason: reason, SignedInRecently: recent, Via: plan.via()}, plan, i, step)
		if !ok {
			return ErrStale
		}
		if err := s.cfg.Runner.Check(ctx, person, runner); err != nil {
			return err
		}
	}
	return nil
}

// via is the audit `via` of the plan: how its agent came in.
func (p Plan) via() string {
	if auth.CredentialKind(p.CredentialKind) == auth.CredentialKindRun {
		return audit.ViaAssistant
	}
	return audit.ViaMCP
}

// Via is the audit `via` of what a person does to the plan in the console.
func (p Plan) Via() string { return p.via() }

func isConsole(person steprunner.Person) bool {
	return person.Kind == auth.CredentialKindSession || person.Kind == auth.CredentialKindForm
}

// madeBy reports whether the credential is the grant the plan was made under.
func madeBy(person steprunner.Person, plan Plan) bool {
	return person.Kind == auth.CredentialKindMCP && person.TokenID == plan.TokenID && person.ClientID == plan.ClientID
}
