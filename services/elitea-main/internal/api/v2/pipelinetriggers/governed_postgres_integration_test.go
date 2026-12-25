package pipelinetriggers_test

// Mandate-bound schedules and triggers (ADR-0039, issue 1122), against a real
// PostgreSQL. The mandate store is the runmandatetest double driving the real
// runmandate.Service; the security context the admission writes from the
// authority is covered by the repos integration test
// (execution_mandate_authority_postgres_integration_test.go).

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/pipelinetriggers"
	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/runmandate"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/runmandate/runmandatetest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/credentialgovernance/profile"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/mandate"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/runtime/securitycontext"
	platformmigrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

var subjectUserID = objectids.UserIDFromTestNumber(57)

// authorityStart is fakeStart that also records the run authority the
// admission context carried.
type authorityStart struct {
	*fakeStart
	authorities []securitycontext.RunAuthority
	// resolutions are the credential governance resolutions the admission
	// context carried (ADR-0039 Amendment 2).
	resolutions []profile.Resolution
}

func (s *authorityStart) StartCurrentApplication(
	ctx context.Context, request agentexecutionapp.CurrentApplicationStartRequest,
) (agentexecutionapp.CurrentApplicationStartOutcome, error) {
	if authority, ok := securitycontext.RunAuthorityFrom(ctx); ok {
		s.mu.Lock()
		s.authorities = append(s.authorities, authority)
		s.mu.Unlock()
	}
	if resolution, ok := profile.ResolutionFrom(ctx); ok {
		s.mu.Lock()
		s.resolutions = append(s.resolutions, resolution)
		s.mu.Unlock()
	}
	return s.fakeStart.StartCurrentApplication(ctx, request)
}

type governedHarness struct {
	*harness
	start    *authorityStart
	mandates *runmandatetest.Store
}

// newGovernedHarness is newHarness with WithGovernedRuns, over the shipped
// tenant 0158. The subject user holds the run permission in the home project.
func newGovernedHarness(t *testing.T) *governedHarness {
	t.Helper()
	return newGovernedHarnessWith(t, nil, map[objectids.UserID]bool{ownerUserID: true, subjectUserID: true})
}

// newGovernedHarnessWith is newGovernedHarness with a runtime mode (nil is
// Enforce) and the users who hold the run permission.
func newGovernedHarnessWith(t *testing.T, modes runmandate.Modes, users map[objectids.UserID]bool) *governedHarness {
	t.Helper()
	h := newHarness(t)
	migration, err := platformmigrations.Files.ReadFile("tenant/0158_unattended_run_mandates.sql")
	if err != nil {
		t.Fatal(err)
	}
	for _, schema := range []string{homeSchema, otherSchema} {
		if _, err := h.pool.Exec(context.Background(),
			fmt.Sprintf("SET search_path TO %s; %s", pgx.Identifier{schema}.Sanitize(), string(migration))); err != nil {
			t.Fatalf("apply 0158 to %s: %v", schema, err)
		}
	}
	mandates := runmandatetest.New()
	start := &authorityStart{fakeStart: h.start}
	h.handler = pipelinetriggers.NewPlatformHandler(
		h.pool, start, h.vault,
		multiUserPermissions{users: users},
		h.recorder, nil, nil, nil,
		pipelinetriggers.WithGovernedRuns(mandates.ServiceWithModes(modes)),
	)
	h.router = mountRoutes(h.handler)
	return &governedHarness{harness: h, start: start, mandates: mandates}
}

// multiUserPermissions grants the run permission to users in the home
// project.
type multiUserPermissions struct{ users map[objectids.UserID]bool }

func (p multiUserPermissions) ResolvePermissions(
	_ context.Context, principal auth.User, _ string, projectID string,
) (auth.PermissionResolution, error) {
	id, _ := objectids.Param[objectids.UserID](principal.UserID)
	if projectID != homeProject || !p.users[id] {
		return auth.PermissionResolution{}, nil
	}
	return auth.PermissionResolution{UserID: id, Permissions: []string{pipelinetriggers.RunPermission}}, nil
}

func (h *governedHarness) attachSchedule(t *testing.T, versionID objectids.ApplicationVersionID, mandateID string) {
	t.Helper()
	if _, err := h.pool.Exec(context.Background(),
		`UPDATE p_00000000000000000000000000000001.pipeline_schedules SET mandate_id = $2 WHERE version_id = $1`, versionID, mandateID); err != nil {
		t.Fatal(err)
	}
}

