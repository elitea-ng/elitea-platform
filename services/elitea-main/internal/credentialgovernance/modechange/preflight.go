// Package modechange is the use case behind the credential governance mode
// API (ADR-0039 Amendment 2, A2.5 to A2.8): the preflight of a change, and the
// propose, confirm, decline and cancel of a change request with its second
// person. The package holds the rules; internal/infra/db/repos writes the
// history and the state in one transaction with the audit event, and the
// handler in internal/api/v2/credentialgovernance serves it.
package modechange

import (
	"context"
	"crypto/sha256"
	"fmt"
	"sort"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/credentialgovernance/profile"
)

// The check ids of A2.5. A client may show any id it does not know.
const (
	CheckPolicyRevisionValid   = "policy_revision_valid"
	CheckSecretStoreReady      = "secret_store_ready"
	CheckAuditOutboxReady      = "audit_outbox_ready"
	CheckUserIdentityVerifier  = "user_identity_verifier"
	CheckGovernedWorkers       = "governed_workers_present"
	CheckActiveBindingsExist   = "active_bindings_exist"
	CheckWouldDenyRecent       = "would_deny_recent"
	CheckPausedLegacyRuns      = "paused_legacy_runs"
	CheckGovernedRunsInFlight  = "governed_runs_in_flight"
	wouldDenyWindow            = 7 * 24 * time.Hour
	governedWorkerPresenceSpan = 2 * time.Minute
)

// WouldDenyWindow is how far back the preflight counts would-deny events.
const WouldDenyWindow = wouldDenyWindow

// Status of one check.
type Status string

const (
	StatusPass    Status = "pass"
	StatusFail    Status = "fail"
	StatusWarning Status = "warning"
	StatusInfo    Status = "info"
)

// Check is one line of the preflight.
type Check struct {
	ID     string
	Status Status
	// Blocking is true when a failure of this check stops the change to the
	// target mode. A check that does not block the target has Blocking false
	// and, when it fails, the status warning.
	Blocking bool
	// Count is the number the check measured, when it measures one.
	Count *int64
	// Detail is a fixed code that tells why the check did not pass (never free
	// text, never a name): for example `not_configured`, `unreadable`.
	Detail string
}

// Preflight is the result of the checks for one target mode.
type Preflight struct {
	From, Target profile.Mode
	Checks       []Check
	// Blocked is true when a blocking check fails and the move is a rise. A
	// move down is never blocked: the way back is always open.
	Blocked bool
	// WouldDenyCount is the number of would-deny groups seen in the window,
	// the number a rise to Enforce must acknowledge.
	WouldDenyCount int64
	// AcknowledgementRequired is true when the target is Enforce and
	// WouldDenyCount is above zero.
	AcknowledgementRequired bool
	// GeneratedAt is when the checks ran.
	GeneratedAt time.Time
}

// Digest identifies the result: the blocking checks with their status.
// Warnings, information and counts are left out on purpose, so a would-deny
// count that moves between the proposal and the confirmation does not refuse a
// change; the acknowledgement of the count is checked on its own.
func (p Preflight) Digest() [32]byte {
	lines := make([]string, 0, len(p.Checks))
	for _, check := range p.Checks {
		if !check.Blocking {
			continue
		}
		lines = append(lines, check.ID+":"+string(check.Status))
	}
	sort.Strings(lines)
	hash := sha256.New()
	_, _ = fmt.Fprintf(hash, "%s>%s", p.From, p.Target)
	for _, line := range lines {
		_, _ = fmt.Fprintf(hash, "\n%s", line)
	}
	var digest [32]byte
	copy(digest[:], hash.Sum(nil))
	return digest
}

// Summary is a short text of the failures and warnings for the history row.
func (p Preflight) Summary() string {
	out := ""
	for _, check := range p.Checks {
		if check.Status == StatusPass || check.Status == StatusInfo {
			continue
		}
		if out != "" {
			out += ","
		}
		out += check.ID + ":" + string(check.Status)
	}
	if out == "" {
		out = "ok"
	}
	return out
}

// Probes are the facts the checks read. Every field is optional: an absent
// probe makes its check an information line, not a failure, except where noted.
// A probe that returns an error makes its check fail with detail `unreadable`.
type Probes struct {
	// Revision validates the revision this process runs under
	// (profile.ValidateForActivation without the dependency checks).
	Revision func(ctx context.Context) error
	// SecretStore and AuditOutbox run the matching boot prerequisite.
	SecretStore func(ctx context.Context) error
	AuditOutbox func(ctx context.Context) error
	// UserIdentityVerified answers whether a user-attended governed run can be
	// admitted: the revision lists asserted user identity modes, or a verified
	// delegation source (Entra OBO or a provider delegated sign-in) is
	// configured.
	UserIdentityVerified func(ctx context.Context) (bool, error)
	// GovernedWorkers answers how many of the governed durables have a worker
	// bound within the presence window, and how many there are.
	GovernedWorkers func(ctx context.Context) (bound, total int, err error)
	// ActiveBindings counts the active agent identity bindings.
	ActiveBindings func(ctx context.Context) (int64, error)
	// WouldDeny counts the would-deny groups last seen since the time.
	WouldDeny func(ctx context.Context, since time.Time) (int64, error)
	// PausedLegacyRuns counts runs that paused on the legacy path and would
	// resume as governed admissions after a rise to Enforce.
	PausedLegacyRuns func(ctx context.Context) (int64, error)
	// GovernedRunsInFlight counts governed runs that have not ended.
	GovernedRunsInFlight func(ctx context.Context) (int64, error)
	Now                  func() time.Time
}

