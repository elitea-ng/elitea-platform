package signalpub

// The security signal wire type (ADR-0058 section 4, story E1.4a, issue
// #2345): the body of one gateway.security.signal.v1.* message, JSON,
// version 1.
//
// A signal holds identifiers, enumerations, counts and bounded labels only:
// no prompt, no matched text, no credential (the durable message rule of
// AGENTS.md). Every field has a type of this package whose constructor
// checks a closed set or a grammar, and Validate checks every field again
// before a signal is published, so a value cast from request text is
// refused. signal_reflect_test.go fails when a field of a type that content
// can reach (a plain string, bytes, a map, an interface) is added.
//
// elitea-main decodes the same JSON (services/elitea-main/internal/
// securitysignal, gateway_wire.go); the case file
// services/elitea-main/internal/securitysignal/testdata/gateway-signal-wire.json
// pins the bytes in both modules.

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/guardrailoutcome"
	"github.com/elitea-ng/elitea-platform/libs/go/natsconn"
)

// WireVersion is the version of the wire type, the "v" field.
const WireVersion = 1

// SubjectPrefix is the subject root of the security signal stream
// (natsconn.SecuritySignalSubjects without its wildcard).
const SubjectPrefix = natsconn.SecuritySignalSubjectPrefix

// VolumeSubjectPrefix is the subject root of the volume stream
// (natsconn.SecuritySignalVolumeSubjects without its wildcard; ADR-0058
// E1.20a, #2569).
const VolumeSubjectPrefix = natsconn.SecuritySignalVolumeSubjectPrefix

// MaxLabels bounds Signal.Labels.
const MaxLabels = 16

// ErrInvalid marks a signal that fails its grammar; the field is named,
// never its value.
var ErrInvalid = errors.New("security signal is not valid")

func invalid(field string) error { return fmt.Errorf("%w: %s", ErrInvalid, field) }

// EventID is the signal's event id: a lower-case uuid, minted by the caller
// (E1.1, #2342). It is the Nats-Msg-Id of the message.
type EventID string

var eventIDPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// ParseEventID checks an event id.
func ParseEventID(s string) (EventID, error) {
	if !eventIDPattern.MatchString(s) {
		return "", invalid("event_id")
	}
	return EventID(s), nil
}

// Type is a signal type of the ADR-0058 taxonomy: "<category>.<name>".
// elitea-main's registry decides whether it is known.
type Type string

var typePattern = regexp.MustCompile(`^[a-z]{1,16}\.[a-z][a-z0-9_]{0,63}$`)

// ParseType checks a signal type.
func ParseType(s string) (Type, error) {
	if !typePattern.MatchString(s) {
		return "", invalid("type")
	}
	return Type(s), nil
}

// Subject is the message subject of a signal of type t: the subject root of
// its stream (Stream) and the type with its dot written as an underscore, so
// that it is one subject token (each stream's filter, gateway.security.
// signal.v1.* and gateway.security.volume.v1.*, matches one token). A
// category has no underscore, so the token is unambiguous.
func (t Type) Subject() string {
	return natsconn.SecuritySignalSubjectFor(string(t))
}

// Stream is the stream a signal of type t is published to: "volume" for
// resource.* and access.authn_*, "signal" for every other type, content.*
// always (ADR-0058 E1.20a, #2569). The route is the one table of
// natsconn.SecuritySignalStreamFor, which elitea-main's decoder reads too, so
// the two cannot disagree on which subject a type may arrive on.
func (t Type) Stream() string {
	return natsconn.SecuritySignalStreamFor(string(t))
}

// Disposition is one of the shared dispositions (libs/go/guardrailoutcome).
type Disposition string

// ParseDisposition checks a disposition.
func ParseDisposition(s string) (Disposition, error) {
	if !slices.Contains(guardrailoutcome.Dispositions(), s) {
		return "", invalid("disposition")
	}
	return Disposition(s), nil
}

// Confidence is the detector's confidence (ADR-0058 decision 1).
// elitea-main takes the confidence its registry declares for the detector;
// this value is informative.
type Confidence string

// The confidences.
const (
	ConfidenceLow    Confidence = "low"
	ConfidenceMedium Confidence = "medium"
	ConfidenceHigh   Confidence = "high"
)

func (c Confidence) valid() bool {
	return c == "" || c == ConfidenceLow || c == ConfidenceMedium || c == ConfidenceHigh
}

// Token is a detector's component, name or type: a short lower-case
// identifier from code, never from a request.
type Token string

var tokenPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{0,63}$`)

// ParseToken checks a token.
func ParseToken(s string) (Token, error) {
	if !tokenPattern.MatchString(s) {
		return "", invalid("detector")
	}
	return Token(s), nil
}

// Detector names the detector that decided.
type Detector struct {
	Component Token `json:"component"`
	Name      Token `json:"name"`
	Type      Token `json:"type"`
}

// Label is one bounded label from a detector's label set.
type Label string

var labelPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_.:-]{0,63}$`)