func (h *governedHarness) scheduleMandate(t *testing.T, versionID objectids.ApplicationVersionID) *string {
	t.Helper()
	var mandateID *string
	if err := h.pool.QueryRow(context.Background(),
		`SELECT mandate_id FROM p_00000000000000000000000000000001.pipeline_schedules WHERE version_id = $1`, versionID).Scan(&mandateID); err != nil {
		t.Fatal(err)
	}
	return mandateID
}

func governedNow() time.Time {
	return time.Now().UTC().Truncate(time.Minute).Add(5 * time.Second)
}

func TestGovernedScheduleWithoutAMandateIsSkipped(t *testing.T) {
	h := newGovernedHarness(t)
	versionID := seedPipeline(t, h.pool, homeSchema, "Nightly report", ownerUserID)
	h.saveSchedule(t, versionID, "*/5 * * * *", true)

	result, err := h.handler.RunDueSchedules(context.Background(), governedNow())
	if err != nil {
		t.Fatalf("tick: %v", err)
	}
	if result.Dispatched != 0 || result.Skipped != 1 || h.start.count() != 0 {
		t.Fatalf("a schedule with no mandate ran: %+v starts=%d", result, h.start.count())
	}
	after := h.readSchedule(t, versionID)
	if after["last_result"] != "skipped_mandate_required" || after["last_run"] != nil ||
		!strings.HasPrefix(fmt.Sprint(after["last_result_detail"]), runmandate.CodeMandateRequired) {
		t.Fatalf("schedule after a refused fire = %v", after)
	}
	refusals := h.mandates.Refusals()
	if len(refusals) != 1 || refusals[0].Code != runmandate.CodeMandateRequired ||
		refusals[0].Target.Origin != runmandate.OriginPipelineSchedule {
		t.Fatalf("security audit refusals = %+v", refusals)
	}
	// No admission was attempted, so no admission row exists to read.
	var executions int
	if err := h.pool.QueryRow(context.Background(),
		`SELECT count(*) FROM p_00000000000000000000000000000001.pipeline_schedules WHERE last_execution_id IS NOT NULL`).Scan(&executions); err != nil {
		t.Fatal(err)
	}
	if executions != 0 {
		t.Fatal("a refused fire recorded an execution")
	}
}

func TestGovernedScheduleRunsUnderItsMandate(t *testing.T) {
	h := newGovernedHarness(t)
	versionID := seedPipeline(t, h.pool, homeSchema, "Nightly report", ownerUserID)
	h.saveSchedule(t, versionID, "*/5 * * * *", true)
	h.mandates.PutBinding("binding-1", objectids.ProjectIDFromTestNumber(1), versionID)
	h.mandates.PutMandate("background", objectids.ProjectIDFromTestNumber(1), mandate.KindDelegatedBackground, "binding-1", subjectUserID)
	h.attachSchedule(t, versionID, "background")

	result, err := h.handler.RunDueSchedules(context.Background(), governedNow())
	if err != nil {
		t.Fatalf("tick: %v", err)
	}
	if result.Dispatched != 1 || len(h.start.authorities) != 1 {
		t.Fatalf("result=%+v authorities=%+v", result, h.start.authorities)
	}
	if got := h.start.authorities[0]; got.MandateID != "background" || got.MandateEpoch != 2 || got.SubjectUserID != subjectUserID {
		t.Fatalf("authority = %+v", got)
	}
	request, _ := h.start.last()
	if request.ActorUserID != subjectUserID {
		t.Fatalf("ActorUserID = %s, want the mandate's subject %s", request.ActorUserID, subjectUserID)
	}
	if after := h.readSchedule(t, versionID); after["last_result"] != "dispatched" {
		t.Fatalf("last_result = %v", after["last_result"])
	}
}

func TestGovernedAutonomousScheduleHasNoSubject(t *testing.T) {
	h := newGovernedHarness(t)
	versionID := seedPipeline(t, h.pool, homeSchema, "Nightly report", ownerUserID)
	h.saveSchedule(t, versionID, "*/5 * * * *", true)
	h.mandates.PutBinding("binding-1", objectids.ProjectIDFromTestNumber(1), versionID)
	h.mandates.PutMandate("auto", objectids.ProjectIDFromTestNumber(1), mandate.KindAutonomous, "binding-1", objectids.UserID{})
	h.attachSchedule(t, versionID, "auto")

	if _, err := h.handler.RunDueSchedules(context.Background(), governedNow()); err != nil {
		t.Fatalf("tick: %v", err)
	}
	if len(h.start.authorities) != 1 || h.start.authorities[0].SubjectUserID != (objectids.UserID{}) {
		t.Fatalf("authorities = %+v", h.start.authorities)
	}
}

