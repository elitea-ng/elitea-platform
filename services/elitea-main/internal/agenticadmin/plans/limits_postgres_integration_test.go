package plans_test

// Priorities 3 to 5: nothing secret at rest, the caps and rate limits under
// concurrency and across servers, and the kill switches.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/accesssignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/plans"
)

const (
	diffSecret   = "DIFF-SECRET-SENTINEL-7f3a"
	paramsSecret = "PARAMS-SECRET-SENTINEL-91bc"
	personal     = "victim.person@corp.example"
)

// planTables are the tables that hold a plan.
var planTables = []string{"admin_plans", "admin_plan_payloads", "admin_plan_receipts", "admin_plan_slots", "admin_plan_slot_events",
	"admin_plan_confirmations", "admin_elicitation_states"}

func (h *harness) mentions(needle string) []string {
	h.t.Helper()
	var found []string
	for _, table := range planTables {
		if h.scalar(`SELECT count(*) FROM elitea_auth.`+table+` t WHERE t::text LIKE '%' || $1 || '%'`, needle) != 0 {
			found = append(found, table)
		}
	}
	return found
}

func (h *harness) secretPlan(p person, label string) plans.Plan {
	h.t.Helper()
	spec := h.newPlan(p, stepSpec{label: label})
	params, _ := json.Marshal(stepInput{Label: label, Secret: paramsSecret})
	spec.Steps[0].Params = params
	spec.Diff = []plans.DiffField{
		{Step: 0, Field: "api_key", Redaction: plans.RedactSecret, After: json.RawMessage(`"` + diffSecret + `"`),
			Before: json.RawMessage(`"` + diffSecret + `"`), Fingerprint: "fp:3b9a"},
		{Step: 0, Field: "owner", Redaction: plans.RedactPersonal, Before: json.RawMessage(`""`), After: json.RawMessage(`"` + personal + `"`)},
		{Step: 0, Field: "budget", Before: json.RawMessage(`100`), After: json.RawMessage(`250`)},
	}
	plan, _, err := h.svc.Create(context.Background(), spec)
	if err != nil {
		h.t.Fatalf("create: %v", err)
	}
	return plan
}

// assertNoSecret looks for the sentinel everywhere a secret could be left: the
// plan tables, the audit rows, the signals, the log, and what a client reads.
func (h *harness) assertNoSecret(needle string, answers ...any) {
	h.t.Helper()
	if tables := h.mentions(needle); len(tables) != 0 {
		h.t.Fatalf("%q is stored in %v", needle, tables)
	}
	for name, text := range map[string]string{"audit": h.audit.text(), "signals": h.signals.text(), "logs": h.logs.String()} {
		if strings.Contains(text, needle) {
			h.t.Fatalf("%q is in the %s", needle, name)
		}
	}
	for _, answer := range answers {
		raw, _ := json.Marshal(answer)
		if strings.Contains(string(raw), needle) {
			h.t.Fatalf("%q is in an answer: %s", needle, raw)
		}
	}
}

