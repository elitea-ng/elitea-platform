package httpaction

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/libs/go/faults/logx"
)

func TestService_EgressDeniedFaultLoggingAndNoSecretLeakage(t *testing.T) {
	h := newHarness(t, "POST", `{"path":{"item":{"from":"k"}},"body":{"kind":"json","from":"b"}}`)
	const (
		secretCred  = "Bearer top-secret-credential-999"
		secretInput = "SECRET_USER_INPUT_PAYLOAD"
	)
	h.rules.rule.Origin = "https://internal-secret.corp.local"
	h.rules.rule.Normalize()
	h.credentials.headers = http.Header{"Authorization": {secretCred}}
	h.respond = func(*http.Request) (*http.Response, error) {
		return nil, ErrEgressRefused
	}

	var logs bytes.Buffer
	h.service.WithLogger(logx.New(&logs, logx.Options{}))

	receipt, err := h.service.Execute(t.Context(), invocationFor(t, h, 0, `{"body":{"secret":"`+secretInput+`"},"path":{"item":"x"}}`))
	if err != nil {
		t.Fatal(err)
	}
	if receipt.State != "failed" || receipt.FailureCode == nil || *receipt.FailureCode != CodePolicyDenied {
		t.Fatalf("receipt = %+v, want failed/policy_denied", receipt)
	}

	raw := logs.String()
	var line map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(raw)), &line); err != nil {
		t.Fatalf("unmarshal log %q: %v", raw, err)
	}
	if line["code"] != faults.HttpactionEgressDenied.String() {
		t.Fatalf("code = %v, want %s", line["code"], faults.HttpactionEgressDenied)
	}
	if line["support_ref"] != "exec" {
		t.Fatalf("support_ref = %v, want exec", line["support_ref"])
	}
	if line["method"] != "POST" {
		t.Fatalf("method = %v, want POST", line["method"])
	}
	for _, forbidden := range []string{secretCred, secretInput, "internal-secret.corp.local"} {
		if strings.Contains(raw, forbidden) {
			t.Fatalf("log leaked %q: %s", forbidden, raw)
		}
	}
}

func TestService_ResponseLimitExceededFaultLogging(t *testing.T) {
	h := newHarness(t, "GET", `{"path":{"item":{"from":"k"}}}`)
	h.respond = func(*http.Request) (*http.Response, error) {
		return jsonResponse(200, strings.Repeat("A", MaxResponse+100)), nil
	}

	var logs bytes.Buffer
	h.service.WithLogger(logx.New(&logs, logx.Options{}))

	receipt, err := h.service.Execute(t.Context(), invocationFor(t, h, 0, `{"path":{"item":"x"}}`))
	if err != nil {
		t.Fatal(err)
	}
	if receipt.State != "failed" || receipt.FailureCode == nil || *receipt.FailureCode != "response_too_large" {
		t.Fatalf("receipt = %+v, want failed/response_too_large", receipt)
	}

	var line map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(logs.String())), &line); err != nil {
		t.Fatalf("unmarshal log %q: %v", logs.String(), err)
	}
	if line["code"] != faults.HttpactionResponseLimitExceeded.String() {
		t.Fatalf("code = %v, want %s", line["code"], faults.HttpactionResponseLimitExceeded)
	}
	if line["support_ref"] != "exec" {
		t.Fatalf("support_ref = %v, want exec", line["support_ref"])
	}
}