func TestGovernedScheduleWithARevokedOrExpiredMandateIsSkipped(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*mandate.Mandate)
	}{
		{"revoked", func(m *mandate.Mandate) { m.State = mandate.StateRevoked; m.RevocationEpoch = 3 }},
		{"expired", func(m *mandate.Mandate) { m.ExpiresAt = time.Now().Add(-time.Minute) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newGovernedHarness(t)
			versionID := seedPipeline(t, h.pool, homeSchema, "Nightly report", ownerUserID)
			h.saveSchedule(t, versionID, "*/5 * * * *", true)
			h.mandates.PutBinding("binding-1", objectids.ProjectIDFromTestNumber(1), versionID)
			h.mandates.PutMandate("auto", objectids.ProjectIDFromTestNumber(1), mandate.KindAutonomous, "binding-1", objectids.UserID{})
			h.mandates.Update("auto", tc.change)
			h.attachSchedule(t, versionID, "auto")

			result, err := h.handler.RunDueSchedules(context.Background(), governedNow())
			if err != nil {
				t.Fatalf("tick: %v", err)
			}
			if result.Skipped != 1 || h.start.count() != 0 {
				t.Fatalf("result=%+v starts=%d", result, h.start.count())
			}
			if after := h.readSchedule(t, versionID); after["last_result"] != "skipped_mandate_not_usable" || after["last_run"] != nil {
				t.Fatalf("schedule = %v", after)
			}
			if refusals := h.mandates.Refusals(); len(refusals) != 1 || refusals[0].Code != runmandate.CodeMandateNotUsable {
				t.Fatalf("refusals = %+v", refusals)
			}
		})
	}
}

func TestGovernedCronEditKeepsTheMandateAndStaysInScope(t *testing.T) {
	h := newGovernedHarness(t)
	versionID := seedPipeline(t, h.pool, homeSchema, "Nightly report", ownerUserID)
	h.saveSchedule(t, versionID, "0 * * * *", true)
	h.mandates.PutBinding("binding-1", objectids.ProjectIDFromTestNumber(1), versionID)
	h.mandates.PutMandate("auto", objectids.ProjectIDFromTestNumber(1), mandate.KindAutonomous, "binding-1", objectids.UserID{},
		runmandate.CronScope("0 * * * *"), runmandate.CronScope("30 * * * *"))
	h.attachSchedule(t, versionID, "auto")

	// Inside the scope: saved, and the attachment survives the save.
	h.saveSchedule(t, versionID, "30 * * * *", true)
	if got := h.scheduleMandate(t, versionID); got == nil || *got != "auto" {
		t.Fatalf("mandate_id after a cron edit = %v", got)
	}

	// Beyond it: refused, and nothing changed.
	body, _ := json.Marshal(map[string]any{"cron": "15 * * * *", "active": true, "input": "scheduled"})
	response := h.do(t, http.MethodPut,
		fmt.Sprintf("/api/v2/pipeline_schedules/prompt_lib/%s/%s", homeProject, versionID), string(body), nil)
	if response.Code != http.StatusConflict || decode(t, response)["code"] != runmandate.CodeMandateScopeMismatch {
		t.Fatalf("out-of-scope save: status = %d, body = %s", response.Code, response.Body.String())
	}
	if after := h.readSchedule(t, versionID); after["cron"] != "30 * * * *" {
		t.Fatalf("a refused save changed the cron: %v", after["cron"])
	}
	if got := h.scheduleMandate(t, versionID); got == nil || *got != "auto" {
		t.Fatalf("mandate_id after a refused save = %v", got)
	}
}

