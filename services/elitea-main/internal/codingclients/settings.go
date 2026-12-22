// Package codingclients holds the switchboard of the coding resources
// (ADR-0064 Amendment 2, A2.11, story C0.6): the Configuration section
// `coding_clients`, read on every call by the project MCP server, the model
// endpoint, their discovery documents, the consent page and the token
// endpoint.
//
// The rule of this package is the one of agenticadmin: absence is OFF. A
// section never saved, a key never saved, a value of the wrong type, an
// unknown value, a section that cannot be read and a deployment whose boot
// flag says so all answer a State in which neither resource is open. Nothing
// here reads a missing or a malformed row as permission. Settings(ctx)
// answers a value, never an error, so a caller cannot forget to check one and
// fall through to "on".
//
// The three boot variables are not settings. They are read once at start and
// can only keep a resource closed or give a default:
//
//   - ELITEA_CODING_CLIENTS_ENABLED: a false word forces both resources off
//     whatever the section says; a true word makes both switches default to
//     on (the way a deployment that already set it keeps working) until the
//     section saves a value; empty has no opinion and the switches default
//     to off.
//   - ELITEA_CODING_CLIENTS_PROJECT_MCP_ISSUER: the default of
//     project_mcp_issuer.
//   - ELITEA_CODING_CLIENTS_CONSENT_MAX_AGE: the default of the consent
//     window.
package codingclients

