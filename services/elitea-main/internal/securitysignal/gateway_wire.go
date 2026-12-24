package securitysignal

// The gateway's security signal wire type, version 1 (ADR-0058 section 4;
// the gateway encodes it in services/elitea-llm-gateway/internal/signalpub,
// #2345; this file decodes it for the drain, #2349). The case file
// testdata/gateway-signal-wire.json pins the bytes in both modules.
//
// DecodeGatewaySignal runs only on a message whose signature verified
// (signature.go): the body is the gateway's. It still refuses what does not
// fit, since a refused message is terminated and counted, never ingested:
// an unknown version, a subject that is not the type's, an event id that is
// not the message's, an origin other than server (client only on
// content.jailbreak, E1.6b), an affected actor on any type but
// content.prompt_injection, a provenance on any type but
// content.prompt_injection and a server content.jailbreak that claims
// self_supplied (E1.18b, #2652).
//
// Mapping to the ingest value: the user id is the subject actor (ingest
// replaces it by the surrogate), no user is an unknown actor; the
// application id is the application target; the stage and the route
// template become the labels "stage:<stage>" and "route:<template>", first,
// before the detector's labels (ingest keeps at most 16 and counts what it
// drops). The confidence on the wire is not used: the registry declares
// the confidence of each detector (ADR-0058 decision 1). A resource.*
// signal whose route is one of the gateway's routes also names it as
// signal.api. notice_reference (E6.8, #2680), the support reference of the
// refusal the person was shown, is kept when it is one (32 lower-case hex
// characters, not the event id) and left out otherwise; ingest mints one for
// a refusal that arrives without it (reference.go).

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"slices"
	"strings"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/guardrailoutcome"
	"github.com/elitea-ng/elitea-platform/libs/go/natsconn"
)

// GatewaySignalWireVersion is the version of the wire type Main decodes.
const GatewaySignalWireVersion = 1

// GatewaySignalSubjectPrefix is the subject root of the gateway's content
// signal stream; the last token is the type with its dot as an underscore.
const GatewaySignalSubjectPrefix = natsconn.SecuritySignalSubjectPrefix

// GatewayVolumeSubjectPrefix is the subject root of the gateway's volume
// signal stream (ADR-0058 E1.20a, #2569).
const GatewayVolumeSubjectPrefix = natsconn.SecuritySignalVolumeSubjectPrefix

// GatewaySignalSubject is the subject of signalType on the content signal
// stream: where every type was published before the volume stream, and
// where a gateway that predates it still publishes resource.* during a
// rolling upgrade. The decoder accepts it for every type.
func GatewaySignalSubject(signalType string) string {
	return GatewaySignalSubjectPrefix + strings.Replace(signalType, ".", "_", 1)
}

// GatewayRoutedSubject is the subject the gateway publishes signalType on
// today (signalpub.Type.Subject): the volume stream's for resource.* and
// access.authn_*, the content stream's for every other type
// (natsconn.SecuritySignalSubjectFor, the one route table of both modules).
func GatewayRoutedSubject(signalType string) string {
	return natsconn.SecuritySignalSubjectFor(signalType)
}

// gatewaySubjectFits reports whether subject is one a signal of signalType
// may arrive on: the content stream's for every type, the volume stream's
// only for a type the route table sends there. A content.* signal on the
// volume subject is refused: a content signal is never in the volume stream.
func gatewaySubjectFits(subject, signalType string) bool {
	return subject == GatewaySignalSubject(signalType) || subject == GatewayRoutedSubject(signalType)
}

// gatewayWireStages are the stages of the wire type.
var gatewayWireStages = []string{"input", "output", "admission"}

// DecodeError is a message the drain refuses after its signature verified;
// Field names what failed, never its value.
type DecodeError struct{ Field string }

func (e *DecodeError) Error() string { return "gateway security signal not decodable: " + e.Field }

// ErrNotDecodable matches every DecodeError with errors.Is.
var ErrNotDecodable = errors.New("gateway security signal not decodable")

// Is makes errors.Is(err, ErrNotDecodable) true for every DecodeError.
func (e *DecodeError) Is(target error) bool { return target == ErrNotDecodable }

type gatewayWireDetector struct {
	Component string `json:"component"`
	Name      string `json:"name"`
	Type      string `json:"type"`
}

