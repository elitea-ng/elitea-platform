package adminaccess

// # The token rule of the action table (ADR-0059 decision 7, story R1.2b)
//
// A personal access token with administration access (`scoped` or
// `inherit`, shared 0265) is refused on an action whose entry says
// `token: never`, which is the default of every critical action. A critical
// action that says `token: allowed` (the identity trust repair path of
// decision 5, until the sunset) is open only to an `inherit` token whose
// owner is a STANDING global administrator. The level and the rule come from
// the action table only, never from the permission.
//
// A token with `none` resolves no administration permission, so the route
// gate refuses it; the rule leaves it to the gate. Every other credential
// (a browser session, a native session, a run token, the system token) is
// not a personal access token and the rule does not apply: the
// administration set of R1.2a already decides what it holds.
//
// The middleware of internal/api applies the rule to every entry it can pick
// from the request alone. On a route whose entries are split by a classifier
// that only the handler can run, it applies the rule when every outcome gives
// the same answer, and otherwise refuses, unless the classifier is one whose
// handler applies the rule itself (TokenRuleInHandler), after classifying.

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"slices"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
)

// CodeTokenCriticalAction is the stable code of the refusal.
const CodeTokenCriticalAction = "token_critical_action_refused"

// TokenRefusedAuditAction is the admin audit row's action of the refusal.
// The security signal of a refusal is access.authz_denied (ADR-0058 E2.6),
// not a new type.
const TokenRefusedAuditAction = "admin.token_refused"

// The admin_access values of a personal access token (shared 0265), as the
// administration-mode resolution reports them.
const (
	TokenAccessNone    = "none"
	TokenAccessScoped  = "scoped"
	TokenAccessInherit = "inherit"
)

// TokenCaller is what the rule needs to know of a personal access token.
type TokenCaller struct {
	// Access is the token row's admin_access.
	Access string
	// StandingGlobalAdmin: the owner is a global administrator by the
	// owner's standing roles, not by an elevation.
	StandingGlobalAdmin bool
}

// TokenRefusal answers the refusal of caller on entry, nil when the token may
// call it.
func TokenRefusal(entry Action, caller TokenCaller) *Refusal {
	switch caller.Access {
	case TokenAccessScoped, TokenAccessInherit:
	default:
		// none (or no row): the token holds no administration permission and
		// the route gate refuses it.
		return nil
	}
	refused := &Refusal{
		Code: CodeTokenCriticalAction,
		Message: "a personal access token cannot call this administration action: " +
			"sign in to the console to do it",
	}
	if entry.Token == TokenNever {
		return refused
	}
	if entry.Danger == DangerCritical {
		// token: allowed on a critical action is the written exception: an
		// inherit token of a standing global administrator only.
		if caller.Access == TokenAccessInherit && caller.StandingGlobalAdmin {
			return nil
		}
		refused.Message = "only a personal access token with inherit access, of a global administrator, " +
			"can call this administration action: sign in to the console to do it"
		return refused
	}
	return nil
}

// AnyTokenMayRefuse reports whether an entry can refuse a personal access
// token at all: a critical one, or one that says never.
func AnyTokenMayRefuse(entries []Action) bool {
	for _, entry := range entries {
		if entry.Danger == DangerCritical || entry.Token == TokenNever {
			return true
		}
	}
	return false
}

// TokenVerdict is the token rule's answer on the entries a request may be.
type TokenVerdict struct {
	// Refusal is set when the request is refused.
	Refusal *Refusal
	// InHandler: the entries disagree and the classifier is one whose handler
	// applies the rule itself after classifying (TokenRuleInHandler); the
	// caller puts the token caller on the context for it.
	InHandler bool
}

// TokenGate applies the rule to the entries a request may be, for one
// personal access token caller: the answer all of them give; when they
// disagree, the handler's, where the classifier says so; and otherwise a
// refusal, the closed failure. It is the one statement of the middleware's
// decision, which Admit calls too.
func TokenGate(entries []Action, caller TokenCaller) TokenVerdict {
	refusals := make([]*Refusal, len(entries))
	agree := true
	for i, entry := range entries {
		refusals[i] = TokenRefusal(entry, caller)
		if (refusals[i] == nil) != (refusals[0] == nil) {
			agree = false
		}
	}
	switch {
	case agree:
		return TokenVerdict{Refusal: refusals[0]}
	case TokenRuleInHandler[entries[0].Classifier]:
		return TokenVerdict{InHandler: true}
	}
	return TokenVerdict{Refusal: &Refusal{
		Code: CodeTokenCriticalAction,
		Message: "a personal access token cannot call this administration route, whose danger depends " +
			"on what the request changes: sign in to the console to do it",
	}}
}

// MCPRefusal answers the refusal of an admin MCP session (credential kind
// `mcp`, ADR-0064 decision 4) on entry, nil when the session may call it.
//
// An `mcp` session is refused on every critical entry whatever the entry's
// token value, the identity trust repair entries that say `token: allowed`
// included: that exception exists for `inherit` personal access tokens of
// standing global administrators and never applies here. It is refused on an
// entry that says `token: never` too. The one way in to a critical entry is
// applying a plan with a valid approval: approvalConsumed is the single
// exception point, and nothing sets it yet (M3.3 adds the approval path).
func MCPRefusal(entry Action, approvalConsumed bool) *Refusal {
	if refusal := ConsoleOnlyRefusal(entry); refusal != nil {
		return refusal
	}
	switch {
	case entry.Danger == DangerCritical && approvalConsumed:
		return nil
	case entry.Danger != DangerCritical && entry.Token != TokenNever:
		return nil
	}
	return &Refusal{
		Code:    CodeTokenCriticalAction,
		Message: "an admin MCP session cannot call this administration action: do it in the console",
	}
}

