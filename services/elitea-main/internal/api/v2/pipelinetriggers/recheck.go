package pipelinetriggers

// The optional webhook re-check — ADR-0045 Amendment 1, A1.7; issue 4123.
//
// A run that waits for CI is resumed by Main's OUTBOUND poll of GitHub. Many
// deployments are not reachable from the internet, so nothing depends on an
// inbound call. Where Elitea IS reachable, GitHub can tell it that a check
// suite finished, and this trigger target turns that into one thing only: the
// next poll of the waiting targets of this repository and commit is moved to
// now.
//
// WHAT THE WEBHOOK NEVER DOES.
//
//   - It never resumes a run and never writes check state. A shared secret can
//     leak and a payload can be replayed or lie ("success" while GitHub says
//     pending); webhooks repeat, arrive out of order and describe one suite,
//     not the commit. The poll reads the commit with the credential the run may
//     use, and only the poll decides.
//   - It reads only the repository's full name and the commit SHA of the
//     event. Nothing else of the payload is parsed, stored or logged.
//   - It starts no run. The trigger anchors to a version like any trigger, but
//     the target admits nothing: it returns before the run admission, the
//     mandate and the variables.
//
// The mode is HMAC only (a GitHub signature over the raw body, #970): a bearer
// secret in a URL would sit in proxy logs. Replay protection is the same
// signed-delivery log every signing trigger uses: a repeated delivery is
// answered and does nothing. A per-trigger limiter bounds how fast one secret
// holder can make this endpoint write, and the effect is debounced per target
// (RecheckInterval). With the platform setting external_wait_webhook_recheck
// off, events are accepted and ignored: the same runs resume at the next
// scheduled poll.

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/externalwait"
)

// TargetKindExternalConditionRecheck is the trigger target of the webhook
// accelerator (tenant 0263).
const TargetKindExternalConditionRecheck = "external_condition_recheck"

// recheckEvents are the GitHub events the target accepts, and its default
// filter. Each carries a repository and a head commit.
var recheckEvents = []string{"check_suite", "check_run", "workflow_run", "status"}

// recheckDeliveryMarker is what the delivery log stores for a delivery that
// asked for a re-check: there is no run to name.
const recheckDeliveryMarker = "external_condition_recheck"

// Limits of one trigger's deliveries. 120 a minute is far above what a
// repository's CI emits for the commits one organization waits on, and low
// enough that a leaked secret cannot turn the endpoint into a write flood.
const (
	recheckPerMinute  = 120
	recheckWindowLen  = time.Minute
	recheckLimiterMax = 4096
)

// ExternalConditionRechecker moves the next poll of the project's waiting
// targets for a repository and commit to now, debounced per target, and
// answers how many it moved. It reads and writes no check state.
type ExternalConditionRechecker interface {
	Recheck(ctx context.Context, projectID objectids.ProjectID, repository, sha string) (int, error)
}

// WithExternalConditionRecheck lets a trigger of the recheck target do its
// one thing. enabled reads the platform setting live. Without it, or with it
// off, a delivery is accepted and ignored.
func WithExternalConditionRecheck(rechecker ExternalConditionRechecker, enabled func(context.Context) (bool, error)) Option {
	return func(h *Handler) {
		if present(rechecker) && enabled != nil {
			h.rechecks, h.rechecksEnabled = rechecker, enabled
		}
	}
}

// recheckLimiter is a fixed-window counter per webhook (its id is the trigger's token id), per replica.
type recheckLimiter struct {
	mu      sync.Mutex
	windows map[string]recheckWindow
}

type recheckWindow struct {
	started time.Time
	count   int
}

// allow counts one delivery of the trigger; false (and the time to wait) when
// the window is full.
func (l *recheckLimiter) allow(triggerID string, now time.Time) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.windows == nil {
		l.windows = map[string]recheckWindow{}
	}
	if len(l.windows) >= recheckLimiterMax {
		for id, window := range l.windows {
			if now.Sub(window.started) >= recheckWindowLen {
				delete(l.windows, id)
			}
		}
	}
	window := l.windows[triggerID]
	if window.started.IsZero() || now.Sub(window.started) >= recheckWindowLen {
		window = recheckWindow{started: now}
	}
	if window.count >= recheckPerMinute {
		return false, window.started.Add(recheckWindowLen).Sub(now)
	}
	window.count++
	l.windows[triggerID] = window
	return true, 0
}

// recheckPayload is the whole of the payload this target reads.
type recheckPayload struct {
	Repository struct {
		FullName string `json:"full_name"`
	} `json:"repository"`
	CheckSuite struct {
		HeadSHA string `json:"head_sha"`
	} `json:"check_suite"`
	CheckRun struct {
		HeadSHA string `json:"head_sha"`
	} `json:"check_run"`
	WorkflowRun struct {
		HeadSHA string `json:"head_sha"`
	} `json:"workflow_run"`
	SHA string `json:"sha"`
}

