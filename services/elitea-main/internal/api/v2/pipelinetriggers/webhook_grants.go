package pipelinetriggers

// The ends of a webhook grant (ADR-0069 decision 14; issue 4560): the lapse
// that follows a change, the sweep that follows the clock and the platform
// switch, and the project switch. The store (repos.WebhookGrantStore) writes
// the rows; this file adds what every end must also do: write an audit row and
// tell the owner. A lapse is always a pause-and-ask for the next run: the
// webhook stays active, and its runs ask again as they did before the grant.
//
// THE RUN-TIME CHECK IS NOT HERE. Every delivery re-reads the grant row and
// the switches before it hands a grant to the run (webhook_grant_admit.go), so a
// run never relies on this file having run first. The lapse here makes the
// STATE tell the truth, so a screen and the audit log agree with the check.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/google/uuid"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/notifications"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/tenantschema"
)

// The audit actions of a grant.
const (
	webhookActionGrantCreated   = "inbound_webhook.grant_created"
	webhookActionGrantRenewed   = "inbound_webhook.grant_renewed"
	webhookActionGrantWithdrawn = "inbound_webhook.grant_withdrawn"
	webhookActionGrantLapsed    = "inbound_webhook.grant_lapsed"
	webhookActionGrantSwitch    = "inbound_webhook.grant_switch_changed"
)

// VoidWebhookGrants is the GrantVoider the handler composes: it lapses the
// active grant of a webhook for reason, writes the audit row and tells the
// owner. A webhook with no grant is not an error.
func (h *Handler) VoidWebhookGrants(
	ctx context.Context, projectID objectids.ProjectID, webhookID uuid.UUID, reason string,
) error {
	if h == nil || h.grantStore == nil {
		return nil
	}
	grant, ended, err := h.grantStore.Lapse(ctx, projectID, webhookID, reason)
	if err != nil {
		return fmt.Errorf("pipelinetriggers: lapse the grant of a webhook: %w", err)
	}
	if ended {
		h.afterGrantsEnded(ctx, []repos.LapsedWebhookGrant{{ProjectID: projectID, Grant: grant}})
	}
	return nil
}

// voidGrant lapses the grant of a webhook after a change to the webhook, and
// logs a failure. The delivery check (webhook_grant_admit.go) judges every
// run again, so a failure here never lets a run use a grant that no longer
// holds; it only leaves the row to the next delivery or the sweep to end.
func (h *Handler) voidGrant(ctx context.Context, projectID objectids.ProjectID, webhookID uuid.UUID, reason string) {
	if err := h.VoidWebhookGrants(context.WithoutCancel(ctx), projectID, webhookID, reason); err != nil {
		h.log().Error("pipelinetriggers: the grant of a webhook could not be lapsed", "reason", reason, "err", err)
	}
}

// afterGrantsEnded writes the audit row of each lapsed grant and tells its
// owner. A failure of either is logged: the grant has ended, and nothing here
// may bring it back.
func (h *Handler) afterGrantsEnded(ctx context.Context, lapsed []repos.LapsedWebhookGrant) {
	ctx = context.WithoutCancel(ctx)
	ids := make([]string, 0, len(lapsed))
	for _, item := range lapsed {
		h.recordGrantEvent(ctx, webhookActionGrantLapsed, item.ProjectID, item.Grant)
		h.notifyGrantEnded(ctx, item.ProjectID, item.Grant)
		ids = append(ids, item.Grant.ID.String())
	}
	// A run that started under the grant stops with it.
	h.stopGrantRuns(ctx, objectids.ProjectID{}, ids)
}