// The value of a secret field is never stored, not even while the plan is open;
// the input of a step is stored while the plan is open and deleted when it
// closes, by whichever way it closes. What stays is a redacted record, and it
// holds no personal value either.
func TestNoSecretValueIsStoredOrLoggedAndPayloadsDieWithThePlan(t *testing.T) {
	closers := map[string]func(h *harness, p person, id string){
		"apply": func(h *harness, p person, id string) {
			if done, err := h.apply(p, id); err != nil || done.State != plans.StateApplied {
				h.t.Fatalf("apply: %v", err)
			}
		},
		"discard": func(h *harness, p person, id string) {
			if _, err := h.svc.Discard(context.Background(), p.Person, id); err != nil {
				h.t.Fatal(err)
			}
		},
		"expiry": func(h *harness, p person, id string) {
			h.exec(`UPDATE elitea_auth.admin_plans SET created_at = now() - interval '2 hours', expires_at = now() - interval '1 hour' WHERE id = $1`, id)
			if got, err := h.svc.Show(context.Background(), p.Person, id); err != nil || got.State != plans.StateExpired {
				h.t.Fatalf("show: %v", err)
			}
		},
		"failure": func(h *harness, p person, id string) {
			h.hook("secret-fail:before", func(context.Context) error { return errors.New("failed with " + paramsSecret + " " + diffSecret) })
			if done, err := h.apply(p, id); err != nil || done.State != plans.StateFailed {
				h.t.Fatalf("apply: %v", err)
			}
		},
		"sweep": func(h *harness, p person, id string) {
			h.exec(`UPDATE elitea_auth.admin_plans SET created_at = now() - interval '2 hours', expires_at = now() - interval '1 hour' WHERE id = $1`, id)
			if n, err := plans.CloseDue(context.Background(), h.pool, 100); err != nil || n != 1 {
				h.t.Fatalf("close due: %d %v", n, err)
			}
		},
	}
	for name, closeIt := range closers {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			p := h.newPerson(adminaccess.RoleLLMManager)
			label := "secret"
			if name == "failure" {
				label = "secret-fail"
			}
			plan := h.secretPlan(p, label)

			// While the plan is open.
			// The page of the person has the open form; the client, which holds no
			// personal data scope, has the recorded one.
			shown, err := h.svc.Show(context.Background(), inBrowser(p), plan.ID)
			if err != nil || shown.State != plans.StateReady {
				t.Fatalf("show: %v", err)
			}
			if asClient, err := h.svc.Show(context.Background(), p.Person, plan.ID); err != nil || strings.Contains(string(asClient.Diff), personal) || strings.Contains(string(plan.Diff), personal) {
				t.Fatalf("a client without the personal data scope was shown a personal value (%v): %s / %s", err, asClient.Diff, plan.Diff)
			}
			if !strings.Contains(string(shown.Diff), personal) || !strings.Contains(string(shown.Diff), "fp:3b9a") || !strings.Contains(string(shown.Diff), "250") {
				t.Fatalf("the open diff lacks what the person decides on: %s", shown.Diff)
			}
			h.assertNoSecret(diffSecret, plan, shown)
			if tables := h.mentions(paramsSecret); len(tables) != 1 || tables[0] != "admin_plan_payloads" {
				t.Fatalf("the input of an open plan is in %v, want the payload only", tables)
			}
			if strings.Contains(string(plan.Diff), paramsSecret) || strings.Contains(h.text(`SELECT redacted_diff::text FROM elitea_auth.admin_plans WHERE id = $1`, plan.ID), paramsSecret) {
				t.Fatal("the record holds an input")
			}

			closeIt(h, p, plan.ID)

			// After it closed: the record stays, the inputs are gone.
			if h.scalar(`SELECT count(*) FROM elitea_auth.admin_plan_payloads WHERE plan_id = $1`, plan.ID) != 0 {
				t.Fatal("the payload outlived the plan")
			}
			if h.scalar(`SELECT count(*) FROM elitea_auth.admin_plans WHERE id = $1 AND closed_at IS NOT NULL`, plan.ID) != 1 {
				t.Fatal("the redacted record was not kept")
			}
			after, err := h.svc.Show(context.Background(), p.Person, plan.ID)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(after.Diff), "250") || !strings.Contains(string(after.Diff), "fp:3b9a") {
				t.Fatalf("the record lost the redacted diff: %s", after.Diff)
			}
			h.assertNoSecret(diffSecret, after)
			h.assertNoSecret(paramsSecret, after)
			h.assertNoSecret(personal, after)
			if len(after.Steps) != 1 || after.Steps[0].Summary == "" {
				t.Fatalf("the record lost the steps: %+v", after.Steps)
			}
		})
	}
}

