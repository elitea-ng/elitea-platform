package agentmonitoring

import (
	"context"
	"errors"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"math"
	"strings"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
)

// Section is the id of the platform Configuration section agent_monitoring
// (ADR-0040 A1.2, A1.5). Its keys are the constants below.
const Section = "agent_monitoring"

// The keys of the section. Every cap has a hard bound in caps.go.
const (
	KeyChatHistoryEnabled      = "chat_history_enabled"
	KeyChatHistoryEnabledSince = "chat_history_enabled_since"
	KeyLookbackDays            = "lookback_days"
	KeyMaxTurnsPerAgent        = "max_turns_per_agent"
	KeyMaxTurnsPerConversation = "max_turns_per_conversation"
	KeyMaxUserSharePercent     = "max_user_share_percent"
	KeyMinTurns                = "min_turns"
	KeyMaxJudgedTurnsPerDay    = "max_judged_turns_per_project_per_day"
	KeyMaxAnalysesPerDay       = "max_analyses_per_project_per_day"
	KeyMaxWatchedAgents        = "max_watched_agents"
	KeyReevaluateDays          = "reevaluate_days"
	KeyHealthProbes            = "health_probes"
	DefaultReevaluateDays      = 1
	MinReevaluateDays          = 1
	MaxReevaluateDays          = 30
)

// PlatformSettings is the platform section as the reader of a read must see it.
// The zero value is OFF: the switch is false, no cap is valid, so nothing is
// read (fail closed).
type PlatformSettings struct {
	// Enabled is the switch chat_history_enabled; default false.
	Enabled bool
	// EnabledSince is when the switch was last turned on. A consent counts only
	// if it was granted after it (A1.2): turning the switch off and on again
	// revives nothing.
	EnabledSince time.Time
	// Caps are the platform caps. A cap that the section never saved is the
	// default; one that the section holds outside its hard bound stays as it
	// is, so that Caps.Validate refuses it and nothing is read.
	Caps Caps
	// ReevaluateDays is how often a watched agent is scored again.
	ReevaluateDays int
	// HealthProbes are the platform probes of the health check, the prompts an
	// agent without a dataset of its own is run on (A1.6). Never empty after
	// ParsePlatformSettings: an unset key is the built-in four; a stored value
	// that is not a list of texts gives none, and the health check has no
	// source (fail closed, no_live_source).
	HealthProbes []string
}

// ParsePlatformSettings reads the stored rows of the section. An absent key is
// the default; the switch is false unless a stored boolean says true; a stored
// value of the wrong type for a cap is NOT replaced by the default: it becomes
// 0, which no cap accepts, so a mistyped row reads nothing instead of reading
// with a value nobody chose.
func ParsePlatformSettings(values map[string]any) PlatformSettings {
	out := PlatformSettings{Caps: DefaultCaps(), ReevaluateDays: DefaultReevaluateDays, HealthProbes: DefaultHealthProbes()}
	if enabled, ok := values[KeyChatHistoryEnabled].(bool); ok {
		out.Enabled = enabled
	}
	if text, ok := values[KeyChatHistoryEnabledSince].(string); ok {
		if parsed, err := time.Parse(time.RFC3339Nano, text); err == nil {
			out.EnabledSince = parsed
		}
	}
	number := func(key string, into *int) {
		raw, present := values[key]
		if !present {
			return
		}
		value, ok := raw.(float64)
		if !ok || value != math.Trunc(value) || math.Abs(value) > 1e9 {
			*into = 0
			return
		}
		*into = int(value)
	}
	number(KeyLookbackDays, &out.Caps.LookbackDays)
	number(KeyMaxTurnsPerAgent, &out.Caps.MaxTurnsPerAgent)
	number(KeyMaxTurnsPerConversation, &out.Caps.MaxTurnsPerConversation)
	number(KeyMaxUserSharePercent, &out.Caps.MaxUserSharePercent)
	number(KeyMinTurns, &out.Caps.MinTurns)
	number(KeyMaxJudgedTurnsPerDay, &out.Caps.MaxJudgedTurnsPerProjectPerDay)
	number(KeyMaxAnalysesPerDay, &out.Caps.MaxAnalysesPerProjectPerDay)
	number(KeyMaxWatchedAgents, &out.Caps.MaxWatchedAgents)
	number(KeyReevaluateDays, &out.ReevaluateDays)
	if raw, present := values[KeyHealthProbes]; present {
		out.HealthProbes, _ = parseProbes(raw)
	}
	return out
}

