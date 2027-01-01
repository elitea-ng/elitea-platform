package agentexecution

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/libs/go/faults/httperr"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	apimw "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	domain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/executioninterrupt"
)

// Per-interrupt HITL decision API (libs/proto/contracts/fanout-interrupt-decisions-v1.md §6).
// Registered whenever the agent runtime is composed (contract v1.1, decision
// D3: no flag).
const (
	CurrentExecutionInterruptsPath        = "/api/v2/elitea_core/task/prompt_lib/{projectID}/{responseMessageID}/interrupts"
	CurrentExecutionInterruptDecisionPath = CurrentExecutionInterruptsPath + "/{interruptKey}/decision"
)

const (
	interruptListSchema   = "elitea.pipeline.fanout-interrupt-list.v1"
	interruptResultSchema = "elitea.pipeline.fanout-interrupt-decision-result.v1"
)

// ExecutionInterruptUseCase is the ledger as this route needs it.
type ExecutionInterruptUseCase interface {
	List(context.Context, domain.Selector) (domain.List, error)
	Decide(context.Context, domain.DecideInput) (domain.DecideResult, error)
}

type interruptListItem struct {
	Card     json.RawMessage `json:"card"`
	State    domain.State    `json:"state"`
	Revision int64           `json:"revision"`
}

type interruptListBody struct {
	Schema            string              `json:"schema"`
	ResponseMessageID string              `json:"response_message_id"`
	DecisionRevision  int64               `json:"decision_revision"`
	Interrupts        []interruptListItem `json:"interrupts"`
}

type interruptDecisionBody struct {
	Schema       string       `json:"schema"`
	InterruptKey string       `json:"interrupt_key"`
	State        domain.State `json:"state"`
	Revision     int64        `json:"revision"`
	RequestID    string       `json:"request_id"`
	Replay       bool         `json:"replay"`
}

// interruptLogFields is the only shape this route logs: ids, a key prefix,
// states and revisions. Values, display text, tool arguments and credential
// references have no field here, so they cannot reach a log line.
type interruptLogFields struct {
	responseMessageID string
	keyPrefix         string
	actorID           objectids.UserID
	state             domain.State
	revision          int64
	replay            bool
}

func (f interruptLogFields) attrs() []any {
	return []any{
		"response_message_id", f.responseMessageID, "interrupt_key_prefix", f.keyPrefix,
		"actor_id", f.actorID.String(), "state", string(f.state), "revision", f.revision, "replay", f.replay,
	}
}

func (f interruptLogFields) slogAttrs() []slog.Attr {
	return []slog.Attr{
		slog.String("response_message_id", f.responseMessageID),
		slog.String("interrupt_key_prefix", f.keyPrefix),
		slog.String("actor_id", f.actorID.String()),
		slog.String("state", string(f.state)),
		slog.Int64("revision", f.revision),
		slog.Bool("replay", f.replay),
	}
}

func interruptKeyPrefix(key string) string {
	if len(key) < 12 {
		return ""
	}
	return key[:12]
}

