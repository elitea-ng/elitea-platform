package pipelinetriggers

// The per-webhook limits in a change (ADR-0069 decision 11, issue 4557). A
// body names `max_in_flight`, `max_per_window` or `max_waiting_approval` with
// a whole number, or null to take the platform default again.

import (
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

// limitChange is one limit in a change: named or not, and its value (nil is
// "the platform default").
type limitChange struct {
	Named bool
	Value *int
}

// limitChanges are the three limits of a change.
type limitChanges struct {
	InFlight, PerWindow, WaitingApproval limitChange
}

func (c limitChanges) any() bool {
	return c.InFlight.Named || c.PerWindow.Named || c.WaitingApproval.Named
}

// parseLimitChanges reads the limits of a body. A value that is not a whole
// number from 1 up is refused, and so is a value above the ceiling of the
// platform. A caller who may not raise a limit (the owner) may not pass the
// default of the platform either; maySetUp says which caller this is.
func parseLimitChanges(raw []byte, platform platformconfig.WebhookLimits, maySetUp bool) (limitChanges, string) {
	var probe map[string]json.RawMessage
	if json.Unmarshal(raw, &probe) != nil {
		return limitChanges{}, ""
	}
	var changes limitChanges
	for _, field := range []struct {
		name              string
		into              *limitChange
		fallback, ceiling int
	}{
		{"max_in_flight", &changes.InFlight, platform.InFlight, platform.InFlightCeiling},
		{"max_per_window", &changes.PerWindow, platform.PerWindow, platform.PerWindowCeiling},
		{"max_waiting_approval", &changes.WaitingApproval, platform.WaitingApproval, platform.WaitingCeiling},
	} {
		value, named := probe[field.name]
		if !named {
			continue
		}
		field.into.Named = true
		if string(value) == "null" {
			continue
		}
		var number int
		if json.Unmarshal(value, &number) != nil || number < platformconfig.MinWebhookLimit {
			return limitChanges{}, fmt.Sprintf("`%s` must be a whole number from 1, or null for the platform default", field.name)
		}
		if number > field.ceiling {
			return limitChanges{}, fmt.Sprintf("`%s` may be at most %d, the limit the platform sets", field.name, field.ceiling)
		}
		if number > field.fallback && !maySetUp {
			return limitChanges{}, fmt.Sprintf("`%s` may be at most %d for you; a project administrator can raise it up to %d",
				field.name, field.fallback, field.ceiling)
		}
		field.into.Value = &number
	}
	return changes, ""
}

// bodyNamesLimitsOnly reports a body that names only the three limits. It is
// what an administrator who is not the owner may send.
func bodyNamesLimitsOnly(raw []byte) bool {
	var probe map[string]json.RawMessage
	if json.Unmarshal(raw, &probe) != nil || len(probe) == 0 {
		return false
	}
	for key := range probe {
		switch key {
		case "max_in_flight", "max_per_window", "max_waiting_approval":
		default:
			return false
		}
	}
	return true
}

// parseWebhookLimits reads the limits of a change into changes. It answers
// the refusal itself.
func (h *Handler) parseWebhookLimits(
	w http.ResponseWriter, r *http.Request, raw []byte, changes *webhookChanges, maySetUp bool,
) bool {
	platform, err := platformconfig.LoadWebhookLimits(r.Context(), h.pool)
	if err != nil {
		h.log().Error("pipelinetriggers: read the webhook limits", "err", err)
		writeError(w, http.StatusInternalServerError, "the limits could not be read")
		return false
	}
	limits, message := parseLimitChanges(raw, platform, maySetUp)
	if message != "" {
		writeError(w, http.StatusBadRequest, message)
		return false
	}
	changes.Limits = limits
	return true
}
