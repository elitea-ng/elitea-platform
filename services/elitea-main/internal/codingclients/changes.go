package codingclients

// What a save of the section changes: the widenings that raise
// platform.control_disabled with the change kind agentic_admin_widened
// (ADR-0064 A2.11, ADR-0058 Amendment 2), the narrowings that run the
// OnNarrowed hooks, and the validation of a save.

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/codingmeta"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/nativeauth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

// ValidateSave refuses what the schema cannot express, with the sentence the
// administrator is shown, or "": a whole number outside its range (a value
// above the ceiling is refused, never clamped), an issuer that is not a
// choice, governed_inbound on a deployment that has no governed inbound
// issuer, and an idle time longer than the cap of the same resource (judged on
// the section as it will be stored). Keys the section does not define are the
// generic validator's.
func ValidateSave(prior platformconfig.Values, saved map[string]any, b Boot) string {
	for _, limit := range Limits {
		raw, present := saved[limit.Key]
		if present && !limit.Valid(raw) {
			return fmt.Sprintf("%q must be a whole number from %d to %d %s: the highest value is a ceiling in code, not a setting",
				limit.Key, limit.Floor, limit.Ceiling, limit.Unit)
		}
	}
	if raw, present := saved[KeyProjectMCPIssuer]; present {
		issuer, _ := raw.(string)
		switch codingmeta.Issuer(issuer) {
		case codingmeta.IssuerNative:
		case codingmeta.IssuerGovernedInbound:
			if !b.GovernedConfigured {
				return fmt.Sprintf("%q cannot be %q: this deployment has no governed inbound issuer configured",
					KeyProjectMCPIssuer, codingmeta.IssuerGovernedInbound)
			}
		default:
			return fmt.Sprintf("%q must be %q or %q", KeyProjectMCPIssuer, codingmeta.IssuerNative, codingmeta.IssuerGovernedInbound)
		}
	}
	merged := Merge(prior, saved)
	for _, pair := range [][2]Limit{{ProjectMCPIdleDays, ProjectMCPSessionDays}, {ModelIdleDays, ModelSessionDays}} {
		idle, hasIdle := wholeNumber(merged[pair[0].Key])
		session := pair[1].FromValue(merged[pair[1].Key], pair[1].Default)
		if _, touched := saved[pair[0].Key]; !touched {
			if _, touched = saved[pair[1].Key]; !touched {
				continue
			}
		}
		if hasIdle && idle > session {
			return fmt.Sprintf("%q (%d days) must not be longer than %q (%d days)", pair[0].Key, idle, pair[1].Key, session)
		}
	}
	return ""
}

// Widening is what a save widens: every key whose stored value now allows
// more than before.
type Widening struct {
	// Keys are the widened keys, in the order of the section.
	Keys []string
}

// Widened reports whether the save widened anything.
func (w Widening) Widened() bool { return len(w.Keys) > 0 }

func switchValue(s State, key string) bool {
	switch key {
	case KeyProjectMCPEnabled:
		return s.ProjectMCP
	case KeyModelEnabled:
		return s.Model
	case KeyDynamicRegistration:
		return s.DynamicRegistration
	}
	return false
}

func limitValue(s State, key string) time.Duration {
	switch key {
	case KeyConsentMaxAge:
		return s.ConsentMaxAge
	case KeyProjectMCPIdleDays:
		return s.ProjectMCPLifetimes.Idle
	case KeyProjectMCPSessionDays:
		return s.ProjectMCPLifetimes.Session
	case KeyModelIdleDays:
		return s.ModelLifetimes.Idle
	case KeyModelSessionDays:
		return s.ModelLifetimes.Session
	}
	return 0
}

// Widenings compares two stored states: a switch off to on, a longer
// lifetime or consent window, and any change of the issuer (changing the mode
// is dangerous, A2.2) are widenings; the same value saved again, a switch
// turned off and a lifetime shortened are not.
func Widenings(before, after State) Widening {
	var w Widening
	for _, key := range []string{KeyProjectMCPEnabled, KeyModelEnabled} {
		if !switchValue(before, key) && switchValue(after, key) {
			w.Keys = append(w.Keys, key)
		}
	}
	if before.Issuer != after.Issuer {
		w.Keys = append(w.Keys, KeyProjectMCPIssuer)
	}
	if !switchValue(before, KeyDynamicRegistration) && switchValue(after, KeyDynamicRegistration) {
		w.Keys = append(w.Keys, KeyDynamicRegistration)
	}
	for _, limit := range Limits {
		if limitValue(after, limit.Key) > limitValue(before, limit.Key) {
			w.Keys = append(w.Keys, limit.Key)
		}
	}
	return w
}

// Merge is the section as stored after a per-key save: the prior rows with
// the saved keys on top.
func Merge(prior platformconfig.Values, saved map[string]any) platformconfig.Values {
	merged := make(platformconfig.Values, len(prior)+len(saved))
	for key, value := range prior {
		merged[key] = value
	}
	for key, value := range saved {
		merged[key] = value
	}
	return merged
}

// WideningOfSave is the widening a save of saved over prior makes.
func WideningOfSave(prior platformconfig.Values, saved map[string]any, b Boot) Widening {
	return Widenings(Stored(prior, b), Stored(Merge(prior, saved), b))
}