// Evaluate runs the checks of A2.5 for a move from one mode to another.
func (p Probes) Evaluate(ctx context.Context, from, target profile.Mode) Preflight {
	now := time.Now
	if p.Now != nil {
		now = p.Now
	}
	rise := target != from && !from.Weaker(target)
	// toAudit and toEnforce say which checks block this target.
	toGoverned := target == profile.ModeAudit || target == profile.ModeEnforce
	toEnforce := target == profile.ModeEnforce
	out := Preflight{From: from, Target: target, GeneratedAt: now().UTC()}

	boolCheck := func(id string, blocks bool, probe func(context.Context) error) {
		check := Check{ID: id, Status: StatusPass, Blocking: blocks}
		if probe == nil {
			check.Status, check.Detail, check.Blocking = StatusInfo, "not_checked", false
		} else if err := probe(ctx); err != nil {
			check.Status, check.Detail = failOrWarn(blocks), "failed"
		}
		out.Checks = append(out.Checks, check)
	}
	boolCheck(CheckPolicyRevisionValid, toGoverned, p.Revision)
	boolCheck(CheckSecretStoreReady, toGoverned, p.SecretStore)
	boolCheck(CheckAuditOutboxReady, toGoverned, p.AuditOutbox)

	// The user identity verifier blocks Enforce and is a warning for Audit.
	{
		check := Check{ID: CheckUserIdentityVerifier, Status: StatusPass, Blocking: toEnforce}
		if p.UserIdentityVerified == nil {
			check.Status, check.Detail, check.Blocking = StatusInfo, "not_checked", false
		} else if ok, err := p.UserIdentityVerified(ctx); err != nil {
			check.Status, check.Detail = failOrWarn(toEnforce), "unreadable"
		} else if !ok {
			check.Status, check.Detail = failOrWarn(toEnforce), "no_verifier"
		}
		if target == profile.ModeOff {
			check.Blocking, check.Status = false, passOr(check.Status)
		}
		out.Checks = append(out.Checks, check)
	}
	{
		check := Check{ID: CheckGovernedWorkers, Status: StatusPass, Blocking: toEnforce}
		if p.GovernedWorkers == nil {
			check.Status, check.Detail, check.Blocking = StatusInfo, "not_checked", false
		} else if bound, total, err := p.GovernedWorkers(ctx); err != nil {
			check.Status, check.Detail = failOrWarn(toEnforce), "unreadable"
		} else {
			missing := int64(total - bound)
			check.Count = &missing
			if missing > 0 {
				check.Status, check.Detail = failOrWarn(toEnforce), "worker_missing"
			}
		}
		if target != profile.ModeEnforce {
			check.Blocking, check.Status = false, passOr(check.Status)
		}
		out.Checks = append(out.Checks, check)
	}
	counted := func(id string, blocks bool, status func(int64) Status, probe func(context.Context) (int64, error)) int {
		check := Check{ID: id, Status: StatusPass, Blocking: blocks}
		if probe == nil {
			check.Status, check.Detail, check.Blocking = StatusInfo, "not_checked", false
			out.Checks = append(out.Checks, check)
			return len(out.Checks) - 1
		}
		n, err := probe(ctx)
		if err != nil {
			check.Status, check.Detail = StatusWarning, "unreadable"
		} else {
			check.Count = &n
			check.Status = status(n)
		}
		out.Checks = append(out.Checks, check)
		return len(out.Checks) - 1
	}
	warnIfZero := func(n int64) Status {
		if n == 0 {
			return StatusWarning
		}
		return StatusPass
	}
	warnIfAny := func(n int64) Status {
		if n > 0 {
			return StatusWarning
		}
		return StatusPass
	}
	infoAlways := func(int64) Status { return StatusInfo }
	counted(CheckActiveBindingsExist, false, warnIfZero, p.ActiveBindings)
	var wouldDenyProbe func(context.Context) (int64, error)
	if p.WouldDeny != nil {
		wouldDenyProbe = func(ctx context.Context) (int64, error) { return p.WouldDeny(ctx, now().Add(-wouldDenyWindow)) }
	}
	wouldDenyAt := counted(CheckWouldDenyRecent, false, warnIfAny, wouldDenyProbe)
	pausedAt := counted(CheckPausedLegacyRuns, false, warnIfAny, p.PausedLegacyRuns)
	if (!toEnforce || from == profile.ModeEnforce) && out.Checks[pausedAt].Status == StatusWarning && out.Checks[pausedAt].Detail == "" {
		// The warning is about a rise to Enforce only.
		out.Checks[pausedAt].Status = StatusInfo
	}
	counted(CheckGovernedRunsInFlight, false, infoAlways, p.GovernedRunsInFlight)

	if count := out.Checks[wouldDenyAt].Count; count != nil {
		out.WouldDenyCount = *count
	}
	out.AcknowledgementRequired = toEnforce && out.WouldDenyCount > 0 && from != profile.ModeEnforce
	// Blocked only for a rise: a lowering is never stopped by a check.
	if rise {
		for _, check := range out.Checks {
			if check.Blocking && check.Status == StatusFail {
				out.Blocked = true
			}
		}
	}
	return out
}

func failOrWarn(blocks bool) Status {
	if blocks {
		return StatusFail
	}
	return StatusWarning
}

func passOr(status Status) Status {
	if status == StatusFail {
		return StatusWarning
	}
	return status
}
