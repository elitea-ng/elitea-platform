package adminaccess

import (
	"net/http"
	"slices"
	"strings"

	"github.com/go-chi/chi/v5"
	"go.opentelemetry.io/otel/trace"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/accesssignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

// UnknownPermission stands in a signal for a permission that is not a
// permission name: the signal never carries a string that is not one.
const UnknownPermission = "unknown_permission"

// maxSignalPermissions bounds the permission names one escalation signal
// carries (the ledger keeps 16 labels; the code and the role take two).
const maxSignalPermissions = 14

// signalEscalationRefused hands a refusal of the role policy (a code of
// RoleRefusalCodes) to the request's signal sink as access.escalation_refused
// (ADR-0058 E2.9, #2570). Write calls it beside the audit annotation, so no
// role policy code is answered without it. Other codes Write answers (the
// last administrator, a group-managed role, …) are audit only. The hand-off
// never blocks and never changes the answer.
func signalEscalationRefused(r *http.Request, refusal *Refusal) {
	if r == nil || refusal == nil || !slices.Contains(RoleRefusalCodes(), refusal.Code) {
		return
	}
	if accesssignal.SinkFrom(r.Context()) == nil {
		return
	}
	out := accesssignal.Refusal{
		Kind:        accesssignal.KindEscalationRefused,
		ProjectID:   max(refusal.PlaneProjectID, 0),
		Code:        refusal.Code,
		Role:        refusal.Role,
		Permissions: signalPermissions(refusal.Permissions),
	}
	if user, ok := auth.UserFromContext(r.Context()); ok {
		out.UserID, _ = user.OwningUserID()
	}
	if rc := chi.RouteContext(r.Context()); rc != nil {
		out.Route = rc.RoutePattern()
	}
	if span := trace.SpanContextFromContext(r.Context()); span.HasTraceID() {
		out.TraceID = span.TraceID().String()
	}
	accesssignal.Emit(r.Context(), out)
}

// signalPermissions keeps at most maxSignalPermissions names. A registered
// permission, or a string of the permission-name shape the role catalogue
// stores (lower-case dotted segments, at most MaxNameLength bytes), is kept;
// anything else becomes UnknownPermission, once.
func signalPermissions(names []string) []string {
	out := make([]string, 0, min(len(names), maxSignalPermissions))
	for _, name := range names {
		if _, ok := Lookup(name); !ok && !permissionNameShaped(name) {
			name = UnknownPermission
		}
		if slices.Contains(out, name) {
			continue
		}
		if len(out) == maxSignalPermissions {
			break
		}
		out = append(out, name)
	}
	return out
}

// permissionNameShaped reports a permission name's shape: dot-separated
// segments of lower-case ASCII letters, digits and underscores, starting
// with a letter, at most MaxNameLength bytes.
func permissionNameShaped(name string) bool {
	if name == "" || len(name) > MaxNameLength || name[0] < 'a' || name[0] > 'z' {
		return false
	}
	for _, segment := range strings.Split(name, ".") {
		if segment == "" {
			return false
		}
		for i := 0; i < len(segment); i++ {
			c := segment[i]
			if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '_' {
				return false
			}
		}
	}
	return true
}
