package gatewaycodes

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
)

func TestRefusalGRPCStatusCarriesNonBlankErrorInfo(t *testing.T) {
	r := Refusal{
		HTTPStatus: http.StatusForbidden,
		ErrorType:  "permission_error",
		ErrorCode:  CodeModelNotPermitted,
		Reason:     ReasonModelNotPermitted,
		Provider:   "",
		GRPCCode:   codes.PermissionDenied,
		Message:    "model not permitted",
	}
	st := r.GRPCStatus("sr-0123456789abcdef")
	if st.Code() != codes.PermissionDenied {
		t.Fatalf("code = %v, want PermissionDenied", st.Code())
	}
	var info *errdetails.ErrorInfo
	for _, d := range st.Details() {
		if ei, ok := d.(*errdetails.ErrorInfo); ok {
			info = ei
			break
		}
	}
	if info == nil {
		t.Fatal("expected errdetails.ErrorInfo detail on gRPC status")
	}
	if info.GetDomain() != Domain {
		t.Errorf("domain = %q, want %q", info.GetDomain(), Domain)
	}
	if info.GetReason() != ReasonModelNotPermitted {
		t.Errorf("reason = %q, want %q", info.GetReason(), ReasonModelNotPermitted)
	}
	if info.GetMetadata()["provider"] != ProviderGateway {
		t.Errorf("metadata[provider] = %q, want %q", info.GetMetadata()["provider"], ProviderGateway)
	}
	if info.GetMetadata()["error_code"] != CodeModelNotPermitted {
		t.Errorf("metadata[error_code] = %q, want %q", info.GetMetadata()["error_code"], CodeModelNotPermitted)
	}
	if info.GetMetadata()["support_ref"] != "sr-0123456789abcdef" {
		t.Errorf("metadata[support_ref] = %q, want sr-0123456789abcdef", info.GetMetadata()["support_ref"])
	}
}

func TestLookupAccountReasonAndTokenRedaction(t *testing.T) {
	cases := []struct {
		msg        string
		wantReason string
		wantCode   string
		wantStatus int
	}{
		{"account: credential cfg-1: " + ReasonEgressNotAllowed, ReasonEgressNotAllowed, CodeEgressNotAllowed, http.StatusBadRequest},
		{"account: credential cfg-2: " + ReasonSelfReferentialCredential, ReasonSelfReferentialCredential, CodeSelfReferentialCredential, http.StatusBadRequest},
		{"account: credential cfg-3: " + ReasonWorkloadIdentityNotAllowed, ReasonWorkloadIdentityNotAllowed, CodeWorkloadIdentityNotAllowed, http.StatusForbidden},
	}
	for _, tc := range cases {
		r, ok := LookupAccountReason(tc.msg)
		if !ok {
			t.Fatalf("LookupAccountReason(%q) = false, want true", tc.msg)
		}
		if r.Reason != tc.wantReason || r.ErrorCode != tc.wantCode || r.HTTPStatus != tc.wantStatus {
			t.Errorf("got %+v, want reason=%q code=%q status=%d", r, tc.wantReason, tc.wantCode, tc.wantStatus)
		}
		if strings.Contains(r.Message, "cfg-") {
			t.Errorf("safe client message leaked credential id: %q", r.Message)
		}
	}

	if got := Token("prompt secret\nline"); got != "redacted" {
		t.Errorf("Token free text = %q, want redacted", got)
	}
	if got := Token(strings.Repeat("x", maxTokenBytes+1)); got != "redacted" {
		t.Errorf("Token overlong = %q, want redacted", got)
	}
	if got := NormalizeProvider(""); got != ProviderGateway {
		t.Errorf("NormalizeProvider(\"\") = %q, want %q", got, ProviderGateway)
	}
}

func TestRefusalRecorderFirstWriteWins(t *testing.T) {
	ctx := WithRefusalRecorder(context.Background())
	RecordRefusal(ctx, Refusal{Reason: ReasonEgressNotAllowed, ErrorCode: CodeEgressNotAllowed, Provider: "vllm"})
	RecordRefusal(ctx, Refusal{Reason: ReasonModelNotPermitted, ErrorCode: CodeModelNotPermitted, Provider: "openai"})
	got, ok := RecordedRefusal(ctx)
	if !ok {
		t.Fatal("expected RecordedRefusal to return true")
	}
	if got.Reason != ReasonEgressNotAllowed || got.Provider != "vllm" || got.ErrorCode != CodeEgressNotAllowed {
		t.Fatalf("RecordedRefusal = %+v, want first write", got)
	}
}
