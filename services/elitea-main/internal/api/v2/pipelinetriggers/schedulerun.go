package pipelinetriggers

// The scheduled-run TICK — issue 193.
//
// One pass over every tenant that holds pipeline schedules. It is driven by
// elitea-main's platform scheduler (internal/application/scheduling), which
// already leases each occurrence across replicas, so this file owns product
// discovery and admission and owns NO clock, no replica claim and no occurrence
// ledger. The package doc states why the tick is here and not in
// services/elitea-scheduler, and what was carried across from it.
//
// # THE THREE RULES CARRIED FROM elitea-scheduler, RESTATED WHERE THEY APPLY
//
//  1. MAINTENANCE SUPPRESSES DISPATCH AND NOTHING ELSE. The switch is read once
//     per tick, from the same two `centry.platform_config` coordinates the
//     daemon reads. On a closed platform this pass starts nothing and returns.
//     It does not stop, so the window is re-checked every tick and work resumes
//     on the first pass after it closes.
//  2. A SUPPRESSED OR SKIPPED TICK DOES NOT STAMP `last_run`. `last_run` is the
//     record that a run HAPPENED. Writing it for a run nothing performed is
//     issue 305 reached by another route, and it would silently consume the
//     schedule's slot.
//  3. NO CATCH-UP STORM. Due-ness is `next(last_run) <= now`, so a schedule
//     that missed six hourly slots is due exactly ONCE when the reason clears.
//     Firing once per missed minute would land a whole backlog on a platform
//     that has just come back.
//
// # FAILURE IS PERMISSIVE, AND HERE THAT MEANS WORK CONTINUES
//
// An unreadable maintenance switch does NOT halt every tenant's schedules. That
// would be an outage this code caused rather than one an operator asked for,
// and it would look exactly like a maintenance window nobody opened. Same for
// one tenant's error: the pass records it against that schedule and continues
// to the next tenant, because one project's broken pipeline must not stop
// everybody else's cron.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	executionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/execution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/safety"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/credentialgovernance/profile"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/runtime/securitycontext"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/tenantschema"
)

// The maintenance switch's coordinates. They mirror
// platformconfig.SectionMaintenance and KeyMaintenanceEnabled, and
// elitea-scheduler restates the same two strings for the same reason: this is a
// DATABASE contract, and both readers must name the same row.
const (
	maintenanceSection    = "maintenance"
	maintenanceEnabledKey = "maintenance_enabled"
)

// maxSchedulesPerTick bounds one pass.
//
// A tick must finish inside its own cadence, and an unbounded pass over a
// platform with thousands of schedules would not. Reaching the bound is
// reported rather than hidden: the remaining rows stay due, because nothing
// stamped them, and the next pass takes them.
var maxSchedulesPerTick = 256

// TickResult reports what one pass did. Every field is a count of a DECISION,
// so a caller can tell "nothing was due" from "everything was suppressed".
type TickResult struct {
	Suppressed bool
	Tenants    int
	Considered int
	Dispatched int
	Skipped    int
	Failed     int
	Truncated  bool
	// CapacityRefused: the platform answered "no capacity" for a run. The
	// schedules of that kind were left for the next pass, nothing was stamped
	// for them, and the job asks for a retry with jitter (ADR-0078, issue
	// 4875).
	CapacityRefused bool
	// NotStarted is the number of due schedules the pass examined and did not
	// start (skipped, failed or refused). It is the metric
	// pipeline_schedule_due_not_started.
	NotStarted int

	// permanent counts the due schedules whose last answer was a skip that
	// does not clear by itself (see permanentSkip). They have a budget of
	// their own, so they cannot use up the one of the schedules that run.
	permanent int
	// deferred counts the schedules left for the next pass without asking,
	// because a run of the same kind was refused for capacity in this pass.
	deferred int
	// refusedKinds holds the target kinds the platform refused for capacity.
	refusedKinds map[string]bool
	// resumeAfter is the cursor for the next pass when a run was refused for
	// capacity: the tenant before the first refused one, or the refused tenant
	// itself when it already started a run in this pass (the others are next).
	resumeAfter string
}