// A mandate restricted to one cron and one input does not cover a webhook
// call, which has neither: the call is refused, whatever input it sends.
func TestGovernedInboundTriggerRefusesAScheduleScopedMandate(t *testing.T) {
	h := newGovernedHarness(t)
	versionID, tokenID, secret := h.mintTrigger(t, homeProject, homeSchema, "Nightly report", ownerUserID)
	h.mandates.PutBinding("binding-1", objectids.ProjectIDFromTestNumber(1), versionID)
	h.mandates.PutMandate("narrow", objectids.ProjectIDFromTestNumber(1), mandate.KindAutonomous, "binding-1", objectids.UserID{},
		runmandate.CronScope("0 3 * * *"), runmandate.InputScope("run it"))
	if _, err := h.pool.Exec(context.Background(),
		`UPDATE p_00000000000000000000000000000001.pipeline_triggers SET mandate_id = 'narrow' WHERE version_id = $1`, versionID); err != nil {
		t.Fatal(err)
	}
	for _, input := range []string{`{"input":"run it"}`, `{"input":"anything else"}`} {
		response := h.do(t, http.MethodPost, inboundTarget(homeProject, tokenID), input,
			map[string]string{"Authorization": "Bearer " + secret})
		if response.Code != http.StatusForbidden || decode(t, response)["code"] != runmandate.CodeMandateScopeMismatch {
			t.Fatalf("input %s: status = %d, body = %s", input, response.Code, response.Body.String())
		}
	}
	if h.start.count() != 0 {
		t.Fatal("a schedule-scoped mandate started a webhook run")
	}
}

func TestGovernedInboundTriggerNeedsAMandate(t *testing.T) {
	h := newGovernedHarness(t)
	versionID, tokenID, secret := h.mintTrigger(t, homeProject, homeSchema, "Nightly report", ownerUserID)
	headers := map[string]string{"Authorization": "Bearer " + secret}

	response := h.do(t, http.MethodPost, inboundTarget(homeProject, tokenID), `{"input":"run it"}`, headers)
	if response.Code != http.StatusForbidden || decode(t, response)["code"] != runmandate.CodeMandateRequired {
		t.Fatalf("no mandate: status = %d, body = %s", response.Code, response.Body.String())
	}
	if h.start.count() != 0 {
		t.Fatal("a trigger with no mandate started a run")
	}
	if refusals := h.mandates.Refusals(); len(refusals) != 1 || refusals[0].Target.Origin != runmandate.OriginPipelineTrigger {
		t.Fatalf("refusals = %+v", refusals)
	}

	h.mandates.PutBinding("binding-1", objectids.ProjectIDFromTestNumber(1), versionID)
	h.mandates.PutMandate("auto", objectids.ProjectIDFromTestNumber(1), mandate.KindAutonomous, "binding-1", objectids.UserID{})
	if _, err := h.pool.Exec(context.Background(),
		`UPDATE p_00000000000000000000000000000001.pipeline_triggers SET mandate_id = 'auto' WHERE version_id = $1`, versionID); err != nil {
		t.Fatal(err)
	}
	response = h.do(t, http.MethodPost, inboundTarget(homeProject, tokenID), `{"input":"run it"}`, headers)
	if response.Code != http.StatusAccepted {
		t.Fatalf("with a mandate: status = %d, body = %s", response.Code, response.Body.String())
	}
	if len(h.start.authorities) != 1 {
		t.Fatalf("authorities = %+v", h.start.authorities)
	}
	got := h.start.authorities[0]
	if got.MandateID != "auto" || got.Caller.CallingApplicationID == "" ||
		!strings.HasPrefix(got.Caller.AuthenticationSource, "pipeline_trigger.") {
		t.Fatalf("authority = %+v", got)
	}
}

type fixedMode profile.Mode

func (m fixedMode) Resolve(context.Context) profile.Resolution {
	return profile.Resolution{Mode: profile.Mode(m), RevisionID: "r1"}
}