func NewCurrentExecutionInterruptRoute(useCase ExecutionInterruptUseCase, authConfig apimw.AuthConfig, permissions auth.PermissionResolver) (http.Handler, error) {
	if useCase == nil || !authConfig.CredentialPlaneComposed() || permissions == nil {
		return nil, errors.New("execution interrupt route dependencies are required")
	}
	list := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		selector, ok := interruptSelector(w, r)
		if !ok {
			return
		}
		if r.ContentLength != 0 || len(r.TransferEncoding) != 0 || r.URL.RawQuery != "" {
			writeInterruptCode(w, http.StatusBadRequest, "agent_interrupt_invalid_decision", "This interrupt request is not valid.")
			return
		}
		listed, err := useCase.List(r.Context(), selector)
		if err != nil {
			writeInterruptError(w, r, err, interruptLogFields{responseMessageID: selector.ResponseMessageID, actorID: selector.ActorUserID})
			return
		}
		body := interruptListBody{Schema: interruptListSchema, ResponseMessageID: listed.ResponseMessageID, DecisionRevision: listed.DecisionRevision, Interrupts: make([]interruptListItem, 0, len(listed.Interrupts))}
		for _, item := range listed.Interrupts {
			body.Interrupts = append(body.Interrupts, interruptListItem{Card: item.Card, State: item.State, Revision: item.Revision})
		}
		writeInterruptJSON(w, r, body)
	})
	decide := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		selector, ok := interruptSelector(w, r)
		if !ok {
			return
		}
		key := chi.URLParam(r, "interruptKey")
		fields := interruptLogFields{responseMessageID: selector.ResponseMessageID, keyPrefix: interruptKeyPrefix(key), actorID: selector.ActorUserID}
		if !domain.ValidDigest(key) {
			writeInterruptCode(w, http.StatusNotFound, "agent_interrupt_not_found", "This interrupt does not exist.")
			return
		}
		raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, domain.MaxDecisionBodyBytes))
		if err != nil || r.URL.RawQuery != "" {
			writeInterruptError(w, r, domain.ErrInvalidDecision, fields)
			return
		}
		raw, inThisChat, err := takeInThisChat(raw)
		if err != nil {
			writeInterruptError(w, r, err, fields)
			return
		}
		_, canonical, err := domain.ParseDecisionRequest(raw)
		if err != nil {
			writeInterruptError(w, r, err, fields)
			return
		}
		result, err := useCase.Decide(r.Context(), domain.DecideInput{Selector: selector, InterruptKey: key, Canonical: canonical, InThisChat: inThisChat})
		if err != nil {
			writeInterruptError(w, r, err, fields)
			return
		}
		fields.state, fields.revision, fields.replay = result.State, result.Revision, result.Replay
		slog.InfoContext(r.Context(), "execution interrupt decided", fields.attrs()...)
		writeJSON(w, http.StatusOK, interruptDecisionBody{
			Schema: interruptResultSchema, InterruptKey: result.InterruptKey, State: result.State,
			Revision: result.Revision, RequestID: result.RequestID, Replay: result.Replay,
		})
	})
	resolveProject := func(r *http.Request) (string, bool) {
		id := chi.URLParam(r, "projectID")
		_, ok := positiveProjectID(id)
		return id, ok
	}
	router := chi.NewRouter()
	router.Method(http.MethodGet, CurrentExecutionInterruptsPath, apimw.Auth(authConfig)(
		apimw.RequireResolvedPermissionsForProject(permissions, auth.PermissionModeDefault, resolveProject, domain.PermissionList)(list)))
	router.Method(http.MethodPost, CurrentExecutionInterruptDecisionPath, apimw.Auth(authConfig)(
		apimw.RequireResolvedPermissionsForProject(permissions, auth.PermissionModeDefault, resolveProject, domain.PermissionDecide)(decide)))
	return router, nil
}

// interruptSelector reads the authenticated owning user and the path ids. A
// malformed response id cannot name anything, so it answers 404.
func interruptSelector(w http.ResponseWriter, r *http.Request) (domain.Selector, bool) {
	actor, ok := owningActor(w, r)
	if !ok {
		return domain.Selector{}, false
	}
	projectID, valid := positiveProjectID(chi.URLParam(r, "projectID"))
	selector := domain.Selector{ProjectID: projectID, ActorUserID: actor, ResponseMessageID: chi.URLParam(r, "responseMessageID")}
	if !valid || !selector.Valid() {
		writeInterruptCode(w, http.StatusNotFound, "agent_interrupt_not_found", "This interrupt does not exist.")
		return domain.Selector{}, false
	}
	return selector, true
}

// owningActor is the authenticated owning user, or the 401 that answers a
// request the Auth middleware let through without one. The ledger's routes and
// the waiting card's routes share it, so the guard is written once.
func owningActor(w http.ResponseWriter, r *http.Request) (objectids.UserID, bool) {
	user, authenticated := auth.UserFromContext(r.Context())
	actor, owning := user.OwningUserID()
	if !authenticated || !owning {
		writeRequestFault(w, r, http.StatusUnauthorized, faults.ApiAuthenticationRequired, nil)
		return objectids.UserID{}, false
	}
	return actor, true
}

