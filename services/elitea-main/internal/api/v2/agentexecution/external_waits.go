package agentexecution

// The waiting card's routes (ADR-0045 Amendment 1, A1.8; issue 4122), beside
// the interrupt ledger's: the card of a run that waits for CI is on that
// ledger, but a person cannot answer it there (409 interrupt_action_not_allowed).
// These routes are the two things a person may do instead, and the list the
// card reads its facts from.
//
//	GET  .../{responseMessageID}/external-waits                       list the open waits
//	POST .../{responseMessageID}/external-waits/{waitID}/check        Check now
//	POST .../{responseMessageID}/external-waits/{waitID}/continue     Continue now
//
// Permissions are the ledger's: models.applications.task.get for the list and
// Check now, models.chat.messages.create for Continue now. The repository
// rechecks them, and who the caller is in the conversation, inside its own
// transaction.

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/libs/go/faults/httperr"
	apimw "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/conditionwait"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	domain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/executioninterrupt"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/externalwait"
)

// The three paths. The router registers these constants, as it does the
// interrupt ledger's.
const (
	// CurrentExternalWaitsPath is the list route; the two actions hang under it.
	CurrentExternalWaitsPath        = "/api/v2/elitea_core/task/prompt_lib/{projectID}/{responseMessageID}/external-waits"
	CurrentExternalWaitCheckPath    = CurrentExternalWaitsPath + "/{waitID}/check"
	CurrentExternalWaitContinuePath = CurrentExternalWaitsPath + "/{waitID}/continue"
)

// ExternalWaitUseCase is conditionwait.Service as these routes need it.
type ExternalWaitUseCase interface {
	Waits(ctx context.Context, selector conditionwait.Selector) ([]conditionwait.WaitDetail, error)
	CheckNow(ctx context.Context, selector conditionwait.Selector, waitID string) (conditionwait.CheckResult, error)
	ContinueNow(ctx context.Context, selector conditionwait.Selector, waitID string) (conditionwait.ContinueResult, error)
}

type externalWaitChecks struct {
	Total   int `json:"total"`
	Running int `json:"running"`
	Passed  int `json:"passed"`
	Failed  int `json:"failed"`
}

type externalWaitItem struct {
	WaitID        string              `json:"wait_id"`
	State         string              `json:"state"`
	Repository    string              `json:"repository"`
	PRNumber      *int64              `json:"pr_number"`
	Ref           *string             `json:"ref"`
	SHA           *string             `json:"sha"`
	LastCheckedAt *string             `json:"last_checked_at"`
	WaitUntil     string              `json:"wait_until"`
	Checks        *externalWaitChecks `json:"checks"`
	CanContinue   bool                `json:"can_continue"`
	CanCheck      bool                `json:"can_check"`
	AgentPath     []string            `json:"agent_path"`
	InterruptKey  string              `json:"interrupt_key,omitempty"`
	ToolCallID    string              `json:"tool_call_id,omitempty"`
}

type externalWaitList struct {
	Waits []externalWaitItem `json:"waits"`
}

type externalWaitCheckBody struct {
	WaitID        string              `json:"wait_id"`
	State         string              `json:"state"`
	LastCheckedAt *string             `json:"last_checked_at"`
	Checks        *externalWaitChecks `json:"checks"`
}

type externalWaitContinueBody struct {
	WaitID string `json:"wait_id"`
	State  string `json:"state"`
	Replay bool   `json:"replay"`
}

func rfc3339(at time.Time) *string {
	if at.IsZero() {
		return nil
	}
	text := at.UTC().Format(time.RFC3339)
	return &text
}

func checksOf(progress externalwait.Progress) *externalWaitChecks {
	return &externalWaitChecks{Total: progress.Total, Running: progress.Running, Passed: progress.Passed,
		Failed: progress.Failed}
}