// ValidateSave judges the keys of a save of the section: each cap inside its
// hard bound (and min_turns not above max_turns_per_agent, judged on the values
// the save leaves in place too), reevaluate_days from 1 to 30. It returns "" or
// a sentence that names the key and never a value of a chat. stored is the
// section as it is stored before the save.
func ValidateSave(stored, saved map[string]any) string {
	merged := map[string]any{}
	for key, value := range stored {
		merged[key] = value
	}
	for key, value := range saved {
		merged[key] = value
	}
	settings := ParsePlatformSettings(merged)
	for key := range saved {
		switch key {
		case KeyChatHistoryEnabled:
			if _, ok := saved[key].(bool); !ok {
				return key + " must be true or false."
			}
		case KeyHealthProbes:
			if _, err := parseProbes(saved[key]); err != nil {
				return key + " " + err.Error() + "."
			}
		case KeyReevaluateDays:
			if settings.ReevaluateDays < MinReevaluateDays || settings.ReevaluateDays > MaxReevaluateDays {
				return key + " must be from 1 to 30."
			}
		}
	}
	if err := settings.Caps.Validate(); err != nil {
		return "A cap is outside its bounds: " + capNames(err) + "."
	}
	return ""
}

func capNames(err error) string {
	text := err.Error()
	if open := strings.Index(text, "["); open >= 0 {
		return text[open:]
	}
	return "see the bounds in the field descriptions"
}

// ConsentRecord is one row of the append-only consent record.
type ConsentRecord struct {
	ID        objectids.ObjectID
	State     string // granted or revoked
	DecidedBy objectids.UserID
	DecidedAt time.Time
	Note      string
}

// Granted reports whether the record is a grant.
func (c ConsentRecord) Granted() bool { return c.State == "granted" }

// SettingsSource reads the platform section. An unreadable section is an error:
// the gate then reads nothing.
type SettingsSource interface {
	PlatformSettings(ctx context.Context) (PlatformSettings, error)
}

// ConsentSource reads the newest consent row of a project.
type ConsentSource interface {
	LatestConsent(ctx context.Context, tenantProjectID objectids.ProjectID) (ConsentRecord, bool, error)
}

// Gate answers, per project, the Consent that Reader.Read checks and the caps a
// read runs under. Every path that reads a real turn (a scheduled run, a manual
// start, a retry, a batch inside a run) asks the Gate again: nothing caches a
// grant, so withdrawing it stops the next read.
type Gate struct {
	settings SettingsSource
	consents ConsentSource
}

// NewGate returns the gate. A nil source is an error.
func NewGate(settings SettingsSource, consents ConsentSource) (*Gate, error) {
	if settings == nil || consents == nil {
		return nil, errors.New("agent monitoring: the gate needs a settings source and a consent source")
	}
	return &Gate{settings: settings, consents: consents}, nil
}

// ErrUnavailable is returned with the zero Consent when the platform section or
// the consent record cannot be read. The zero Consent grants nothing.
var ErrUnavailable = errors.New("agent monitoring: the consent or the platform setting cannot be read")

// Open returns the consent and the caps of one project, as of now. A read error
// is the zero Consent (nothing is read) and ErrUnavailable. A missing table is
// the caller's error to map to "off": the zero Consent reads nothing either way.
func (g *Gate) Open(ctx context.Context, tenantProjectID objectids.ProjectID) (Consent, PlatformSettings, error) {
	if g == nil || !tenantProjectID.Valid() {
		return Consent{}, PlatformSettings{}, &Refusal{Code: faults.MonitoringPlatformDisabled}
	}
	platform, err := g.settings.PlatformSettings(ctx)
	if err != nil {
		return Consent{}, PlatformSettings{}, errors.Join(ErrUnavailable, err)
	}
	consent := Consent{PlatformEnabled: platform.Enabled, PlatformEnabledSince: platform.EnabledSince}
	record, found, err := g.consents.LatestConsent(ctx, tenantProjectID)
	if err != nil {
		return Consent{}, platform, errors.Join(ErrUnavailable, err)
	}
	if found {
		consent.ID, consent.Granted, consent.GrantedAt = record.ID, record.Granted(), record.DecidedAt
	}
	return consent, platform, nil
}

// Allows reports whether a read of the project may start now: the platform
// switch is on and the project's consent is granted after the switch was last
// turned on. It is Consent.check seen from outside; Reader.Read checks it again.
func (c Consent) Allows() error { return c.check() }
