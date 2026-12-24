package adminaccess

// # What an elevation cannot do (ADR-0059 decision 5; story R2.8a, issue 2522)
//
// Every entry of the action table carries an elevation value. When the
// permission that admits a request came from an elevation (it is in the
// resolution's elevated part, not in the standing set), the value decides:
//
//   - allow:  the request goes on;
//   - flag:   it goes on, and its admin audit row is marked elevation_flagged
//     for the review;
//   - deny:   403 elevation_restricted, under any elevation;
//   - sealed: 403 elevation_restricted, except under a sealed elevation at
//     the super_admin level, where it goes on and is flagged: repairing
//     identity trust while nobody can sign in is what the sealed path is
//     for.
//
// The value is the entry's and never the permission's: one permission covers
// both sides of several lines of the table (a retention policy shortened or
// lengthened). An action the STANDING set already admits is not restricted
// here, which is the ADR text: the named rules that bind the elevated person
// whatever admitted the request are R2.8b's.
//
// The middleware of internal/api applies the rule to every entry it can pick
// from the request. On a route whose entries are split by a classifier only
// the handler can run, it applies the rule when every outcome gives the same
// answer, and otherwise defers to the handler when the classifier is one of
// ElevationRuleInHandler (the handler calls RestrictElevation after
// classifying), and refuses otherwise: the closed failure.

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"slices"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

// CodeElevationRestricted is the stable code of the refusal.
const CodeElevationRestricted = "elevation_restricted"

// ElevationRestrictedAuditAction is the admin audit row's action of the
// refusal.
const ElevationRestrictedAuditAction = "admin.elevation_restricted"

// ElevationCaller is what the rule needs to know of an elevated caller.
type ElevationCaller struct {
	// Elevated: an active elevation took part in the resolution.
	Elevated bool
	// Standing is the caller's standing administration set.
	Standing []string
	// SealedSuperAdmin: the credential is a sealed session and an elevation
	// on the sealed path at the super_admin level took part.
	SealedSuperAdmin bool
	// UserID is the elevated person; ElevationIDs the active elevations
	// that took part; SessionRef the browser session they are bound to.
	// The announcement of a critical change names them (R2.8b).
	UserID       objectids.UserID
	ElevationIDs []string
	SessionRef   int64
	// Announcer writes the announcement of a critical change; nil refuses
	// every critical action under an elevation (ArmCriticalChange).
	Announcer *CriticalAnnouncer
}

// ElevationCallerOf answers the caller of a resolution of credential.
func ElevationCallerOf(credential auth.Credential, resolution auth.PermissionResolution) ElevationCaller {
	caller := ElevationCaller{Elevated: resolution.Elevated(), Standing: resolution.StandingPermissions(),
		UserID: resolution.UserID, ElevationIDs: append([]string(nil), resolution.ElevationIDs...),
		SessionRef: credential.ElevationSessionRef()}
	if len(caller.ElevationIDs) == 0 {
		for _, elevation := range resolution.Elevations {
			caller.ElevationIDs = append(caller.ElevationIDs, elevation.ID)
		}
	}
	if credential.IsSealed() {
		for _, elevation := range resolution.Elevations {
			if elevation.Path == ElevationPathSealed && elevation.Level == ElevationLevelSuperAdmin {
				caller.SealedSuperAdmin = true
			}
		}
	}
	return caller
}

// ElevationDecision is the rule's answer on one entry.
type ElevationDecision struct {
	// Refusal is set when the request is refused.
	Refusal *Refusal
	// Flag: the request goes on and its audit row is marked for the review.
	Flag bool
}

// Same reports whether two decisions give the same answer.
func (d ElevationDecision) Same(other ElevationDecision) bool {
	return (d.Refusal == nil) == (other.Refusal == nil) && d.Flag == other.Flag
}