// recordGrantEvent writes the audit row of a grant event that has no request
// of its own (a lapse the clock or a switch caused). The action says what
// happened; the entity is the webhook; the person is the owner of the grant.
func (h *Handler) recordGrantEvent(
	ctx context.Context, action string, projectID objectids.ProjectID, grant repos.WebhookGrant,
) {
	if h.recorder == nil {
		return
	}
	statusCode := int32(http.StatusOK)
	event := audit.Event{
		Timestamp:  time.Now().UTC(),
		EventType:  audit.EventTypeAdminTask,
		Action:     action,
		StatusCode: &statusCode,
		EntityType: "inbound_webhook",
		EntityName: grant.WebhookID.String(),
		ProjectID:  &projectID,
		UserGUID:   audit.UserGUID(grant.OwnerID),
	}
	if grant.VersionID.Valid() {
		event.EntityGUID = audit.GUID(grant.VersionID)
	}
	if grant.LapseReason != "" {
		event.HTTPRoute = "grant:" + grant.LapseReason
	}
	h.recorder.Record(ctx, event)
}

// recordGrantSwitch writes the audit row of a change of the project switch.
func (h *Handler) recordGrantSwitch(ctx context.Context, projectID objectids.ProjectID, on bool, by objectids.UserID) {
	if h.recorder == nil {
		return
	}
	statusCode := int32(http.StatusOK)
	route := "grant_switch:off"
	if on {
		route = "grant_switch:on"
	}
	h.recorder.Record(ctx, audit.Event{
		Timestamp: time.Now().UTC(), EventType: audit.EventTypeAdminTask, Action: webhookActionGrantSwitch,
		StatusCode: &statusCode, EntityType: "project", EntityName: projectID.String(), ProjectID: &projectID,
		UserGUID: audit.UserGUID(by), HTTPRoute: route,
	})
}

// grantEndedMessage is what the owner reads.
func grantEndedMessage(name, reason string) string {
	if reason == "" {
		reason = "withdrawn"
	}
	text := map[string]string{
		repos.WebhookGrantLapseOwnerChange:    "its owner changed",
		repos.WebhookGrantLapseOwnerAccess:    "its owner has no access to the project any more",
		repos.WebhookGrantLapseVersionMoved:   "the webhook now runs another version",
		repos.WebhookGrantLapseToolsChanged:   "the tools of the agent version changed",
		repos.WebhookGrantLapseSuspended:      "the webhook was suspended",
		repos.WebhookGrantLapseRevoked:        "the webhook was revoked",
		repos.WebhookGrantLapseSecretChanged:  "the secret of the webhook changed",
		repos.WebhookGrantLapseAuthMode:       "the way the webhook is signed changed",
		repos.WebhookGrantLapseExpired:        "it reached its end date",
		repos.WebhookGrantLapsePlatformOff:    "an administrator turned webhook grants off for the platform",
		repos.WebhookGrantLapseProjectOff:     "webhook grants were turned off in the project",
		repos.WebhookGrantLapseAgentSuspended: "the agent was suspended",
		repos.WebhookGrantLapseMandateEnded:   "the mandate of the webhook ended",
		repos.WebhookGrantLapsePolicyChanged:  "a rule of the platform now requires a person to approve one of its tools",
		"withdrawn":                           "an administrator withdrew it",
	}[reason]
	if text == "" {
		text = "it was ended"
	}
	return "The webhook " + name + " no longer runs tools without asking: " + text +
		". Its runs ask for approval again."
}

// notifyGrantEnded tells the owner of the grant that it ended. It never fails
// the caller.
func (h *Handler) notifyGrantEnded(ctx context.Context, projectID objectids.ProjectID, grant repos.WebhookGrant) {
	schema, err := tenantschema.Quote(projectID.String())
	if err != nil {
		return
	}
	var name string
	if err := h.pool.QueryRow(ctx, fmt.Sprintf(
		`SELECT name FROM %s.inbound_webhooks WHERE id = $1::uuid`, schema), grant.WebhookID.String()).Scan(&name); err != nil {
		h.log().Warn("pipelinetriggers: could not read a webhook for a grant notice", "err", err)
		return
	}
	endedBy := ""
	if grant.EndedBy != nil {
		endedBy = grant.EndedBy.String()
	}
	meta, err := json.Marshal(map[string]any{
		"message":      grantEndedMessage(name, grant.LapseReason),
		"webhook_id":   grant.WebhookID.String(),
		"webhook_name": name,
		"reason":       grantEndReason(grant),
		"ended_by":     endedBy,
	})
	if err != nil {
		return
	}
	if _, err := h.pool.Exec(ctx, `
INSERT INTO centry.notifications (id, is_seen, project_id, user_id, meta, event_type, created_at, updated_at)
VALUES (gen_random_uuid(), FALSE, $1::uuid, $2, $3::jsonb, $4, now(), now())`,
		projectID, grant.OwnerID, string(meta), string(notifications.EventTypeInboundWebhookGrantEnded)); err != nil {
		h.log().Warn("pipelinetriggers: could not tell the owner a grant ended", "err", err)
	}
}

