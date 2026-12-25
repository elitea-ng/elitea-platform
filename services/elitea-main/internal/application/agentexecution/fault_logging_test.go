package agentexecution

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/libs/go/faults/logx"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	executionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/execution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/identity/entra/delegationstore"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/identity/entra/obo"
)

func captureAgentExecutionFaultLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(logx.New(&buf, logx.Options{Level: slog.LevelDebug}))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return &buf
}

type failingRequirementsStore struct {
	err error
}

func (f *failingRequirementsStore) RecordRequirement(context.Context, delegationstore.Requirement) (delegationstore.Requirement, error) {
	return delegationstore.Requirement{}, f.err
}

func (f *failingRequirementsStore) ResolveRequirement(context.Context, string, objectids.ProjectID, objectids.UserID, string) (delegationstore.Requirement, error) {
	return delegationstore.Requirement{}, f.err
}

func TestExecutionLifecycleFaultLoggingAndNoPromptLeakage(t *testing.T) {
	const (
		secretPrompt = "TOP_SECRET_USER_PROMPT_XYZ"
		secretHITL   = "SECRET_HITL_DECISION_VALUE_XYZ"
	)

	t.Run("launch failure logs execution.launch_failed without prompt", func(t *testing.T) {
		logs := captureAgentExecutionFaultLogs(t)
		resolver := &currentApplicationResolverStub{err: errors.New("db connection failed")}
		service, err := NewCurrentApplicationStartService(
			resolver, resolver, resolver, resolver, &currentAgentGuardrailStub{},
			&currentApplicationVersionFreezerStub{}, &currentApplicationAdmissionStub{},
		)
		if err != nil {
			t.Fatal(err)
		}

		ctx := faults.WithSupportRef(t.Context(), "sr-launch-00112233")
		_, err = service.StartCurrentApplication(ctx, CurrentApplicationStartRequest{
			ProjectID:           objectids.ProjectIDFromTestNumber(7),
			ActorUserID:         objectids.UserIDFromTestNumber(11),
			ConversationUUID:    "8bc66e50-46c4-4e2c-94ec-daec6c596ac0",
			TargetParticipantID: objectids.ParticipantIDFromTestNumber(21),
			QuestionID:          "ee92ccbd-3312-4c72-b20b-fddf224e7c0e",
			UserInput:           secretPrompt,
		})
		if err == nil {
			t.Fatal("expected launch error")
		}

		var line map[string]any
		if err := json.Unmarshal([]byte(strings.TrimSpace(logs.String())), &line); err != nil {
			t.Fatalf("unmarshal log %q: %v", logs.String(), err)
		}
		if line["code"] != faults.ExecutionLaunchFailed.String() {
			t.Fatalf("code = %v, want %s", line["code"], faults.ExecutionLaunchFailed)
		}
		if line["support_ref"] != "sr-launch-00112233" {
			t.Fatalf("support_ref = %v, want sr-launch-00112233", line["support_ref"])
		}
		if strings.Contains(logs.String(), secretPrompt) {
			t.Fatalf("launch fault log leaked user prompt: %s", logs.String())
		}
	})

	t.Run("resume failure logs execution.resume_failed without HITL value", func(t *testing.T) {
		logs := captureAgentExecutionFaultLogs(t)
		resolver := &currentApplicationResolverStub{err: errors.New("checkpoint store unavailable")}
		service, err := NewCurrentApplicationStartService(
			resolver, resolver, resolver, resolver, &currentAgentGuardrailStub{},
			&currentApplicationVersionFreezerStub{}, &currentApplicationAdmissionStub{},
		)
		if err != nil {
			t.Fatal(err)
		}

		ctx := faults.WithSupportRef(t.Context(), "sr-resume-00112233")
		_, err = service.ContinueCurrentAgent(ctx, CurrentContinuationRequest{
			ProjectID:         objectids.ProjectIDFromTestNumber(7),
			ActorUserID:       objectids.UserIDFromTestNumber(11),
			ConversationUUID:  "8bc66e50-46c4-4e2c-94ec-daec6c596ac0",
			ResponseMessageID: "30e0913e-10d4-43db-b8d0-c7b79480935a",
			Kind:              CurrentContinuationHITL,
			Action:            "edit",
			Value:             secretHITL,
		})
		if err == nil {
			t.Fatal("expected resume error")
		}

		var line map[string]any
		if err := json.Unmarshal([]byte(strings.TrimSpace(logs.String())), &line); err != nil {
			t.Fatalf("unmarshal log %q: %v", logs.String(), err)
		}
		if line["code"] != faults.ExecutionResumeFailed.String() {
			t.Fatalf("code = %v, want %s", line["code"], faults.ExecutionResumeFailed)
		}
		if line["support_ref"] != "sr-resume-00112233" {
			t.Fatalf("support_ref = %v, want sr-resume-00112233", line["support_ref"])
		}
		if strings.Contains(logs.String(), secretHITL) {
			t.Fatalf("resume fault log leaked HITL value: %s", logs.String())
		}
	})

	t.Run("pause failure logs execution.pause_failed with execution support_ref", func(t *testing.T) {
		logs := captureAgentExecutionFaultLogs(t)
		auths, err := NewCredentialAuthorizations(
			&failingRequirementsStore{err: errors.New("pg write failed")},
			unusedContinuer{},
		)
		if err != nil {
			t.Fatal(err)
		}
		target := credentialTarget()
		_, _, err = auths.PauseOnExchangeError(t.Context(), target, obo.ErrInteractionRequired)
		if err == nil {
			t.Fatal("expected pause error")
		}

		var line map[string]any
		if err := json.Unmarshal([]byte(strings.TrimSpace(logs.String())), &line); err != nil {
			t.Fatalf("unmarshal log %q: %v", logs.String(), err)
		}
		if line["code"] != faults.ExecutionPauseFailed.String() {
			t.Fatalf("code = %v, want %s", line["code"], faults.ExecutionPauseFailed)
		}
		if line["support_ref"] != target.ExecutionID {
			t.Fatalf("support_ref = %v, want %s", line["support_ref"], target.ExecutionID)
		}
	})

	t.Run("cancel failure logs execution.cancel_failed", func(t *testing.T) {
		logs := captureAgentExecutionFaultLogs(t)
		service, err := NewCurrentAgentCancellationService(&currentAgentCancellationStoreStub{
			err: errors.New("cancel store unavailable"),
		})
		if err != nil {
			t.Fatal(err)
		}

		ctx := faults.WithSupportRef(t.Context(), "sr-cancel-00112233")
		_, err = service.Cancel(ctx, CurrentAgentCancelRequest{
			ProjectID:         objectids.ProjectIDFromTestNumber(7),
			ActorUserID:       objectids.UserIDFromTestNumber(11),
			ResponseMessageID: "10000000-0000-4000-8000-000000000021",
		})
		if !errors.Is(err, ErrCurrentAgentCancelFailed) {
			t.Fatalf("err = %v, want ErrCurrentAgentCancelFailed", err)
		}

		var line map[string]any
		if err := json.Unmarshal([]byte(strings.TrimSpace(logs.String())), &line); err != nil {
			t.Fatalf("unmarshal log %q: %v", logs.String(), err)
		}
		if line["code"] != faults.ExecutionCancelFailed.String() {
			t.Fatalf("code = %v, want %s", line["code"], faults.ExecutionCancelFailed)
		}
		if line["support_ref"] != "sr-cancel-00112233" {
			t.Fatalf("support_ref = %v, want sr-cancel-00112233", line["support_ref"])
		}
	})
}