// The step kinds' state hashes come from the payload and never contain input:
// a state hash of a secret would be a fingerprint of it. Nothing to assert on
// the payload here beyond the above; the audit annotation of a step names the
// plan and the kind and nothing of its input.
func TestTheAuditRowOfAPlanStepNamesThePlanAndNoInput(t *testing.T) {
	h := newHarness(t)
	p := h.newPerson(adminaccess.RoleLLMManager)
	plan := h.secretPlan(p, "secret")
	if _, err := h.apply(p, plan.ID); err != nil {
		t.Fatal(err)
	}
	rows := h.audit.withPlan(plan.ID)
	if len(rows) != 1 || rows[0].Tool != testTool || rows[0].Via != "mcp" {
		t.Fatalf("rows %+v", rows)
	}
	raw, _ := json.Marshal(rows)
	if !strings.Contains(string(raw), "plan="+plan.ID) {
		t.Fatalf("the row does not name the plan: %s", raw)
	}
	h.assertNoSecret(paramsSecret)
	h.assertNoSecret(diffSecret)
}

/* ── caps ───────────────────────────────────────────────────────────────── */

func (h *harness) createDistinct(svc *plans.Service, p person, i int) (plans.Plan, error) {
	spec := h.newPlan(p, stepSpec{label: fmt.Sprintf("n%d", i)})
	plan, _, err := svc.Create(context.Background(), spec)
	return plan, err
}

// V9: the 21st open plan of a person is refused, and so is the 501st of the
// deployment.
func TestThe21stOpenPlanOfAPersonAndThe501stOfTheDeploymentAreRefused(t *testing.T) {
	h := newHarness(t)
	h.set(func(s *agenticadmin.State) { s.RateLimits.PlansPerHour = 1000 })
	p := h.newPerson(adminaccess.RoleLLMManager)
	for i := range 20 {
		if _, err := h.createDistinct(h.svc, p, i); err != nil {
			t.Fatalf("plan %d: %v", i+1, err)
		}
	}
	_, err := h.createDistinct(h.svc, p, 20)
	var capped *plans.CapError
	if !errors.As(err, &capped) || capped.Deployment {
		t.Fatalf("the 21st plan of a person: %v", err)
	}
	// Another person is not held by it.
	q := h.newPerson(adminaccess.RoleLLMManager)
	if _, err := h.createDistinct(h.svc, q, 0); err != nil {
		t.Fatalf("another person: %v", err)
	}
	// A discarded plan frees a place.
	var first string
	if err := h.pool.QueryRow(context.Background(), `SELECT id FROM elitea_auth.admin_plans WHERE person_id = $1 ORDER BY created_at LIMIT 1`, p.UserID).Scan(&first); err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.Discard(context.Background(), p.Person, first); err != nil {
		t.Fatal(err)
	}
	if _, err := h.createDistinct(h.svc, p, 21); err != nil {
		t.Fatalf("after a discard: %v", err)
	}

	// The deployment: fill it to 500 open plans of other people by SQL.
	h.exec(`
		INSERT INTO elitea_auth.admin_plans (id, person_id, client_id, token_id, scopes, credential_kind, tool, fingerprint, state, level,
		                                     summary, steps, standing_hash, grant_hash, expires_at)
		SELECT 'pl_' || md5(g::text), lpad((900000 + g)::text, 32, '0')::uuid, client_id, token_id, scopes, credential_kind, tool, md5(g::text) || md5(g::text), 'ready', level,
		       summary, steps, standing_hash, grant_hash, now() + interval '30 minutes'
		  FROM elitea_auth.admin_plans, generate_series(1, 500) g
		 WHERE id = (SELECT id FROM elitea_auth.admin_plans WHERE person_id = $1 LIMIT 1)
		 LIMIT 500 - (SELECT count(*) FROM elitea_auth.admin_plans WHERE state IN ('pending_slots', 'ready', 'applying'))`, p.UserID)
	if open := h.scalar(`SELECT count(*) FROM elitea_auth.admin_plans WHERE state IN ('pending_slots', 'ready', 'applying')`); open != 500 {
		t.Fatalf("open plans = %d", open)
	}
	r := h.newPerson(adminaccess.RoleLLMManager)
	_, err = h.createDistinct(h.svc, r, 0)
	if !errors.As(err, &capped) || !capped.Deployment {
		t.Fatalf("the 501st plan of the deployment: %v", err)
	}
	// An open plan that ran out of time frees its place at once.
	h.exec(`UPDATE elitea_auth.admin_plans SET created_at = now() - interval '2 hours', expires_at = now() - interval '1 hour'
	         WHERE id = 'pl_' || md5('1')`)
	if _, err := h.createDistinct(h.svc, r, 1); err != nil {
		t.Fatalf("after an expiry: %v", err)
	}
}