// notifyOwner writes one notification of a grant to its owner. It never fails
// the caller.
func (h *Handler) notifyOwner(
	ctx context.Context, projectID objectids.ProjectID, owner objectids.UserID, eventType notifications.EventType,
	meta map[string]any,
) {
	raw, err := json.Marshal(meta)
	if err != nil {
		return
	}
	if _, err := h.pool.Exec(ctx, `
INSERT INTO centry.notifications (id, is_seen, project_id, user_id, meta, event_type, created_at, updated_at)
VALUES (gen_random_uuid(), FALSE, $1::uuid, $2, $3::jsonb, $4, now(), now())`,
		projectID, owner, string(raw), string(eventType)); err != nil {
		h.log().Warn("pipelinetriggers: could not write a grant notice", "event", string(eventType), "err", err)
	}
}

// webhookName reads the name of a webhook for a notice; empty when it cannot.
func (h *Handler) webhookName(ctx context.Context, schema string, id uuid.UUID) string {
	var name string
	if err := h.pool.QueryRow(ctx, fmt.Sprintf(
		`SELECT name FROM %s.inbound_webhooks WHERE id = $1::uuid`, schema), id.String()).Scan(&name); err != nil {
		return ""
	}
	return name
}

var grantLimitText = map[string]string{
	repos.GrantLimitRunsPerHour: "the number of runs it may start in one hour",
	repos.GrantLimitUsesPerDay:  "the number of tool uses it allows in one day",
	repos.GrantLimitSpendPerDay: "the spend it allows in one day",
}

// notifyGrantLimit tells the owner that a limit stopped the grant. Once per
// period: the store says which delivery is the first to find the limit.
func (h *Handler) notifyGrantLimit(
	ctx context.Context, schema string, projectID objectids.ProjectID, grant repos.WebhookGrant, limit string,
) {
	name := h.webhookName(ctx, schema, grant.WebhookID)
	h.notifyOwner(ctx, projectID, grant.OwnerID, notifications.EventTypeInboundWebhookGrantLimit, map[string]any{
		"message": "The webhook " + name + " reached " + grantLimitText[limit] +
			". Its runs ask for approval until the period ends.",
		"webhook_id": grant.WebhookID.String(), "webhook_name": name, "limit": limit,
	})
}

// SendWebhookGrantUseCounts tells each owner how many times a grant let a tool
// run without asking on each finished day, once for each day. It returns how
// many notices it wrote.
func (h *Handler) SendWebhookGrantUseCounts(ctx context.Context) (int, error) {
	if h == nil || h.grantStore == nil {
		return 0, nil
	}
	projects, err := h.grantStore.ProjectsWithWebhooks(ctx)
	if err != nil {
		return 0, fmt.Errorf("pipelinetriggers: list the projects with webhooks: %w", err)
	}
	sent := 0
	for _, project := range projects {
		if ctx.Err() != nil {
			return sent, ctx.Err()
		}
		schema, err := tenantschema.Quote(project.String())
		if err != nil {
			continue
		}
		counts, err := h.grantStore.TakeDailyUses(ctx, project)
		if err != nil {
			h.log().Error("pipelinetriggers: could not read the use counts of a project", "err", err)
			continue
		}
		for _, count := range counts {
			name := h.webhookName(ctx, schema, count.WebhookID)
			day := count.Day.UTC().Format("2006-01-02")
			h.notifyOwner(ctx, project, count.OwnerID, notifications.EventTypeInboundWebhookGrantUses, map[string]any{
				"message":    fmt.Sprintf("On %s the webhook %s ran tools without asking %d times.", day, name, count.Uses),
				"webhook_id": count.WebhookID.String(), "webhook_name": name, "day": day, "uses": count.Uses,
			})
			sent++
		}
	}
	return sent, nil
}

