// Package agenticadmin holds the switchboard of agentic administration
// (ADR-0064 section 9, story F.5, issue 3809): the Configuration section
// `agentic_administration`, read on every call by the endpoint, the
// assistant panel and every apply.
//
// The rule of this package is that absence is OFF. A section never saved, a
// key never saved, a value of the wrong type, an unknown value, a section
// that cannot be read and a deployment whose boot flag says so all answer
// the same State: everything off, the default limits. Nothing here reads a
// missing or a malformed row as permission. Settings(ctx) answers a value,
// never an error, so a caller cannot forget to check one and fall through to
// "on".
package agenticadmin

import (
	"context"
	"log/slog"
	"math"
	"strings"
	"sync"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

// Section is the id of the Configuration section.
const Section = "agentic_administration"

// Permission is the permission that reads and saves the section: the global
// administrator's. It is `seeded_only`, so it is never a token scope and no
// admin MCP tool can change these settings. #3814 reuses the name for the
// registration of an `mcp`-kind native client.
const Permission = adminaccess.AdminAuthUsersSuperAdmin

// The keys of the section. The boolean switches are off by default; the
// limits are the ADR defaults.
const (
	KeyEnabled                = "enabled"
	KeyWritesEnabled          = "writes_enabled"
	KeyAssistantEnabled       = "assistant_enabled"
	KeyCriticalInClient       = "critical_in_client"
	KeyPersonalDataExternal   = "personal_data_external"
	KeyAssistantModelInternal = "assistant_model_internal"
	KeyAssistantModel         = "assistant_model"

	KeyPlansPerHour   = "rate_limit_plans_per_hour"
	KeyAppliesPerHour = "rate_limit_applies_per_hour"
	KeyReadsPerHour   = "rate_limit_reads_per_hour"

	KeyPendingPerPerson     = "pending_plans_per_person"
	KeyPendingPerDeployment = "pending_plans_per_deployment"
)

// Switches are the boolean keys, in display order. Turning any of them on is
// a widening.
var Switches = []string{
	KeyEnabled, KeyWritesEnabled, KeyAssistantEnabled, KeyCriticalInClient,
	KeyPersonalDataExternal, KeyAssistantModelInternal,
}

// Limit is one numeric setting: its default, its ceiling in code and its
// floor. A limit can be lowered to the floor at any time and raised up to the
// ceiling only as a widening; a value above the ceiling is refused on save
// and clamped to the default on read.
type Limit struct {
	Key     string
	Default int
	Ceiling int
	Floor   int
	Title   string
}

// The rate limits (ADR-0064 section 5) and the pending-plan caps. The
// ceilings of the rate limits are four times the default; the pending caps
// can be lowered but never raised past their default.
var (
	PlansPerHour   = Limit{KeyPlansPerHour, 30, 120, 1, "Plans per hour"}
	AppliesPerHour = Limit{KeyAppliesPerHour, 10, 40, 1, "Applies per hour"}
	ReadsPerHour   = Limit{KeyReadsPerHour, 600, 2400, 1, "Reads per hour"}

	PendingPerPerson     = Limit{KeyPendingPerPerson, 20, 20, 1, "Pending plans per person"}
	PendingPerDeployment = Limit{KeyPendingPerDeployment, 500, 500, 1, "Pending plans per deployment"}
)

// Limits are every numeric setting, in display order.
var Limits = []Limit{PlansPerHour, AppliesPerHour, ReadsPerHour, PendingPerPerson, PendingPerDeployment}

// Valid reports whether v is a whole number from the floor to the ceiling.
func (l Limit) Valid(v any) bool {
	n, ok := wholeNumber(v)
	return ok && n >= l.Floor && n <= l.Ceiling
}

// FromValue reads the stored value: the default for an absent, mistyped,
// fractional or out-of-range one, so a hand-written row never lifts a limit.
func (l Limit) FromValue(v any) int {
	if n, ok := wholeNumber(v); ok && n >= l.Floor && n <= l.Ceiling {
		return n
	}
	return l.Default
}

func wholeNumber(v any) (int, bool) {
	switch n := v.(type) {
	case float64:
		if n == math.Trunc(n) && !math.IsInf(n, 0) && math.Abs(n) < 1<<31 {
			return int(n), true
		}
	case int:
		return n, true
	case int64:
		if n > math.MinInt32 && n < math.MaxInt32 {
			return int(n), true
		}
	}
	return 0, false
}

// RateLimits are the per-hour limits of one deployment's agentic
// administration.
type RateLimits struct {
	PlansPerHour   int
	AppliesPerHour int
	ReadsPerHour   int
}

// State is what the section says now, after the boot flag and the
// dependencies of the switches are applied (Effective). The zero value is
// everything off with no limits; Defaults and FromValues answer the real
// limits.
type State struct {
	// Enabled: the endpoint answers and the panel shows. Off: 404.
	Enabled bool
	// WritesEnabled: plan tools exist. Off: read tools only.
	WritesEnabled bool
	// AssistantEnabled: the console panel.
	AssistantEnabled bool
	// CriticalInClient: an approved critical plan may be applied from a
	// client. Off: in the console only.
	CriticalInClient bool
	// PersonalDataExternal: external clients, and the assistant when its
	// model is external, may call personal data reads.
	PersonalDataExternal bool
	// AssistantModelInternal: the administrator marked the chosen assistant
	// model as internal to the deployment. Never detected automatically.
	AssistantModelInternal bool
	// AssistantModel is the assistant's model; "" is the deployment's
	// default model.
	AssistantModel string

	RateLimits           RateLimits
	PendingPerPerson     int
	PendingPerDeployment int

	// ForcedOff is true when the boot flag held the answer off.
	ForcedOff bool
}

// Defaults is a deployment that never saved the section: everything off.
func Defaults() State {
	return State{
		RateLimits: RateLimits{
			PlansPerHour:   PlansPerHour.Default,
			AppliesPerHour: AppliesPerHour.Default,
			ReadsPerHour:   ReadsPerHour.Default,
		},
		PendingPerPerson:     PendingPerPerson.Default,
		PendingPerDeployment: PendingPerDeployment.Default,
	}
}

// boolFrom is true only for the JSON boolean true: "true", 1 and every other
// value read as off.
func boolFrom(v any) bool {
	b, ok := v.(bool)
	return ok && b
}

// Stored reads the section's rows as saved, with no dependency applied: the
// value each key holds, off and default where it holds nothing usable. The
// widening rules compare Stored values, so turning writes_enabled on while
// enabled is off still counts as a widening.
func Stored(values platformconfig.Values) State {
	s := Defaults()
	s.Enabled = boolFrom(values[KeyEnabled])
	s.WritesEnabled = boolFrom(values[KeyWritesEnabled])
	s.AssistantEnabled = boolFrom(values[KeyAssistantEnabled])
	s.CriticalInClient = boolFrom(values[KeyCriticalInClient])
	s.PersonalDataExternal = boolFrom(values[KeyPersonalDataExternal])
	s.AssistantModelInternal = boolFrom(values[KeyAssistantModelInternal])
	if model, ok := values[KeyAssistantModel].(string); ok {
		s.AssistantModel = strings.TrimSpace(model)
	}
	s.RateLimits.PlansPerHour = PlansPerHour.FromValue(values[KeyPlansPerHour])
	s.RateLimits.AppliesPerHour = AppliesPerHour.FromValue(values[KeyAppliesPerHour])
	s.RateLimits.ReadsPerHour = ReadsPerHour.FromValue(values[KeyReadsPerHour])
	s.PendingPerPerson = PendingPerPerson.FromValue(values[KeyPendingPerPerson])
	s.PendingPerDeployment = PendingPerDeployment.FromValue(values[KeyPendingPerDeployment])
	return s
}

// Effective applies the dependencies of the switches and the boot flag:
//
//   - enabled off turns the whole surface off (endpoint and panel);
//   - critical_in_client needs writes_enabled: there is no plan to apply
//     without plan tools;
//   - the boot flag forces enabled off whatever the section says.
//
// The settings that only widen what an enabled surface may do (writes,
// personal data, the assistant) are off whenever the surface is.
func (s State) Effective(forceOff bool) State {
	if forceOff {
		s.ForcedOff = true
		s.Enabled = false
	}
	if !s.Enabled {
		s.WritesEnabled = false
		s.AssistantEnabled = false
		s.CriticalInClient = false
		s.PersonalDataExternal = false
		return s
	}
	if !s.WritesEnabled {
		s.CriticalInClient = false
	}
	return s
}

// FromValues is the settings a request sees for the stored rows.
func FromValues(values platformconfig.Values, forceOff bool) State {
	return Stored(values).Effective(forceOff)
}

// OffSettings is what every failure answers: Defaults with the boot flag
// state kept.
func OffSettings(forceOff bool) State {
	return Defaults().Effective(forceOff)
}

// ParseForceOff reads the boot flag ELITEA_AGENTIC_ADMIN_FORCE_OFF. Empty and
// the plain false words leave the section in charge; any other value,
// including a typo, forces the surface off: a flag whose job is to switch the
// surface off errs toward off.
func ParseForceOff(raw string) bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "0", "false", "no", "off":
		return false
	}
	return true
}