// The caps hold under concurrency and across servers: count and insert are
// one decision, under a lock.
func TestTheCapsHoldWhenPlansAreMadeAtOnceFromTwoServers(t *testing.T) {
	h := newHarness(t)
	second := h.secondServer()
	h.set(func(s *agenticadmin.State) {
		s.RateLimits.PlansPerHour = 1000
		s.PendingPerPerson = 5
		s.PendingPerDeployment = 8
	})
	people := []person{h.newPerson(adminaccess.RoleLLMManager), h.newPerson(adminaccess.RoleLLMManager), h.newPerson(adminaccess.RoleLLMManager)}
	var wg sync.WaitGroup
	var made, capped, other atomic.Int32
	for pi, p := range people {
		for i := range 12 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				svc := h.svc
				if i%2 == 1 {
					svc = second
				}
				_, err := h.createDistinct(svc, p, pi*100+i)
				var capErr *plans.CapError
				switch {
				case err == nil:
					made.Add(1)
				case errors.As(err, &capErr):
					capped.Add(1)
				default:
					other.Add(1)
					t.Errorf("unexpected: %v", err)
				}
			}()
		}
	}
	wg.Wait()
	open := h.scalar(`SELECT count(*) FROM elitea_auth.admin_plans WHERE state = 'ready'`)
	if open != 8 || made.Load() != 8 || other.Load() != 0 {
		t.Fatalf("open %d made %d capped %d other %d, want 8 made under a deployment cap of 8", open, made.Load(), capped.Load(), other.Load())
	}
	for _, p := range people {
		if n := h.scalar(`SELECT count(*) FROM elitea_auth.admin_plans WHERE person_id = $1`, p.UserID); n > 5 {
			t.Fatalf("a person holds %d open plans, cap 5", n)
		}
	}
}

// Rate limits: 30 plans and 10 applies an hour per person and client trip
// resource.rate_limited, and the signal is raised.
func TestThePlanAndApplyRateLimitsTripAndRaiseTheSignal(t *testing.T) {
	h := newHarness(t)
	h.set(func(s *agenticadmin.State) { s.PendingPerPerson = 1000; s.PendingPerDeployment = 1000 })
	p := h.newPerson(adminaccess.RoleLLMManager)
	var ids []string
	for i := range 30 {
		plan, err := h.createDistinct(h.svc, p, i)
		if err != nil {
			t.Fatalf("plan %d: %v", i+1, err)
		}
		ids = append(ids, plan.ID)
	}
	_, err := h.createDistinct(h.svc, p, 30)
	var rate *plans.RateError
	if !errors.As(err, &rate) || rate.Limit != plans.LimitPlans || rate.RetryAfter <= 0 {
		t.Fatalf("the 31st plan of the hour: %v", err)
	}
	if h.signals.count(accesssignal.KindResourceRateLimited) != 1 {
		t.Fatalf("signals: %s", h.signals.text())
	}
	// Another client of the same person has its own count.
	other := h.sessionFor(p.UserID, p.Email, "other.client")
	if _, err := h.createDistinct(h.svc, other, 0); err != nil {
		t.Fatalf("another client: %v", err)
	}

	for i := range 10 {
		if done, err := h.apply(p, ids[i]); err != nil || done.State != plans.StateApplied {
			t.Fatalf("apply %d: %v", i+1, err)
		}
	}
	if _, err := h.apply(p, ids[10]); !errors.As(err, &rate) || rate.Limit != plans.LimitApplies {
		t.Fatalf("the 11th apply of the hour: %v", err)
	}
	if h.signals.count(accesssignal.KindResourceRateLimited) != 2 {
		t.Fatalf("signals: %s", h.signals.text())
	}
	if h.state0(ids[10]) != "ready" || h.effects("n10") != 0 {
		t.Fatal("a rate-limited apply changed the plan")
	}
	// A re-apply of an applied plan is no new apply.
	if _, err := h.apply(p, ids[0]); err != nil {
		t.Fatalf("a replay: %v", err)
	}
}

