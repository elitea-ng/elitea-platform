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
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/guardrailoutcome"
	"github.com/elitea-ng/elitea-platform/libs/go/natsconn"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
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

// Origin is where the text behind the signal came from (ADR-0058 decision
// 1, signal.origin): server when a trusted assembler built the request (and
// for every signal that is not about request text), client for a prompt
// attack on a request a client assembled (E1.6b, #2647), client_attested
// for a prompt injection in the untrusted parts of a request a registered
// desktop signed (E9.11b, #2703).
type Origin string

// The origins.
const (
	OriginServer         Origin = "server"
	OriginClient         Origin = "client"
	OriginClientAttested Origin = "client_attested"
)

func (o Origin) valid() bool {
	return o == OriginServer || o == OriginClient || o == OriginClientAttested
}

// ActorRole is the actor's role (ADR-0058 decision 1, actor.role): subject
// (the default) or affected (an injection the actor's run met, E1.6b).
type ActorRole string

// The two prompt-attack types (E1.6b): the only types with origin client,
// an affected actor or a provenance.
const (
	TypePromptInjection Type = "content.prompt_injection"
	TypeJailbreak       Type = "content.jailbreak"
)

// The actor roles.
const (
	ActorSubject  ActorRole = "subject"
	ActorAffected ActorRole = "affected"
)

func (r ActorRole) valid() bool { return r == "" || r == ActorSubject || r == ActorAffected }

// ProvenanceKind is the kind of content a finding was in (ADR-0058 decision
// 1, signal.provenance.kind): a closed set.
type ProvenanceKind string

var provenanceKinds = []ProvenanceKind{
	"user_turn", "tool_result", "retrieval", "attachment", "skill", "participant_message", "subagent_brief",
}

// ParseProvenanceKind checks a provenance kind.
func ParseProvenanceKind(s string) (ProvenanceKind, error) {
	if !slices.Contains(provenanceKinds, ProvenanceKind(s)) {
		return "", invalid("provenance.kind")
	}
	return ProvenanceKind(s), nil
}

// ProvenanceName is an envelope header value naming a source (a tool name,
// a document id): the writer's character set (ASCII letters, digits, _ - .
// and :), 128 bytes at most.
type ProvenanceName string

var provenanceNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}$`)

// ParseProvenanceName checks a provenance name.
func ParseProvenanceName(s string) (ProvenanceName, error) {
	if !provenanceNamePattern.MatchString(s) {
		return "", invalid("provenance")
	}
	return ProvenanceName(s), nil
}

// StepRef is the step reference of an untrusted envelope (the `step` header
// field the worker writes, ADR-0058 E7.5 #2685): `<step id>:<side>`, the
// envelope header character set (ASCII letters, digits, _ - . and :), 1 to
// 128 bytes. It names a stored step, never its content.
type StepRef string

var stepRefPattern = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,128}$`)

// ParseStepRef checks a step reference.
func ParseStepRef(s string) (StepRef, error) {
	if !stepRefPattern.MatchString(s) {
		return "", invalid("locator")
	}
	return StepRef(s), nil
}

// RecordID is the source record id of an envelope header: a decimal row id
// of elitea-main, 1 to 2147483647, no sign and no leading zero (a skill
// version), or the canonical lower-case uuid of a message group (the record
// of an attachment or a participant's message; ADR-0058 E1.18b, #2652).
type RecordID string

var (
	recordIDPattern   = regexp.MustCompile(`^[1-9][0-9]{0,9}$`)
	recordUUIDPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
)

// ParseRecordID checks a source record id.
func ParseRecordID(s string) (RecordID, error) {
	if !validRecordID(s) {
		return "", invalid("provenance.source_record_id")
	}
	return RecordID(s), nil
}

func validRecordID(s string) bool {
	if recordUUIDPattern.MatchString(s) {
		return true
	}
	if !recordIDPattern.MatchString(s) {
		return false
	}
	n, err := strconv.ParseInt(s, 10, 64)
	return err == nil && n <= 1<<31-1
}

