// Package externalwait is the pure model of a run that waits for an external
// condition (ADR-0045 Amendment 1, issues 4120 and 4121): the closed set of
// condition types, the normalized spec, the administrator's limits, the poll
// schedule with jitter, the per-credential rate budget, and the result the
// model reads when the run resumes.
//
// Nothing here does I/O. Main's admission (the AdmitExternalWait RPC), the
// poller job and the resume path share these rules, so one test suite pins
// them.
package externalwait

import (
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
)

// ConditionCIChecksCompleted is the one condition type of this amendment
// (A1.3). A new type is a code change reviewed against the ADR: an agent can
// never define a condition, a URL, a host or an expression.
const ConditionCIChecksCompleted = "ci_checks_completed"

// ProviderGitHub is the one provider of ConditionCIChecksCompleted today
// (github.com and GitHub Enterprise Server at the toolkit's saved base URL).
const ProviderGitHub = "github"

// ToolkitTypeGitHub is the toolkit type whose wait_for_ci tool asks for a
// wait, and the toolkit_type suspension that ends one (A1.6).
const ToolkitTypeGitHub = "github"

// State is a wait's lifecycle state (external_waits.state).
type State string

const (
	StateWaiting   State = "WAITING"
	StateDecided   State = "DECIDED"
	StateResumed   State = "RESUMED"
	StateCancelled State = "CANCELLED"
	StateFailed    State = "FAILED"
)

// ResumedBy says what decided a wait (external_waits.resumed_by, and the
// run.external_wait.resumed audit event).
type ResumedBy string

const (
	ResumedByCondition ResumedBy = "condition"
	ResumedByTimeout   ResumedBy = "timeout"
	ResumedByPerson    ResumedBy = "person"
)

// Counted reports whether a resume counts against the chain's
// max_continuations: an automatic resume does, a person's Continue now does
// not (owner decision (c), A1.11 question 4).
func (r ResumedBy) Counted() bool { return r != ResumedByPerson }

// Result statuses (A1.3), plus resumed_early for Continue now (A1.8).
const (
	StatusCompleted    = "completed"
	StatusTimedOut     = "timed_out"
	StatusSuperseded   = "superseded"
	StatusNoChecks     = "no_checks"
	StatusUnavailable  = "unavailable"
	StatusResumedEarly = "resumed_early"
	// StatusRefused is the result of a refused admission: the run goes on
	// with the reason as the tool's answer.
	StatusRefused = "refused"
)

// Reasons of an unavailable result (A1.4 errors, egress, A1.6 governed).
const (
	ReasonNotInstalled         = "not_installed"
	ReasonLacksPermission      = "lacks_permission"
	ReasonNotFound             = "not_found"
	ReasonEgressRefused        = "egress_refused"
	ReasonCredentialUseRefused = "credential_use_refused"
	// ReasonRateLimited and ReasonGitHubUnavailable answer only an
	// admission whose reads could not resolve the commit: once a wait is
	// parked, a rate limit or an outage only delays it.
	ReasonRateLimited       = "rate_limited"
	ReasonGitHubUnavailable = "github_unavailable"
)

// Refusal reasons of an admission. Each is a registered fault code under
// run.external_wait. (libs/go/faults/registry/main.json); the tool result
// carries the short reason, the audit event and the log the dotted code.
const (
	RefusalDisabled              = "external_waits_disabled"
	RefusalInvalidSpec           = "invalid_spec"
	RefusalNoRequiredChecks      = "no_required_checks"
	RefusalCredentialUnsupported = "credential_unsupported"
	RefusalTooManyWaits          = "too_many_waits"
	RefusalOneWaitPerResponse    = "one_wait_per_response"
	RefusalRepositoryNotAllowed  = "repository_not_allowed"
	RefusalSuspended             = "suspended"
	RefusalToolkitUnsupported    = "toolkit_unsupported"
	RefusalChainDeadline         = "chain_deadline"
	RefusalSurfaceUnsupported    = "surface_unsupported"
	// RefusalPollerUnavailable: no poller can run in this deployment, or an
	// operator switched runs.external_condition.poll.v1 off. A run is never
	// parked on a wait nothing would resume.
	RefusalPollerUnavailable = "poller_unavailable"
	// RefusalEgressNotAllowed: the toolkit's GitHub host is not on the
	// poller's allowlist (ELITEA_EXTERNAL_CONDITION_EGRESS_ALLOWLIST).
	RefusalEgressNotAllowed = "egress_not_allowed"
)