// The rate limit holds under concurrency and across servers.
func TestTheRateLimitsHoldWhenCallsComeAtOnceFromTwoServers(t *testing.T) {
	h := newHarness(t)
	second := h.secondServer()
	h.set(func(s *agenticadmin.State) { s.PendingPerPerson = 1000; s.PendingPerDeployment = 1000 })
	p := h.newPerson(adminaccess.RoleLLMManager)
	var wg sync.WaitGroup
	var made, limited atomic.Int32
	for i := range 45 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			svc := h.svc
			if i%2 == 1 {
				svc = second
			}
			_, err := h.createDistinct(svc, p, i)
			var rate *plans.RateError
			switch {
			case err == nil:
				made.Add(1)
			case errors.As(err, &rate):
				limited.Add(1)
			default:
				t.Errorf("unexpected: %v", err)
			}
		}()
	}
	wg.Wait()
	if made.Load() != 30 || limited.Load() != 15 {
		t.Fatalf("made %d limited %d, want 30 and 15", made.Load(), limited.Load())
	}

	// Applies: 25 plans of another person applied at once; 10 get through.
	q := h.newPerson(adminaccess.RoleLLMManager)
	var ids []string
	for i := range 25 {
		plan, err := h.createDistinct(h.svc, q, 1000+i)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, plan.ID)
	}
	var applied, refused atomic.Int32
	for i, id := range ids {
		wg.Add(1)
		go func() {
			defer wg.Done()
			svc := h.svc
			if i%2 == 1 {
				svc = second
			}
			_, err := h.applyOn(svc, q, id)
			var rate *plans.RateError
			switch {
			case err == nil:
				applied.Add(1)
			case errors.As(err, &rate):
				refused.Add(1)
			default:
				t.Errorf("unexpected: %v", err)
			}
		}()
	}
	wg.Wait()
	if applied.Load() != 10 || refused.Load() != 15 {
		t.Fatalf("applied %d refused %d, want 10 and 15", applied.Load(), refused.Load())
	}
}

// The same plan made twice is one plan (the plan tools are idempotent), and two
// calls at once are one plan.
func TestTheSamePlanMadeTwiceIsOnePlan(t *testing.T) {
	h := newHarness(t)
	second := h.secondServer()
	p := h.newPerson(adminaccess.RoleLLMManager)
	var wg sync.WaitGroup
	ids := make(chan string, 8)
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			svc := h.svc
			if i%2 == 1 {
				svc = second
			}
			plan, _, err := svc.Create(context.Background(), h.newPlan(p, stepSpec{label: "same"}))
			if err != nil {
				t.Errorf("create: %v", err)
				return
			}
			ids <- plan.ID
		}()
	}
	wg.Wait()
	close(ids)
	seen := map[string]bool{}
	for id := range ids {
		seen[id] = true
	}
	if len(seen) != 1 || h.scalar(`SELECT count(*) FROM elitea_auth.admin_plans`) != 1 {
		t.Fatalf("%d plans for one call", len(seen))
	}
}

/* ── kill switches ──────────────────────────────────────────────────────── */

