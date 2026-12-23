package agentexecution

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	apimw "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	app "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/noderecovery"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	domain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/noderecovery"
	"github.com/go-chi/chi/v5"
)

const CurrentNodeRecoveryPath = "/api/v2/elitea_core/task/prompt_lib/{projectID}/{responseMessageID}/node_recovery"
const CurrentNodeRecoveryActionPath = CurrentNodeRecoveryPath + "/actions"

type CurrentNodeRecoveryUseCase interface {
	Read(context.Context, app.Selector) (app.State, error)
	Submit(context.Context, app.Submission) (app.Outcome, error)
}

func NewCurrentNodeRecoveryRoute(useCase CurrentNodeRecoveryUseCase, authConfig apimw.AuthConfig, permissions auth.PermissionResolver) (http.Handler, error) {
	if useCase == nil || !authConfig.CredentialPlaneComposed() || permissions == nil {
		return nil, app.ErrInvalid
	}
	router := chi.NewRouter()
	endpoint := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		projectID, valid := positiveProjectID(chi.URLParam(r, "projectID"))
		user, authenticated := auth.UserFromContext(r.Context())
		actor, owning := user.OwningUserID()
		if !authenticated || !owning {
			writeRequestFault(w, r, http.StatusUnauthorized, faults.ApiAuthenticationRequired, nil)
			return
		}
		selector := app.Selector{ProjectID: projectID.Int64(), ActorUserID: actor, ResponseMessageID: chi.URLParam(r, "responseMessageID")}
		if !valid || selector.Validate() != nil {
			writeRequestFault(w, r, http.StatusBadRequest, faults.ApiInvalidRequest, nil)
			return
		}
		if r.Method == http.MethodGet {
			if r.ContentLength != 0 || len(r.TransferEncoding) != 0 {
				writeRequestFault(w, r, http.StatusBadRequest, faults.ApiInvalidRequest, nil)
				return
			}
			graphThread, queryOK := parseNodeRecoveryReadThread(r.URL.RawQuery)
			if !queryOK {
				writeRequestFault(w, r, http.StatusBadRequest, faults.ApiInvalidRequest, nil)
				return
			}
			selector.GraphThread = graphThread
			if selector.Validate() != nil {
				writeRequestFault(w, r, http.StatusBadRequest, faults.ApiInvalidRequest, nil)
				return
			}
			state, err := useCase.Read(r.Context(), selector)
			if err != nil {
				writeNodeRecoveryError(w, r, err, true)
				return
			}
			writeJSON(w, http.StatusOK, state)
			return
		}
		raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 8192))
		if err != nil || r.URL.RawQuery != "" {
			writeRequestFault(w, r, http.StatusBadRequest, faults.ApiInvalidRequest, err)
			return
		}
		request, err := domain.DecodeRequest(raw)
		if err != nil {
			writeRequestFault(w, r, http.StatusBadRequest, faults.ApiInvalidRequest, err)
			return
		}
		outcome, err := useCase.Submit(r.Context(), app.Submission{Selector: selector, Request: request})
		if err != nil {
			writeNodeRecoveryError(w, r, err, false)
			return
		}
		writeJSON(w, http.StatusAccepted, outcome)
	})
	resolveProject := func(r *http.Request) (string, bool) {
		id := chi.URLParam(r, "projectID")
		_, ok := positiveCanonicalID(id)
		return id, ok
	}
	read := apimw.RequireResolvedPermissionsForProject(permissions, auth.PermissionModeDefault, resolveProject, "models.applications.task.get")(endpoint)
	write := apimw.RequireResolvedPermissionsForProject(permissions, auth.PermissionModeDefault, resolveProject, "models.chat.messages.create")(endpoint)
	router.Method(http.MethodGet, CurrentNodeRecoveryPath, apimw.Auth(authConfig)(read))
	router.Method(http.MethodPost, CurrentNodeRecoveryActionPath, apimw.Auth(authConfig)(write))
	return router, nil
}

const maxNodeRecoveryRawQueryBytes = 2048

func parseNodeRecoveryReadThread(rawQuery string) (string, bool) {
	if rawQuery == "" {
		return "", true
	}
	if len(rawQuery) > maxNodeRecoveryRawQueryBytes || strings.ContainsAny(rawQuery, "&;") {
		return "", false
	}
	values, err := url.ParseQuery(rawQuery)
	if err != nil || len(values) != 1 {
		return "", false
	}
	threads, ok := values["graph_thread"]
	if !ok || len(threads) != 1 || threads[0] == "" || !domain.ValidGraphThread(threads[0]) {
		return "", false
	}
	return threads[0], true
}

func writeNodeRecoveryError(w http.ResponseWriter, r *http.Request, err error, read bool) {
	status := http.StatusBadGateway
	if errors.Is(err, app.ErrInvalid) {
		status = http.StatusBadRequest
	}
	if errors.Is(err, app.ErrNotAllowed) {
		status = http.StatusConflict
		if read {
			status = http.StatusNotFound
		}
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		status = http.StatusGatewayTimeout
	}
	writeRequestFault(w, r, status, faults.ExecutionNodeRecoveryUnavailable, err)
}
