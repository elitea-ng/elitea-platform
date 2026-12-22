package ocsf

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auditexport"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

// CheckpointType is the event_type of the signed chain checkpoint (ADR-0058
// decision 6). It has no signal object; its OCSF form is a Detection Finding
// at info with finding_info.types ["chain.checkpoint"].
const CheckpointType = "chain.checkpoint"

// checkpointTitle is the finding title of a checkpoint.
const checkpointTitle = "Signed checkpoint of an evidence chain"

// LinkType is the event_type of the signed re-anchor of a chain (ADR-0058
// section 6, E4.15a). Like a checkpoint it has no signal object; its OCSF
// form is a Detection Finding at info with finding_info.types
// ["chain.link"].
const LinkType = "chain.link"

// linkTitle is the finding title of a re-anchor.
const linkTitle = "Signed re-anchor of an evidence chain after a break"

// Product names the producing software in metadata.product, and the
// service of an Authentication event. They are fixed on purpose and not
// taken from the deployment's brand (ADR-0024, ADR-0052): a receiver's OCSF
// parser keys on the product, and a value that changed per brand would break
// it. The deployment is told apart by the sink, not by these names.
const (
	ProductName   = "Elitea"
	ProductVendor = "Elitea"
)

// Event is one OCSF 1.1.0 event. Only the attributes of its class are set;
// what has no OCSF attribute travels in unmapped.
type Event struct {
	ActivityID   int            `json:"activity_id"`
	ActivityName string         `json:"activity_name,omitempty"`
	CategoryUID  int            `json:"category_uid"`
	ClassUID     int            `json:"class_uid"`
	ClassName    string         `json:"class_name"`
	TypeUID      int            `json:"type_uid"`
	Time         int64          `json:"time"`
	StartTime    int64          `json:"start_time,omitempty"`
	EndTime      int64          `json:"end_time,omitempty"`
	Count        int64          `json:"count,omitempty"`
	SeverityID   int            `json:"severity_id"`
	Severity     string         `json:"severity"`
	StatusID     int            `json:"status_id,omitempty"`
	ConfidenceID int            `json:"confidence_id,omitempty"`
	Message      string         `json:"message,omitempty"`
	Metadata     Metadata       `json:"metadata"`
	FindingInfo  *FindingInfo   `json:"finding_info,omitempty"`
	User         *User          `json:"user,omitempty"`
	Service      *Service       `json:"service,omitempty"`
	Actor        *Actor         `json:"actor,omitempty"`
	Entity       *Entity        `json:"entity,omitempty"`
	Privileges   []string       `json:"privileges,omitempty"`
	API          *API           `json:"api,omitempty"`
	SrcEndpoint  *Endpoint      `json:"src_endpoint,omitempty"`
	DstEndpoint  *Endpoint      `json:"dst_endpoint,omitempty"`
	Unmapped     map[string]any `json:"unmapped,omitempty"`
}

// Metadata is the OCSF metadata object.
type Metadata struct {
	Version        string   `json:"version"`
	Product        Product  `json:"product"`
	UID            string   `json:"uid"`
	CorrelationUID string   `json:"correlation_uid,omitempty"`
	TenantUID      string   `json:"tenant_uid,omitempty"`
	Sequence       int64    `json:"sequence,omitempty"`
	Labels         []string `json:"labels,omitempty"`
}

// Product is the OCSF product object.
type Product struct {
	Name       string   `json:"name"`
	VendorName string   `json:"vendor_name"`
	Feature    *Feature `json:"feature,omitempty"`
}

// Feature is the OCSF feature object: the evidence source.
type Feature struct {
	Name string `json:"name"`
}

// FindingInfo is the OCSF finding_info object.
type FindingInfo struct {
	UID           string         `json:"uid"`
	Title         string         `json:"title"`
	Types         []string       `json:"types,omitempty"`
	RelatedEvents []RelatedEvent `json:"related_events,omitempty"`
}

// RelatedEvent is one contributing event of a derived finding.
type RelatedEvent struct {
	UID string `json:"uid"`
}

// User is the OCSF user object. For a security signal UID is the subject
// surrogate of the ledger, never a user id or an email; for an older source
// it is the envelope's actor id (the principal or the user id), and on a
// pseudonymous sink the pseudonym the identity transform gave it.
type User struct {
	UID    string `json:"uid"`
	Type   string `json:"type,omitempty"`
	TypeID int    `json:"type_id,omitempty"`
}

