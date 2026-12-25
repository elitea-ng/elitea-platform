package pipelinetriggers

// The delivery list of a webhook (ADR-0069 decision 9, issue 4555). It holds
// metadata only: when, what came of it, the status, the event name, the id the
// sender gave the delivery, the size of the body, the run, whether the
// signature was checked, and the version and release the run executed. No body
// and no header is kept. Only a delivery that showed the right secret is
// listed, so a flood of wrong secrets writes nothing here. The list keeps the
// last 100 deliveries of the last 30 days.

import (
	"fmt"
	"net/http"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// webhookDeliveryView is one row of the delivery list.
type webhookDeliveryView struct {
	ReceivedAt       time.Time                       `json:"received_at"`
	Outcome          string                          `json:"outcome"`
	HTTPStatus       int                             `json:"http_status"`
	Event            string                          `json:"event,omitempty"`
	SenderDeliveryID string                          `json:"sender_delivery_id,omitempty"`
	BodyBytes        int                             `json:"body_bytes"`
	ExecutionID      string                          `json:"execution_id,omitempty"`
	SignatureResult  string                          `json:"signature_result"`
	VersionID        *objectids.ApplicationVersionID `json:"version_id,omitempty"`
	ReleaseID        *objectids.ReleaseID            `json:"release_id,omitempty"`
}

// webhookDeliveryList is the answer of the list.
type webhookDeliveryList struct {
	Items []webhookDeliveryView `json:"items"`
}

// ListWebhookDeliveries answers the delivery list of one webhook, newest first.
func (h *Handler) ListWebhookDeliveries(w http.ResponseWriter, r *http.Request) {
	route, hook, ok := h.loadWebhook(w, r)
	if !ok {
		return
	}
	if _, ok := h.seesWebhook(w, r, route, hook); !ok {
		return
	}
	rows, err := h.pool.Query(r.Context(), fmt.Sprintf(`
SELECT received_at, outcome, http_status, COALESCE(event, ''), COALESCE(sender_delivery_id, ''), body_bytes,
       COALESCE(execution_id, ''), signature_result, version_id, release_id
  FROM %s.inbound_webhook_deliveries
 WHERE webhook_id = $1::uuid AND received_at > now() - make_interval(secs => $2)
 ORDER BY received_at DESC, seq DESC
 LIMIT $3`, route.schema), hook.ID.String(), webhookDeliveriesRetention.Seconds(), webhookDeliveriesKept)
	if err != nil {
		h.log().Error("pipelinetriggers: list webhook deliveries", "err", err)
		writeError(w, http.StatusInternalServerError, "the deliveries could not be read")
		return
	}
	defer rows.Close()
	list := webhookDeliveryList{Items: []webhookDeliveryView{}}
	for rows.Next() {
		var item webhookDeliveryView
		if err := rows.Scan(&item.ReceivedAt, &item.Outcome, &item.HTTPStatus, &item.Event, &item.SenderDeliveryID,
			&item.BodyBytes, &item.ExecutionID, &item.SignatureResult, &item.VersionID, &item.ReleaseID); err != nil {
			h.log().Error("pipelinetriggers: read a webhook delivery", "err", err)
			writeError(w, http.StatusInternalServerError, "the deliveries could not be read")
			return
		}
		list.Items = append(list.Items, item)
	}
	if err := rows.Err(); err != nil {
		h.log().Error("pipelinetriggers: list webhook deliveries", "err", err)
		writeError(w, http.StatusInternalServerError, "the deliveries could not be read")
		return
	}
	writeJSON(w, http.StatusOK, list)
}