func itemOf(detail conditionwait.WaitDetail) externalWaitItem {
	item := externalWaitItem{WaitID: detail.WaitID, State: "waiting", Repository: detail.Spec.Repository,
		LastCheckedAt: rfc3339(detail.LastCheckedAt), WaitUntil: detail.WaitUntil.UTC().Format(time.RFC3339),
		CanContinue: detail.CanContinue, CanCheck: true, AgentPath: append([]string{}, detail.AgentPath...),
		InterruptKey: detail.InterruptKey, ToolCallID: detail.ToolCallID}
	if detail.Spec.PRNumber > 0 {
		number := detail.Spec.PRNumber
		item.PRNumber = &number
	}
	if detail.Spec.Ref != "" {
		ref := detail.Spec.Ref
		item.Ref = &ref
	}
	if detail.SHA != "" {
		sha := detail.SHA
		item.SHA = &sha
	}
	if progress, ok := externalwait.ProgressFromSummary(detail.Summary); ok {
		item.Checks = checksOf(progress)
	}
	return item
}

// NewCurrentExternalWaitRoute builds the three routes.
func NewCurrentExternalWaitRoute(useCase ExternalWaitUseCase, authConfig apimw.AuthConfig, permissions auth.PermissionResolver) (http.Handler, error) {
	if useCase == nil || !authConfig.CredentialPlaneComposed() || permissions == nil {
		return nil, errors.New("external wait route dependencies are required")
	}
	list := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		selector, ok := externalWaitSelector(w, r)
		if !ok {
			return
		}
		if r.ContentLength != 0 || len(r.TransferEncoding) != 0 || r.URL.RawQuery != "" {
			writeInterruptCode(w, http.StatusBadRequest, "external_wait_invalid_request", "This request is not valid.")
			return
		}
		waits, err := useCase.Waits(r.Context(), selector)
		if err != nil {
			writeExternalWaitError(w, r, err, selector)
			return
		}
		body := externalWaitList{Waits: make([]externalWaitItem, 0, len(waits))}
		for _, wait := range waits {
			body.Waits = append(body.Waits, itemOf(wait))
		}
		writeInterruptJSON(w, r, body)
	})
	check := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		selector, waitID, ok := externalWaitAction(w, r)
		if !ok {
			return
		}
		result, err := useCase.CheckNow(r.Context(), selector, waitID)
		if err != nil {
			writeExternalWaitError(w, r, err, selector)
			return
		}
		state := "waiting"
		if result.Decided {
			state = "decided"
		}
		body := externalWaitCheckBody{WaitID: result.WaitID, State: state, LastCheckedAt: rfc3339(result.LastCheckedAt)}
		if result.Progress != nil {
			body.Checks = checksOf(*result.Progress)
		}
		slog.InfoContext(r.Context(), "external wait check requested", "response_message_id", selector.ResponseMessageID,
			"actor_id", selector.ActorUserID, "state", state)
		writeInterruptJSON(w, r, body)
	})
	proceed := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		selector, waitID, ok := externalWaitAction(w, r)
		if !ok {
			return
		}
		result, err := useCase.ContinueNow(r.Context(), selector, waitID)
		if err != nil {
			writeExternalWaitError(w, r, err, selector)
			return
		}
		slog.InfoContext(r.Context(), "external wait continued by a person", "response_message_id", selector.ResponseMessageID,
			"actor_id", selector.ActorUserID, "replay", result.Replay)
		writeInterruptJSON(w, r, externalWaitContinueBody{WaitID: result.WaitID, State: "decided", Replay: result.Replay})
	})
	resolveProject := func(r *http.Request) (string, bool) {
		id := chi.URLParam(r, "projectID")
		_, ok := positiveCanonicalID(id)
		return id, ok
	}
	router := chi.NewRouter()
	router.Method(http.MethodGet, CurrentExternalWaitsPath, apimw.Auth(authConfig)(
		apimw.RequireResolvedPermissionsForProject(permissions, auth.PermissionModeDefault, resolveProject, domain.PermissionList)(list)))
	router.Method(http.MethodPost, CurrentExternalWaitCheckPath, apimw.Auth(authConfig)(
		apimw.RequireResolvedPermissionsForProject(permissions, auth.PermissionModeDefault, resolveProject, domain.PermissionList)(check)))
	router.Method(http.MethodPost, CurrentExternalWaitContinuePath, apimw.Auth(authConfig)(
		apimw.RequireResolvedPermissionsForProject(permissions, auth.PermissionModeDefault, resolveProject, domain.PermissionDecide)(proceed)))
	return router, nil
}

