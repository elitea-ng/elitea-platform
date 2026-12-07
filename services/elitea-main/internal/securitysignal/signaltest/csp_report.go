package signaltest

// The CSP report producer in the no-content journey (ADR-0058 E9.9a,
// issue 2466): a browser's content security policy report, in both formats
// the public route reads, with a marker text in every member a browser
// sends: the page address and its query, the referrer, the sample, the
// original policy, the blocked address's path and query, and a forged
// directive. The route's own parser and signal builder run on it.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/telemetry"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

func init() {
	Register(Producer{Name: "csp-report", Trigger: triggerCSPReport})
}

func triggerCSPReport(ctx context.Context, env Env) ([]string, error) {
	m := env.Markers
	page := "https://app.example.com/chat/" + url.PathEscape(m.PromptText()) + "?q=" + url.QueryEscape(m.SecretText())
	blocked := "https://cdn.example.com/" + url.PathEscape(m.ToolResultText()) + "?k=" + url.QueryEscape(m.Secret)
	legacy, err := json.Marshal(map[string]any{"csp-report": map[string]any{
		"document-uri": page, "referrer": page, "script-sample": m.PromptText(),
		"original-policy": "default-src 'self' " + m.SecretText(), "effective-directive": "script-src",
		"blocked-uri": blocked, "disposition": "enforce",
	}})
	if err != nil {
		return nil, err
	}
	reporting, err := json.Marshal([]map[string]any{{
		"type": "csp-violation", "url": page,
		"body": map[string]any{
			"documentURL": page, "referrer": page, "sample": m.ToolResultText(),
			"originalPolicy": m.SecretText(), "effectiveDirective": "img-src " + m.PromptText(),
			"blockedURL": blocked, "disposition": "report",
		},
	}})
	if err != nil {
		return nil, err
	}
	var inputs []securitysignal.Input
	for _, body := range []struct {
		media string
		raw   []byte
	}{{"application/csp-report", legacy}, {"application/reports+json", reporting}} {
		reports, ok := telemetry.ParseCSPReports(body.media, body.raw)
		if !ok {
			return nil, fmt.Errorf("the CSP route did not parse its own %s report", body.media)
		}
		for _, r := range reports {
			in, _ := telemetry.CSPSignal(r, "203.0.113.66", time.Now())
			inputs = append(inputs, in)
		}
	}
	return ingest(ctx, env, inputs)
}