// Narrowing says which resources a save closed.
type Narrowing struct {
	// ProjectMCPOff: the project MCP server went from open to closed, by its
	// switch or by the issuer.
	ProjectMCPOff bool
	// ModelOff: the model endpoint went from open to closed.
	ModelOff bool
}

// Any reports whether a hook is to run.
func (n Narrowing) Any() bool { return n.ProjectMCPOff || n.ModelOff }

// Kinds are the resources the narrowing closed.
func (n Narrowing) Kinds() []nativeauth.ResourceKind {
	var kinds []nativeauth.ResourceKind
	if n.ProjectMCPOff {
		kinds = append(kinds, nativeauth.ResourceProjectMCP)
	}
	if n.ModelOff {
		kinds = append(kinds, nativeauth.ResourceModel)
	}
	return kinds
}

// NarrowingOfSave is what a save of saved over prior closes, judged on the
// stored states without the boot flag: the section going from open to closed.
func NarrowingOfSave(prior platformconfig.Values, saved map[string]any, b Boot) Narrowing {
	before, after := Stored(prior, b), Stored(Merge(prior, saved), b)
	return Narrowing{
		ProjectMCPOff: before.Open(nativeauth.ResourceProjectMCP) && !after.Open(nativeauth.ResourceProjectMCP),
		ModelOff:      before.Open(nativeauth.ResourceModel) && !after.Open(nativeauth.ResourceModel),
	}
}

// Opening says which resources a save opens.
type Opening struct {
	ProjectMCP bool
	Model      bool
}

// Any reports whether a resource is opened.
func (o Opening) Any() bool { return o.ProjectMCP || o.Model }

// Kinds are the resources the save opens.
func (o Opening) Kinds() []nativeauth.ResourceKind {
	var kinds []nativeauth.ResourceKind
	if o.ProjectMCP {
		kinds = append(kinds, nativeauth.ResourceProjectMCP)
	}
	if o.Model {
		kinds = append(kinds, nativeauth.ResourceModel)
	}
	return kinds
}

// OpeningOfSave is what a save of saved over prior opens, judged on the stored
// states without the boot flag.
func OpeningOfSave(prior platformconfig.Values, saved map[string]any, b Boot) Opening {
	before, after := Stored(prior, b), Stored(Merge(prior, saved), b)
	return Opening{
		ProjectMCP: !before.Open(nativeauth.ResourceProjectMCP) && after.Open(nativeauth.ResourceProjectMCP),
		Model:      !before.Open(nativeauth.ResourceModel) && after.Open(nativeauth.ResourceModel),
	}
}

// Hook is a subscriber to a switch-off: it revokes the sessions of the
// resource. The settings are read on every call, so a hook is the cleanup,
// never the only guard: the resource is closed at the next call whether or
// not a hook ran.
type Hook func(ctx context.Context, n Narrowing) error

// EnableHook runs inside the transaction of a save that opens a resource,
// before anything is stored. Its error refuses the save, so the resource stays
// closed.
type EnableHook func(ctx context.Context, tx pgx.Tx, o Opening) error

var (
	hooksMu     sync.Mutex
	hooks       []Hook
	enableHooks []EnableHook
)

// BeforeEnabled subscribes fn to the switch-on. A Hook is a cleanup that can
// fail after the switch-off has committed; this is where what it left behind
// is removed, before the resource could work again.
func BeforeEnabled(fn EnableHook) {
	if fn == nil {
		return
	}
	hooksMu.Lock()
	defer hooksMu.Unlock()
	enableHooks = append(enableHooks, fn)
}

// RunBeforeEnabled runs the EnableHooks when the save opens a resource. The
// first error stops it.
func RunBeforeEnabled(ctx context.Context, tx pgx.Tx, o Opening) error {
	if !o.Any() {
		return nil
	}
	hooksMu.Lock()
	list := append([]EnableHook(nil), enableHooks...)
	hooksMu.Unlock()
	for _, hook := range list {
		if err := hook(ctx, tx, o); err != nil {
			return fmt.Errorf("prepare the switch-on: %w", err)
		}
	}
	return nil
}

// OnNarrowed subscribes fn. It runs after the save commits.
func OnNarrowed(fn Hook) {
	if fn == nil {
		return
	}
	hooksMu.Lock()
	defer hooksMu.Unlock()
	hooks = append(hooks, fn)
}

// ResetHooks drops every subscriber. For tests.
func ResetHooks() {
	hooksMu.Lock()
	defer hooksMu.Unlock()
	hooks, enableHooks = nil, nil
}

// NotifyNarrowed runs every subscriber for a save that closed a resource. One
// hook failing never stops the others; the errors are logged and joined. The
// caller does not fail the save: it has committed, and the resource is closed
// by the next read of the settings.
func NotifyNarrowed(ctx context.Context, n Narrowing, log *slog.Logger) error {
	if !n.Any() {
		return nil
	}
	hooksMu.Lock()
	list := append([]Hook(nil), hooks...)
	hooksMu.Unlock()
	var errs []error
	for _, hook := range list {
		if err := hook(ctx, n); err != nil {
			errs = append(errs, err)
			if log != nil {
				log.Error("coding clients: a switch-off subscriber failed", "error", err)
			}
		}
	}
	return errors.Join(errs...)
}
