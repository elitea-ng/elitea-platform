package platformconfig

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"
)

// SectionClientTelemetry is the client telemetry policy (ADR-0058 §12, story
// E9.1a): one policy per client kind (web, desktop, mobile) and the level a
// policy that turns reporting on uses. The platform administrator writes it on
// the Configuration page; internal/application/clienttelemetry resolves the
// caller's own kind, and the clients receive the entry for that kind: the
// native ones in `client_policy.client_telemetry` of every token response, the
// web application in its platform settings. Nothing is sent yet: the route that
// receives reports and the reporters are later stories.
const SectionClientTelemetry = "client_telemetry"

// Field keys of SectionClientTelemetry.
const (
	KeyTelemetryWebPolicy     = "web_policy"
	KeyTelemetryDesktopPolicy = "desktop_policy"
	KeyTelemetryMobilePolicy  = "mobile_policy"
	KeyTelemetryDefaultLevel  = "default_level"
)

// The four policies an administrator may set for a client kind.
const (
	// TelemetryForbidden: the client sends nothing and hides the control,
	// naming the reason; the receiving route refuses a report.
	TelemetryForbidden = "forbidden"
	// TelemetryDefaultOff: off until the person turns it on in Settings.
	TelemetryDefaultOff = "default_off"
	// TelemetryDefaultOn: on at the default level until the person turns it
	// off in Settings.
	TelemetryDefaultOn = "default_on"
	// TelemetryRequired: on at the default level; the person cannot turn it
	// off.
	TelemetryRequired = "required"
)

// The levels a policy that turns reporting on may use. `off` is not a stored
// level: it is what forbidden, or default_off without the person's consent,
// resolves to on the client.
const (
	TelemetryLevelErrors = "errors"
	// TelemetryLevelErrorsAndPerformance is accepted and stored, but no
	// performance payload is defined yet (ADR-0058 §12): the reporters send
	// errors only until a later decision.
	TelemetryLevelErrorsAndPerformance = "errors_and_performance"
)

// TelemetryPolicyValues lists the policies in the order the admin form offers
// them.
func TelemetryPolicyValues() []string {
	return []string{TelemetryForbidden, TelemetryDefaultOff, TelemetryDefaultOn, TelemetryRequired}
}

// TelemetryLevelValues lists the stored levels in the order the admin form
// offers them.
func TelemetryLevelValues() []string {
	return []string{TelemetryLevelErrors, TelemetryLevelErrorsAndPerformance}
}

// ValidTelemetryPolicy reports whether value is one of the four policies,
// compared exactly (no trimming or case folding).
func ValidTelemetryPolicy(value string) bool {
	for _, allowed := range TelemetryPolicyValues() {
		if value == allowed {
			return true
		}
	}
	return false
}

// ValidTelemetryLevel reports whether value is a stored level, compared
// exactly.
func ValidTelemetryLevel(value string) bool {
	for _, allowed := range TelemetryLevelValues() {
		if value == allowed {
			return true
		}
	}
	return false
}

// ClientTelemetry is what one client receives: the policy for its own kind
// and the level that policy uses when it turns reporting on. The two enums
// and nothing else: it is also served, per native kind, in the anonymous
// discovery document.
type ClientTelemetry struct {
	Policy string `json:"policy"`
	Level  string `json:"level"`
}

// ClientTelemetryPolicy is the whole section.
type ClientTelemetryPolicy struct {
	Web     string
	Desktop string
	Mobile  string
	// Level is the level of every kind whose policy turns reporting on.
	Level string
}

// DefaultClientTelemetryPolicy is ADR-0058 decision 12: on by default for the
// web application, which runs on the deployment's own origin, and off by
// default on personal devices (desktop, mobile), at the errors level.
func DefaultClientTelemetryPolicy() ClientTelemetryPolicy {
	return ClientTelemetryPolicy{
		Web:     TelemetryDefaultOn,
		Desktop: TelemetryDefaultOff,
		Mobile:  TelemetryDefaultOff,
		Level:   TelemetryLevelErrors,
	}
}

// UnreadableClientTelemetryPolicy is what applies while the section cannot be
// read: every kind forbidden. A failed read never hands a client a default
// that may be more permissive than what the administrator saved.
func UnreadableClientTelemetryPolicy() ClientTelemetryPolicy {
	return ClientTelemetryPolicy{
		Web:     TelemetryForbidden,
		Desktop: TelemetryForbidden,
		Mobile:  TelemetryForbidden,
		Level:   TelemetryLevelErrors,
	}
}

// Entry answers the object one kind receives.
func (p ClientTelemetryPolicy) Entry(policy string) ClientTelemetry {
	return ClientTelemetry{Policy: policy, Level: p.Level}
}

// LoadClientTelemetryPolicy reads the section and overlays it on the
// defaults. A stored value outside the enumerations is ABSENT and keeps its
// default. A nil pool yields the defaults; a query error yields the error and
// the defaults.
func LoadClientTelemetryPolicy(ctx context.Context, pool *pgxpool.Pool) (ClientTelemetryPolicy, error) {
	values, err := Load(ctx, pool, SectionClientTelemetry)
	if err != nil {
		return DefaultClientTelemetryPolicy(), err
	}
	return ClientTelemetryPolicyFromValues(values), nil
}

func loadClientTelemetryPolicyVia(ctx context.Context, query QueryFunc) (ClientTelemetryPolicy, error) {
	values, err := LoadVia(ctx, query, SectionClientTelemetry)
	if err != nil {
		return DefaultClientTelemetryPolicy(), err
	}
	return ClientTelemetryPolicyFromValues(values), nil
}

// ClientTelemetryPolicyFromValues is the overlay, separated for tests.
func ClientTelemetryPolicyFromValues(values Values) ClientTelemetryPolicy {
	policy := DefaultClientTelemetryPolicy()
	for key, field := range map[string]*string{
		KeyTelemetryWebPolicy:     &policy.Web,
		KeyTelemetryDesktopPolicy: &policy.Desktop,
		KeyTelemetryMobilePolicy:  &policy.Mobile,
	} {
		if value, ok := values[key].(string); ok && ValidTelemetryPolicy(value) {
			*field = value
		}
	}
	if level, ok := values[KeyTelemetryDefaultLevel].(string); ok && ValidTelemetryLevel(level) {
		policy.Level = level
	}
	return policy
}

// ValidateClientTelemetryValues is the save rule: every present key must hold
// one of its enumeration's values. It answers the refusal, naming the key, or
// "" when the values may be stored.
func ValidateClientTelemetryValues(values map[string]any) string {
	for _, key := range []string{KeyTelemetryWebPolicy, KeyTelemetryDesktopPolicy, KeyTelemetryMobilePolicy} {
		raw, present := values[key]
		if !present {
			continue
		}
		if value, ok := raw.(string); !ok || !ValidTelemetryPolicy(value) {
			return fmt.Sprintf("%q must be forbidden, default_off, default_on or required", key)
		}
	}
	if raw, present := values[KeyTelemetryDefaultLevel]; present {
		if value, ok := raw.(string); !ok || !ValidTelemetryLevel(value) {
			return fmt.Sprintf("%q must be errors or errors_and_performance", KeyTelemetryDefaultLevel)
		}
	}
	return ""
}
