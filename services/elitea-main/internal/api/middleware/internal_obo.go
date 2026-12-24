package middleware

import (
	"context"
	"errors"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

const (
	internalOBOPrefix         = "eio1."
	reasonInternalOBOAudience = "internal_obo_audience"
	reasonInternalOBOScope    = "internal_obo_scope"
	reasonInternalOBORejected = "internal_obo_rejected"
)

// InternalOBOValidator verifies an eio1. internal OBO run token against live
// context/epoch state and target project scope.
type InternalOBOValidator interface {
	ValidateOBO(ctx context.Context, token string, targetProjectID objectids.ProjectID) (auth.User, context.Context, error)
}

// InternalOBOScope admits eio1. internal OBO run tokens exclusively on the
// internal MCP server route group. Every other route rejects eio1. with 403.
type InternalOBOScope struct {
	Validator InternalOBOValidator
	Project   func(*http.Request) string
}

func hasInternalOBOPrefix(token string) bool {
	return strings.HasPrefix(token, internalOBOPrefix)
}

func serveInternalOBOToken(next http.Handler, w http.ResponseWriter, r *http.Request, cfg AuthConfig, source, token string) {
	scope := cfg.InternalOBO
	if scope == nil || scope.Validator == nil || scope.Project == nil {
		logCredentialRefusal(r, source, reasonInternalOBOAudience)
		writeJSONError(w, http.StatusForbidden, errTypePermission, reasonInternalOBOAudience,
			"internal OBO tokens are only valid on MCP runtime endpoints")
		return
	}
	rawProject := strings.TrimSpace(scope.Project(r))
	targetProjectID, err := strconv.ParseInt(rawProject, 10, 64)
	if err != nil || targetProjectID <= 0 {
		logCredentialRefusal(r, source, reasonInternalOBOScope)
		writeJSONError(w, http.StatusForbidden, errTypePermission, reasonInternalOBOScope,
			"internal OBO token requires a valid project scope")
		return
	}
	user, oboCtx, err := scope.Validator.ValidateOBO(r.Context(), token, objectids.ProjectIDFromInt64(targetProjectID))
	if err != nil {
		if errors.Is(err, auth.ErrCredentialValidationUnavailable) {
			logCredentialRefusal(r, source, reasonTokenStoreUnavailable)
			slog.ErrorContext(r.Context(), "internal OBO context liveness check failed", "err", err)
			w.Header().Set("Retry-After", "5")
			writeJSONError(w, http.StatusServiceUnavailable,
				"server_error", reasonTokenStoreUnavailable, "token store unavailable")
			return
		}
		writeCredentialRefusal(w, r, source, reasonInternalOBORejected)
		return
	}
	r = r.WithContext(oboCtx)
	claimed := user
	user, err = validatePrincipal(r.Context(), cfg, user)
	if err != nil {
		writePrincipalRefusal(w, r, source, claimed, err)
		return
	}
	user.CredentialKind = auth.CredentialKindRun
	serveAuthenticated(next, w, r, user, auth.AuthenticationSourceToken)
}