// noteFirstRefusal sets resumeAfter for the tenant in which the pass met its
// first capacity refusal.
func (r *TickResult) noteFirstRefusal(before, tenant string, startedInTenant bool) {
	r.resumeAfter = before
	if startedInTenant {
		r.resumeAfter = tenant
	}
}

// permanentSkip reports whether a schedule's last answer was a skip that stays
// until somebody changes something: the author lost the permission, the
// version is gone, or the mandate is unusable. Such a schedule is due at every
// pass and never starts; it must not use up the budget of the others.
func permanentSkip(lastResult *string) bool {
	if lastResult == nil {
		return false
	}
	switch *lastResult {
	case resultSkippedAuth, resultSkippedMissing,
		resultSkippedMandateRequired, resultSkippedMandateUnusable, resultSkippedMandateScope:
		return true
	}
	return false
}

// healthyBudgetUsed is the number of examined schedules that count against
// maxSchedulesPerTick.
func (r *TickResult) healthyBudgetUsed() int { return r.Considered - r.permanent - r.deferred }

// RunDueSchedules performs one pass.
func (h *Handler) RunDueSchedules(ctx context.Context, now time.Time) (TickResult, error) {
	var result TickResult
	if h == nil || h.pool == nil {
		return result, errors.New("pipelinetriggers: no database for the schedule tick")
	}
	if h.maintenanceActive(ctx) {
		h.log().Info("pipelinetriggers: maintenance mode is active; not dispatching pipeline schedules")
		result.Suppressed = true
		return result, nil
	}
	tenants, err := h.scheduleTenants(ctx)
	if err != nil {
		return result, err
	}
	result.Tenants = len(tenants)

	// The pass starts after the tenant the last cut-off pass finished and wraps
	// around (schedulecursor.go): tenants that come late in name order get their
	// turn even while the first ones keep their due schedules (a run that is
	// refused is not stamped, so it stays due).
	after := h.loadScheduleCursor(ctx)
	finished := after // the last tenant whose due schedules were all examined
	fullVisits := 0
	stoppedIn := ""
	for _, tenant := range rotateAfter(tenants, after) {
		if result.healthyBudgetUsed() >= maxSchedulesPerTick {
			result.Truncated = true
			break
		}
		if err := ctx.Err(); err != nil {
			return result, err // the cursor stays where it was: nothing is skipped for good
		}
		refusedBefore, dispatchedBefore := result.CapacityRefused, result.Dispatched
		complete := h.runTenantSchedules(ctx, tenant, now, &result)
		if result.CapacityRefused && !refusedBefore {
			result.noteFirstRefusal(finished, tenant.Name, result.Dispatched > dispatchedBefore)
		}
		if !complete {
			stoppedIn = tenant.Name
			break
		}
		finished = tenant.Name
		fullVisits++
	}
	result.NotStarted = result.Considered - result.Dispatched
	recordScheduleDueNotStarted(ctx, result.NotStarted)
	if next := nextScheduleCursor(finished, stoppedIn, fullVisits, &result); next != after {
		h.saveScheduleCursor(ctx, next)
	}
	return result, nil
}

// scheduleTenant is one tenant schema the tick visits.
type scheduleTenant struct {
	ProjectID objectids.ProjectID
	Schema    string
	// Name is the schema's catalogue name; the tenants are in its order and the
	// cursor of the pass is one of these names.
	Name string
}