// Service is the OCSF service object: what a person authenticated to.
type Service struct {
	Name string `json:"name"`
}

// Actor is the OCSF actor object.
type Actor struct {
	User *User `json:"user"`
}

// API is the OCSF api object: the operation a refused call named.
type API struct {
	Operation string `json:"operation"`
}

// Endpoint is the OCSF network endpoint object: the calling workload of an
// internal call or the caller's address (src_endpoint), and the refused
// destination of an egress refusal (dst_endpoint).
type Endpoint struct {
	// UID is the workload identity of the caller of a security audit
	// event (its SPIFFE id).
	UID      string `json:"uid,omitempty"`
	SvcName  string `json:"svc_name,omitempty"`
	Hostname string `json:"hostname,omitempty"`
	Port     int    `json:"port,omitempty"`
	// IP is the caller's address, truncated to /24 or /48 unless the
	// platform administrator switched full addresses on (ADR-0058 E7.4).
	// It is always a bare address (the OCSF ip type): for a prefix it is
	// the network address, and the prefix itself is in
	// unmapped.src_endpoint.prefix.
	IP string `json:"ip,omitempty"`
	// prefix is the exported prefix (203.0.113.0/24) when the address is
	// one; Map writes it to unmapped.
	prefix string
}

// Entity is the OCSF managed entity object.
type Entity struct {
	Name string `json:"name"`
	Type string `json:"type"`
}

// ErrNotASignal refuses an envelope that is none of a security signal, a
// chain checkpoint or re-anchor and an event of the three older sources.
var ErrNotASignal = errors.New("ocsf: the event is not a security signal")

// ErrNoEventID refuses an envelope with no event_id: the uid of every OCSF
// event, which the mapper never invents.
var ErrNoEventID = errors.New("ocsf: the event has no event id")

var severityIDs = map[string]struct {
	id      int
	caption string
}{
	"info": {1, "Informational"}, "low": {2, "Low"}, "medium": {3, "Medium"},
	"high": {4, "High"}, "critical": {5, "Critical"},
}

var confidenceIDs = map[string]int{"low": 1, "medium": 2, "high": 3}

// The status of a Detection Finding (New) and of the other classes.
const (
	findingStatusNew = 1
	statusSuccess    = 1
	statusFailure    = 2
	// activityOther is the API Activity activity of a refused call: none of
	// Create, Read, Update or Delete is true of it.
	activityOther = 99
)

// Map is the OCSF form of one envelope, with the titles of reg (nil for
// the platform registry). A security signal gets the class of its type, or
// a Detection Finding when a required attribute of that class has no true
// value; a chain checkpoint is a Detection Finding at info. A type reg does
// not know, or the class table does not cover, is a Detection Finding
// titled by its type. An event of the three older sources (security_audit,
// admin_audit, run_step) gets the class its stored ocsf field names, under
// the same rule (mapOlder). An error is an envelope of another source, or
// with no event id, or a time, severity or window that does not parse.
func Map(e auditexport.Event, reg *securitysignal.Registry) (Event, error) {
	if reg == nil {
		reg = securitysignal.Builtin()
	}
	if e.EventID == "" {
		return Event{}, ErrNoEventID
	}
	at, err := millis(e.Time)
	if err != nil {
		return Event{}, fmt.Errorf("ocsf: event %s: time: %w", e.EventID, err)
	}
	if e.EventType == CheckpointType && e.Signal == nil {
		out := base(e, at, "info")
		finding(&out, e.EventID, checkpointTitle, CheckpointType)
		return out, nil
	}
	if e.EventType == LinkType && e.Signal == nil {
		out := base(e, at, "info")
		finding(&out, e.EventID, linkTitle, LinkType)
		return out, nil
	}
	switch e.Source {
	case auditexport.SourceSecurityAudit, auditexport.SourceAdminAudit, auditexport.SourceRunStep:
		return mapOlder(e, at), nil
	}
	if e.Source != auditexport.SourceSecuritySignal || e.Signal == nil {
		return Event{}, fmt.Errorf("%w: source %q", ErrNotASignal, e.Source)
	}
	s := e.Signal
	// A type this registry does not know (a newer producer during a rolling
	// upgrade) or that the class table does not cover is still exported, as
	// a Detection Finding titled by its type: the export never fails or
	// drops a row for a type, and the type is a true title.
	typ, known := reg.Lookup(s.Type)
	if !known {
		typ = securitysignal.Type{Name: s.Type, Title: s.Type}
	}
	if _, ok := severityIDs[s.Severity]; !ok {
		return Event{}, fmt.Errorf("ocsf: event %s: severity %q", e.EventID, s.Severity)
	}
	first, err := optionalMillis(s.FirstSeen)
	if err != nil {
		return Event{}, fmt.Errorf("ocsf: event %s: first_seen: %w", e.EventID, err)
	}
	last, err := optionalMillis(s.LastSeen)
	if err != nil {
		return Event{}, fmt.Errorf("ocsf: event %s: last_seen: %w", e.EventID, err)
	}
	class, ok := ClassFor(s.Type)
	if !ok || !known {
		class = ClassDetectionFinding
	}
	start := func() Event {
		out := base(e, at, s.Severity)
		out.Message, out.Metadata.Labels = typ.Title, s.Labels
		out.StartTime, out.EndTime = first, last
		if s.Count > 0 {
			out.Count = s.Count
		}
		return out
	}
	if class != ClassDetectionFinding {
		if out := start(); fill(&out, class, e) {
			return out, nil
		}
	}
	// A Detection Finding by the table, or by the rule for an absent
	// required attribute: the signal's own type in finding_info.types.
	out := start()
	finding(&out, e.EventID, typ.Title, s.Type)
	if confidence, ok := confidenceIDs[s.Confidence]; ok {
		out.ConfidenceID = confidence
	}
	if typ.Category() == securitysignal.DerivedCategory {
		for _, id := range s.Folded {
			out.FindingInfo.RelatedEvents = append(out.FindingInfo.RelatedEvents, RelatedEvent{UID: id})
		}
	}
	if s.Type == securitysignal.TypeUserRestricted {
		// A response names the signal that caused it (taxonomy 1.20.0).
		for _, l := range s.Labels {
			if id, ok := strings.CutPrefix(l, securitysignal.LabelRelatedEvent); ok && id != "" {
				out.FindingInfo.RelatedEvents = append(out.FindingInfo.RelatedEvents, RelatedEvent{UID: id})
			}
		}
	}
	return out, nil
}