// Digest is a keyed digest: "<key id>:<64 lower-case hex>", the form of
// elitea-main's keyed values (HMAC-SHA256; digest.go). Fixed length after
// the key id: it cannot hold content.
type Digest string

var digestPattern = regexp.MustCompile(`^[A-Za-z0-9._-]{1,32}:[0-9a-f]{64}$`)

// ParseDigest checks a keyed digest.
func ParseDigest(s string) (Digest, error) {
	if !digestPattern.MatchString(s) {
		return "", invalid("provenance.digest")
	}
	return Digest(s), nil
}

// Provenance is where the content of a content.prompt_injection finding
// came from (ADR-0058 decision 1, signal.provenance; E1.6b): the values of
// the envelope header of a trusted request and the keyed digest of the
// untrusted text. Main resolves the source record id to the author at
// ingest and never stores it.
type Provenance struct {
	// Kind is empty on an egress.host_refused (the only type whose
	// provenance names a URL host and nothing else); elitea-main's decoder
	// records it as the provenance kind "egress".
	Kind           ProvenanceKind `json:"kind,omitempty"`
	Toolkit        ProvenanceName `json:"toolkit,omitempty"`
	DocumentID     ProvenanceName `json:"document_id,omitempty"`
	SourceRecordID RecordID       `json:"source_record_id,omitempty"`
	Digest         Digest         `json:"digest,omitempty"`
	// SelfSupplied is the claim of a content.jailbreak found only in
	// content the actor supplied (an envelope Main marked author_is_actor;
	// E1.18b, #2652). Main verifies it against the source record and
	// refuses it when the record does not name the actor.
	SelfSupplied bool `json:"self_supplied,omitempty"`
	// URLHost is the refused destination of an egress.host_refused (ADR-0058
	// E3.5b, #2374): host and port, set on that type only, with no other
	// provenance field.
	URLHost URLHost `json:"url_host,omitempty"`
}

// TypeEgressHostRefused is the only type whose provenance is a URL host.
const TypeEgressHostRefused Type = "egress.host_refused"

// URLHost is a destination host and port: a lower-case DNS name or an IP
// address (an IPv6 address in brackets), a colon and a port of 1 to 65535.
// It names the destination a provider credential points at, never a path,
// a query or credentials.
type URLHost string

var urlHostNamePattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,62}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,62}[a-z0-9])?)*:[1-9][0-9]{0,4}$`)

// ParseURLHost checks a host and port.
func ParseURLHost(s string) (URLHost, error) {
	if !validURLHost(s) {
		return "", invalid("provenance.url_host")
	}
	return URLHost(s), nil
}

func validURLHost(s string) bool {
	if len(s) == 0 || len(s) > 261 {
		return false
	}
	if ap, err := netip.ParseAddrPort(s); err == nil {
		// An address: the canonical form only, no zone, a real port.
		return ap.Port() != 0 && ap.Addr().Zone() == "" && ap.String() == s
	}
	if !urlHostNamePattern.MatchString(s) {
		return false
	}
	port, err := strconv.Atoi(s[strings.LastIndexByte(s, ':')+1:])
	return err == nil && port <= 65535
}

// ClientKey is the client key of an edge identity refusal (ADR-0058 E2.4c,
// #2362; decision 4, "Hierarchical client keys", E0.6b): the socket peer
// address of the refused request, an IPv4 address or the /64 of an IPv6
// address, in netip's canonical text form. elitea-main derives the upper
// level (the /24, the /48) from it and keeps it in clear only on access.*
// signals.
type ClientKey string

// ParseClientKey checks a client key: a canonical IPv4 address or a
// canonical, masked IPv6 /64.
func ParseClientKey(s string) (ClientKey, error) {
	if !validClientKey(s) {
		return "", invalid("client_key")
	}
	return ClientKey(s), nil
}

func validClientKey(s string) bool {
	if a, err := netip.ParseAddr(s); err == nil {
		return a.Is4() && a.String() == s
	}
	p, err := netip.ParsePrefix(s)
	return err == nil && p.Addr().Is6() && !p.Addr().Is4In6() && p.Bits() == 64 && p.Masked() == p && p.String() == s
}

// ClientKeyOf is the client key of a socket address ("host:port", as
// net/http's RemoteAddr and a gRPC peer write it): the IPv4 address (an
// IPv4-mapped IPv6 address is its IPv4 address), or the /64 of an IPv6
// address. ok is false when the address does not parse; a forwarded header
// is never read.
func ClientKeyOf(remoteAddr string) (ClientKey, bool) {
	var addr netip.Addr
	if ap, err := netip.ParseAddrPort(remoteAddr); err == nil {
		addr = ap.Addr()
	} else if a, err := netip.ParseAddr(remoteAddr); err == nil {
		addr = a
	} else {
		return "", false
	}
	addr = addr.Unmap().WithZone("")
	if addr.Is4() {
		return ClientKey(addr.String()), true
	}
	p, err := addr.Prefix(64)
	if err != nil {
		return "", false
	}
	return ClientKey(p.String()), true
}

// Locator points into the content without quoting it: a part index and a
// byte range, all integers, and the step reference of the envelope that holds
// the finding when the worker wrote one (E7.5, #2685). With a step, the byte
// range is relative to the envelope's inner text in the neutralised bytes the
// gateway scanned (every `<untrusted` or `</untrusted` of the stored content
// has its `<` written as `&lt;`), so a reader of the stored step applies the
// same neutralisation before it slices. Without a step it is relative to the
// part.
type Locator struct {
	PartIndex int     `json:"part_index"`
	Start     int     `json:"start"`
	End       int     `json:"end"`
	Step      StepRef `json:"step,omitempty"`
}

// Signal is one security signal as the gateway publishes it. The field
// order is the JSON order; the exact encoded bytes are signed.
type Signal struct {
	Version     int                 `json:"v"`
	EventID     EventID             `json:"event_id"`
	Type        Type                `json:"type"`
	Disposition Disposition         `json:"disposition"`
	Confidence  Confidence          `json:"confidence,omitempty"`
	Detector    *Detector           `json:"detector,omitempty"`
	Labels      Labels              `json:"labels,omitempty"`
	ProjectID   objectids.ProjectID `json:"project_id,omitempty"`
	UserID      int64               `json:"user_id,omitempty"`
	ExecutionID ExecutionID         `json:"execution_id,omitempty"`
	// ApplicationID is the agent of the execution, filled by the publisher
	// off the request path (policy.AgentResolver); 0 when it is not known.
	ApplicationID objectids.ApplicationID `json:"application_id,omitempty"`
	Stage         Stage                   `json:"stage,omitempty"`
	Route         RouteTemplate           `json:"route,omitempty"`
	Time          time.Time               `json:"time"`
	Origin        Origin                  `json:"origin"`
	Locator       *Locator                `json:"locator,omitempty"`
	// ActorRole is the role of the user: empty is subject (E1.6b).
	ActorRole ActorRole `json:"actor_role,omitempty"`
	// Provenance is set on content.prompt_injection only (E1.6b).
	Provenance *Provenance `json:"provenance,omitempty"`
	// NoticeReference is the support reference of the refusal the person
	// was shown (E6.8): set only on the signal of a delivered refusal.
	NoticeReference NoticeReference `json:"notice_reference,omitempty"`
	// Count is the number of refusals a folded signal stands for
	// (aggregate.go, ADR-0058 E1.20b #2653): omitted for one, set by the
	// aggregator on a foldable type (Foldable), and by the egress refusal
	// limiter on egress.host_refused (E3.5b #2374).
	Count int64 `json:"count,omitempty"`
	// LastSeen is the time of the last refusal a folded signal stands for
	// (Time is the first): set with Count only.
	LastSeen time.Time `json:"last_seen,omitzero"`
	// ClientKey is the socket peer's client key of an edge identity refusal
	// (access.authn_*, E2.4c #2362): it is part of the fold key, so one
	// client's refusals fold apart from another's. Set on access.* only.
	ClientKey ClientKey `json:"client_key,omitempty"`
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
	case !s.Origin.valid(), s.Origin == OriginClient && s.Type != TypeJailbreak,
		s.Origin == OriginClientAttested && s.Type != TypePromptInjection:
		// Only a prompt attack is ever typed by a client's request, and only
		// an injection the person met by an attested one (E9.11b).
		return invalid("origin")
	case !s.ActorRole.valid(), s.ActorRole == ActorAffected && s.Type != TypePromptInjection:
		return invalid("actor_role")
	case s.ClientKey != "" && (!strings.HasPrefix(string(s.Type), "access.") || !validClientKey(string(s.ClientKey))):
		return invalid("client_key")
	case s.Provenance != nil && s.Type == TypeEgressHostRefused && !s.Provenance.destinationOnly():
		// The refused destination only (E3.5b): no content provenance.
		return invalid("provenance")
	case s.Provenance != nil && s.Type != TypeEgressHostRefused && s.Provenance.URLHost != "":
		return invalid("provenance.url_host")
	case s.Provenance != nil && s.Type != TypePromptInjection && s.Type != TypeEgressHostRefused &&
		(s.Type != TypeJailbreak || s.Origin == OriginClient || !s.Provenance.SelfSupplied):
		// An injection's provenance, or the self-supplied claim of a
		// server jailbreak (E1.18b): nothing else carries one.
		return invalid("provenance")
	case s.Provenance != nil && s.Type == TypePromptInjection && s.Provenance.SelfSupplied:
		return invalid("provenance.self_supplied")
	case s.NoticeReference != "" && !noticeReferencePattern.MatchString(string(s.NoticeReference)):
		return invalid("notice_reference")
	case s.Count < 0, s.Count > 1 && !Foldable(s.Type) && s.Type != TypeEgressHostRefused:
		// Only a folded refusal stands for more than one (E1.20b), and an
		// egress refusal its producer limited to one message per window
		// (E3.5b, internal/account egress_signal.go).
		return invalid("count")
	case !s.LastSeen.IsZero() && (s.Count < 2 || s.LastSeen.Before(s.Time)):
		return invalid("last_seen")
	}
	if p := s.Provenance; p != nil && s.Type != TypeEgressHostRefused {
		if err := p.validate(); err != nil {
			return err
		}
	}
	return s.validateRest()
}

// destinationOnly reports whether p is an egress refusal's provenance: a
// valid URL host and no other field.
func (p *Provenance) destinationOnly() bool {
	return p.Kind == "" && p.Toolkit == "" && p.DocumentID == "" && p.SourceRecordID == "" &&
		p.Digest == "" && !p.SelfSupplied && validURLHost(string(p.URLHost))
}

// validate checks a content provenance's fields.
func (p *Provenance) validate() error {
	switch {
	case !slices.Contains(provenanceKinds, p.Kind):
		return invalid("provenance.kind")
	case p.Toolkit != "" && !provenanceNamePattern.MatchString(string(p.Toolkit)),
		p.DocumentID != "" && !provenanceNamePattern.MatchString(string(p.DocumentID)):
		return invalid("provenance")
	case p.SourceRecordID != "" && !validRecordID(string(p.SourceRecordID)):
		return invalid("provenance.source_record_id")
	case p.Digest != "" && !digestPattern.MatchString(string(p.Digest)):
		return invalid("provenance.digest")
	}
	return nil
}

// validateRest checks the detector, the labels and the locator.
func (s Signal) validateRest() error {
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
	if l := s.Locator; l != nil && l.Step != "" {
		if _, err := ParseStepRef(string(l.Step)); err != nil {
			return err
		}
	}
	return nil
}