type gatewayWireLocator struct {
	PartIndex *int `json:"part_index"`
	Start     *int `json:"start"`
	End       *int `json:"end"`
	// Step is the step reference of the envelope that holds the finding
	// (ADR-0058 E7.5, #2685); with it the range is relative to that
	// envelope's neutralised inner text. A gateway before it sends none.
	Step string `json:"step,omitempty"`
}

type gatewayWire struct {
	V             int                     `json:"v"`
	EventID       string                  `json:"event_id"`
	Type          string                  `json:"type"`
	Disposition   string                  `json:"disposition"`
	Confidence    string                  `json:"confidence"`
	Detector      *gatewayWireDetector    `json:"detector"`
	Labels        []string                `json:"labels"`
	ProjectID     objectids.ProjectID     `json:"project_id"`
	UserID        int64                   `json:"user_id"`
	ExecutionID   string                  `json:"execution_id"`
	ApplicationID objectids.ApplicationID `json:"application_id"`
	Stage         string                  `json:"stage"`
	Route         string                  `json:"route"`
	Time          time.Time               `json:"time"`
	Origin        string                  `json:"origin"`
	Locator       *gatewayWireLocator     `json:"locator"`
	// ActorRole and Provenance are the prompt-attack fields of ADR-0058
	// E1.6b (#2647); a gateway before it sends neither.
	ActorRole  string                 `json:"actor_role,omitempty"`
	Provenance *gatewayWireProvenance `json:"provenance,omitempty"`
	// NoticeReference is the support reference of the refusal the person
	// was shown (ADR-0058 E6.8, #2680): 32 lower-case hex characters. A
	// gateway before it sends none, and ingest mints one for a refusal of a
	// notice type. It goes to security_signal_references only.
	NoticeReference string `json:"notice_reference,omitempty"`
	// Count and LastSeen are a folded refusal's (ADR-0058 E1.20b, #2653):
	// how many refusals of one type, reason and key in one second the
	// message stands for, and when the last of them was decided (Time is
	// the first). A gateway before it, and every message of one, sends
	// neither. Only a volume-stream type, and egress.host_refused (E3.5b),
	// may carry a count above 1.
	Count    int64     `json:"count,omitempty"`
	LastSeen time.Time `json:"last_seen,omitzero"`
	// ClientKey is the socket peer's client key of an edge identity
	// refusal (ADR-0058 E2.4c, #2362): an IPv4 address or an IPv6 /64. It
	// is kept on an access.* signal only (ingest digests it and keeps the
	// clear key in the side column); a gateway before it sends none.
	ClientKey string `json:"client_key,omitempty"`
}

// maxGatewayFoldCount bounds a folded message's count: far above what one
// key can be refused in one second, far below an overflow of the window's
// bigint count.
const maxGatewayFoldCount = 1 << 40

// gatewayWireProvenance is the provenance of a content.prompt_injection
// signal: envelope header values of a trusted request and the keyed digest
// the gateway made with its content digest key.
type gatewayWireProvenance struct {
	Kind           string `json:"kind"`
	Toolkit        string `json:"toolkit,omitempty"`
	DocumentID     string `json:"document_id,omitempty"`
	SourceRecordID string `json:"source_record_id,omitempty"`
	Digest         string `json:"digest,omitempty"`
	// SelfSupplied is the claim of a server content.jailbreak found only in
	// content the actor supplied (E1.18b, #2652); ingest verifies it.
	SelfSupplied bool `json:"self_supplied,omitempty"`
	// URLHost is the refused destination of an egress.host_refused (ADR-0058
	// E3.5b, #2374): the provenance of that type carries it and nothing
	// else, and has no kind on the wire; it maps to the kind egress.
	URLHost string `json:"url_host,omitempty"`
}

// GatewaySourceService is the src_endpoint.svc_name of a gateway egress
// refusal.
const GatewaySourceService = "elitea-llm-gateway"

// gatewayTypeEgressHostRefused is the only gateway type whose provenance is
// a destination (E3.5b).
const gatewayTypeEgressHostRefused = "egress.host_refused"

// The two prompt-attack types (E1.6b): the only gateway types that may
// carry origin client, an affected actor or a provenance.
const (
	gatewayTypePromptInjection = "content.prompt_injection"
	gatewayTypeJailbreak       = "content.jailbreak"
)