// ForceOffEnv is the name of the boot flag.
const ForceOffEnv = "ELITEA_AGENTIC_ADMIN_FORCE_OFF"

// Source reads the section's stored rows.
type Source func(ctx context.Context) (platformconfig.Values, error)

var (
	mu       sync.RWMutex
	source   Source
	forceOff bool
	logger   = slog.Default()
)

// Wire installs the reader of the section and the boot flag. Until it runs,
// Settings answers off.
func Wire(src Source, force bool, log *slog.Logger) {
	mu.Lock()
	defer mu.Unlock()
	source, forceOff = src, force
	if log != nil {
		logger = log
	}
}

// WirePool is Wire for the platform configuration table of pool. A database
// without the table never saved the section: off, no error.
func WirePool(pool *pgxpool.Pool, lookupEnv func(string) (string, bool), log *slog.Logger) {
	raw, _ := lookupEnv(ForceOffEnv)
	force := ParseForceOff(raw)
	if log != nil && force {
		log.Warn("agentic administration is forced off by the boot flag", "flag", ForceOffEnv)
	}
	Wire(func(ctx context.Context) (platformconfig.Values, error) {
		if pool == nil {
			return nil, nil
		}
		values, err := platformconfig.Load(ctx, pool, Section)
		if platformconfig.UndefinedTable(err) {
			return nil, nil
		}
		return values, err
	}, force, log)
}