// In Off and Audit only a schedule with NO mandate runs on the legacy path;
// in Enforce it is skipped, as ever (ADR-0039 Amendment 2, P3).
func TestScheduleWithoutAMandateFollowsTheMode(t *testing.T) {
	for _, mode := range []profile.Mode{profile.ModeOff, profile.ModeAudit} {
		t.Run(string(mode), func(t *testing.T) {
			h := newGovernedHarnessWith(t, fixedMode(mode), map[objectids.UserID]bool{ownerUserID: true})
			versionID := seedPipeline(t, h.pool, homeSchema, "Nightly report", ownerUserID)
			h.saveSchedule(t, versionID, "*/5 * * * *", true)

			result, err := h.handler.RunDueSchedules(context.Background(), governedNow())
			if err != nil {
				t.Fatalf("tick: %v", err)
			}
			if result.Dispatched != 1 || h.start.count() != 1 {
				t.Fatalf("a schedule with no mandate must run in %s: %+v", mode, result)
			}
			if len(h.start.authorities) != 0 {
				t.Fatalf("a legacy run carried an authority: %+v", h.start.authorities)
			}
			if len(h.start.resolutions) != 1 || h.start.resolutions[0].Mode != mode {
				t.Fatalf("the admission must carry the mode of the stop check: %+v", h.start.resolutions)
			}
			if request, _ := h.start.last(); request.ActorUserID != ownerUserID {
				t.Fatalf("the run is the author's: %s", request.ActorUserID)
			}
			if len(h.mandates.Refusals()) != 0 {
				t.Fatalf("nothing is refused: %+v", h.mandates.Refusals())
			}
		})
	}
	enforce := newGovernedHarnessWith(t, fixedMode(profile.ModeEnforce), map[objectids.UserID]bool{ownerUserID: true})
	versionID := seedPipeline(t, enforce.pool, homeSchema, "Nightly report", ownerUserID)
	enforce.saveSchedule(t, versionID, "*/5 * * * *", true)
	if result, err := enforce.handler.RunDueSchedules(context.Background(), governedNow()); err != nil || result.Skipped != 1 || enforce.start.count() != 0 {
		t.Fatalf("Enforce keeps no mandate, no run: %+v %v", result, err)
	}
}

// A valid mandate is a stop check only: its authority is discarded, so the
// run is the author's and the normal permission check applies. An autonomous
// mandate whose author lost project access therefore stops, like a legacy
// schedule; in Enforce the mandate (which has no subject) carries it.
func TestAutonomousMandateWhoseAuthorLostAccessStopsInOffAndAuditOnly(t *testing.T) {
	setup := func(t *testing.T, modes runmandate.Modes) (*governedHarness, objectids.ApplicationVersionID) {
		t.Helper()
		// The author (ownerUserID) no longer holds the run permission.
		h := newGovernedHarnessWith(t, modes, map[objectids.UserID]bool{subjectUserID: true})
		versionID := seedPipeline(t, h.pool, homeSchema, "Nightly report", ownerUserID)
		h.saveSchedule(t, versionID, "*/5 * * * *", true)
		h.mandates.PutBinding("binding-1", objectids.ProjectIDFromTestNumber(1), versionID)
		h.mandates.PutMandate("auto", objectids.ProjectIDFromTestNumber(1), mandate.KindAutonomous, "binding-1", objectids.UserID{})
		h.attachSchedule(t, versionID, "auto")
		return h, versionID
	}
	for _, mode := range []profile.Mode{profile.ModeOff, profile.ModeAudit} {
		t.Run(string(mode), func(t *testing.T) {
			h, versionID := setup(t, fixedMode(mode))
			result, err := h.handler.RunDueSchedules(context.Background(), governedNow())
			if err != nil {
				t.Fatalf("tick: %v", err)
			}
			if result.Skipped != 1 || h.start.count() != 0 {
				t.Fatalf("an autonomous mandate granted a run to an author with no access: %+v", result)
			}
			if after := h.readSchedule(t, versionID); after["last_result"] != "skipped_unauthorized" {
				t.Fatalf("last_result = %v, want what a legacy schedule says", after["last_result"])
			}
		})
	}
	h, _ := setup(t, fixedMode(profile.ModeEnforce))
	if result, err := h.handler.RunDueSchedules(context.Background(), governedNow()); err != nil || result.Dispatched != 1 || len(h.start.authorities) != 1 {
		t.Fatalf("Enforce: the mandate is the authority: %+v %v", result, err)
	}
}

// A valid delegated mandate runs as the schedule's author in Off, not as its
// subject; the mandate's authority never reaches the admission.
func TestDelegatedMandateGrantsNothingInOffAndAuditOnly(t *testing.T) {
	for _, mode := range []profile.Mode{profile.ModeOff, profile.ModeAudit} {
		t.Run(string(mode), func(t *testing.T) {
			h := newGovernedHarnessWith(t, fixedMode(mode), map[objectids.UserID]bool{ownerUserID: true, subjectUserID: true})
			versionID := seedPipeline(t, h.pool, homeSchema, "Nightly report", ownerUserID)
			h.saveSchedule(t, versionID, "*/5 * * * *", true)
			h.mandates.PutBinding("binding-1", objectids.ProjectIDFromTestNumber(1), versionID)
			h.mandates.PutMandate("background", objectids.ProjectIDFromTestNumber(1), mandate.KindDelegatedBackground, "binding-1", subjectUserID)
			h.attachSchedule(t, versionID, "background")
			if result, err := h.handler.RunDueSchedules(context.Background(), governedNow()); err != nil || result.Dispatched != 1 {
				t.Fatalf("tick: %+v %v", result, err)
			}
			request, _ := h.start.last()
			if request.ActorUserID != ownerUserID || len(h.start.authorities) != 0 {
				t.Fatalf("actor=%s authorities=%+v: the mandate must grant nothing", request.ActorUserID, h.start.authorities)
			}
		})
	}
}