// V10: `enabled` off expires every open plan and deletes its inputs; the apply
// of a plan that was not reached by the hook still reads the settings.
func TestSwitchingEnabledOffExpiresOpenPlans(t *testing.T) {
	h := newHarness(t)
	p := h.newPerson(adminaccess.RoleLLMManager)
	open := h.make(p, "a")
	applied := h.make(p, "b")
	if _, err := h.apply(p, applied.ID); err != nil {
		t.Fatal(err)
	}
	hook := plans.ExpireOnSwitchOff(h.pool, nil)
	if err := hook(context.Background(), agenticadmin.Narrowing{AssistantOff: true}); err != nil {
		t.Fatal(err)
	}
	if h.state0(open.ID) != "ready" {
		t.Fatal("an assistant switch-off expired a plan")
	}
	if err := hook(context.Background(), agenticadmin.Narrowing{EnabledOff: true}); err != nil {
		t.Fatal(err)
	}
	if h.state0(open.ID) != "expired" || h.text(`SELECT outcome_code FROM elitea_auth.admin_plans WHERE id = $1`, open.ID) != plans.CodeKillSwitch {
		t.Fatalf("state %s", h.state0(open.ID))
	}
	if h.scalar(`SELECT count(*) FROM elitea_auth.admin_plan_payloads`) != 0 {
		t.Fatal("a payload outlived the switch-off")
	}
	if h.state0(applied.ID) != "applied" {
		t.Fatal("the switch-off touched a closed plan")
	}
	got, err := h.svc.Show(context.Background(), p.Person, open.ID)
	if err != nil || got.State != plans.StateExpired {
		t.Fatalf("show: %v", err)
	}
	if _, err := h.apply(p, open.ID); !errors.Is(err, plans.ErrStale) {
		t.Fatalf("apply: %v", err)
	}
	// Turning it on in the save that follows leaves nothing open from before.
	late := h.make(p, "late")
	h.inTx(func(tx pgx.Tx) error { return plans.ExpireOnSwitchOn(context.Background(), tx) })
	if h.state0(late.ID) != "expired" {
		t.Fatal("a plan survived the switch-on")
	}
}

// V10: `writes_enabled` off refuses the next apply and plan creation, and an apply
// that is under way stops before its next step. A discard only deletes, and works.
func TestSwitchingWritesOffRefusesTheNextApplyAndStopsTheOneUnderWay(t *testing.T) {
	h := newHarness(t)
	p := h.newPerson(adminaccess.RoleLLMManager)
	plan := h.make(p, "a")
	h.set(func(s *agenticadmin.State) { s.WritesEnabled = false })
	if _, err := h.apply(p, plan.ID); !errors.Is(err, plans.ErrWritesDisabled) {
		t.Fatalf("apply: %v", err)
	}
	if _, _, err := h.svc.Create(context.Background(), h.newPlan(p, stepSpec{label: "new"})); !errors.Is(err, plans.ErrWritesDisabled) {
		t.Fatalf("create: %v", err)
	}
	if h.effects("a") != 0 || h.state0(plan.ID) != "ready" {
		t.Fatal("a refused apply changed the plan")
	}
	// Show still answers: the person may read what is there.
	if got, err := h.svc.Show(context.Background(), p.Person, plan.ID); err != nil || got.State != plans.StateReady {
		t.Fatalf("show: %v", err)
	}
	if got, err := h.svc.Discard(context.Background(), p.Person, plan.ID); err != nil || got.State != plans.StateDiscarded {
		t.Fatalf("discard: %v %s", err, got.State)
	}

	// Switched off while a plan applies: the next step does not run.
	h.set(func(s *agenticadmin.State) { s.WritesEnabled = true })
	two := h.make(p, "x", "y")
	h.hook("x:after", func(context.Context) error {
		h.set(func(s *agenticadmin.State) { s.WritesEnabled = false })
		return nil
	})
	done, err := h.apply(p, two.ID)
	if err != nil || done.State != plans.StatePartiallyApplied || done.OutcomeCode != plans.CodeWritesSwitchedOff {
		t.Fatalf("apply: %v %s %s", err, done.State, done.OutcomeCode)
	}
	if h.effects("x") != 1 || h.effects("y") != 0 {
		t.Fatalf("x=%d y=%d", h.effects("x"), h.effects("y"))
	}
}