// scheduleTenants finds the tenant schemas that actually HOLD the table.
//
// It reads the PostgreSQL catalogue rather than `centry.project`, and that is
// the point: a project whose tenant schema has not yet run migration 0133 has
// no `pipeline_schedules` to scan, and asking it for one every minute would
// raise 42P01 once per project per tick during a rollout. The catalogue answers
// "which schemas can be scanned" directly.
//
// The schema NAME is re-derived through `tenantschema.Quote` from the project
// id parsed out of it, never interpolated from the catalogue string. A
// catalogue read is trusted less than it looks: this query's result becomes
// statement TEXT, and quoting it with the same helper every request path uses
// keeps one rule for that in the service instead of two.
func (h *Handler) scheduleTenants(ctx context.Context) ([]scheduleTenant, error) {
	rows, err := h.pool.Query(ctx, `
SELECT namespace.nspname
  FROM pg_class AS table_entry
  JOIN pg_namespace AS namespace ON namespace.oid = table_entry.relnamespace
 WHERE table_entry.relname = 'pipeline_schedules'
   AND table_entry.relkind = 'r'
   AND `+tenantschema.SQLIsSchema("namespace.nspname")+`
 ORDER BY namespace.nspname`)
	if err != nil {
		return nil, fmt.Errorf("pipelinetriggers: list schedule tenants: %w", err)
	}
	defer rows.Close()
	var tenants []scheduleTenant
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		text, ok := tenantschema.ProjectID(name)
		if !ok {
			continue
		}
		projectID, ok := objectids.Param[objectids.ProjectID](text)
		if !ok {
			continue
		}
		schema, err := tenantschema.Quote(projectID.String())
		if err != nil {
			continue
		}
		tenants = append(tenants, scheduleTenant{ProjectID: projectID, Schema: schema, Name: name})
	}
	return tenants, rows.Err()
}

// runTenantSchedules examines the due schedules of one tenant. It reports
// whether it examined all of them: false when the pass ran out of its budget
// inside this tenant.
func (h *Handler) runTenantSchedules(
	ctx context.Context, tenant scheduleTenant, now time.Time, result *TickResult,
) bool {
	schedules, err := h.activeSchedules(ctx, tenant.Schema)
	if err != nil {
		// One tenant's failure is not the platform's. Recorded and stepped
		// over; the rows stay due because nothing stamped them.
		h.log().Error("pipelinetriggers: list active schedules",
			"project_id", tenant.ProjectID, "err", err)
		return true
	}
	// The schedules that run come first; the ones that have been skipped for a
	// reason that stays are examined after them, from a start that moves every
	// minute, so the same first rows never use up the pass and every one of them
	// is looked at again within a few minutes (they may have been repaired).
	var healthy, stuck []scheduleRow
	for _, schedule := range schedules {
		if !timeToRun(schedule, now) {
			continue
		}
		if permanentSkip(schedule.LastResult) {
			stuck = append(stuck, schedule)
		} else {
			healthy = append(healthy, schedule)
		}
	}
	if len(stuck) > 1 {
		start := int(now.Unix()/60) % len(stuck)
		stuck = append(append([]scheduleRow(nil), stuck[start:]...), stuck[:start]...)
	}
	for _, schedule := range healthy {
		if result.healthyBudgetUsed() >= maxSchedulesPerTick {
			result.Truncated = true
			return false
		}
		result.Considered++
		h.fireSchedule(ctx, tenant, schedule, now, result)
	}
	for _, schedule := range stuck {
		if result.permanent >= maxSchedulesPerTick {
			break
		}
		result.Considered++
		result.permanent++
		h.fireSchedule(ctx, tenant, schedule, now, result)
	}
	return true
}

// timeToRun is elitea-scheduler's rule, unchanged: a row that has never run is
// due, and otherwise the next occurrence after the LAST RUN must have passed.
//
// An unparseable expression answers FALSE. The write path refuses one, so a row
// holding one arrived some other way; firing it on an unknown cadence would be
// worse than not firing it, and `last_result` is not touched because nothing
// about the row changed.
//
// The cron is evaluated in the schedule's own time zone (0261, nil is UTC), and
// a schedule never fires twice inside minScheduleInterval: the save refuses a
// cron that could, so this only holds back a row saved before the rule existed.
// The gap is measured from the minute last_run fell in, because the tick stamps
// the moment it ran and a fire a few seconds late must not push the next
// five-minute fire a whole tick later.
func timeToRun(schedule scheduleRow, now time.Time) bool {
	if schedule.LastRun == nil {
		return true
	}
	if now.Sub(schedule.LastRun.Truncate(time.Minute)) < minScheduleInterval {
		return false
	}
	next, ok := nextRunIn(schedule.Cron, scheduleZoneOf(schedule.Timezone), *schedule.LastRun)
	if !ok {
		return false
	}
	return !next.After(now)
}

