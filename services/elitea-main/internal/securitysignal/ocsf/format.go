package ocsf

import (
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auditexport"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

// WebhookFormat is the ocsf format of the webhook (ADR-0058 E4.6, #2393):
// each event is projected by Map, with the titles of the platform registry,
// and written in the sink's framing (json_array or ndjson). An event Map
// refuses is a permanent refusal of that event alone (the webhook
// dead-letters it and sends its neighbours). The identity transform of a
// pseudonymous sink runs before the webhook sees the batch, so the
// projection reads pseudonyms only.
func WebhookFormat() auditexport.WebhookFormat {
	reg := securitysignal.Builtin()
	return auditexport.WebhookFormat{Project: func(e auditexport.Event) (any, error) {
		out, err := Map(e, reg)
		if err != nil {
			return nil, err
		}
		return out, nil
	}}
}

// RegisterWebhookFormat installs the ocsf format in the webhook.
func RegisterWebhookFormat() error {
	return auditexport.RegisterWebhookFormat(auditexport.FormatOCSF, WebhookFormat())
}