// writeInterruptJSON writes a 200 without HTML escaping, so stored card text
// reaches the client as the bytes the ledger holds.
func writeInterruptJSON(w http.ResponseWriter, r *http.Request, value any) {
	var body bytes.Buffer
	encoder := json.NewEncoder(&body)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		httperr.Write(w, r, slog.Default(), http.StatusInternalServerError, faults.Unexpected(err))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body.Bytes())
}

// writeInterruptCode writes the fanout-interrupt-error.v1 envelope.
func writeInterruptCode(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, map[string]any{"error": code, "message": message, "retryable": false})
}

const (
	discoveryOtherPersonMessage = "Only the person who started this turn can answer this question."
	discoveryNotOfferedMessage  = "This question has no answer for the whole chat. Answer for this call only."
)

// takeInThisChat takes "in_this_chat" out of a decision body. Main keeps it with
// the decision; the stored decision, which the worker reads, has the fields of
// its own contract only.
func takeInThisChat(raw []byte) ([]byte, bool, error) {
	var object map[string]json.RawMessage
	if json.Unmarshal(raw, &object) != nil {
		return raw, false, nil // the parser of the decision answers this body
	}
	value, exists := object["in_this_chat"]
	if !exists {
		return raw, false, nil
	}
	var inThisChat *bool
	if json.Unmarshal(value, &inThisChat) != nil || inThisChat == nil {
		return nil, false, domain.ErrInvalidDecision
	}
	delete(object, "in_this_chat")
	rest, err := json.Marshal(object)
	if err != nil {
		return nil, false, domain.ErrInvalidDecision
	}
	return rest, *inThisChat, nil
}

func writeInterruptError(w http.ResponseWriter, r *http.Request, err error, fields interruptLogFields) {
	switch {
	case errors.Is(err, domain.ErrInvalidDecision):
		writeInterruptCode(w, http.StatusBadRequest, "agent_interrupt_invalid_decision", "This decision is not valid for the interrupt.")
	case errors.Is(err, domain.ErrNotFound):
		writeInterruptCode(w, http.StatusNotFound, "agent_interrupt_not_found", "This interrupt does not exist.")
	case errors.Is(err, domain.ErrAlreadyResolved):
		writeInterruptCode(w, http.StatusConflict, "agent_interrupt_already_resolved", "This request was already answered.")
	case errors.Is(err, domain.ErrActionNotAllowed):
		writeInterruptCode(w, http.StatusConflict, "interrupt_action_not_allowed",
			"This card continues by itself when its condition is met; it cannot be answered.")
	case errors.Is(err, domain.ErrAuthorizeUnavailable):
		writeInterruptCode(w, http.StatusBadRequest, "agent_interrupt_invalid_decision",
			"Signing in from this card is not available; choose Skip.")
	case errors.Is(err, domain.ErrCredentialRefused):
		writeInterruptCode(w, http.StatusConflict, "agent_interrupt_credential_refused",
			"The sign-in could not be used for this run. Only the person who started the run can sign in for it.")
	case errors.Is(err, agentexecutionapp.ErrDiscoveryAnswerOfAnotherPerson):
		writeInterruptCode(w, http.StatusForbidden, "agent_hitl_other_person", discoveryOtherPersonMessage)
	case errors.Is(err, agentexecutionapp.ErrDiscoveryAnswerNotOffered):
		writeInterruptCode(w, http.StatusBadRequest, "agent_hitl_chat_answer_not_offered", discoveryNotOfferedMessage)
	case errors.Is(err, domain.ErrNotAllowed):
		writeRequestFault(w, r, http.StatusForbidden, faults.ApiForbidden, err)
	case errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded):
		writeRequestFault(w, r, http.StatusGatewayTimeout, faults.ApiGatewayTimeout, err)
	default:
		slog.ErrorContext(r.Context(), "execution interrupt request failed", append(fields.attrs(), "err", err)...)
		httperr.Write(w, r, slog.Default(), http.StatusInternalServerError, faults.Unexpected(err, fields.slogAttrs()...))
	}
}