// End reasons of a wait that never resumes (external_waits.end_reason).
const (
	EndStopped          = "stopped"
	EndSuperseded       = "superseded"
	EndSuspended        = "suspended"
	EndChainDeadline    = "chain_deadline"
	EndNotParked        = "not_parked"
	EndActorNotAllowed  = "actor_not_allowed"
	EndAdmissionRefused = "admission_refused"
)

// faultCodes maps every short reason above to its registered dotted code
// (libs/go/faults/registry/main.json, family run.external_wait.).
var faultCodes = map[string]faults.Code{
	RefusalDisabled:              faults.RunExternalWaitExternalWaitsDisabled,
	RefusalInvalidSpec:           faults.RunExternalWaitInvalidSpec,
	RefusalNoRequiredChecks:      faults.RunExternalWaitNoRequiredChecks,
	RefusalCredentialUnsupported: faults.RunExternalWaitCredentialUnsupported,
	RefusalTooManyWaits:          faults.RunExternalWaitTooManyWaits,
	RefusalOneWaitPerResponse:    faults.RunExternalWaitOneWaitPerResponse,
	RefusalRepositoryNotAllowed:  faults.RunExternalWaitRepositoryNotAllowed,
	RefusalSuspended:             faults.RunExternalWaitSuspended,
	RefusalToolkitUnsupported:    faults.RunExternalWaitToolkitUnsupported,
	RefusalChainDeadline:         faults.RunExternalWaitChainDeadline,
	RefusalSurfaceUnsupported:    faults.RunExternalWaitSurfaceUnsupported,
	RefusalPollerUnavailable:     faults.RunExternalWaitPollerUnavailable,
	RefusalEgressNotAllowed:      faults.RunExternalWaitEgressNotAllowed,
	ReasonNotInstalled:           faults.RunExternalWaitNotInstalled,
	ReasonLacksPermission:        faults.RunExternalWaitLacksPermission,
	ReasonNotFound:               faults.RunExternalWaitNotFound,
	ReasonEgressRefused:          faults.RunExternalWaitEgressRefused,
	ReasonCredentialUseRefused:   faults.RunExternalWaitCredentialUseRefused,
	ReasonRateLimited:            faults.RunExternalWaitRateLimited,
	ReasonGitHubUnavailable:      faults.RunExternalWaitGithubUnavailable,
	EndStopped:                   faults.RunExternalWaitStopped,
	EndSuperseded:                faults.RunExternalWaitSuperseded,
	EndNotParked:                 faults.RunExternalWaitNotParked,
	EndActorNotAllowed:           faults.RunExternalWaitActorNotAllowed,
	EndAdmissionRefused:          faults.RunExternalWaitAdmissionRefused,
}

// FaultCode is the registered dotted code of a short reason; an unknown
// reason answers the admission refusal's code.
func FaultCode(reason string) string {
	if code, ok := faultCodes[reason]; ok {
		return string(code)
	}
	return string(faults.RunExternalWaitAdmissionRefused)
}

// Spec bounds (A1.3).
const (
	MaxSpecBytes      = 4096
	MaxCheckNames     = 20
	MaxCheckNameRunes = 200
	MaxResultBytes    = 8192
	MaxResultChecks   = 50
	// NoChecksAfter ends a wait that has seen no watched check for this long.
	NoChecksAfter = 10 * time.Minute
)

