package adminaccess

// The reason of a dangerous action (ADR-0059 decision 6, "Dangerous actions";
// story R3.8a, issue 2539). Every entry of the action table whose Reason is
// set asks the caller why. The check is internal/api/middleware/reason.go;
// this file holds its constants and the closed list of reason codes, so the
// registry is the one place that says what a reason is.
//
// The reason travels in the JSON body as `reason_code` and `reason`, or, for
// a request without a body (most DELETE requests), in the headers
// Elitea-Reason-Code and Elitea-Reason. A header value is percent-encoded
// UTF-8 of at most MaxReasonHeaderBytes after decoding: a browser refuses a
// header value outside ISO-8859-1, so a reason typed in Cyrillic or CJK would
// otherwise break the action.
//
// The text goes to the admin audit row only (centry.audit_events.reason,
// never hashed into the chain, so it stays erasable); the code also goes into
// the chained security events (admin.access.changed).

import (
	"net/http"
	"slices"
	"strings"
	"unicode"
)

// The headers of the reason.
const (
	// ReasonCodeHeader carries the reason code of a request without a body.
	ReasonCodeHeader = "Elitea-Reason-Code"
	// ReasonHeader carries the reason text of a request without a body.
	// Proxy and ingress access logs must not record it: the text can hold
	// personal data.
	ReasonHeader = "Elitea-Reason"
)

// The JSON body fields of the reason.
const (
	ReasonCodeField = "reason_code"
	ReasonField     = "reason"
)

// CodeReasonRequired is the refusal of a marked action without a reason code.
const CodeReasonRequired = "reason_required"

// MaxReasonHeaderBytes bounds a reason header after percent-decoding. A
// longer value answers 400 CodeReasonInvalid.
const MaxReasonHeaderBytes = 500

// MaxReasonBodyBytes bounds the body field `reason`: the longest reason a
// marked route's own request already takes (a legal hold release, 2000).
const MaxReasonBodyBytes = 2000

// ReasonBody says where a marked route's reason is read and what the handler
// then reads.
type ReasonBody int

const (
	// ReasonBodyStrip, the default: the body fields `reason_code` and
	// `reason` are read and taken out of the body before the handler decodes
	// it, because several handlers refuse an unknown field.
	ReasonBodyStrip ReasonBody = iota
	// ReasonBodyKeepText: the route's own request has a `reason` field the
	// handler reads (v2.yaml CredentialRevokeRequest,
	// ExecutionSuspensionCreate, LegalHoldRelease). It stays in the body;
	// `reason_code` is taken out.
	ReasonBodyKeepText
	// ReasonBodyHeadersOnly: the body's top-level keys are data (the role
	// map of the permission matrix save names roles), so only the headers
	// carry the reason and the body is left alone.
	ReasonBodyHeadersOnly
)

var reasonBodies = map[string]ReasonBody{
	"POST /api/v2/console/credential_inventory/revoke":     ReasonBodyKeepText,
	"POST /api/v2/console/execution_suspensions":           ReasonBodyKeepText,
	"POST /api/v2/console/plans/{planID}/apply":            ReasonBodyKeepText,
	"POST /api/v2/console/plans/{planID}/approval":         ReasonBodyKeepText,
	"POST /api/v2/console/plans/{planID}/confirm":          ReasonBodyKeepText,
	"POST /api/v2/console/legal_holds/{id}/release":        ReasonBodyKeepText,
	"PUT /api/v2/console/user_project_permissions/console": ReasonBodyHeadersOnly,
}

// ReasonBodyOf answers the ReasonBody of (method, pattern).
func ReasonBodyOf(method, pattern string) ReasonBody { return reasonBodies[method+" "+pattern] }

// CodeReasonInvalid is the refusal of a reason the check cannot accept: an
// unknown code, a header that does not decode or is too long, `other` with no
// text, a body field that is not a string or a body reason over
// MaxReasonBodyBytes.
const CodeReasonInvalid = "reason_invalid"

// The reason codes of a dangerous action. One closed list, recorded in the
// docs page and in v2.yaml as an enum.
const (
	ReasonIncident    = "incident"
	ReasonRequest     = "request"
	ReasonMaintenance = "maintenance"
	ReasonCorrection  = "correction"
	ReasonOffboarding = "offboarding"
	// ReasonOther needs a reason text.
	ReasonOther = "other"
)

var actionReasonCodes = []string{
	ReasonIncident, ReasonRequest, ReasonMaintenance, ReasonCorrection, ReasonOffboarding, ReasonOther,
}