// DecideElevation answers the rule on entry for caller.
func DecideElevation(entry Action, caller ElevationCaller) ElevationDecision {
	if !caller.Elevated {
		return ElevationDecision{}
	}
	if entry.OwnRecord && entry.Elevation == ElevationDeny {
		// No permission of a standing role could admit it: the action itself is
		// not for a session under an elevation.
		return ElevationDecision{Refusal: elevationRefusal(
			"a session under an active elevation cannot do this administration action: end the elevation first")}
	}
	if entry.Permission == "" || standingAdmits(caller.Standing, entry.Permission) {
		return ElevationDecision{}
	}
	switch entry.Elevation {
	case ElevationFlag:
		return ElevationDecision{Flag: true}
	case ElevationDeny:
		return ElevationDecision{Refusal: elevationRefusal(
			"an elevation cannot do this administration action: it needs the permission by a standing role")}
	case ElevationSealed:
		if caller.SealedSuperAdmin {
			return ElevationDecision{Flag: true}
		}
		return ElevationDecision{Refusal: elevationRefusal(
			"only a sealed break-glass elevation at the super_admin level can do this administration action")}
	}
	return ElevationDecision{}
}

// standingAdmits reports whether a standing set admits the permission of an
// entry: the name itself, or a legacy name it narrows, which the gates of
// ADR-0059 decision 2 accept beside it.
func standingAdmits(standing []string, permission string) bool {
	if slices.Contains(standing, permission) {
		return true
	}
	row, ok := Lookup(permission)
	if !ok {
		return false
	}
	for _, legacy := range row.Narrows {
		if slices.Contains(standing, legacy) {
			return true
		}
	}
	return false
}

func elevationRefusal(message string) *Refusal {
	return &Refusal{Code: CodeElevationRestricted, Message: message}
}

// AnyElevationRestricted reports whether an entry's elevation value is not
// allow, or the entry is critical (an allowed critical change is announced,
// R2.8b).
func AnyElevationRestricted(entries []Action) bool {
	for _, entry := range entries {
		if entry.Elevation != ElevationAllow || entry.Danger == DangerCritical {
			return true
		}
	}
	return false
}

// AnyElevationMayRestrict reports whether an entry can refuse an elevation at
// all: a deny or sealed value, or a critical entry, which is refused when it
// cannot be announced.
func AnyElevationMayRestrict(entries []Action) bool {
	for _, entry := range entries {
		if entry.Elevation == ElevationDeny || entry.Elevation == ElevationSealed || entry.Danger == DangerCritical {
			return true
		}
	}
	return false
}

// MixedDanger reports entries of which some are critical and some are not:
// only the handler's classification tells which one the request is.
func MixedDanger(entries []Action) bool {
	critical := 0
	for _, entry := range entries {
		if entry.Danger == DangerCritical {
			critical++
		}
	}
	return critical > 0 && critical < len(entries)
}

// ElevationVerdict is the elevation rule's answer on the entries a request
// may be, for an elevated caller.
type ElevationVerdict struct {
	// Refusal is set when the request is refused.
	Refusal *Refusal
	// Flag: the request goes on and its admin audit row is marked for the
	// review (FlagElevation). Applied after Arm.
	Flag bool
	// InHandler: the handler classifies and applies the rule itself after
	// (RestrictElevation); the caller puts the elevated caller on the
	// context for it.
	InHandler bool
	// Arm is the critical entry whose announcement the caller arms before
	// the request goes on (ArmCriticalChange); nil when there is none.
	Arm *Action
}

// ElevationGate applies the rule to the entries a request may be, for an
// elevated caller: the decision all of them give; when they disagree, the
// handler's, where the classifier says so; and otherwise a refusal, the
// closed failure. A critical entry it admits is returned in Arm, because
// arming writes to the request's transaction hooks, which only the caller
// has. It is the one statement of the middleware's decision, which Admit
// calls too.
func ElevationGate(entries []Action, caller ElevationCaller) ElevationVerdict {
	decisions := make([]ElevationDecision, len(entries))
	agree := true
	for i, entry := range entries {
		decisions[i] = DecideElevation(entry, caller)
		if !decisions[i].Same(decisions[0]) {
			agree = false
		}
	}
	inHandler := ElevationRuleInHandler[entries[0].Classifier]
	switch {
	case agree && decisions[0].Refusal != nil:
		return ElevationVerdict{Refusal: decisions[0].Refusal}
	case agree && inHandler && MixedDanger(entries):
		return ElevationVerdict{Flag: decisions[0].Flag, InHandler: true}
	case agree:
		if MixedDanger(entries) {
			return ElevationVerdict{Refusal: elevationRefusal(
				"an elevation cannot call this administration route, whose danger depends on what the " +
					"request changes")}
		}
		verdict := ElevationVerdict{Flag: decisions[0].Flag}
		for i := range entries {
			if entries[i].Danger == DangerCritical {
				verdict.Arm = &entries[i]
				break
			}
		}
		return verdict
	case inHandler:
		return ElevationVerdict{InHandler: true}
	}
	return ElevationVerdict{Refusal: elevationRefusal(
		"an elevation cannot call this administration route, whose restriction depends " +
			"on what the request changes")}
}