var (
	// ErrInvalidSpec is any spec this package refuses.
	ErrInvalidSpec = errors.New("external wait spec is invalid")

	repositoryPattern = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,100}/[A-Za-z0-9_.-]{1,100}$`)
	shaPattern        = regexp.MustCompile(`^[0-9a-f]{40}$`)
)

// Spec is the normalized spec of ci_checks_completed (A1.3).
type Spec struct {
	Repository     string   `json:"repository"`
	PRNumber       int64    `json:"pr_number,omitempty"`
	Ref            string   `json:"ref,omitempty"`
	CheckNames     []string `json:"check_names,omitempty"`
	RequiredOnly   bool     `json:"required_only,omitempty"`
	TimeoutMinutes int      `json:"timeout_minutes,omitempty"`
	// RequiredChecks are the checks the base branch's rulesets require,
	// resolved at admission for required_only (never from the tool).
	RequiredChecks []string `json:"required_checks,omitempty"`
}

// WatchedNames are the names Evaluate watches: check_names, else the
// required checks, else none (every check).
func (s Spec) WatchedNames() []string {
	if len(s.CheckNames) > 0 {
		return s.CheckNames
	}
	return s.RequiredChecks
}

// rawSpec is what the tool sends: every key optional, unknown keys refused.
type rawSpec struct {
	Repository     *string  `json:"repository"`
	PRNumber       *int64   `json:"pr_number"`
	Ref            *string  `json:"ref"`
	CheckNames     []string `json:"check_names"`
	RequiredOnly   *bool    `json:"required_only"`
	TimeoutMinutes *int     `json:"timeout_minutes"`
}

// ParseSpec validates the tool's arguments. defaultRepository is the
// toolkit's saved repository ("owner/name"), used when the tool names none.
func ParseSpec(raw []byte, defaultRepository string) (Spec, error) {
	if len(raw) == 0 || len(raw) > MaxSpecBytes {
		return Spec{}, ErrInvalidSpec
	}
	decoder := json.NewDecoder(strings.NewReader(string(raw)))
	decoder.DisallowUnknownFields()
	var in rawSpec
	if err := decoder.Decode(&in); err != nil || decoder.More() {
		return Spec{}, ErrInvalidSpec
	}
	var spec Spec
	spec.Repository = strings.TrimSpace(defaultRepository)
	if in.Repository != nil {
		spec.Repository = strings.TrimSpace(*in.Repository)
	}
	if !repositoryPattern.MatchString(spec.Repository) || strings.Contains(spec.Repository, "..") {
		return Spec{}, ErrInvalidSpec
	}
	switch {
	case in.PRNumber != nil && in.Ref != nil, in.PRNumber == nil && in.Ref == nil:
		return Spec{}, ErrInvalidSpec
	case in.PRNumber != nil:
		if *in.PRNumber < 1 || *in.PRNumber > 1<<31 {
			return Spec{}, ErrInvalidSpec
		}
		spec.PRNumber = *in.PRNumber
	default:
		ref := strings.TrimSpace(*in.Ref)
		if !validRef(ref) {
			return Spec{}, ErrInvalidSpec
		}
		spec.Ref = ref
	}
	if len(in.CheckNames) > MaxCheckNames {
		return Spec{}, ErrInvalidSpec
	}
	seen := make(map[string]struct{}, len(in.CheckNames))
	for _, name := range in.CheckNames {
		if name == "" || utf8.RuneCountInString(name) > MaxCheckNameRunes || !utf8.ValidString(name) ||
			strings.ContainsAny(name, "\x00\r\n") {
			return Spec{}, ErrInvalidSpec
		}
		if _, dup := seen[name]; dup {
			continue
		}
		seen[name] = struct{}{}
		spec.CheckNames = append(spec.CheckNames, name)
	}
	if in.RequiredOnly != nil {
		spec.RequiredOnly = *in.RequiredOnly
	}
	if spec.RequiredOnly && len(spec.CheckNames) > 0 {
		// One source of watched names: the tool names them, or the rulesets do.
		return Spec{}, ErrInvalidSpec
	}
	if in.TimeoutMinutes != nil {
		if *in.TimeoutMinutes < 1 || *in.TimeoutMinutes > MaxBoundMinutes {
			return Spec{}, ErrInvalidSpec
		}
		spec.TimeoutMinutes = *in.TimeoutMinutes
	}
	return spec, nil
}

// validRef admits a branch, a tag or a SHA: git ref characters only, no
// path tricks, at most 255 bytes.
func validRef(ref string) bool {
	if ref == "" || len(ref) > 255 || strings.HasPrefix(ref, "/") || strings.HasSuffix(ref, "/") ||
		strings.Contains(ref, "..") || strings.Contains(ref, "//") || strings.HasPrefix(ref, "-") {
		return false
	}
	for _, r := range ref {
		if r <= ' ' || r == 0x7f || strings.ContainsRune("~^:?*[\\", r) {
			return false
		}
	}
	return true
}

// ValidSHA reports a full lowercase commit SHA.
func ValidSHA(sha string) bool { return shaPattern.MatchString(sha) }

// ValidRepository reports an owner/name repository.
func ValidRepository(repository string) bool {
	return repositoryPattern.MatchString(repository) && !strings.Contains(repository, "..")
}

// maxEncodedSpecBytes keeps the compact form well inside the column's
// 4 KiB bound, which PostgreSQL measures on jsonb's spaced text form.
const maxEncodedSpecBytes = MaxSpecBytes * 3 / 4

// Encode is the spec as stored (external_waits.spec).
func (s Spec) Encode() ([]byte, error) {
	encoded, err := json.Marshal(s)
	if err != nil || len(encoded) > maxEncodedSpecBytes {
		return nil, ErrInvalidSpec
	}
	return encoded, nil
}

// DecodeSpec reads a stored spec.
func DecodeSpec(raw []byte) (Spec, error) {
	var spec Spec
	if len(raw) == 0 || len(raw) > MaxSpecBytes || json.Unmarshal(raw, &spec) != nil || !ValidRepository(spec.Repository) {
		return Spec{}, ErrInvalidSpec
	}
	return spec, nil
}