// ActionReasonCodes answers the reason codes of a dangerous action, in the
// order the console lists them. The break-glass codes are the elevation's own
// (ElevationReason*, elevation.go): an elevation asks why the person needs
// the access, an action why the change is made.
func ActionReasonCodes() []string { return slices.Clone(actionReasonCodes) }

// KnownActionReasonCode reports whether code is one of ActionReasonCodes.
func KnownActionReasonCode(code string) bool { return slices.Contains(actionReasonCodes, code) }

// CheckedReason is the reason as it was given, trimmed, or the problem that makes
// it unacceptable: an unknown code, a control character, or `other` with no text.
// No reason at all is no problem here; ReasonGate asks for one.
func CheckedReason(code, text string) ReasonInput {
	reason := ReasonInput{Code: strings.TrimSpace(code), Text: strings.TrimSpace(text)}
	switch {
	case reason.Code != "" && !KnownActionReasonCode(reason.Code):
		return ReasonInput{Problem: "reason_code is not a known reason code; use one of " + strings.Join(ActionReasonCodes(), ", ")}
	case strings.IndexFunc(reason.Text, forbiddenInReason) >= 0:
		return ReasonInput{Problem: "the reason holds a control character"}
	case len(reason.Text) > MaxReasonBodyBytes:
		return ReasonInput{Problem: "the reason is too long"}
	case reason.Code == ReasonOther && reason.Text == "":
		return ReasonInput{Problem: "a reason with the code other needs a reason text"}
	}
	return reason
}

// forbiddenInReason is a control character other than tab and line breaks.
func forbiddenInReason(r rune) bool {
	return unicode.IsControl(r) && r != '\t' && r != '\n' && r != '\r'
}

// ReasonRequired reports whether any of entries asks for a reason. The check
// calls it on the entries a request selects: when the request alone cannot
// tell a route's classifier outcomes apart (a retention write that may
// shorten or lengthen), any outcome that asks for a reason asks for one.
func ReasonRequired(entries []Action) bool {
	return slices.ContainsFunc(entries, func(a Action) bool { return a.Reason })
}

// ReasonInput is what a request says about why it is made, already read: the
// middleware parses the body fields and the headers, a tool step passes the
// fields of its plan.
type ReasonInput struct {
	// Code is one of ActionReasonCodes, "" for none.
	Code string
	// Text is the free text, "" for none.
	Text string
	// Problem is what made the reason unacceptable ("" when it is
	// acceptable, which includes no reason at all): an unknown code, a
	// header that does not decode, `other` with no text.
	Problem string
}

// ReasonVerdict is the reason check's answer on the entries a request may be.
type ReasonVerdict struct {
	// Refusal is set when the request is refused (HTTP 400).
	Refusal *Refusal
}

// ReasonGate applies the reason check to the entries a request may be. It is
// the one statement of the middleware's decision, which Admit calls too.
func ReasonGate(entries []Action, reason ReasonInput) ReasonVerdict {
	if !ReasonRequired(entries) {
		return ReasonVerdict{}
	}
	if reason.Problem != "" {
		return ReasonVerdict{Refusal: &Refusal{Code: CodeReasonInvalid, Message: reason.Problem, Status: http.StatusBadRequest}}
	}
	if reason.Code == "" {
		return ReasonVerdict{Refusal: &Refusal{
			Code: CodeReasonRequired, Message: "this administration action needs a reason_code",
			Status: http.StatusBadRequest,
		}}
	}
	return ReasonVerdict{}
}

// ReasonInHandler lists the classifiers whose handler asks for the reason
// itself, after it has read the stored row: the request alone cannot say
// whether a save of the agentic_administration section widens anything (a
// raised limit needs the stored value), and a reason on every save would ask
// one of a person who only narrows. For these the middleware reads and
// records a reason that is sent, and serves a request that sends none; the
// handler answers 400 CodeReasonRequired when the save widens (dangerous or
// critical outcome) and no reason code came with it. It asks from the first
// release of the section: there is no warning period for a new action.
var ReasonInHandler = map[Classifier]bool{
	ClassifyAgenticAdministration: true,
	ClassifyCodingClients:         true,
	ClassifyProjectBackups:        true,
	ClassifyNativeClient:          true,
	// The Maintenance section asks only when the save turns the mode on, which
	// the stored row says (MaintenanceAction): turning it off or editing its
	// text is an ordinary save.
	ClassifyMaintenance: true,
	// The default_secrets section asks only when the save turns the host
	// requirement off, which the stored row says.
	ClassifySecretHostsRequirement: true,
}