// base is what every event has: the version, the product, the event id, the
// time, the severity and the envelope fields with no OCSF attribute.
func base(e auditexport.Event, at int64, severity string) Event {
	sev := severityIDs[severity]
	out := Event{
		Time: at, SeverityID: sev.id, Severity: sev.caption,
		Metadata: Metadata{
			Version: securitysignal.OCSFVersion,
			Product: Product{Name: ProductName, VendorName: ProductVendor, Feature: &Feature{Name: string(e.Source)}},
			UID:     e.EventID,
		},
		Unmapped: unmapped(e),
	}
	if e.Correlation != nil {
		out.Metadata.CorrelationUID = e.Correlation.TraceID
	}
	if p := e.Tenant.ProjectID; p != nil && *p > 0 {
		out.Metadata.TenantUID = fmt.Sprint(*p)
	}
	if e.Chain != nil && e.Chain.Sequence > 0 {
		out.Metadata.Sequence = e.Chain.Sequence
	}
	return out
}

// finding makes out a Detection Finding (activity Create, status New).
func finding(out *Event, eventID, title, signalType string) {
	setClass(out, ClassDetectionFinding, 1, "")
	out.StatusID = findingStatusNew
	out.FindingInfo = &FindingInfo{UID: eventID, Title: title, Types: []string{signalType}}
}

func setClass(out *Event, class, activity int, activityName string) {
	c := Classes[class]
	out.ClassUID, out.ClassName, out.CategoryUID = c.UID, c.Name, c.CategoryUID
	out.ActivityID, out.ActivityName = activity, activityName
	out.TypeUID = class*100 + activity
}

