package output

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"

	executiondomain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/execution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

// AC (E6.1b #2679): the code table maps each public code to its kind and
// nothing else; a generic code (INTERNAL) and the two codes that stay
// generic in the frame carry no notice.
func TestFailureNoticeCodeTable(t *testing.T) {
	want := map[string]string{
		"MODEL_RATE_LIMITED":       "rate_limited",
		"PROJECT_BUDGET_EXHAUSTED": "budget_exceeded",
		"MEMBER_BUDGET_EXHAUSTED":  "budget_exceeded",
		"MODEL_BUDGET_EXHAUSTED":   "budget_exceeded",
		"CAP_REACHED":              "cap_reached",
		"MODEL_ACCESS_DENIED":      "access_denied",
		"MODEL_GUARDRAIL_BLOCKED":  "guardrail",
	}
	if got := FailureNoticeCodes(); !reflect.DeepEqual(got, want) {
		t.Fatalf("table = %v, want %v", got, want)
	}
	known := map[string]bool{}
	for _, k := range securitysignal.NoticeKinds() {
		known[string(k)] = true
	}
	for code, kind := range want {
		if !known[kind] {
			t.Errorf("%s maps to %q, not a contract kind", code, kind)
		}
		for _, reported := range []bool{true, false} {
			notice := FailureBlockedNotice(code, reported)
			if notice == nil || *notice != (BlockedNotice{Kind: kind, Reported: reported}) {
				t.Errorf("%s reported=%v: notice = %+v", code, reported, notice)
			}
		}
	}
	for _, code := range []string{"INTERNAL", "AUTHORIZATION_FAILED", "MODEL_REQUEST_REJECTED", "MODEL_UNAVAILABLE", "CANCELLED", "RESOURCE_EXHAUSTED", FailureCodeModelProviderQuotaRefused, ""} {
		if notice := FailureBlockedNotice(code, true); notice != nil {
			t.Errorf("%s has a notice: %+v", code, notice)
		}
		data, err := json.Marshal(NewFailureBrowserData(code, "", "x", false, true))
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]any
		if err := json.Unmarshal(data, &fields); err != nil {
			t.Fatal(err)
		}
		if _, has := fields["response_metadata"]; has {
			t.Errorf("%s frame holds response_metadata: %s", code, data)
		}
	}
}

type noticeSettingsStub struct {
	settings platformconfig.SecurityNoticeSettings
}

func (s noticeSettingsStub) NoticeSettings(context.Context) platformconfig.SecurityNoticeSettings {
	return s.settings
}

// AC (E6.1b #2679): the failure frame data of MODEL_RATE_LIMITED,
// PROJECT_BUDGET_EXHAUSTED, CAP_REACHED and MODEL_ACCESS_DENIED holds
// blocked_notice (kind and reported only, reported from the disclosure
// setting); INTERNAL holds none.
func TestIngestFailureSendsTheBlockedNotice(t *testing.T) {
	for _, tc := range []struct {
		code, cap, kind string
		reported        bool
	}{
		{"MODEL_RATE_LIMITED", "", "rate_limited", true},
		{"PROJECT_BUDGET_EXHAUSTED", "", "budget_exceeded", false},
		{"CAP_REACHED", "max_tool_calls", "cap_reached", true},
		{"MODEL_ACCESS_DENIED", "", "access_denied", false},
		{"INTERNAL", "", "", true},
	} {
		t.Run(tc.code, func(t *testing.T) {
			frame, expected := validRuntimeFailureOutput(t, executiondomain.AgentAdhocCapability)
			frame.Failure.Code, frame.Failure.Cap = tc.code, tc.cap
			projector := &runtimeFailureProjectorStub{}
			service, err := NewRuntimeFailureService(&runtimeFailureBindingStub{expected: expected},
				fenceVerifierStub{expected: &frame.Fence}, projector,
				WithNoticeSettings(noticeSettingsStub{platformconfig.SecurityNoticeSettings{Reported: tc.reported, ShowControlName: true}}))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := service.IngestFailure(context.Background(), frame); err != nil {
				t.Fatal(err)
			}
			var data struct {
				Code             string `json:"code"`
				Cap              string `json:"cap"`
				ResponseMetadata *struct {
					BlockedNotice map[string]any `json:"blocked_notice"`
				} `json:"response_metadata"`
			}
			raw := projector.projections[0].BrowserData
			if err := json.Unmarshal(raw, &data); err != nil {
				t.Fatal(err)
			}
			if data.Code != tc.code || data.Cap != tc.cap {
				t.Fatalf("frame = %s", raw)
			}
			if tc.kind == "" {
				if data.ResponseMetadata != nil {
					t.Fatalf("a generic code holds a notice: %s", raw)
				}
				return
			}
			if data.ResponseMetadata == nil {
				t.Fatalf("no blocked_notice: %s", raw)
			}
			want := map[string]any{"kind": tc.kind, "reported": tc.reported}
			if !reflect.DeepEqual(data.ResponseMetadata.BlockedNotice, want) {
				t.Fatalf("blocked_notice = %v, want %v (no reference, policy, stage or retry_after in a frame)",
					data.ResponseMetadata.BlockedNotice, want)
			}
		})
	}
}

// Without a settings source the frame reads the defaults: the default
// disclosure text is shown, so the notice says reported.
func TestIngestFailureNoticeDefaultsToReported(t *testing.T) {
	frame, expected := validRuntimeFailureOutput(t, executiondomain.AgentAdhocCapability)
	frame.Failure.Code = "MODEL_RATE_LIMITED"
	projector := &runtimeFailureProjectorStub{}
	service, err := NewRuntimeFailureService(&runtimeFailureBindingStub{expected: expected},
		fenceVerifierStub{expected: &frame.Fence}, projector)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.IngestFailure(context.Background(), frame); err != nil {
		t.Fatal(err)
	}
	var data FailureBrowserData
	if err := json.Unmarshal(projector.projections[0].BrowserData, &data); err != nil {
		t.Fatal(err)
	}
	if data.ResponseMetadata == nil || data.ResponseMetadata.BlockedNotice == nil || !data.ResponseMetadata.BlockedNotice.Reported {
		t.Fatalf("frame = %s", projector.projections[0].BrowserData)
	}
}