// Settings reads the section now and answers its effective settings. It is
// the call every request of the surface makes, so a change takes effect at
// the next call. A source that is not wired, a read error and a section never
// saved all answer off: absence is never permission. The error is logged, not
// returned, so no caller can skip the check and read zero values as on (the
// zero State is off as well).
func Settings(ctx context.Context) State {
	mu.RLock()
	src, force, log := source, forceOff, logger
	mu.RUnlock()
	if src == nil {
		return OffSettings(force)
	}
	values, err := src(ctx)
	if err != nil {
		log.Error("agentic administration settings unreadable; the surface is off", "error", err)
		return OffSettings(force)
	}
	return FromValues(values, force)
}

// SettingsIn is Settings through q, for a caller that must read the section
// inside its own transaction: a token grant holds one connection, and a second
// one from the same pool could wait for it. The answer is off until Wire ran,
// while the boot flag holds the surface off, and on every error.
func SettingsIn(ctx context.Context, q interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}) State {
	mu.RLock()
	wired, force, log := source != nil, forceOff, logger
	mu.RUnlock()
	if !wired || force {
		return OffSettings(force)
	}
	values, err := platformconfig.LoadVia(ctx, func(ctx context.Context, sql string, args ...any) (platformconfig.Rows, error) {
		return q.Query(ctx, sql, args...)
	}, Section)
	if err != nil {
		log.Error("agentic administration settings unreadable; the surface is off", "error", err)
		return OffSettings(force)
	}
	return FromValues(values, force)
}
