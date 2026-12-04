package agentexecution

import (
	"context"
	"errors"
	"log/slog"
	"strings"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	executionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/execution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/applicationcomposition"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/approvalpolicy"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/pipelinelimits"
)

func withExecutionSupportRef(ctx context.Context, executionID string) context.Context {
	if ctx == nil || executionID == "" || len(executionID) > 128 || strings.ContainsAny(executionID, "\r\n\x00") {
		return ctx
	}
	if faults.SupportRef(ctx) != "" {
		return ctx
	}
	return faults.WithSupportRef(ctx, executionID)
}

func executionFaultLevel(err error) slog.Level {
	var governed *GovernedCredentialAdmissionError
	var scopeErr *AssertedScopeError
	switch {
	case err == nil:
		return slog.LevelInfo
	case errors.Is(err, context.Canceled),
		errors.Is(err, ErrInvalidCurrentAgentStart),
		errors.Is(err, ErrUnsupportedCurrentAgentStart),
		errors.Is(err, ErrInvalidAgentAdmission),
		errors.Is(err, ErrCurrentAgentRegenerationStillFinalizing),
		errors.Is(err, ErrConversationTurnInFlight),
		errors.Is(err, ErrLocalWorkThread),
		errors.Is(err, ErrAgentTargetRequired),
		errors.Is(err, ErrCloudTurnRunning),
		errors.Is(err, ErrLocalWorkTurn),
		errors.Is(err, ErrCloudTurnNotNewest),
		errors.Is(err, ErrConversationLegalHold),
		errors.Is(err, ErrCurrentAgentHITLAlreadyResolved),
		errors.Is(err, ErrCurrentAgentAuthorizationAlreadyResolved),
		errors.Is(err, ErrCurrentAgentOutputLimitAlreadyResolved),
		errors.Is(err, ErrInvalidCurrentAgentCancel),
		errors.Is(err, ErrCurrentAgentCancelNotAllowed),
		errors.Is(err, ErrProjectSkillUnknown),
		errors.Is(err, ErrProjectSkillsTooMany),
		errors.Is(err, ErrProjectSkillsTooLarge),
		errors.Is(err, ErrProjectSkillNameConflict),
		errors.Is(err, ErrFloorAddressee),
		errors.Is(err, executionapp.ErrIdempotencyConflict),
		errors.As(err, &governed),
		errors.As(err, &scopeErr),
		pipelinelimits.Refusal(err) != nil,
		applicationcomposition.Refusal(err) != nil,
		approvalpolicy.Refusal(err) != nil:
		return slog.LevelWarn
	default:
		return slog.LevelError
	}
}

func logExecutionFault(ctx context.Context, code faults.Code, err error, attrs ...slog.Attr) {
	if ctx == nil {
		ctx = context.Background()
	}
	faults.Log(ctx, slog.Default(), executionFaultLevel(err), faults.New(code, err, attrs...))
}

func logExecutionAction(ctx context.Context, message string, attrs ...slog.Attr) {
	if ctx == nil {
		ctx = context.Background()
	}
	slog.Default().LogAttrs(ctx, slog.LevelInfo, message, attrs...)
}