// fill sets the class and its required attributes from the envelope, and
// reports false when one has no true value.
func fill(out *Event, class int, e auditexport.Event) bool {
	s := e.Signal
	switch class {
	case ClassAuthentication:
		// The account the attempt was for: the actor when the person
		// authenticated and was refused, else the affected account a failed
		// sign-in named (target {type user}): OCSF's user is the account to
		// authenticate, not necessarily who acted.
		user := personActor(e.Actor)
		if user == nil && e.Target != nil && e.Target.Type == "user" && e.Target.ID != "" {
			user = &User{UID: e.Target.ID}
		}
		if user == nil {
			return false
		}
		setClass(out, class, 1, "") // Logon
		out.User = user
		// Authentication needs a service or a destination (an at_least_one
		// constraint of the class): the platform the person signed in to.
		out.Service = &Service{Name: ProductName}
		// Every Authentication type but the Form sign-in of an administrator
		// records an attempt that failed or was refused.
		out.StatusID = statusFailure
		if s.Type == securitysignal.TypeAdminLocalSignin {
			out.StatusID = statusSuccess
		}
	case ClassAuthorizeSession:
		// The person who authorized the client, and the scopes they gave it
		// as the privileges (just_one of privileges and group in the class).
		// Without a person or a scope it is a Detection Finding.
		user := personActor(e.Actor)
		scopes := labelValues(s.Labels, securitysignal.LabelScope)
		if user == nil || len(scopes) == 0 {
			return false
		}
		setClass(out, class, 1, "") // Assign Privileges
		out.User = user
		out.Privileges = scopes
		out.StatusID = statusSuccess
	case ClassUserAccessManagement:
		roles := labelValues(s.Labels, securitysignal.LabelRole)
		if e.Target == nil || e.Target.Type != "user" || e.Target.ID == "" || len(roles) == 0 {
			return false
		}
		setClass(out, class, 1, "") // Assign Privileges
		out.User = &User{UID: e.Target.ID}
		out.Privileges = roles
		out.StatusID = statusSuccess
	case ClassEntityManagement:
		// The entity is one role. A change that touched several (a role
		// assignment that adds one role and removes another) has no single
		// true entity: it is a Detection Finding.
		roles := labelValues(s.Labels, securitysignal.LabelRole)
		if len(roles) != 1 {
			return false
		}
		activity := 3 // Update
		switch firstLabel(s.Labels, securitysignal.LabelKind) {
		case "role_created":
			activity = 1
		case "role_deleted":
			activity = 4
		}
		setClass(out, class, activity, "")
		out.Entity = &Entity{Name: roles[0], Type: "role"}
		out.StatusID = statusSuccess
	case ClassAPIActivity:
		// The principal, the operation and where the call came from: the
		// calling workload of an internal call, and the caller's address of
		// a call from outside (ClientAddress, in the form the address
		// truncation setting gave it, ADR-0058 E7.4). Only an access.*
		// signal carries an address. Without either it is a Detection
		// Finding.
		user := personActor(e.Actor)
		endpoint := apiSourceEndpoint(s)
		if user == nil || s.API == "" || endpoint == nil {
			return false
		}
		activityName, status := "Refuse", statusFailure
		if s.Disposition == string(securitysignal.DispositionObserved) {
			// A step the platform let through (a critical apply).
			activityName, status = "Apply", statusSuccess
		}
		setClass(out, class, activityOther, activityName)
		out.Actor = &Actor{User: user}
		out.API = &API{Operation: s.API}
		out.SrcEndpoint = endpoint
		if endpoint.prefix != "" {
			if out.Unmapped == nil {
				out.Unmapped = map[string]any{}
			}
			out.Unmapped["src_endpoint"] = map[string]any{"prefix": endpoint.prefix}
		}
		out.StatusID = status
	case ClassNetworkActivity:
		// The refused destination and the workload that dialled. A refusal
		// that named no destination (an invalid run token before any host
		// was asked for), or whose producer named no workload, is a
		// Detection Finding.
		dst := egressDestination(s)
		if dst == nil || s.SrcEndpoint == nil || s.SrcEndpoint.SvcName == "" {
			return false
		}
		setClass(out, class, 5, "") // Refuse
		out.DstEndpoint = dst
		out.SrcEndpoint = &Endpoint{SvcName: s.SrcEndpoint.SvcName}
		out.StatusID = statusFailure
	default:
		return false
	}
	return true
}

// hostnameRe is the OCSF hostname_t grammar.
var hostnameRe = regexp.MustCompile(`^(([a-zA-Z0-9]|[a-zA-Z0-9][a-zA-Z0-9\-]*[a-zA-Z0-9])\.)*([A-Za-z0-9]|[A-Za-z0-9][A-Za-z0-9\-]*[A-Za-z0-9])$`)

// placeholderHosts are host names that stand for no destination; such a
// refusal is a Detection Finding, not Network Activity with an invented
// dst_endpoint. ocsftest.Placeholders is the test-side list of the rule.
var placeholderHosts = []string{"unknown", "na", "n-a", "none", "null", "nil", "0", "placeholder", "unset", "undefined"}

func placeholderHost(host string) bool {
	return slices.Contains(placeholderHosts, strings.ToLower(host))
}

