package llmproxy

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/maximhq/bifrost/core/schemas"

	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/failmode"
)

// TestBudgetRefusalScopeFieldNamesOnlyTheGate pins error.scope (#6732).
//
// A provider's own quota refusal and the gate's project refusal share
// type=budget_exceeded and code=insufficient_quota. The workers name the
// refusing budget from error.scope only, so the gate must set it and a
// provider-origin refusal says "provider".
func TestBudgetRefusalScopeFieldNamesOnlyTheGate(t *testing.T) {
	type refusal struct {
		Error struct {
			Type    string  `json:"type"`
			Code    string  `json:"code"`
			Message string  `json:"message"`
			Scope   *string `json:"scope"`
		} `json:"error"`
	}
	cases := []struct {
		name           string
		projectVerdict failmode.Decision
		memberVerdict  failmode.Decision
		wantCode       string
		wantScope      string
	}{
		{"project ceiling", block402(), allow(), "insufficient_quota", "project"},
		{"member ceiling", allow(), block402(), "member_budget_exceeded", "member"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gate := newScopedChecker(tc.projectVerdict, tc.memberVerdict)
			router := &trackingRouter{}
			router.chatResp = &schemas.BifrostChatResponse{ID: "should-not-reach"}
			h := newHandlerWithScopedGate(router, gate, 500_000)

			rec := httptest.NewRecorder()
			h.Chat(rec, memberChatRequest(t, "00000000-0000-0000-0000-000000000042", "00000000-0000-0000-0000-000000000007"))

			if rec.Code != http.StatusPaymentRequired {
				t.Fatalf("status = %d, want 402; body %s", rec.Code, rec.Body.String())
			}
			var got refusal
			if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
				t.Fatalf("decode %s: %v", rec.Body.String(), err)
			}
			if got.Error.Type != "budget_exceeded" || got.Error.Code != tc.wantCode {
				t.Fatalf("type/code = %q/%q, want budget_exceeded/%q", got.Error.Type, got.Error.Code, tc.wantCode)
			}
			if got.Error.Scope == nil || *got.Error.Scope != tc.wantScope {
				t.Fatalf("error.scope = %v, want %q; body %s", got.Error.Scope, tc.wantScope, rec.Body.String())
			}
		})
	}

	// A refusal the model provider answered (its own quota or billing) says
	// "provider", so no client sends the person to a usage page of this
	// platform (issue #4904). It keeps the shared type and code.
	t.Run("provider quota refusal carries the provider scope", func(t *testing.T) {
		// A structured provider message (not the raw-body form) is the case that
		// used to be forwarded, cut to 256 characters.
		const upstream = "You exceeded your current quota for key sk-live-abc123, please check your plan and billing details."
		for _, status := range []int{http.StatusPaymentRequired, http.StatusTooManyRequests} {
			raw, err := json.Marshal(openAIErrorBody(bErr(status, "insufficient_quota", "insufficient_quota", upstream)))
			if err != nil {
				t.Fatal(err)
			}
			var got refusal
			if err := json.Unmarshal(raw, &got); err != nil {
				t.Fatal(err)
			}
			if got.Error.Type != "budget_exceeded" || got.Error.Code != "insufficient_quota" {
				t.Fatalf("status %d: type/code = %q/%q, want the shared budget contract", status, got.Error.Type, got.Error.Code)
			}
			if got.Error.Scope == nil || *got.Error.Scope != "provider" {
				t.Fatalf("status %d: error.scope = %v, want provider; body %s", status, got.Error.Scope, raw)
			}
			if got.Error.Message != providerQuotaMessage {
				t.Fatalf("status %d: message = %q, want the fixed provider text", status, got.Error.Message)
			}
			if strings.Contains(string(raw), "sk-live-abc123") {
				t.Fatalf("status %d: the provider's own text left the gateway: %s", status, raw)
			}
		}
	})

	// An error the gateway itself produced (Bifrost's own error) is not a
	// provider answer, whatever its status.
	t.Run("a gateway-origin 402 is not marked as the provider", func(t *testing.T) {
		e := bErr(http.StatusPaymentRequired, "budget_exceeded", "insufficient_quota", "refused")
		e.IsBifrostError = true
		raw, err := json.Marshal(openAIErrorBody(e))
		if err != nil {
			t.Fatal(err)
		}
		var got refusal
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatal(err)
		}
		if got.Error.Scope != nil {
			t.Fatalf("a gateway-origin refusal carries error.scope=%q; body %s", *got.Error.Scope, raw)
		}
	})

	t.Run("realtime refusal frame carries the gate scope", func(t *testing.T) {
		frame := realtimeRefusalFrameScoped("budget_exceeded", "member_budget_exceeded", "m", "member")
		var got struct {
			Error struct {
				Scope string `json:"scope"`
			} `json:"error"`
		}
		if err := json.Unmarshal(frame, &got); err != nil || got.Error.Scope != "member" {
			t.Fatalf("frame %s: scope %q err %v", frame, got.Error.Scope, err)
		}
	})
}