// gatewayOriginFits reports whether a gateway signal of signalType may
// carry origin: server always, client only for content.jailbreak (a prompt
// attack on a request a client assembled, E1.6b), client_attested only for
// content.prompt_injection (an injection in the untrusted parts of a request
// a registered desktop signed, E9.11b; its provenance is claimed, ingest.go).
func gatewayOriginFits(signalType, origin string) bool {
	return origin == OriginServer || origin == OriginClient && signalType == gatewayTypeJailbreak ||
		origin == OriginClientAttested && signalType == gatewayTypePromptInjection
}

// DecodeGatewaySignal decodes a verified message body into the ingest
// value. subject and eventID are the message's (eventID is its
// Nats-Msg-Id). A field the decoder does not know is ignored: a newer
// gateway may add optional fields (a change that is not compatible is a new
// version).
func DecodeGatewaySignal(subject, eventID string, body []byte) (Input, error) {
	bad := func(field string) (Input, error) { return Input{}, &DecodeError{Field: field} }
	var w gatewayWire
	dec := json.NewDecoder(bytes.NewReader(body))
	if err := dec.Decode(&w); err != nil {
		return bad("json")
	}
	if dec.More() {
		return bad("json")
	}
	return inputFromWire(subject, eventID, w)
}

// inputFromWire checks a decoded wire value and maps it to the ingest
// value. The reconcile routine (reconcile.go) builds the wire value of a
// stored gateway row and maps it here too, so a reconciled signal is the
// signal the stream would have carried, only later.
func inputFromWire(subject, eventID string, w gatewayWire) (Input, error) {
	bad := func(field string) (Input, error) { return Input{}, &DecodeError{Field: field} }
	switch {
	case w.V != GatewaySignalWireVersion:
		return bad("v")
	case w.EventID == "" || w.EventID != eventID:
		return bad("event_id")
	case w.Type == "" || !gatewaySubjectFits(subject, w.Type):
		return bad("subject")
	case !gatewayOriginFits(w.Type, w.Origin):
		return bad("origin")
	case !gatewayActorRoleFits(w.Type, w.ActorRole):
		return bad("actor_role")
	case w.Provenance != nil && (!gatewayProvenanceTypeFits(w) || !gatewayProvenanceFits(*w.Provenance)):
		return bad("provenance")
	case w.Time.IsZero():
		return bad("time")
	case w.ProjectID < 0 || w.UserID < 0 || w.ApplicationID < 0:
		return bad("id")
	case len(w.Labels) > maxLabels:
		return bad("labels")
	case w.Stage != "" && !slices.Contains(gatewayWireStages, w.Stage):
		return bad("stage")
	case w.Count < 0 || w.Count > maxGatewayFoldCount:
		return bad("count")
	case w.Count > 1 && natsconn.SecuritySignalStreamFor(w.Type) != natsconn.SecuritySignalVolumeStreamLabel &&
		w.Type != gatewayTypeEgressHostRefused:
		// The gateway folds the volume types only, and limits its egress
		// refusals to one message per credential, host and minute with a
		// count (E3.5b, #2374); content.* never.
		return bad("count")
	case !w.LastSeen.IsZero() && (w.Count < 2 || w.LastSeen.Before(w.Time)):
		return bad("last_seen")
	}
	in := Input{
		EventID:     w.EventID,
		Time:        w.Time,
		ProjectID:   w.ProjectID,
		ExecutionID: w.ExecutionID,
		Type:        w.Type,
		Disposition: Disposition(w.Disposition),
		Origin:      w.Origin,
		Actor:       InputActor{Type: "unknown"},
		producer:    "gateway",
	}
	if w.UserID > 0 {
		role := "subject"
		if w.ActorRole == "affected" {
			// The reader of an injection: never the source (E1.6b).
			role = "affected"
		}
		in.Actor = InputActor{Type: "user", UserID: w.UserID, Role: role}
	}
	if w.Type == gatewayTypeEgressHostRefused {
		// The gateway dialled: the OCSF src_endpoint of the Network
		// Activity form (E4.6, #2393).
		in.SourceService = GatewaySourceService
	}
	if p := w.Provenance; p != nil && w.Type == gatewayTypeEgressHostRefused {
		in.Provenance = &InputProvenance{Kind: ProvenanceKindEgress, URLHost: p.URLHost}
	} else if p != nil {
		in.Provenance = &InputProvenance{Kind: p.Kind, Toolkit: p.Toolkit, DocumentID: p.DocumentID,
			SourceRecordID: p.SourceRecordID, Digest: p.Digest}
	}
	if w.ClientKey != "" && strings.HasPrefix(w.Type, "access.") {
		// The refused peer's address (E2.4c); ingest checks its grammar and
		// keeps it in clear on access.* only. On any other type it is left
		// out: addresses appear only on access.* signals (decision 7).
		in.ClientKey = w.ClientKey
	}
	// A server jailbreak whose type rests on the author mark is a claim
	// ingest verifies against the record (author_claim.go). The reconcile
	// routine's wire value has the label and no provenance: unverifiable.
	in.authorClaim = w.Type == gatewayTypeJailbreak && w.Origin == OriginServer &&
		(selfSuppliedOnly(w.Labels) || w.Provenance != nil && w.Provenance.SelfSupplied)
	if w.ApplicationID > 0 {
		in.Target = &Target{Type: "application", ID: formatID(w.ApplicationID.Int64())}
	}
	if d := w.Detector; d != nil {
		in.Detector = &SignalDetector{Component: d.Component, Name: d.Name, Type: d.Type}
	}
	// The context labels come first, while there is room next to the
	// detector's labels; a route that does not fit the label grammar (too
	// long once prefixed) is left out rather than refusing the signal.
	room := maxLabels - len(w.Labels)
	for _, l := range []string{contextLabel("stage:", w.Stage), contextLabel("route:", routeLabel(w.Route))} {
		if l != "" && room > 0 {
			in.Labels = append(in.Labels, l)
			room--
		}
	}
	in.Labels = append(in.Labels, w.Labels...)
	// A refusal of a call names the gateway route it refused as signal.api
	// (OCSF api of API Activity; ADR-0058 E1.5, issue 2346), only when the
	// route is one of the gateway router's own (guardrailoutcome.GatewayRoutes).
	if strings.HasPrefix(w.Type, "resource.") && guardrailoutcome.IsGatewayRoute(w.Route) {
		in.API = w.Route
		in.gatewayAPI = true
	}
	in.NoticeReference = wireNoticeReference(w)
	if w.Count > 1 {
		// A folded refusal stands for Count signals: the window and the
		// rule counters move by it (weight), and the ledger row says so
		// (signal.count, first_seen, last_seen).
		last := w.LastSeen
		if last.IsZero() {
			last = w.Time
		}
		in.aggregated = &aggregate{count: w.Count, first: w.Time, last: last}
	}
	if l := w.Locator; l != nil {
		if l.PartIndex == nil || l.Start == nil || l.End == nil || *l.PartIndex < 0 || *l.Start < 0 || *l.End < *l.Start {
			return bad("locator")
		}
		if l.Step != "" && !gatewayStepRef(l.Step) {
			return bad("locator")
		}
		in.Locator = &SignalLocator{StepRef: l.Step, PartIndex: l.PartIndex, ByteStart: l.Start, ByteEnd: l.End}
	}
	return in, nil
}

