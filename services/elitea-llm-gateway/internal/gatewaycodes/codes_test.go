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

	// Valid 128-byte support_ref must be preserved in ErrorInfo metadata,
	// matching grpcapi's 128-byte limit; 129 bytes or unsafe chars are dropped.
	maxRef := "sr-" + strings.Repeat("a", MaxSupportRefBytes-3)
	stMax := r.GRPCStatus(maxRef)
	var maxInfo *errdetails.ErrorInfo
	for _, d := range stMax.Details() {
		if ei, ok := d.(*errdetails.ErrorInfo); ok {
			maxInfo = ei
			break
		}
	}
	if maxInfo.GetMetadata()["support_ref"] != maxRef {
		t.Errorf("128-byte metadata[support_ref] = %q, want %q", maxInfo.GetMetadata()["support_ref"], maxRef)
	}
	stOver := r.GRPCStatus("sr-" + strings.Repeat("a", MaxSupportRefBytes))
	for _, d := range stOver.Details() {
		if ei, ok := d.(*errdetails.ErrorInfo); ok {
			if got := ei.GetMetadata()["support_ref"]; got != "" {
				t.Errorf("overlong metadata[support_ref] = %q, want empty", got)
			}
		}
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
		{"account: credential cfg-4: " + ReasonCredentialResolverUnavailable + ": Unavailable", ReasonCredentialResolverUnavailable, CodeCredentialResolverUnavailable, http.StatusBadGateway},
		{"account: credential cfg-5: " + ReasonCredentialNotPermitted, ReasonCredentialNotPermitted, CodeCredentialNotPermitted, http.StatusForbidden},
		{"account: credential cfg-6: " + ReasonCredentialSecretUnresolved, ReasonCredentialSecretUnresolved, CodeCredentialSecretUnresolved, http.StatusBadRequest},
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