// egressDestination is the dst_endpoint of an egress refusal: the refused
// host[:port] of provenance {kind egress} (Main, the egress proxy, the
// gateway), else the host: and port: labels (the worker); nil when it
// names no host, or a host that is neither an address nor a hostname.
func egressDestination(s *auditexport.Signal) *Endpoint {
	host, port := "", ""
	if p := s.Provenance; p != nil && p.Kind == securitysignal.ProvenanceKindEgress && p.URLHost != "" {
		host = p.URLHost
		if h, pt, err := net.SplitHostPort(p.URLHost); err == nil {
			host, port = h, pt
		}
		host = strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
	} else {
		host, port = firstLabel(s.Labels, securitysignal.LabelHost), firstLabel(s.Labels, securitysignal.LabelPort)
	}
	var ep Endpoint
	if a, err := netip.ParseAddr(host); err == nil {
		if a.IsUnspecified() {
			return nil // 0.0.0.0 or :: names no destination
		}
		ep.IP = a.String()
	} else if hostnameRe.MatchString(host) && !placeholderHost(host) {
		ep.Hostname = host
	} else {
		return nil
	}
	if n, err := strconv.Atoi(port); err == nil && n > 0 && n <= 65535 {
		ep.Port = n
	}
	return &ep
}

// apiSourceEndpoint is the src_endpoint of an API Activity: the calling
// workload's service name and, for an access.* signal only, the exported
// client address; nil when it has neither.
func apiSourceEndpoint(s *auditexport.Signal) *Endpoint {
	var ep Endpoint
	if s.SrcEndpoint != nil {
		ep.SvcName = s.SrcEndpoint.SvcName
	}
	if strings.HasPrefix(s.Type, "access.") {
		ep.IP, ep.prefix = endpointIP(s.ClientAddress)
	}
	if ep.SvcName == "" && ep.IP == "" {
		return nil
	}
	return &ep
}

// endpointIP splits an exported address into the bare address OCSF ip
// takes and, for a prefix, the prefix text. An address that parses as
// neither gives nothing, so the field is never filled with a value a strict
// OCSF validator would refuse.
func endpointIP(exported string) (ip, prefix string) {
	if exported == "" {
		return "", ""
	}
	if strings.Contains(exported, "/") {
		p, err := netip.ParsePrefix(exported)
		if err != nil {
			return "", ""
		}
		p = p.Masked()
		return p.Addr().String(), p.String()
	}
	a, err := netip.ParseAddr(exported)
	if err != nil {
		return "", ""
	}
	return a.String(), ""
}

// personActor is the actor as an OCSF user when it names a person. In the
// ledger both "user" and "principal" are person types, whose id is always a
// subject surrogate the subjects table issued (securitysignal.Actor; Append
// refuses any other id), so the uid is never a clear id and never a
// service; an agent, the system and an unknown actor are not a person.
func personActor(a auditexport.Actor) *User {
	if (a.Type != "user" && a.Type != "principal") || a.ID == "" || a.ID == "unknown" {
		return nil
	}
	return &User{UID: a.ID}
}

// labelValues are the values of the labels with prefix, in label order.
func labelValues(labels []string, prefix string) []string {
	var out []string
	for _, label := range labels {
		if v, ok := strings.CutPrefix(label, prefix); ok && v != "" {
			out = append(out, v)
		}
	}
	return out
}

func firstLabel(labels []string, prefix string) string {
	if values := labelValues(labels, prefix); len(values) > 0 {
		return values[0]
	}
	return ""
}

// unmapped holds the envelope fields with no OCSF attribute, as the
// envelope has them, so nothing of the evidence is lost.
func unmapped(e auditexport.Event) map[string]any {
	out := map[string]any{"source": string(e.Source), "event_type": e.EventType, "actor": e.Actor, "tenant": e.Tenant}
	if e.Signal != nil {
		out["signal"] = e.Signal
	}
	if e.Target != nil {
		out["target"] = e.Target
	}
	if e.Correlation != nil {
		out["correlation"] = e.Correlation
	}
	if e.Chain != nil {
		out["chain"] = e.Chain
	}
	if e.DeliverySeq != nil {
		out["delivery_seq"] = *e.DeliverySeq
	}
	if e.Details != nil {
		out["details"] = e.Details
	}
	return out
}

func millis(s string) (int64, error) {
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return 0, err
	}
	return t.UnixMilli(), nil
}

func optionalMillis(s string) (int64, error) {
	if s == "" {
		return 0, nil
	}
	return millis(s)
}