func externalWaitSelector(w http.ResponseWriter, r *http.Request) (conditionwait.Selector, bool) {
	actor, ok := owningActor(w, r)
	if !ok {
		return conditionwait.Selector{}, false
	}
	projectID, valid := positiveProjectID(chi.URLParam(r, "projectID"))
	selector := conditionwait.Selector{ProjectID: projectID.Int64(), ActorUserID: actor,
		ResponseMessageID: chi.URLParam(r, "responseMessageID")}
	if !valid || !domain.ValidResponseMessageID(selector.ResponseMessageID) {
		writeInterruptCode(w, http.StatusNotFound, "external_wait_not_found", "This wait does not exist.")
		return conditionwait.Selector{}, false
	}
	return selector, true
}

// externalWaitAction reads the selector and the wait id of an action route.
// An action takes no body and no query: a body would be ignored input.
func externalWaitAction(w http.ResponseWriter, r *http.Request) (conditionwait.Selector, string, bool) {
	selector, ok := externalWaitSelector(w, r)
	if !ok {
		return conditionwait.Selector{}, "", false
	}
	waitID := chi.URLParam(r, "waitID")
	if parsed, err := uuid.Parse(waitID); err != nil || parsed.String() != strings.ToLower(waitID) {
		writeInterruptCode(w, http.StatusNotFound, "external_wait_not_found", "This wait does not exist.")
		return conditionwait.Selector{}, "", false
	}
	if r.ContentLength > 0 || len(r.TransferEncoding) != 0 || r.URL.RawQuery != "" {
		writeInterruptCode(w, http.StatusBadRequest, "external_wait_invalid_request", "This request is not valid.")
		return conditionwait.Selector{}, "", false
	}
	return selector, strings.ToLower(waitID), true
}

func writeExternalWaitError(w http.ResponseWriter, r *http.Request, err error, selector conditionwait.Selector) {
	var soon *conditionwait.TooSoonError
	switch {
	case errors.As(err, &soon):
		seconds := int(soon.RetryAfter / time.Second)
		if soon.RetryAfter%time.Second != 0 {
			seconds++
		}
		w.Header().Set("Retry-After", strconv.Itoa(max(seconds, 1)))
		writeInterruptCode(w, http.StatusTooManyRequests, "external_wait_check_too_soon",
			"This wait was checked less than a minute ago.")
	case errors.Is(err, conditionwait.ErrWaitNotFound):
		writeInterruptCode(w, http.StatusNotFound, "external_wait_not_found", "This wait does not exist.")
	case errors.Is(err, conditionwait.ErrWaitNotOpen):
		writeInterruptCode(w, http.StatusConflict, "external_wait_not_open", "This wait is no longer waiting.")
	case errors.Is(err, conditionwait.ErrNotAllowed):
		writeRequestFault(w, r, http.StatusForbidden, faults.ApiForbidden, err)
	case errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded):
		writeRequestFault(w, r, http.StatusGatewayTimeout, faults.ApiGatewayTimeout, err)
	default:
		slog.ErrorContext(r.Context(), "external wait request failed", "response_message_id", selector.ResponseMessageID,
			"actor_id", selector.ActorUserID, "err", err)
		httperr.Write(w, r, slog.Default(), http.StatusInternalServerError, faults.Unexpected(err))
	}
}