func (h *Handler) fireSchedule(
	ctx context.Context, tenant scheduleTenant, schedule scheduleRow, now time.Time, result *TickResult,
) {
	if result.refusedKinds[schedule.TargetKind] {
		// A run of this kind was refused for capacity in this pass: asking
		// again would meet the same answer. Nothing is written; the schedule
		// stays due and the retry of the job takes it.
		result.deferred++
		result.Skipped++
		return
	}
	started := time.Now()
	record := func(outcome, detail, executionID string) {
		if err := h.recordScheduleOutcome(
			ctx, tenant.Schema, schedule.ID, outcome, detail, executionID, now,
		); err != nil {
			h.log().Error("pipelinetriggers: record schedule outcome",
				"project_id", tenant.ProjectID, "schedule_id", schedule.ID, "err", err)
		}
		h.recordScheduleAudit(ctx, tenant.ProjectID, schedule, outcome, detail, time.Since(started))
	}

	// OVERLAP. Asked before the run is authorized, because a schedule whose
	// previous run is still going must not start a second one even if
	// everything else about it is fine.
	thread := schedule.TargetKind == TargetKindWorkspaceThread
	var active bool
	var err error
	if thread {
		// A thread target makes no conversation of its own: the overlap is
		// the run its last occurrence started (last_execution_id), and the
		// chain that run is the root of.
		active, err = h.threadRunActive(ctx, tenant.ProjectID, schedule)
	} else {
		active, err = h.previousRunActive(ctx, tenant.Schema, schedule.ID)
	}
	if err != nil {
		h.log().Error("pipelinetriggers: overlap check", "schedule_id", schedule.ID, "err", err)
		result.Failed++
		record(resultFailed, "the previous run could not be checked", "")
		return
	}
	if active {
		result.Skipped++
		record(resultSkippedOverlap, "the previous run has not finished", "")
		return
	}

	// GOVERNED: the attached mandate, checked now, or no run (governed.go).
	var authority *securitycontext.RunAuthority
	var resolution *profile.Resolution
	if h.governed != nil {
		admitted, skip, detail, err := h.scheduleAuthority(ctx, tenant, schedule)
		switch {
		case err != nil:
			h.log().Error("pipelinetriggers: mandate check", "schedule_id", schedule.ID, "err", err)
			result.Failed++
			record(resultFailed, "the schedule's mandate could not be checked", "")
			return
		case skip != "":
			result.Skipped++
			record(skip, detail, "")
			return
		}
		// Under Off and Audit only the mandate was a stop check: the run has
		// no authority and the author's own permission is checked as for a
		// schedule with no mandate (ADR-0039 Amendment 2, A2.2).
		resolution = &admitted.Resolution
		if admitted.Enforced() {
			authority = &admitted.Authority
		}
	}

	request := runRequest{
		ProjectID:   tenant.ProjectID,
		ActorUserID: schedule.AuthorID,
		VersionID:   schedule.VersionID,
		Input:       scheduledPipelineInput(schedule.UserInput),
		Origin:      OriginSchedule,
		TimeZone:    scheduleZoneOf(schedule.Timezone).String(),
		ScheduleID:  schedule.ID,
		Authority:   authority,
		Resolution:  resolution,
	}
	if authority != nil {
		request.MandateTarget = scheduleTarget(tenant.ProjectID, schedule)
	}
	var outcome runOutcome
	if thread {
		// A cloud turn on the handed-off thread (workspacethread.go), with
		// the prompt as its message.
		request.Input = ""
		outcome, err = h.admitThread(ctx, tenant.Schema, request, schedule.Target,
			scheduleQuestionID(tenant.ProjectID, schedule.ID, now))
		if skip, detail := threadOutcome(err); skip != "" {
			if skip == resultFailed {
				h.log().Error("pipelinetriggers: scheduled thread turn refused",
					"project_id", tenant.ProjectID, "schedule_id", schedule.ID, "err", err)
				result.Failed++
			} else {
				result.Skipped++
			}
			record(skip, detail, "")
			return
		}
	} else {
		outcome, err = h.admit(ctx, tenant.Schema, request)
	}
	switch {
	case errors.Is(err, safety.ErrExecutionSuspended):
		// The kill switch (ADR-0041 decision 1). The tenant table's result
		// CHECK has no "suspended" value, so the row says failed and the
		// detail says why; the next tick tries again.
		result.Skipped++
		code := safety.ErrorCode
		if suspended, ok := safety.AsSuspended(err); ok {
			code = suspended.Code()
		}
		record(resultFailed, "skipped: an administrator suspended execution ("+code+")", "")
	case governedStartRefusal(err) != "":
		result.Skipped++
		_, detail := mandateSkip(governedStartRefusal(err))
		record(resultSkippedMandateUnusable, detail, "")
	case errors.Is(err, ErrRunForbidden):
		result.Skipped++
		record(resultSkippedAuth,
			"the schedule author no longer holds "+RunPermission+" in this project", "")
	case errors.Is(err, ErrVersionNotRunnable):
		result.Skipped++
		record(resultSkippedMissing, "the pipeline version is gone or is not a pipeline", "")
	case errors.Is(err, ErrInvalidInput), errors.Is(err, ErrInputTooLarge):
		// The schedule's own stored input, so retrying the next tick cannot
		// help. Named, so the settings tab says what to fix, and logged,
		// because that one sentence is otherwise all an operator has.
		h.log().Warn("pipelinetriggers: scheduled run input refused",
			"project_id", tenant.ProjectID, "schedule_id", schedule.ID, "err", err)
		result.Failed++
		record(resultFailed, "the schedule's `input` is not valid run input", "")
	case errors.Is(err, executionapp.ErrAdmissionCapacityExhausted):
		// The platform has no room for a run of this kind now (ADR-0078, issue
		// 4875). The pass goes on, because a schedule of another kind may still
		// start; the schedules of this kind are left for the next pass without
		// asking again (the top of fireSchedule). The job retries with jitter. last_run is NOT stamped (recordSchedule
		// Outcome moves it only on a dispatch), so the schedule is due again,
		// once, when capacity returns. The outcome row says why; no audit event,
		// because the attempt is repeated within seconds and a refusal for
		// capacity is not a decision about this schedule.
		result.Skipped++
		result.CapacityRefused = true
		if result.refusedKinds == nil {
			result.refusedKinds = map[string]bool{}
		}
		result.refusedKinds[schedule.TargetKind] = true
		if recordErr := h.recordScheduleOutcome(ctx, tenant.Schema, schedule.ID, resultFailed,
			"skipped: the platform has no capacity for a new run; it is tried again shortly", "", now); recordErr != nil {
			h.log().Error("pipelinetriggers: record schedule outcome",
				"project_id", tenant.ProjectID, "schedule_id", schedule.ID, "err", recordErr)
		}
	case err != nil:
		h.log().Error("pipelinetriggers: scheduled run failed",
			"project_id", tenant.ProjectID, "schedule_id", schedule.ID, "err", err)
		result.Failed++
		record(resultFailed, "the run could not be started", "")
	default:
		result.Dispatched++
		record(resultDispatched, "", outcome.ExecutionID)
	}
}

