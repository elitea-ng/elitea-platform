package adminaccess

// # Recent authentication for critical actions (ADR-0059 decision 6; story R4.1, issue 2547)
//
// A `critical` action of the action table asks that the person behind a
// browser session signed in recently: within the limit of R1.10a
// (ELITEA_SESSION_REAUTHENTICATION_MAX_AGE, 15 minutes by default; there is
// no second setting). The check itself is apimw.RecentAuthentication; the
// middleware of internal/api applies it, in one place, to every entry this
// rule names.
//
// The rule is the entry's danger and nothing else, with one exemption: a
// sealed session is the break-glass elevation itself and has no identity
// provider to sign in again with, so the entries a sealed elevation exists to
// do (elevation value `sealed`, the identity trust repair) are exempt for it.
// Its other critical actions are not exempt, and it cannot satisfy them.
//
// Tokens are not this rule's: the token rule (R1.2b) already refuses them on
// critical actions, and the written `token: allowed` exception of the trust
// repair path stays as it is. Only a browser session (session, form, sealed)
// is asked.
//
// Classifier outcomes the request alone cannot tell apart (a retention write
// that may shorten or lengthen, a governance row that may be a guardrail, an
// identity provider or global provider save) ask for a recent sign-in when
// any outcome is critical: the closed failure, as the reason check does.

// RecentAuthenticationRequired answers whether entry asks a browser session
// for a recent sign-in. sealedSession is true for a sealed break-glass
// session.
func RecentAuthenticationRequired(entry Action, sealedSession bool) bool {
	if entry.Danger != DangerCritical {
		return false
	}
	return !sealedSession || entry.Elevation != ElevationSealed
}

// AnyRecentAuthenticationRequired applies RecentAuthenticationRequired to the
// entries a request may be: true when any of them asks.
//
// One exception, for a sealed session only: a route whose outcomes include a
// `sealed` entry (the identity provider save, whose `trust` outcome is the
// repair a sealed elevation exists for, beside `disable` and `settings`) is
// not asked when the request alone cannot say which outcome it is, and every
// critical outcome is that same repair work: `sealed` itself, or an outcome
// that needs the same permission as the sealed one (`disable`, which also
// needs identity.sso.trust.manage). Asking would refuse the repair itself,
// since a sealed session can never sign in again. A route that mixed a sealed
// outcome with critical work of another permission would ask:
// TestOnlyTheIdentityProviderSaveMixesASealedOutcome pins which routes mix.
func AnyRecentAuthenticationRequired(entries []Action, sealedSession bool) bool {
	if sealedSession && sealedRepairRoute(entries) {
		return false
	}
	for _, entry := range entries {
		if RecentAuthenticationRequired(entry, sealedSession) {
			return true
		}
	}
	return false
}

// sealedRepairRoute reports entries of which at least one is a critical
// `sealed` entry and every critical one is `sealed` or needs the permission
// of a `sealed` one.
func sealedRepairRoute(entries []Action) bool {
	repair := map[string]bool{}
	for _, entry := range entries {
		if entry.Danger == DangerCritical && entry.Elevation == ElevationSealed {
			repair[entry.Permission] = true
		}
	}
	if len(repair) == 0 {
		return false
	}
	for _, entry := range entries {
		if entry.Danger == DangerCritical && entry.Elevation != ElevationSealed && !repair[entry.Permission] {
			return false
		}
	}
	return true
}

// CodeReauthenticationRequired is the code of the refusal of a critical
// action to a browser session whose sign-in is older than the limit. It is
// the same string as apimw.CodeReauthenticationRequired, which the web client
// reacts to.
const CodeReauthenticationRequired = "reauthentication_required"

// statusReauthenticationRequired is the HTTP status the refusal carries. The
// gate writes nothing: the router's wrapper (critical_action_reauth.go) writes
// the 401 through apimw.RecentAuthentication.Refuse, which logs the refusal
// and raises its security signal.
const statusReauthenticationRequired = 401

// RecentSignInGate answers the refusal of a browser session on the entries a
// request may be: nil when no entry asks for a recent sign-in, or the session
// signed in recently (recent). The refusal is 401; the middleware adds the
// limit and the sign-in that renews the session to its answer.
func RecentSignInGate(entries []Action, sealedSession, recent bool) *Refusal {
	if recent || !AnyRecentAuthenticationRequired(entries, sealedSession) {
		return nil
	}
	return &Refusal{
		Code:    CodeReauthenticationRequired,
		Message: "this administration action needs a recent sign-in",
		Status:  statusReauthenticationRequired,
	}
}
