package agentexecution

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/libs/go/faults/logx"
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

func (f *failingRequirementsStore) ResolveRequirement(context.Context, string, int64, int64, string) (delegationstore.Requirement, error) {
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
			ProjectID:           7,
			ActorUserID:         11,
			ConversationUUID:    "8bc66e50-46c4-4e2c-94ec-daec6c596ac0",
			TargetParticipantID: 21,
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
			ProjectID:         7,
			ActorUserID:       11,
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
			ProjectID:         7,
			ActorUserID:       11,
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