// wireNoticeReference is the wire's notice reference, or "" when it is not
// one (not 32 lower-case hex characters, or the event id written as hex):
// the reference is left out, never the signal, and ingest mints another.
func wireNoticeReference(w gatewayWire) string {
	ref := w.NoticeReference
	if ref == "" || !ValidReference(ref) || ref == strings.ReplaceAll(strings.ToLower(w.EventID), "-", "") {
		return ""
	}
	return ref
}

// gatewayActorRoleFits reports whether a gateway signal of signalType may
// carry the actor role: none or subject always, affected only on
// content.prompt_injection (the reader of an injection, E1.6b).
func gatewayActorRoleFits(signalType, role string) bool {
	switch role {
	case "", "subject":
		return true
	case "affected":
		return signalType == gatewayTypePromptInjection
	}
	return false
}

// gatewayProvenanceFits checks the shape of a wire provenance: a known
// kind and, when set, a keyed digest. The header values are checked by
// ingest's grammars (a value that fails is dropped and counted).
// gatewayProvenanceTypeFits reports whether a signal may carry a
// provenance: a content.prompt_injection without the self_supplied claim, or
// a server content.jailbreak with it (E1.18b, #2652).
func gatewayProvenanceTypeFits(w gatewayWire) bool {
	if w.Provenance.URLHost != "" || w.Type == gatewayTypeEgressHostRefused {
		// A destination, on an egress refusal only, and nothing else in it.
		p := w.Provenance
		return w.Type == gatewayTypeEgressHostRefused && p.URLHost != "" && p.Kind == "" && p.Toolkit == "" &&
			p.DocumentID == "" && p.SourceRecordID == "" && p.Digest == "" && !p.SelfSupplied
	}
	switch w.Type {
	case gatewayTypePromptInjection:
		return !w.Provenance.SelfSupplied
	case gatewayTypeJailbreak:
		return w.Origin == OriginServer && w.Provenance.SelfSupplied
	}
	return false
}