// ConsoleOnlyRefusal answers the refusal of an entry marked console only
// (ADR-0064 decision 3): no agent applies it, whatever approval a plan holds,
// so ApprovalConsumed never opens it. It is nil for any other entry.
func ConsoleOnlyRefusal(entry Action) *Refusal {
	if !entry.ConsoleOnly {
		return nil
	}
	return &Refusal{
		Code:    CodeTokenCriticalAction,
		Message: "this administration action is done in the console only, never by an agent",
	}
}

// MCPGate applies MCPRefusal to every entry a request may be: one refusal
// refuses the request, since no handler hands the decision on for this kind.
func MCPGate(entries []Action, approvalConsumed bool) *Refusal {
	for _, entry := range entries {
		if refusal := MCPRefusal(entry, approvalConsumed); refusal != nil {
			return refusal
		}
	}
	return nil
}

// MCPPlanGate is the gate of a step that is only being planned: a critical
// entry may be planned (its apply needs the console approval), but an entry
// marked console only may not.
func MCPPlanGate(entries []Action) *Refusal {
	for _, entry := range entries {
		if refusal := ConsoleOnlyRefusal(entry); refusal != nil {
			return refusal
		}
	}
	return nil
}

// StandingGlobalAdmin answers whether a STANDING administration set makes its
// owner a global administrator. The caller passes the standing set: the
// resolution's StandingPermissions, which leaves out what an elevation adds
// (ADR-0059 R2.1b), so an elevation never satisfies the check. A personal
// access token never holds an elevation in the first place.
var StandingGlobalAdmin = func(_ context.Context, ownerSet []string) bool {
	return slices.Contains(ownerSet, SuperAdminPermission)
}

// TokenRuleInHandler lists the classifiers whose handler applies the token
// rule itself after classifying (CheckTokenRule). On any other classified
// route whose outcomes disagree, the middleware refuses a token: the closed
// failure.
var TokenRuleInHandler = map[Classifier]bool{
	ClassifyIdentityProvider: true,
	// The gateway governance rows, the global provider update and the
	// retention writes (issue 2993). Each handler classifies from the stored
	// row and the body, and makes its write conditional on what it
	// classified, so a concurrent change cannot turn the harmless outcome
	// into the critical one between the check and the write.
	ClassifyGovernanceRow:  true,
	ClassifyGlobalProvider: true,
	ClassifyRetention:      true,
}

type tokenCallerKey struct{}

// ContextWithTokenCaller records the token caller for a handler that applies
// the rule itself (TokenRuleInHandler).
func ContextWithTokenCaller(ctx context.Context, caller TokenCaller) context.Context {
	return context.WithValue(ctx, tokenCallerKey{}, caller)
}

// CheckTokenRule is the handler half of the rule: the refusal of the token
// caller the middleware recorded on ctx, on the entry the handler classified.
// nil when the request is not a token's, or the token may call the entry.
func CheckTokenRule(ctx context.Context, method, pattern, action string) *Refusal {
	caller, ok := ctx.Value(tokenCallerKey{}).(TokenCaller)
	if !ok {
		return nil
	}
	entry, found := ActionFor(method, pattern, action)
	if !found {
		// The handler names an entry the table does not have: a defect, and
		// the closed failure.
		return &Refusal{Code: CodeTokenCriticalAction,
			Message: "a personal access token cannot call this administration action"}
	}
	return TokenRefusal(entry, caller)
}

// TokenRefused answers whether the token caller of ctx is refused the entry
// (method, pattern, action): CheckTokenRule as a question, for a handler that
// narrows its write by the answer before it can classify (a stored row read
// in the write's own statement).
func TokenRefused(ctx context.Context, method, pattern, action string) bool {
	return CheckTokenRule(ctx, method, pattern, action) != nil
}

// RefuseToken applies the handler half of the rule to the entry (method,
// pattern, action) the handler classified. When the token caller of r is
// refused it, RefuseToken writes the 403 the middleware writes, annotates
// the admin audit row with TokenRefusedAuditAction and answers true: the
// handler returns without writing.
func RefuseToken(w http.ResponseWriter, r *http.Request, method, pattern, action string) bool {
	refusal := CheckTokenRule(r.Context(), method, pattern, action)
	if refusal == nil {
		return false
	}
	WriteTokenRefusal(w, r, method, pattern, action, refusal)
	return true
}

// WriteTokenRefusal writes the token rule's refusal of the entry (method,
// pattern, action) the way the middleware of internal/api writes it.
func WriteTokenRefusal(w http.ResponseWriter, r *http.Request, method, pattern, action string, refusal *Refusal) {
	name := Action{Method: method, Pattern: pattern, Name: action}.Key()
	audit.Annotate(r.Context(), audit.Annotation{
		Action:     TokenRefusedAuditAction,
		EntityType: "admin_action",
		EntityName: name,
	})
	slog.WarnContext(r.Context(), "a personal access token was refused on an administration action",
		"code", refusal.Code, "action", name)
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusForbidden)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": refusal.Message, "code": refusal.Code})
}

// CriticalEntries lists the critical entries of the action table, sorted, for
// the upgrade note and its guard.
func CriticalEntries() []Action {
	var out []Action
	for _, entry := range ActionTable().Entries() {
		if entry.Danger == DangerCritical {
			out = append(out, entry)
		}
	}
	return out
}
