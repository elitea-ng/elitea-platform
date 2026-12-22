package agenticadmin

// What a save of the section changes: the widenings that raise
// platform.control_disabled with the change kind agentic_admin_widened
// (ADR-0064 section 9, ADR-0058 Amendment 2), the narrowings that run the
// OnNarrowed hooks, and the validation of a save.

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

// MaxAssistantModelBytes bounds the assistant model name.
const MaxAssistantModelBytes = 200

// ValidateValues refuses what the schema cannot express: a limit that is not
// a whole number from its floor to its ceiling (a value above the ceiling is
// refused, never clamped), and a model name that is too long or carries a
// control character. It answers the sentence the administrator is shown, or
// "". Keys the section does not define are the generic validator's.
func ValidateValues(values map[string]any) string {
	for _, limit := range Limits {
		raw, present := values[limit.Key]
		if !present {
			continue
		}
		if !limit.Valid(raw) {
			return fmt.Sprintf("%q must be a whole number from %d to %d: the highest value is a ceiling in code, not a setting",
				limit.Key, limit.Floor, limit.Ceiling)
		}
	}
	if raw, present := values[KeyAssistantModel]; present {
		model, _ := raw.(string)
		if len(model) > MaxAssistantModelBytes {
			return fmt.Sprintf("%q is too long (at most %d bytes)", KeyAssistantModel, MaxAssistantModelBytes)
		}
		if strings.ContainsFunc(model, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
			return fmt.Sprintf("%q must not contain a control character", KeyAssistantModel)
		}
	}
	return ""
}

// Widening is what a save widens: every key whose stored value now allows
// more than before.
type Widening struct {
	// Keys are the widened keys, in the order of the section.
	Keys []string
	// Critical is true when the save turned writes_enabled or
	// critical_in_client on: the plan tools, or the client apply of a
	// critical plan. The change is then at the severity the ADR names, and
	// the action is `critical`.
	Critical bool
}

// Widened reports whether the save widened anything.
func (w Widening) Widened() bool { return len(w.Keys) > 0 }

// IsCriticalSwitch reports whether turning key on is critical.
func IsCriticalSwitch(key string) bool {
	return key == KeyWritesEnabled || key == KeyCriticalInClient
}

func switchValue(s State, key string) bool {
	switch key {
	case KeyEnabled:
		return s.Enabled
	case KeyWritesEnabled:
		return s.WritesEnabled
	case KeyAssistantEnabled:
		return s.AssistantEnabled
	case KeyCriticalInClient:
		return s.CriticalInClient
	case KeyPersonalDataExternal:
		return s.PersonalDataExternal
	case KeyAssistantModelInternal:
		return s.AssistantModelInternal
	}
	return false
}

func limitValue(s State, key string) int {
	switch key {
	case KeyPlansPerHour:
		return s.RateLimits.PlansPerHour
	case KeyAppliesPerHour:
		return s.RateLimits.AppliesPerHour
	case KeyReadsPerHour:
		return s.RateLimits.ReadsPerHour
	case KeyPendingPerPerson:
		return s.PendingPerPerson
	case KeyPendingPerDeployment:
		return s.PendingPerDeployment
	}
	return 0
}

// Widenings compares two stored states (Stored, not Effective: turning
// writes_enabled on while enabled is off still widens, and is raised when it
// is saved, not when a later save turns enabled on). A switch off to on and a
// limit raised are widenings; the same value saved again, a switch turned
// off, a limit lowered and a model name changed are not.
func Widenings(before, after State) Widening {
	var w Widening
	for _, key := range Switches {
		if !switchValue(before, key) && switchValue(after, key) {
			w.Keys = append(w.Keys, key)
			w.Critical = w.Critical || IsCriticalSwitch(key)
		}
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
func WideningOfSave(prior platformconfig.Values, saved map[string]any) Widening {
	return Widenings(Stored(prior), Stored(Merge(prior, saved)))
}

// Narrowing says which kill switches a save turned off.
type Narrowing struct {
	// EnabledOff: the endpoint, and with it everything, went off.
	EnabledOff bool
	// AssistantOff: the assistant panel went off while the surface stayed on.
	AssistantOff bool
}

// Any reports whether a hook is to run.
func (n Narrowing) Any() bool { return n.EnabledOff || n.AssistantOff }

// NarrowingOfSave is what a save of saved over prior switches off, judged on
// the EFFECTIVE states without the boot flag: the section going from usable
// to not.
func NarrowingOfSave(prior platformconfig.Values, saved map[string]any) Narrowing {
	before := Stored(prior).Effective(false)
	after := Stored(Merge(prior, saved)).Effective(false)
	return Narrowing{
		EnabledOff:   before.Enabled && !after.Enabled,
		AssistantOff: before.AssistantEnabled && !after.AssistantEnabled && after.Enabled,
	}
}

// Hook is a subscriber to a kill switch: enabled off revokes the surface's
// tokens, expires plans, deletes staged entries and revokes grants (M0.4,
// M1.1, M1.4, M2.1). The settings are read on every call, so a hook is the
// cleanup, never the only guard: the surface is closed at the next call
// whether or not a hook ran.
type Hook func(ctx context.Context, n Narrowing) error

// EnableHook runs inside the transaction of a save that turns the surface on,
// before anything is stored. Its error refuses the save, so the surface stays
// off.
type EnableHook func(ctx context.Context, tx pgx.Tx) error

var (
	hooksMu     sync.Mutex
	hooks       []Hook
	enableHooks []EnableHook
)

// TurnsOn reports whether a save of saved over prior turns the surface on,
// without the boot flag.
func TurnsOn(prior platformconfig.Values, saved map[string]any) bool {
	return !Stored(prior).Effective(false).Enabled && Stored(Merge(prior, saved)).Effective(false).Enabled
}

// BeforeEnabled subscribes fn to the switch-on. A Hook is a cleanup that can
// fail after the switch-off has committed; this is where what it left behind
// is removed, before it could work again.
func BeforeEnabled(fn EnableHook) {
	if fn == nil {
		return
	}
	hooksMu.Lock()
	defer hooksMu.Unlock()
	enableHooks = append(enableHooks, fn)
}

// RunBeforeEnabled runs the EnableHooks. The first error stops it.
func RunBeforeEnabled(ctx context.Context, tx pgx.Tx) error {
	hooksMu.Lock()
	list := append([]EnableHook(nil), enableHooks...)
	hooksMu.Unlock()
	for _, hook := range list {
		if err := hook(ctx, tx); err != nil {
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

// NotifyNarrowed runs every subscriber for a save that switched a kill switch
// off. One hook failing never stops the others; the errors are logged and
// joined. The caller does not fail the save: it has committed, and the
// surface is closed by the next read of the settings.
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
				log.Error("agentic administration: a kill-switch subscriber failed", "error", err)
			}
		}
	}
	return errors.Join(errs...)
}