// ParseLabel checks a label.
func ParseLabel(s string) (Label, error) {
	if !labelPattern.MatchString(s) {
		return "", invalid("labels")
	}
	return Label(s), nil
}

// Labels is at most MaxLabels labels.
type Labels []Label

// ExecutionID is the run's execution id (the correlation id).
type ExecutionID string

var executionIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`)

// ParseExecutionID checks an execution id.
func ParseExecutionID(s string) (ExecutionID, error) {
	if !executionIDPattern.MatchString(s) {
		return "", invalid("execution_id")
	}
	return ExecutionID(s), nil
}

// Stage is where on the request the decision was made.
type Stage string

// The stages.
const (
	StageInput     Stage = "input"
	StageOutput    Stage = "output"
	StageAdmission Stage = "admission"
)

func (s Stage) valid() bool {
	return s == "" || s == StageInput || s == StageOutput || s == StageAdmission
}

// RouteTemplate is the matched route pattern, never the raw request target.
type RouteTemplate string

var routePattern = regexp.MustCompile(`^/[A-Za-z0-9/_.{}-]{0,127}$`)

// ParseRouteTemplate checks a route template.
func ParseRouteTemplate(s string) (RouteTemplate, error) {
	if !routePattern.MatchString(s) {
		return "", invalid("route")
	}
	return RouteTemplate(s), nil
}

// Origin is where the signal was decided; the gateway is a server.
type Origin string

// OriginServer is the only origin of a gateway signal.
const OriginServer Origin = "server"

// Locator points into the content without quoting it: a part index and a
// byte range, all integers.
type Locator struct {
	PartIndex int `json:"part_index"`
	Start     int `json:"start"`
	End       int `json:"end"`
}

// Signal is one security signal as the gateway publishes it. The field
// order is the JSON order; the exact encoded bytes are signed.
type Signal struct {
	Version     int         `json:"v"`
	EventID     EventID     `json:"event_id"`
	Type        Type        `json:"type"`
	Disposition Disposition `json:"disposition"`
	Confidence  Confidence  `json:"confidence,omitempty"`
	Detector    *Detector   `json:"detector,omitempty"`
	Labels      Labels      `json:"labels,omitempty"`
	ProjectID   int64       `json:"project_id,omitempty"`
	UserID      int64       `json:"user_id,omitempty"`
	ExecutionID ExecutionID `json:"execution_id,omitempty"`
	// ApplicationID is the agent of the execution, filled by the publisher
	// off the request path (policy.AgentResolver); 0 when it is not known.
	ApplicationID int64         `json:"application_id,omitempty"`
	Stage         Stage         `json:"stage,omitempty"`
	Route         RouteTemplate `json:"route,omitempty"`
	Time          time.Time     `json:"time"`
	Origin        Origin        `json:"origin"`
	Locator       *Locator      `json:"locator,omitempty"`
}

// NewSignal builds a signal of version 1 with origin server, decided at at (UTC).
func NewSignal(id EventID, t Type, d Disposition, at time.Time) Signal {
	return Signal{Version: WireVersion, EventID: id, Type: t, Disposition: d, Time: at.UTC(), Origin: OriginServer}
}

// Validate checks every field against its grammar: a value cast from text
// instead of built by a constructor is refused here.
func (s Signal) Validate() error {
	switch {
	case s.Version != WireVersion:
		return invalid("v")
	case !eventIDPattern.MatchString(string(s.EventID)):
		return invalid("event_id")
	case !typePattern.MatchString(string(s.Type)):
		return invalid("type")
	case !slices.Contains(guardrailoutcome.Dispositions(), string(s.Disposition)):
		return invalid("disposition")
	case !s.Confidence.valid():
		return invalid("confidence")
	case len(s.Labels) > MaxLabels:
		return invalid("labels")
	case s.ProjectID < 0, s.UserID < 0, s.ApplicationID < 0:
		return invalid("id")
	case s.ExecutionID != "" && !executionIDPattern.MatchString(string(s.ExecutionID)):
		return invalid("execution_id")
	case !s.Stage.valid():
		return invalid("stage")
	case s.Route != "" && !routePattern.MatchString(string(s.Route)):
		return invalid("route")
	case s.Time.IsZero():
		return invalid("time")
	case s.Origin != OriginServer:
		return invalid("origin")
	}
	if d := s.Detector; d != nil {
		for _, tok := range []Token{d.Component, d.Name, d.Type} {
			if !tokenPattern.MatchString(string(tok)) {
				return invalid("detector")
			}
		}
	}
	for _, l := range s.Labels {
		if !labelPattern.MatchString(string(l)) {
			return invalid("labels")
		}
	}
	if l := s.Locator; l != nil && (l.PartIndex < 0 || l.Start < 0 || l.End < l.Start) {
		return invalid("locator")
	}
	return nil
}