// previousRunActiveSQL names the source as a LITERAL: the partial index of
// tenant 0286 (chat_conversations_pipeline_schedule_idx) has that predicate,
// and a bound parameter would hide it from the planner in a reused plan.
const previousRunActiveSQL = `
SELECT EXISTS (
    SELECT 1
      FROM %[1]s.chat_message_group AS response
      JOIN %[1]s.chat_conversations AS conversation
        ON conversation.id = response.conversation_id
     WHERE conversation.source = 'pipeline_trigger'
       AND conversation.meta ->> 'schedule_id' = $1
       AND response.is_streaming
)`

// previousRunActive reports whether this schedule's last run is still going.
//
// It reads the CHAT PROJECTION — a response group with `is_streaming` still
// set — rather than the runtime execution row, for the same reason MCP's settle
// poll does: the projection commits the terminal state for every ending,
// including a failure, in one transaction. A run that failed leaves no terminal
// event on the replay stream, so a check built on that stream would treat a
// failed run as forever active and would suppress the schedule for good.
func (h *Handler) previousRunActive(ctx context.Context, schema string, scheduleID objectids.ObjectID) (bool, error) {
	var active bool
	err := h.pool.QueryRow(ctx, fmt.Sprintf(previousRunActiveSQL, schema), scheduleID.String()).Scan(&active)
	if err != nil {
		return false, err
	}
	return active, nil
}