// grantEndReason is the reason a grant shows: its lapse reason, or withdrawn.
func grantEndReason(grant repos.WebhookGrant) string {
	if grant.State == repos.WebhookGrantWithdrawn {
		return "withdrawn"
	}
	return grant.LapseReason
}

// SweepWebhookGrants ends the grants whose end has passed and, when the
// platform switch is not `allowed`, every grant. It returns how many ended.
// The delivery path checks both again at every call, so a sweep that is late
// changes what the screens show and never what a run may do.
func (h *Handler) SweepWebhookGrants(ctx context.Context) (int, error) {
	if h == nil || h.grantStore == nil {
		return 0, nil
	}
	settings, err := h.grantStore.PlatformSettings(ctx)
	if err != nil {
		return 0, fmt.Errorf("pipelinetriggers: read the webhook grant settings: %w", err)
	}
	projects, err := h.grantStore.ProjectsWithWebhooks(ctx)
	if err != nil {
		return 0, fmt.Errorf("pipelinetriggers: list the projects with webhooks: %w", err)
	}
	ended := 0
	for _, project := range projects {
		if ctx.Err() != nil {
			return ended, ctx.Err()
		}
		var lapsed []repos.LapsedWebhookGrant
		var projectErr error
		if settings.Allowed {
			lapsed, projectErr = h.grantStore.LapseProjectExpired(ctx, project)
		} else {
			lapsed, projectErr = h.grantStore.LapseProjectForPlatform(ctx, project)
		}
		if projectErr != nil {
			h.log().Error("pipelinetriggers: could not end the grants of a project", "err", projectErr)
			continue
		}
		h.afterGrantsEnded(ctx, lapsed)
		ended += len(lapsed)
		ended += h.sweepMandates(ctx, project)
	}
	return ended, nil
}

// sweepMandates ends the grants whose mandate is no longer active, under
// credential governance (ADR-0069 decision 14, rule 11). A webhook whose
// mandate ended refuses every delivery before the grant is read, so the check of
// the delivery never sees it; this is what ends the grant and tells the owner.
func (h *Handler) sweepMandates(ctx context.Context, project objectids.ProjectID) int {
	if h.governed == nil {
		return 0
	}
	schema, err := tenantschema.Quote(project.String())
	if err != nil {
		return 0
	}
	grants, err := h.grantStore.ActiveInProject(ctx, project, 1000)
	if err != nil {
		h.log().Error("pipelinetriggers: could not list the grants of a project for the mandate check", "err", err)
		return 0
	}
	ended := 0
	for _, grant := range grants {
		hook, err := h.webhookByID(ctx, schema, grant.WebhookID)
		if err != nil {
			continue
		}
		active, _, err := h.mandateStanding(ctx, hook)
		if err != nil || active {
			continue
		}
		if err := h.VoidWebhookGrants(ctx, project, grant.WebhookID, repos.WebhookGrantLapseMandateEnded); err == nil {
			ended++
		}
	}
	return ended
}

// SetWebhookGrantSwitch saves the project switch. Turning it off lapses every
// active grant of the project in the same transaction; each is audited and
// its owner told. It writes its own audit row for the change.
func (h *Handler) SetWebhookGrantSwitch(
	ctx context.Context, projectID objectids.ProjectID, on bool, by objectids.UserID,
) error {
	lapsed, err := h.grantStore.SetProjectSwitch(ctx, projectID, on, by)
	if err != nil {
		return err
	}
	h.afterGrantsEnded(ctx, lapsed)
	return nil
}
