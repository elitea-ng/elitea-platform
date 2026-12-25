package pipelinetriggers

// Mandate-bound schedules and triggers (ADR-0039, issue #1122).
//
// With credential governance on, the composition root hands this package a
// runmandate.Service (WithGovernedRuns). Every schedule fire and inbound call
// then runs under the mandate attached to its row, and under nothing else:
//
//   - NO MANDATE, NO RUN. A schedule with no `mandate_id` is skipped with
//     `skipped_mandate_required` (MANDATE_REQUIRED); a trigger answers 403.
//     Both append a security audit decision event. There is no fallback to
//     `author_id`, to `created_by` or to any system identity.
//   - THE MANDATE IS RE-CHECKED AT EVERY FIRE: active, not expired, the
//     epochs of the mandate, its binding and its delegation current, its
//     binding bound to the version, and its scopes still covering the
//     schedule. The admission then writes it into the run's security
//     context (repos.bindMandateAuthority), where every lease renewal checks
//     its epoch again (#1121).
//   - THE SUBJECT IS THE MANDATE'S. A delegated_background mandate runs as
//     its subject user, whose project permission is still re-resolved at
//     fire time (rule 4 of the package doc). An autonomous mandate has no
//     subject: the run is attributed to the author or creator, and no
//     person's permission is its authority.
//   - A WEBHOOK'S CALLER IS EVIDENCE, NOT AUTHORITY. The inbound credential
//     still proves the caller; the security context records it as
//     CallerContextV1 only.
//
// Without the service none of this runs, no statement here is sent, and
// both entry points behave exactly as before, including the author reset.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/runmandate"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/runtime/securitycontext"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
)

// The governed schedule skips (tenant 0158 adds them to the CHECK).
const (
	resultSkippedMandateRequired = "skipped_mandate_required"
	resultSkippedMandateUnusable = "skipped_mandate_not_usable"
	resultSkippedMandateScope    = "skipped_mandate_scope"
)

// WithGovernedRuns makes every schedule fire and inbound call mandate-bound.
// The composition root passes it only with credential governance on; a nil
// service leaves the handler as it was.
func WithGovernedRuns(service *runmandate.Service) Option {
	return func(h *Handler) {
		if service != nil {
			h.governed = service
		}
	}
}

// attachedMandate reads the mandate attached to one row of table.
func (h *Handler) attachedMandate(ctx context.Context, schema, table string, id int64) (string, error) {
	var mandateID *string
	if err := h.pool.QueryRow(ctx, fmt.Sprintf(
		`SELECT mandate_id FROM %s.%s WHERE id = $1`, schema, table), id).Scan(&mandateID); err != nil {
		return "", err
	}
	if mandateID == nil {
		return "", nil
	}
	return *mandateID, nil
}

// scheduleTarget is what a schedule's mandate must cover.
//
// For a `workspace_thread` target (0159) the input is the prompt each
// occurrence starts with: that is the text the mandate's scope reads
// (runmandate.ScheduleInput, which the admin attach reads too).
func scheduleTarget(projectID objectids.ProjectID, schedule scheduleRow) runmandate.Target {
	input := runmandate.ScheduleInput(schedule.TargetKind, schedule.UserInput, schedule.Target.prompt())
	return runmandate.Target{
		Origin: runmandate.OriginPipelineSchedule, TenantProjectID: projectID,
		ResourceID: strconv.FormatInt(schedule.ID, 10), ApplicationVersionID: schedule.VersionID,
		Cron: schedule.Cron, Input: &input,
	}
}