// A revoked or expired mandate refuses in every mode.
func TestStoppedMandateRefusesInEveryMode(t *testing.T) {
	for _, mode := range []profile.Mode{profile.ModeOff, profile.ModeAudit, profile.ModeEnforce} {
		t.Run(string(mode), func(t *testing.T) {
			h := newGovernedHarnessWith(t, fixedMode(mode), map[objectids.UserID]bool{ownerUserID: true})
			versionID := seedPipeline(t, h.pool, homeSchema, "Nightly report", ownerUserID)
			h.saveSchedule(t, versionID, "*/5 * * * *", true)
			h.mandates.PutBinding("binding-1", objectids.ProjectIDFromTestNumber(1), versionID)
			h.mandates.PutMandate("auto", objectids.ProjectIDFromTestNumber(1), mandate.KindAutonomous, "binding-1", objectids.UserID{})
			h.mandates.Update("auto", func(m *mandate.Mandate) { m.State = mandate.StateRevoked; m.RevocationEpoch = 3 })
			h.attachSchedule(t, versionID, "auto")
			result, err := h.handler.RunDueSchedules(context.Background(), governedNow())
			if err != nil || result.Skipped != 1 || h.start.count() != 0 {
				t.Fatalf("a revoked mandate ran in %s: %+v %v", mode, result, err)
			}
			if after := h.readSchedule(t, versionID); after["last_result"] != "skipped_mandate_not_usable" {
				t.Fatalf("last_result = %v", after["last_result"])
			}
		})
	}
}

// An inbound trigger with no mandate runs on the legacy path in Off and Audit
// only; a revoked mandate refuses with 403.
func TestInboundTriggerFollowsTheMode(t *testing.T) {
	for _, mode := range []profile.Mode{profile.ModeOff, profile.ModeAudit} {
		t.Run(string(mode), func(t *testing.T) {
			h := newGovernedHarnessWith(t, fixedMode(mode), map[objectids.UserID]bool{ownerUserID: true})
			versionID, tokenID, secret := h.mintTrigger(t, homeProject, homeSchema, "Nightly report", ownerUserID)
			headers := map[string]string{"Authorization": "Bearer " + secret}
			response := h.do(t, http.MethodPost, inboundTarget(homeProject, tokenID), `{"input":"run it"}`, headers)
			if response.Code != http.StatusAccepted || len(h.start.authorities) != 0 {
				t.Fatalf("no mandate: status = %d authorities=%+v body = %s", response.Code, h.start.authorities, response.Body.String())
			}
			if len(h.start.resolutions) != 1 || h.start.resolutions[0].Mode != mode {
				t.Fatalf("resolutions = %+v", h.start.resolutions)
			}

			h.mandates.PutBinding("binding-1", objectids.ProjectIDFromTestNumber(1), versionID)
			h.mandates.PutMandate("auto", objectids.ProjectIDFromTestNumber(1), mandate.KindAutonomous, "binding-1", objectids.UserID{})
			h.mandates.Update("auto", func(m *mandate.Mandate) { m.State = mandate.StateRevoked; m.RevocationEpoch = 3 })
			if _, err := h.pool.Exec(context.Background(),
				`UPDATE p_00000000000000000000000000000001.pipeline_triggers SET mandate_id = 'auto' WHERE version_id = $1`, versionID); err != nil {
				t.Fatal(err)
			}
			response = h.do(t, http.MethodPost, inboundTarget(homeProject, tokenID), `{"input":"run it again"}`, headers)
			if response.Code != http.StatusForbidden || decode(t, response)["code"] != runmandate.CodeMandateNotUsable {
				t.Fatalf("revoked mandate: status = %d body = %s", response.Code, response.Body.String())
			}
		})
	}
}
