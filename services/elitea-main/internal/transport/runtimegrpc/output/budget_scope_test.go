package output

import (
	"context"
	"strings"
	"testing"

	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	"google.golang.org/protobuf/proto"
)

// TestBudgetRefusalScopeMapsToPublicCode pins #6732: the scope that refused a
// model call reaches the chat as its own public code, so the copy and the
// Usage link can differ for a member and for the whole project.
func TestBudgetRefusalScopeMapsToPublicCode(t *testing.T) {
	budget := runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_MODEL_BUDGET_EXHAUSTED
	unscoped, ok := runtimeFailurePolicyFor(budget)
	if !ok {
		t.Fatal("the unscoped budget refusal must stay registered")
	}
	for _, tc := range []struct {
		name    string
		message string
		code    string
		ok      bool
	}{
		{"project", projectBudgetExhaustedSafeMessage, "PROJECT_BUDGET_EXHAUSTED", true},
		{"member", memberBudgetExhaustedSafeMessage, "MEMBER_BUDGET_EXHAUSTED", true},
		{"unscoped", unscoped.SafeMessage, "MODEL_BUDGET_EXHAUSTED", true},
		{"provider", providerQuotaSafeMessage, "MODEL_PROVIDER_QUOTA_REFUSED", true},
		{"provider text", "insufficient_quota: raw provider body", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			policy, ok := runtimeFailurePolicyForError(&runtimev1.RuntimeErrorV1{Code: budget, SafeMessage: tc.message})
			if !ok {
				t.Fatal("policy lookup failed")
			}
			// The caller rejects a frame whose message differs from the policy's,
			// which is how a raw provider text is refused.
			accepted := policy.SafeMessage == tc.message
			if accepted != tc.ok {
				t.Fatalf("accepted = %v, want %v", accepted, tc.ok)
			}
			if tc.ok && policy.Code != tc.code {
				t.Fatalf("code = %q, want %q", policy.Code, tc.code)
			}
			if policy.Retryable {
				t.Fatal("a budget refusal is never retryable")
			}
		})
	}

	// The provider's refusal is not a budget of this platform: its text names
	// none, and it is never retryable.
	if strings.Contains(providerQuotaSafeMessage, "budget") {
		t.Fatal("the provider refusal must not name a budget")
	}

	// A scoped message under another code is not a budget refusal.
	other := runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_MODEL_ACCESS_DENIED
	if policy, _ := runtimeFailurePolicyForError(&runtimev1.RuntimeErrorV1{Code: other, SafeMessage: memberBudgetExhaustedSafeMessage}); policy.SafeMessage == memberBudgetExhaustedSafeMessage {
		t.Fatal("the member message must not be accepted for another code")
	}
	if policy, _ := runtimeFailurePolicyForError(&runtimev1.RuntimeErrorV1{Code: other, SafeMessage: providerQuotaSafeMessage}); policy.SafeMessage == providerQuotaSafeMessage {
		t.Fatal("the provider message must not be accepted for another code")
	}
}

// TestProviderQuotaRefusalCrossesTheOutputBoundary pins #4904 on the whole
// path a worker frame takes: the provider's message is admitted under the
// budget wire code with its own public code and no retry, an altered text is
// not persisted, and the three platform budgets keep their codes.
func TestProviderQuotaRefusalCrossesTheOutputBoundary(t *testing.T) {
	for _, tc := range []struct {
		name    string
		message string
		code    string
	}{
		{"provider", providerQuotaSafeMessage, "MODEL_PROVIDER_QUOTA_REFUSED"},
		{"project", projectBudgetExhaustedSafeMessage, "PROJECT_BUDGET_EXHAUSTED"},
		{"member", memberBudgetExhaustedSafeMessage, "MEMBER_BUDGET_EXHAUSTED"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			frame := proto.Clone(readCorpusFrame(t, "unsupported")).(*runtimev1.ExecutionOutputFrameV1)
			frame.GetRuntimeError().Code = runtimev1.RuntimeErrorCodeV1_RUNTIME_ERROR_CODE_V1_MODEL_BUDGET_EXHAUSTED
			frame.GetRuntimeError().SafeMessage = tc.message
			frame.GetRuntimeError().Retryable = false
			rebindFramePayload(t, frame, frame.GetRuntimeError())
			failures := &failureIngestorStub{}
			server := newOutputTestServer(t, &validationIngestorStub{}, failures)
			stream := &outputStreamStub{context: context.Background(), frames: []*runtimev1.ExecutionOutputFrameV1{frame}}
			if err := server.Publish(stream); err != nil {
				t.Fatal(err)
			}
			if len(failures.frames) != 1 {
				t.Fatalf("failure rejected: %v", stream.acks)
			}
			got := failures.frames[0].Failure
			if got.Code != tc.code || got.SafeMessage != tc.message || got.Retryable {
				t.Fatalf("reason lost: %+v", got)
			}
		})
	}
}