// maintenanceActive reports whether an operator has closed the platform.
//
// An absent row means no window — the switch has never been written, which is
// the state of every deployment that has not used the feature. Every failure
// mode returns FALSE and lets work continue; see this file's header.
func (h *Handler) maintenanceActive(ctx context.Context) bool {
	var raw []byte
	err := h.pool.QueryRow(ctx, `
SELECT value FROM centry.platform_config
 WHERE section = $1 AND key = $2
 LIMIT 1`, maintenanceSection, maintenanceEnabledKey).Scan(&raw)
	if err != nil {
		// pgx reports "no rows" here, which is the common case and not worth a
		// log line; anything else is, but neither halts the pass.
		if !strings.Contains(err.Error(), "no rows") {
			h.log().Error("pipelinetriggers: maintenance switch unreadable; continuing to dispatch", "err", err)
		}
		return false
	}
	var enabled bool
	if err := json.Unmarshal(raw, &enabled); err != nil {
		// A value of another type is a row this platform did not write — the
		// admin surface type-checks every field. Treating it as "on" would halt
		// every tenant's scheduled work on one malformed row.
		h.log().Error("pipelinetriggers: maintenance switch is not a boolean; continuing to dispatch", "err", err)
		return false
	}
	return enabled
}

// recordScheduleAudit writes the operator-facing half of failure visibility.
//
// It is written for EVERY outcome, not only failures. "This schedule fired at
// 03:00 as user 42" is the row that answers who a run belonged to, and a trail
// that holds only the failures cannot answer it.
func (h *Handler) recordScheduleAudit(
	ctx context.Context, projectID objectids.ProjectID, schedule scheduleRow, outcome, detail string, elapsed time.Duration,
) {
	if h == nil || h.recorder == nil {
		return
	}
	action := "pipeline schedule " + outcome
	if detail != "" {
		action += " — " + detail
	}
	status := int32(http.StatusAccepted)
	if outcome != resultDispatched {
		status = int32(http.StatusConflict)
	}
	// A duration is ALWAYS recorded. The Audit Trail's heatmap buckets rows into
	// five duration bands, and a row with no duration belongs to no band — so it
	// disappears from the view an operator uses to find slow work.
	duration := float64(elapsed.Microseconds()) / 1000
	// `schedule` is one of the two event types the admin Audit Trail files on
	// its SYSTEM tab (apps/elitea-web/src/pages/admin/auditPalette.json). A
	// scheduled pipeline run belongs there and not on the user tab: no person
	// made the request.
	h.recorder.Record(context.WithoutCancel(ctx), audit.Event{
		Timestamp:  time.Now().UTC(),
		EventType:  audit.EventTypeSchedule,
		Action:     action,
		ProjectID:  &projectID,
		UserGUID:   audit.UserGUID(schedule.AuthorID),
		StatusCode: &status,
		DurationMS: &duration,
		IsError:    outcome == resultFailed,
		EntityType: "pipeline",
		EntityGUID: audit.GUID(schedule.VersionID),
	})
}

// scheduledFirstMessage is the first message of a pipeline run a schedule
// started when the schedule has no input of its own (issue 3782, v1 parity),
// the counterpart of `[Webhook triggered: <provider>]`.
const scheduledFirstMessage = "[Scheduled execution triggered]"

// scheduledPipelineInput is the text a scheduled run starts with: the
// schedule's own input as written, else the fixed label.
func scheduledPipelineInput(input string) string {
	if strings.TrimSpace(input) != "" {
		return input
	}
	return scheduledFirstMessage
}