// recheckTarget reads the repository and the commit the event names; false
// when it names neither, or when either is not well formed.
func recheckTarget(event string, raw []byte) (string, string, bool) {
	var payload recheckPayload
	if json.Unmarshal(raw, &payload) != nil {
		return "", "", false
	}
	var sha string
	switch strings.ToLower(event) {
	case "check_suite":
		sha = payload.CheckSuite.HeadSHA
	case "check_run":
		sha = payload.CheckRun.HeadSHA
	case "workflow_run":
		sha = payload.WorkflowRun.HeadSHA
	case "status":
		sha = payload.SHA
	default:
		return "", "", false
	}
	repository, sha := strings.TrimSpace(payload.Repository.FullName), strings.ToLower(strings.TrimSpace(sha))
	if !externalwait.ValidRepository(repository) || !externalwait.ValidSHA(sha) {
		return "", "", false
	}
	return repository, sha, true
}

// handleRecheck answers a verified, event-filtered delivery of a recheck
// trigger. The caller has checked the signature, the revocation and the event
// filter; nothing here can start a run.
func (h *Handler) handleRecheck(
	w http.ResponseWriter, r *http.Request, schema string, projectID objectids.ProjectID, trigger triggerRow, raw []byte, event string,
	record func(status int, projectID objectids.ProjectID, userID objectids.UserID, versionID objectids.ApplicationVersionID, reason string),
) {
	ignore := func(reason string) {
		record(http.StatusNoContent, projectID, trigger.CreatedBy, trigger.VersionID, reason)
		w.WriteHeader(http.StatusNoContent)
	}
	if h.rechecks == nil || h.rechecksEnabled == nil {
		ignore("ignored: the webhook re-check is not composed on this deployment")
		return
	}
	enabled, err := h.rechecksEnabled(r.Context())
	if err != nil {
		// An accelerator never fails a delivery on a read it can do without.
		h.log().Warn("pipelinetriggers: webhook re-check setting unreadable", "err", err)
		ignore("ignored: the webhook re-check setting could not be read")
		return
	}
	if !enabled {
		ignore("ignored: the webhook re-check is off")
		return
	}
	repository, sha, named := recheckTarget(event, raw)
	if !named {
		ignore("ignored: the delivery names no repository and commit")
		return
	}
	if allowed, wait := h.recheckLimiter.allow(trigger.TokenID, time.Now()); !allowed {
		record(http.StatusTooManyRequests, projectID, trigger.CreatedBy, trigger.VersionID,
			"the trigger's delivery rate limit is reached")
		w.Header().Set("Retry-After", strconv.Itoa(int(wait/time.Second)+1))
		writeError(w, http.StatusTooManyRequests, "this trigger received too many deliveries; retry later")
		return
	}
	// One effect per signed delivery. The claim is taken only now, after the
	// signature and the checks above: an unauthenticated request writes no row.
	deliveryKey := signedDeliveryKey(trigger, r.Header, raw)
	if deliveryKey != "" {
		state, _, claimErr := h.claimDelivery(r.Context(), schema, trigger.TokenID, deliveryKey, false)
		switch {
		case claimErr != nil:
			h.log().Error("pipelinetriggers: recheck delivery claim failed", "err", claimErr)
			record(http.StatusServiceUnavailable, projectID, trigger.CreatedBy, trigger.VersionID,
				"delivery log unavailable")
			writeError(w, http.StatusServiceUnavailable, "this trigger could not be checked")
			return
		case state == deliveryInFlight:
			record(http.StatusServiceUnavailable, projectID, trigger.CreatedBy, trigger.VersionID,
				"this delivery is already being handled")
			w.Header().Set("Retry-After", deliveryRetryAfterSeconds)
			writeError(w, http.StatusServiceUnavailable, "this delivery is already being handled; retry it shortly")
			return
		case state == deliveryAdmitted:
			record(http.StatusAccepted, projectID, trigger.CreatedBy, trigger.VersionID, "a repeated delivery; nothing done")
			writeJSON(w, http.StatusAccepted, map[string]any{"status": "accepted", "replay": true})
			return
		}
	}
	moved, err := h.rechecks.Recheck(r.Context(), projectID, repository, sha)
	if err != nil {
		if deliveryKey != "" {
			h.releaseDelivery(r.Context(), schema, trigger.TokenID, deliveryKey)
		}
		h.log().Error("pipelinetriggers: webhook re-check failed", "err", err)
		record(http.StatusServiceUnavailable, projectID, trigger.CreatedBy, trigger.VersionID, "the re-check could not be recorded")
		writeError(w, http.StatusServiceUnavailable, "the re-check could not be recorded")
		return
	}
	if deliveryKey != "" {
		h.completeDelivery(r.Context(), schema, trigger.TokenID, deliveryKey, runOutcome{ExecutionID: recheckDeliveryMarker})
	}
	if id, ok := parseWebhookID(trigger.WebhookID); ok {
		h.stampWebhookUse(r.Context(), schema, id, "")
	}
	record(http.StatusAccepted, projectID, trigger.CreatedBy, trigger.VersionID,
		"re-check requested for "+strconv.Itoa(moved)+" waiting target(s)")
	writeJSON(w, http.StatusAccepted, map[string]any{"status": "accepted"})
}