// selfSuppliedOnly reports whether a prompt-attack verdict's labels say it
// was found in content the actor supplied and not in the typed turn.
func selfSuppliedOnly(labels []string) bool {
	return slices.Contains(labels, guardrailoutcome.FoundInLabel(guardrailoutcome.FoundInSelfSupplied)) &&
		!slices.Contains(labels, guardrailoutcome.FoundInLabel(guardrailoutcome.FoundInUserTurn))
}

func gatewayProvenanceFits(p gatewayWireProvenance) bool {
	if p.URLHost != "" {
		// An egress destination (gatewayProvenanceTypeFits checked the
		// rest); ingest checks the host's grammar.
		return true
	}
	return slices.Contains(provenanceKinds, p.Kind) && (p.Digest == "" || keyedShaped(p.Digest))
}

// contextLabel is prefix+value when value is set and the result is a
// label (Name), else "".
func contextLabel(prefix, value string) string {
	if value == "" {
		return ""
	}
	l, ok := Name(prefix + value)
	if !ok {
		return ""
	}
	return l
}

// routeLabel writes a route template's parameters ({id}) as :id, which the
// label grammar (Name) accepts.
func routeLabel(route string) string {
	return strings.NewReplacer("{", ":", "}", "").Replace(route)
}

// gatewaySignalSkew is the clock difference between the gateway and Main
// that the age check allows.
const gatewaySignalSkew = 5 * time.Minute

// Reasons of a decoded signal refused for its signed event time.
const (
	// AgeExpired: the event time is older than the stream's max_age plus
	// the skew; no message can wait that long in the stream, so it is a
	// replay of an old signed message.
	AgeExpired = "expired"
	// AgeFuture: the event time is more than the skew ahead of Main's clock.
	AgeFuture = "future"
)

// checkGatewaySignalAge refuses an event time outside [now - maxAge -
// skew, now + skew]; "" when it is inside.
func checkGatewaySignalAge(at, now time.Time, maxAge time.Duration) string {
	switch {
	case at.Before(now.Add(-maxAge - gatewaySignalSkew)):
		return AgeExpired
	case at.After(now.Add(gatewaySignalSkew)):
		return AgeFuture
	}
	return ""
}

// DefaultGatewaySignalMaxAge is the stream's max_age when Main is not told
// (ELITEA_SECURITY_SIGNAL_STREAM_MAX_AGE unset or not a duration): the
// ADR's 7 days, the longest the chart allows.
const DefaultGatewaySignalMaxAge = 7 * 24 * time.Hour

// ParseGatewaySignalMaxAge reads the stream's max_age as the chart renders
// it (hours, "168h"). An empty value is the default; a value that is not a
// positive duration is the default and an error that says so.
func ParseGatewaySignalMaxAge(raw string) (time.Duration, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return DefaultGatewaySignalMaxAge, nil
	}
	d, err := time.ParseDuration(raw)
	if err != nil || d <= 0 {
		return DefaultGatewaySignalMaxAge, fmt.Errorf("the security signal stream max_age %q is not a positive duration; using %s", raw, DefaultGatewaySignalMaxAge)
	}
	return d, nil
}

// gatewayStepRef reports whether s is a step reference the gateway sends:
// the envelope header rule, 1 to 128 bytes of ASCII letters, digits, _, -,
// . and : (signalpub.ParseStepRef).
func gatewayStepRef(s string) bool {
	if s == "" || len(s) > 128 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && c != '_' && c != '-' && c != '.' && c != ':' {
			return false
		}
	}
	return true
}