func TestExecutionLifecycleNarrativeActionLogsAndNoSecretLeakage(t *testing.T) {
	const (
		secretPrompt = "SENSITIVE_PROMPT_SHOULD_NEVER_BE_LOGGED"
		secretToken  = "Bearer sk-narrative-secret-token"
	)
	logs := captureAgentExecutionFaultLogs(t)
	admittedAt := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	resolver := &currentApplicationResolverStub{
		target: CurrentApplicationTarget{
			ApplicationID:        objectids.ApplicationIDFromTestNumber(31),
			ApplicationVersionID: objectids.ApplicationVersionIDFromTestNumber(41),
			Variables:            json.RawMessage(`[]`),
			VersionDetails:       json.RawMessage(`{"id":"00000000-0000-0000-0000-000000000041","application_id":"00000000-0000-0000-0000-000000000031","agent_type":"agent","instructions":"Be concise","llm_settings":{"model_name":"test"},"meta":{},"tools":[]}`),
			ChatHistory:          json.RawMessage(`[]`),
			InternalTools:        json.RawMessage(`[]`),
		},
	}
	admissions := &currentApplicationAdmissionStub{
		outcome: executionapp.AdmissionOutcome{
			ExecutionID: "exec-narrative-001",
			CommandID:   "cmd-narrative-001",
			Created:     true,
			AdmittedAt:  admittedAt,
			Deadline:    admittedAt.Add(time.Minute),
		},
	}
	service, err := NewCurrentApplicationStartService(
		resolver, resolver, resolver, resolver, &currentAgentGuardrailStub{},
		&currentApplicationVersionFreezerStub{}, admissions,
	)
	if err != nil {
		t.Fatal(err)
	}

	req := validCurrentApplicationStartRequest()
	req.UserInput = secretPrompt
	req.MCPTokens = json.RawMessage(`{"srv":"` + secretToken + `"}`)

	if _, err := service.StartCurrentApplication(t.Context(), req); err != nil {
		t.Fatalf("StartCurrentApplication() error = %v", err)
	}

	cancelSvc, err := NewCurrentAgentCancellationService(&currentAgentCancellationStoreStub{
		outcome: CurrentAgentCancelOutcome{Deleted: false, Salvaged: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cancelSvc.Cancel(faults.WithSupportRef(t.Context(), "sr-cancel-narrative"), CurrentAgentCancelRequest{
		ProjectID:         objectids.ProjectIDFromTestNumber(7),
		ActorUserID:       objectids.UserIDFromTestNumber(11),
		ResponseMessageID: "10000000-0000-4000-8000-000000000021",
	}); err != nil {
		t.Fatalf("Cancel() error = %v", err)
	}

	rawLogs := logs.String()
	for _, forbidden := range []string{secretPrompt, secretToken, "sk-narrative-secret-token"} {
		if strings.Contains(rawLogs, forbidden) {
			t.Fatalf("narrative log leaked secret %q: %s", forbidden, rawLogs)
		}
	}
	lines := strings.Split(strings.TrimSpace(rawLogs), "\n")
	if len(lines) < 2 {
		t.Fatalf("expected at least 2 narrative log lines, got %d: %s", len(lines), rawLogs)
	}
	var startLine, cancelLine map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &startLine); err != nil {
		t.Fatalf("unmarshal start log %q: %v", lines[0], err)
	}
	if startLine["msg"] != "Admitting application agent execution turn" ||
		startLine["execution_id"] != "exec-narrative-001" ||
		startLine["support_ref"] != "exec-narrative-001" ||
		startLine["application_id"] != objectids.ApplicationIDFromTestNumber(31).String() ||
		startLine["application_version_id"] != objectids.ApplicationVersionIDFromTestNumber(41).String() {
		t.Fatalf("unexpected start narrative log: %v", startLine)
	}
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &cancelLine); err != nil {
		t.Fatalf("unmarshal cancel log %q: %v", lines[len(lines)-1], err)
	}
	if cancelLine["msg"] != "Cancelling agent execution response" ||
		cancelLine["support_ref"] != "sr-cancel-narrative" ||
		cancelLine["salvaged"] != true {
		t.Fatalf("unexpected cancel narrative log: %v", cancelLine)
	}
}