import (
	"context"
	"log/slog"
	"math"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/nativeauth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

// Section is the id of the Configuration section.
const Section = "coding_clients"

// Permission is the permission that reads and saves the section: the global
// administrator's, the one of agentic_administration. It is `seeded_only`, so
// it is never a token scope and no admin MCP tool can change these settings.
const Permission = adminaccess.AdminAuthUsersSuperAdmin

// The keys of the section.
const (
	KeyProjectMCPEnabled     = "project_mcp_enabled"
	KeyModelEnabled          = "llm_enabled"
	KeyProjectMCPIssuer      = "project_mcp_issuer"
	KeyDynamicRegistration   = "dynamic_registration"
	KeyConsentMaxAge         = "consent_max_age_minutes"
	KeyProjectMCPIdleDays    = "project_mcp_idle_days"
	KeyProjectMCPSessionDays = "project_mcp_session_days"
	KeyModelIdleDays         = "llm_idle_days"
	KeyModelSessionDays      = "llm_session_days"
)

// Switches are the boolean keys, in display order. Turning any of them on is a
// widening.
var Switches = []string{KeyProjectMCPEnabled, KeyModelEnabled, KeyDynamicRegistration}

// Limit is one whole-number setting: its default, its floor and its ceiling.
// A value outside the range is refused on save and read as the default.
type Limit struct {
	Key     string
	Default int
	Floor   int
	Ceiling int
	Title   string
	Unit    string
}

const (
	maxLifetimeDays = int(nativeauth.MaxCodingSessionTTL / (24 * time.Hour))

	// DefaultConsentMaxAgeMinutes and the range of the consent window, in the
	// minutes the setting is stored in.
	defaultConsentMinutes = int(nativeauth.DefaultCodingConsentMaxAge / time.Minute)
	minConsentMinutes     = int(nativeauth.MinCodingConsentMaxAge / time.Minute)
	maxConsentMinutes     = int(nativeauth.MaxCodingConsentMaxAge / time.Minute)
)

// The limits. The lifetime ceilings are the ones of A2.5 (90 days, in code).
var (
	ConsentMaxAge = Limit{KeyConsentMaxAge, defaultConsentMinutes, minConsentMinutes, maxConsentMinutes,
		"Recent sign-in needed to approve a client", "minutes"}

	ProjectMCPIdleDays = Limit{KeyProjectMCPIdleDays, int(nativeauth.CodingIdleTTL / (24 * time.Hour)), 1,
		maxLifetimeDays, "Project MCP: days without use before a sign-in ends", "days"}
	ProjectMCPSessionDays = Limit{KeyProjectMCPSessionDays, int(nativeauth.CodingSessionTTL / (24 * time.Hour)), 1,
		maxLifetimeDays, "Project MCP: longest a sign-in lasts", "days"}
	ModelIdleDays = Limit{KeyModelIdleDays, int(nativeauth.CodingIdleTTL / (24 * time.Hour)), 1,
		maxLifetimeDays, "Model endpoint: days without use before a sign-in ends", "days"}
	ModelSessionDays = Limit{KeyModelSessionDays, int(nativeauth.CodingSessionTTL / (24 * time.Hour)), 1,
		maxLifetimeDays, "Model endpoint: longest a sign-in lasts", "days"}
)

// Limits are every whole-number setting, in display order.
var Limits = []Limit{ConsentMaxAge, ProjectMCPIdleDays, ProjectMCPSessionDays, ModelIdleDays, ModelSessionDays}

// Valid reports whether v is a whole number from the floor to the ceiling.
func (l Limit) Valid(v any) bool {
	n, ok := wholeNumber(v)
	return ok && n >= l.Floor && n <= l.Ceiling
}

// FromValue reads the stored value: fallback for an absent, mistyped,
// fractional or out-of-range one, so a hand-written row never lifts a limit.
func (l Limit) FromValue(v any, fallback int) int {
	if n, ok := wholeNumber(v); ok && n >= l.Floor && n <= l.Ceiling {
		return n
	}
	return fallback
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

// Boot is what the process learned at start. The zero value has no opinion, so
// the switches default to off and the issuer and the window to the defaults of
// the amendment.
type Boot struct {
	// ForceOff is a false word in ELITEA_CODING_CLIENTS_ENABLED: both
	// resources are closed whatever the section says.
	ForceOff bool
	// DefaultOn is a true word there: both switches read as on until the
	// section saves a value for them.
	DefaultOn bool
	// Issuer is the default of project_mcp_issuer. Empty is native.
	Issuer Issuer
	// GovernedConfigured says whether the governed inbound issuer is
	// configured: the issuer may be saved as governed_inbound only then.
	GovernedConfigured bool
	// ConsentMaxAge is the default of the consent window. Zero is 8 hours.
	ConsentMaxAge time.Duration
}

func (b Boot) issuer() Issuer {
	if b.Issuer == IssuerGovernedInbound && b.GovernedConfigured {
		return IssuerGovernedInbound
	}
	return IssuerNative
}

// ConsentMinutes is the default of the consent window on this deployment: the
// boot value, or the code default when none was given.
func (b Boot) ConsentMinutes() int { return b.consentMinutes() }

func (b Boot) consentMinutes() int {
	if b.ConsentMaxAge >= nativeauth.MinCodingConsentMaxAge && b.ConsentMaxAge <= nativeauth.MaxCodingConsentMaxAge {
		return int(b.ConsentMaxAge / time.Minute)
	}
	return defaultConsentMinutes
}

// Lifetimes are the two lifetimes of a coding session that the section sets.
type Lifetimes struct {
	Idle    time.Duration
	Session time.Duration
}

// State is what the section says now, after the boot flag is applied
// (Effective). The zero value has both resources closed.
type State struct {
	// ProjectMCP and Model are the switches of the two resources. Open
	// (below) adds the issuer rule.
	ProjectMCP bool
	Model      bool
	// Issuer says whose tokens the project MCP route is meant for.
	Issuer Issuer
	// DynamicRegistration is stored and has no behaviour yet (#4277).
	DynamicRegistration bool
	// ConsentMaxAge is how old the browser sign-in can be that approves a
	// client of either coding resource.
	ConsentMaxAge time.Duration

	ProjectMCPLifetimes Lifetimes
	ModelLifetimes      Lifetimes

	// ForcedOff is true when the boot flag held the answer off.
	ForcedOff bool
}

// Open says whether the server of a coding resource accepts the tokens of an
// `mcp` sign-in now. The project MCP server needs this deployment's own
// authorization server to be the issuer it names, because a deployment that
// names the governed inbound issuer keeps that route for it. The
// administration endpoint is not decided here.
func (s State) Open(kind nativeauth.ResourceKind) bool {
	switch kind {
	case nativeauth.ResourceModel:
		return s.Model
	case nativeauth.ResourceProjectMCP:
		return s.ProjectMCP && s.Issuer != IssuerGovernedInbound
	}
	return false
}

// LifetimesOf is the configured lifetimes of a coding resource's sessions.
func (s State) LifetimesOf(kind nativeauth.ResourceKind) (Lifetimes, bool) {
	switch kind {
	case nativeauth.ResourceModel:
		return s.ModelLifetimes, true
	case nativeauth.ResourceProjectMCP:
		return s.ProjectMCPLifetimes, true
	}
	return Lifetimes{}, false
}

// Defaults is a deployment that never saved the section.
func Defaults(boot Boot) State { return Stored(nil, boot) }

func days(n int) time.Duration { return time.Duration(n) * 24 * time.Hour }

// boolFrom is true only for the JSON boolean true: "true", 1 and every other
// value read as off.
func boolFrom(v any) bool {
	b, ok := v.(bool)
	return ok && b
}

// switchFrom is the stored switch, or the boot default of a key never saved
// (a value of the wrong type is off, never the default: it was written).
func switchFrom(values platformconfig.Values, key string, fallback bool) bool {
	v, present := values[key]
	if !present {
		return fallback
	}
	return boolFrom(v)
}

// Stored reads the section's rows as saved, with the boot defaults for keys
// never saved and no boot flag applied: the widening rules compare Stored
// values.
func Stored(values platformconfig.Values, boot Boot) State {
	s := State{
		ProjectMCP:          switchFrom(values, KeyProjectMCPEnabled, boot.DefaultOn),
		Model:               switchFrom(values, KeyModelEnabled, boot.DefaultOn),
		Issuer:              boot.issuer(),
		DynamicRegistration: boolFrom(values[KeyDynamicRegistration]),
	}
	if raw, ok := values[KeyProjectMCPIssuer].(string); ok {
		switch Issuer(raw) {
		case IssuerNative:
			s.Issuer = IssuerNative
		case IssuerGovernedInbound:
			s.Issuer = IssuerGovernedInbound
		}
	}
	s.ConsentMaxAge = time.Duration(ConsentMaxAge.FromValue(values[KeyConsentMaxAge], boot.consentMinutes())) * time.Minute
	s.ProjectMCPLifetimes = lifetimesFrom(values, ProjectMCPIdleDays, ProjectMCPSessionDays)
	s.ModelLifetimes = lifetimesFrom(values, ModelIdleDays, ModelSessionDays)
	return s
}

// lifetimesFrom reads the idle time and the cap of one resource. A stored
// idle time above its cap (a hand-written row; a save never makes one) is cut
// to the cap.
func lifetimesFrom(values platformconfig.Values, idle, session Limit) Lifetimes {
	cap := session.FromValue(values[session.Key], session.Default)
	return Lifetimes{
		Idle:    days(min(idle.FromValue(values[idle.Key], idle.Default), cap)),
		Session: days(cap),
	}
}

// Effective applies the boot flag: a flag that says off closes both
// resources and the switches that depend on them.
func (s State) Effective(boot Boot) State {
	if boot.ForceOff {
		s.ForcedOff = true
		s.ProjectMCP = false
		s.Model = false
		s.DynamicRegistration = false
	}
	return s
}

// FromValues is the settings a request sees for the stored rows.
func FromValues(values platformconfig.Values, boot Boot) State {
	return Stored(values, boot).Effective(boot)
}

// Source reads the section's stored rows, on q when it is not nil.
type Source func(ctx context.Context, q Querier) (platformconfig.Values, error)

// Querier is what a read on a caller's own transaction needs.
type Querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

var (
	mu     sync.RWMutex
	source Source
	boot   Boot
	logger = slog.Default()
)

// Wire installs the reader of the section and the boot state. Until it runs,
// Settings answers closed.
func Wire(src Source, b Boot, log *slog.Logger) {
	mu.Lock()
	defer mu.Unlock()
	source, boot = src, b
	if log != nil {
		logger = log
	}
}

// WirePool is Wire for the platform configuration table of pool. A database
// without the table never saved the section: closed, no error.
func WirePool(pool *pgxpool.Pool, b Boot, log *slog.Logger) {
	Wire(func(ctx context.Context, q Querier) (platformconfig.Values, error) {
		var values platformconfig.Values
		var err error
		switch {
		case q != nil:
			values, err = platformconfig.LoadVia(ctx, func(ctx context.Context, sql string, args ...any) (platformconfig.Rows, error) {
				return q.Query(ctx, sql, args...)
			}, Section)
		case pool != nil:
			values, err = platformconfig.Load(ctx, pool, Section)
		default:
			return nil, nil
		}
		if platformconfig.UndefinedTable(err) {
			return nil, nil
		}
		return values, err
	}, b, log)
}

// BootState is the boot state the process was wired with.
func BootState() Boot {
	mu.RLock()
	defer mu.RUnlock()
	return boot
}

// Settings reads the section now and answers its effective settings. It is
// the call every request of the surface makes, so a change takes effect at
// the next call, on every replica. A source that is not wired, a read error
// and a section never saved all answer closed: absence is never permission.
// The error is logged, not returned, so no caller can skip the check and read
// zero values as on.
func Settings(ctx context.Context) State { return settingsVia(ctx, nil) }

// SettingsIn is Settings on q, for a caller that must read the section inside
// its own transaction: a token grant holds one connection, and a second one
// from the same pool could wait for it.
func SettingsIn(ctx context.Context, q Querier) State { return settingsVia(ctx, q) }

func settingsVia(ctx context.Context, q Querier) State {
	mu.RLock()
	src, b, log := source, boot, logger
	mu.RUnlock()
	if src == nil {
		return closed(b)
	}
	values, err := src(ctx, q)
	if err != nil {
		log.Error("coding clients settings unreadable; the coding resources are closed", "error", err)
		return closed(b)
	}
	return FromValues(values, b)
}

// closed is what every failure answers: nothing is open.
func closed(b Boot) State {
	s := Defaults(b)
	s.ProjectMCP, s.Model, s.DynamicRegistration = false, false, false
	s.ForcedOff = b.ForceOff
	return s
}

// LifetimeSource is the nativeauth.LifetimeSource of the section: the idle
// time and the cap of a session are the ones the section says at the moment
// the session is made.
type LifetimeSource struct{}

// ResourceLifetimes implements nativeauth.LifetimeSource.
func (LifetimeSource) ResourceLifetimes(ctx context.Context, q nativeauth.Querier, kind nativeauth.ResourceKind) (nativeauth.ResourceLifetimes, bool) {
	var querier Querier
	if q != nil {
		querier = q
	}
	set, ok := SettingsIn(ctx, querier).LifetimesOf(kind)
	if !ok {
		return nativeauth.ResourceLifetimes{}, false
	}
	return nativeauth.ResourceLifetimes{Idle: set.Idle, Session: set.Session}, true
}

// Issuer says whose tokens the project MCP route is meant for.
type Issuer string

const (
	// IssuerNative names this deployment's own authorization server.
	IssuerNative Issuer = "native"
	// IssuerGovernedInbound names the external issuer of governed inbound MCP
	// servers.
	IssuerGovernedInbound Issuer = "governed_inbound"
)