// scheduleAuthority is the governed fire-time check of one schedule. It
// answers the admitted mandate (its authority only under Enforce; see
// runmandate.Service.AdmitUnattended), or the last_result and detail of the
// skip; an error is a fault of this deployment, not of the schedule.
func (h *Handler) scheduleAuthority(
	ctx context.Context, tenant scheduleTenant, schedule scheduleRow,
) (runmandate.Admitted, string, string, error) {
	mandateID, err := h.attachedMandate(ctx, tenant.Schema, "pipeline_schedules", schedule.ID)
	if err != nil {
		return runmandate.Admitted{}, "", "", err
	}
	target := scheduleTarget(tenant.ProjectID, schedule)
	admitted, err := h.governed.AdmitUnattended(ctx, mandateID, target)
	if err == nil {
		return admitted, "", "", nil
	}
	code := runmandate.Code(err)
	if code == "" {
		return runmandate.Admitted{}, "", "", err
	}
	if auditErr := h.governed.Refuse(ctx, target, mandateID, err); auditErr != nil {
		h.log().Error("pipelinetriggers: record the mandate refusal",
			"project_id", tenant.ProjectID, "schedule_id", schedule.ID, "err", auditErr)
	}
	result, detail := mandateSkip(code)
	return runmandate.Admitted{}, result, detail, nil
}

// mandateSkip is the settings-tab answer for a refusal code. The detail
// leads with the code, so a client can match it.
func mandateSkip(code string) (string, string) {
	switch code {
	case runmandate.CodeMandateRequired:
		return resultSkippedMandateRequired, code + ": attach a mandate to this schedule; governed schedules run only under one"
	case runmandate.CodeMandateScopeMismatch:
		return resultSkippedMandateScope, code + ": the mandate's scope no longer covers this schedule's cron or input"
	case runmandate.CodeMandateReleaseRolledBack:
		return resultSkippedMandateUnusable, code + ": " + releaseRolledBackAdvice
	default:
		return resultSkippedMandateUnusable, code + ": the attached mandate is not usable for this schedule"
	}
}

// releaseRolledBackAdvice is the caller-facing sentence of a
// MANDATE_RELEASE_ROLLED_BACK refusal.
const releaseRolledBackAdvice = "the agent was rolled back to an earlier release, and the attached mandate " +
	"binds the version this trigger names, not the release's version. Roll the agent forward to the " +
	"release of this version, or point the trigger at the release's version with a mandate bound to it"

// triggerMandateTarget is what a trigger's mandate must cover.
func triggerMandateTarget(projectID objectids.ProjectID, trigger triggerRow) runmandate.Target {
	resource := strconv.FormatInt(trigger.ID, 10)
	if trigger.WebhookID != "" {
		resource = trigger.WebhookID
	}
	return runmandate.Target{
		Origin: runmandate.OriginPipelineTrigger, TenantProjectID: projectID,
		ResourceID: resource, ApplicationVersionID: trigger.VersionID,
	}
}