// ElevationRuleInHandler lists the classifiers whose handler applies the
// rule itself after classifying (RestrictElevation). On any other classified
// route whose outcomes disagree, the middleware refuses an elevated caller.
var ElevationRuleInHandler = map[Classifier]bool{
	ClassifyIdentityProvider: true,
	ClassifyRetention:        true,
	ClassifyGlobalProvider:   true,
	ClassifyGovernanceRow:    true,
	// The native client save (ADR-0064 decision 4): the handler classifies from
	// the stored client, whose kind can never change.
	ClassifyNativeClient: true,
}

type elevationCallerKey struct{}

// ContextWithElevationCaller records the elevated caller for a handler that
// applies the rule itself (ElevationRuleInHandler).
func ContextWithElevationCaller(ctx context.Context, caller ElevationCaller) context.Context {
	return context.WithValue(ctx, elevationCallerKey{}, caller)
}

// ElevationCallerFrom answers the elevated caller the middleware recorded on
// ctx for a handler that applies the rule itself, and false when there is
// none (the request is not elevated, or the middleware decided already). A
// handler reads it to know that it must classify and announce in one
// transaction.
func ElevationCallerFrom(ctx context.Context) (ElevationCaller, bool) {
	caller, ok := ctx.Value(elevationCallerKey{}).(ElevationCaller)
	return caller, ok
}

// CheckElevationRule is the handler half of the rule: the decision for the
// caller the middleware recorded on ctx, on the entry the handler
// classified. The zero decision when no caller was recorded (the request is
// not elevated, or the middleware decided already).
func CheckElevationRule(ctx context.Context, method, pattern, action string) ElevationDecision {
	caller, ok := ctx.Value(elevationCallerKey{}).(ElevationCaller)
	if !ok {
		return ElevationDecision{}
	}
	entry, found := ActionFor(method, pattern, action)
	if !found {
		// The handler names an entry the table does not have: a defect, and
		// the closed failure.
		return ElevationDecision{Refusal: elevationRefusal("an elevation cannot do this administration action")}
	}
	return DecideElevation(entry, caller)
}

// RestrictElevation applies the handler half of the rule to the entry
// (method, pattern, action) the handler classified: a refusal is written
// (WriteElevationRefusal) and answers true, so the handler returns without
// writing; a flag marks the audit row.
//
// A critical entry it admits under an elevation arms the announcement of the
// change (ArmCriticalChange), which the change's write runs in its
// transaction; one that cannot be announced is refused.
func RestrictElevation(w http.ResponseWriter, r *http.Request, method, pattern, action string) bool {
	decision := CheckElevationRule(r.Context(), method, pattern, action)
	if decision.Refusal == nil {
		if caller, ok := r.Context().Value(elevationCallerKey{}).(ElevationCaller); ok {
			if entry, found := ActionFor(method, pattern, action); found {
				decision.Refusal = ArmCriticalChange(r.Context(), entry, caller)
			}
		}
	}
	if decision.Refusal != nil {
		WriteElevationRefusal(w, r, Action{Method: method, Pattern: pattern, Name: action}.Key(), decision.Refusal)
		return true
	}
	if decision.Flag {
		FlagElevation(r.Context())
	}
	return false
}

// FlagElevation marks the admin audit row of the request for the review.
func FlagElevation(ctx context.Context) {
	audit.Annotate(ctx, audit.Annotation{ElevationFlagged: true})
}

// WriteElevationRefusal answers 403 with the stable code and annotates the
// admin audit row with the action name.
func WriteElevationRefusal(w http.ResponseWriter, r *http.Request, name string, refusal *Refusal) {
	audit.Annotate(r.Context(), audit.Annotation{
		Action:     ElevationRestrictedAuditAction,
		EntityType: "admin_action",
		EntityName: name,
	})
	slog.WarnContext(r.Context(), "an elevation was refused an administration action",
		"code", refusal.Code, "action", name)
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusForbidden)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": refusal.Message, "code": refusal.Code})
}