// triggerAuthority is the governed check of one inbound call. ok false means
// the response is written.
func (h *Handler) triggerAuthority(
	w http.ResponseWriter, r *http.Request, schema string, projectID objectids.ProjectID, trigger triggerRow,
	record func(status int, projectID objectids.ProjectID, userID objectids.UserID, versionID objectids.ApplicationVersionID, reason string),
) (runmandate.Admitted, bool) {
	// A webhook holds its mandate on its own row, already read.
	mandateID, err := trigger.MandateID, error(nil)
	if trigger.WebhookID == "" {
		mandateID, err = h.attachedMandate(r.Context(), schema, "pipeline_triggers", trigger.ID)
	}
	if err != nil {
		h.log().Error("pipelinetriggers: read the trigger mandate", "err", err)
		record(http.StatusServiceUnavailable, projectID, trigger.CreatedBy, trigger.VersionID, "the mandate could not be read")
		writeError(w, http.StatusServiceUnavailable, "this trigger could not be checked")
		return runmandate.Admitted{}, false
	}
	target := triggerMandateTarget(projectID, trigger)
	admitted, err := h.governed.AdmitUnattended(r.Context(), mandateID, target)
	if err != nil {
		code := runmandate.Code(err)
		if code == "" {
			h.log().Error("pipelinetriggers: check the trigger mandate", "err", err)
			record(http.StatusServiceUnavailable, projectID, trigger.CreatedBy, trigger.VersionID, "the mandate could not be checked")
			writeError(w, http.StatusServiceUnavailable, "this trigger could not be checked")
			return runmandate.Admitted{}, false
		}
		if auditErr := h.governed.Refuse(r.Context(), target, mandateID, err); auditErr != nil {
			h.log().Error("pipelinetriggers: record the mandate refusal", "err", auditErr)
		}
		// The credential was accepted, so naming the cause is no oracle.
		record(http.StatusForbidden, projectID, trigger.CreatedBy, trigger.VersionID, code)
		writeJSON(w, http.StatusForbidden, map[string]any{
			"error": "this trigger has no usable mandate", "code": code,
		})
		return runmandate.Admitted{}, false
	}
	// The inbound credential proved the caller; it is recorded, not trusted.
	caller := "pipeline_trigger:" + strconv.FormatInt(trigger.ID, 10)
	if trigger.WebhookID != "" {
		caller = "inbound_webhook:" + trigger.WebhookID
	}
	admitted.Authority.Caller = securitycontext.Caller{
		AuthenticationSource: "pipeline_trigger." + trigger.AuthMode,
		CallingApplicationID: caller,
	}
	return admitted, true
}

// saveCovered is the governed save check: a schedule with an attached
// mandate keeps it, and the new cron and input must stay inside its scope.
// ok false means the response is written.
func (h *Handler) saveCovered(
	w http.ResponseWriter, r *http.Request, schema string, projectID objectids.ProjectID, versionID objectids.ApplicationVersionID, cron, input string,
	kind string, thread threadTarget,
) bool {
	existing, err := h.scheduleByVersion(r.Context(), schema, versionID)
	if errors.Is(err, ErrNotFound) {
		return true
	}
	if err != nil {
		h.log().Error("pipelinetriggers: read schedule", "err", err)
		writeError(w, http.StatusInternalServerError, "the schedule could not be read")
		return false
	}
	mandateID, err := h.attachedMandate(r.Context(), schema, "pipeline_schedules", existing.ID)
	if err != nil {
		h.log().Error("pipelinetriggers: read the schedule mandate", "err", err)
		writeError(w, http.StatusInternalServerError, "the schedule could not be read")
		return false
	}
	if mandateID == "" {
		return true
	}
	existing.Cron, existing.UserInput = cron, input
	existing.TargetKind, existing.Target = kind, thread
	switch err := h.governed.Covers(r.Context(), mandateID, scheduleTarget(projectID, existing)); {
	case err == nil, errors.Is(err, runmandate.ErrMandateNotFound):
		// A mandate that is gone stops the next fire; it does not block
		// the save.
		return true
	case errors.Is(err, runmandate.ErrScopeMismatch):
		writeJSON(w, http.StatusConflict, map[string]any{
			"error": "the schedule's mandate does not cover this cron or input",
			"code":  runmandate.CodeMandateScopeMismatch,
		})
		return false
	default:
		h.log().Error("pipelinetriggers: check the schedule mandate", "err", err)
		writeError(w, http.StatusInternalServerError, "the schedule's mandate could not be checked")
		return false
	}
}

// governedStartRefusal is the refusal code of a start the admission
// refused under its mandate: MANDATE_NOT_USABLE when the mandate changed
// after the fire-time check, MANDATE_RELEASE_ROLLED_BACK when the agent was
// rolled back to a release the mandate does not bind. Empty for any other
// error.
func governedStartRefusal(err error) string {
	switch {
	case errors.Is(err, repos.ErrRunAuthorityReleaseRolledBack):
		return runmandate.CodeMandateReleaseRolledBack
	case errors.Is(err, repos.ErrRunAuthorityNotUsable):
		return runmandate.CodeMandateNotUsable
	}
	return ""
}
