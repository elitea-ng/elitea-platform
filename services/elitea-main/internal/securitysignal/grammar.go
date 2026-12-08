package securitysignal

// Field grammars (ADR-0058 decision 7, "Strings that an outsider chooses";
// story E0.4b, issue #2628).
//
// A few signal fields come from a caller or from an injected agent: a URL
// host, a toolkit or MCP server name, a label, an account identifier. They
// later reach CEF, syslog and HEC lines, where a value that carries a field
// separator or a line break could add a field or a record. Ingest checks
// every such field against its grammar before the ledger, in this order:
// validate, drop the value that fails, count the drop by field, store the
// signal without it. One failing optional string never rejects a signal:
// the detection is worth more than the string. A value that fails is never
// echoed: logs, errors and counter labels carry the field name and a reason
// code only.
//
// The grammars are exported so that the producer stories that add their own
// fields (the route template of E2.6, the blocked host and the directive of
// E9.9a, the egress host) validate them the same way.

import (
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"golang.org/x/net/idna"
	"golang.org/x/text/unicode/norm"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/excerpt/mask"
)

// Fields whose values ingest validates; the bounded label set of the
// field-drop counter.
const (
	FieldURLHost        = "provenance.url_host"
	FieldToolkit        = "provenance.toolkit"
	FieldMCPServer      = "provenance.mcp_server"
	FieldDocumentID     = "provenance.document_id"
	FieldSourceRecordID = "provenance.source_record_id"
	FieldLabels         = "labels"
	FieldStepRef        = "locator.step_ref"
	FieldEvidenceRef    = "evidence.ref"
	FieldTargetType     = "target.type"
	FieldTargetID       = "target.id"
	FieldTargetRelease  = "target.release_id"
	FieldTraceID        = "correlation.trace_id"
	FieldAccount        = "account"
	FieldAPI            = "api"
	FieldSourceService  = "src_endpoint.svc_name"
	FieldExecutionID    = "correlation.execution_id"
	FieldActorID        = "actor.id"
	FieldClientKey      = "client_key"
)

// Reasons of a dropped value.
const (
	// DropGrammar: the value does not match its field's grammar.
	DropGrammar = "grammar"
	// DropTooMany: a label past the sixteenth.
	DropTooMany = "too_many"
	// DropNoMatch: an account identifier that matched no account.
	DropNoMatch = "no_match"
	// DropLookupFailed: the account or author lookup failed; the signal is
	// kept without the account or the author.
	DropLookupFailed = "lookup_failed"
	// DropUntrustedOrigin: an account identifier on a signal a client
	// reported; a client never names the person a signal is about.
	DropUntrustedOrigin = "untrusted_origin"
)

// FieldDrop is one value ingest dropped: the field and the reason, never the
// value.
type FieldDrop struct {
	Field  string
	Reason string
}

// Bounds of the grammars.
const (
	maxHostBytes      = 253
	maxHostLabelBytes = 63
	maxNameBytes      = 128
	maxAccountBytes   = 320
	maxRouteBytes     = 512
)

// Host checks a host name or an IP literal, with no port: RFC 1123 labels
// (ASCII letters, digits and inner hyphens, 1 to 63 bytes each, at most 253
// bytes in all, a top label that is not all digits; the underscore of
// internal service names such as my_service is accepted too) or an IPv4 or
// IPv6 address (an IPv6 address bare or in brackets, no zone). One trailing
// dot is accepted and removed. An internationalised name is kept only in its
// ASCII form, so it is stored and exported as xn-- and never as a Unicode
// look-alike: a Unicode label is refused, an xn-- label must be valid
// Punycode, and a label whose Unicode form mixes Latin, Cyrillic or Greek
// letters (a look-alike of a Latin name) is refused. The result is lower
// case, an address in its canonical form.
func Host(s string) (string, bool) {
	if s == "" || len(s) > maxHostBytes+1 {
		return "", false
	}
	if strings.HasPrefix(s, "[") {
		if !strings.HasSuffix(s, "]") {
			return "", false
		}
		addr, err := netip.ParseAddr(s[1 : len(s)-1])
		if err != nil || !addr.Is6() || addr.Zone() != "" {
			return "", false
		}
		return addr.String(), true
	}
	if addr, err := netip.ParseAddr(s); err == nil {
		if addr.Zone() != "" {
			return "", false
		}
		return addr.String(), true
	}
	s = strings.TrimSuffix(s, ".")
	if s == "" || len(s) > maxHostBytes {
		return "", false
	}
	labels := strings.Split(s, ".")
	for _, l := range labels {
		if !hostLabel(l) {
			return "", false
		}
	}
	if allDigits(labels[len(labels)-1]) {
		// "1.2.3" or "010.1.1.1" is no address and no name; a resolver
		// could read it as either.
		return "", false
	}
	return strings.ToLower(s), true
}

// URLHost checks the host of a URL: a Host, optionally with a port 1 to
// 65535. An IPv6 address with a port must be in brackets.
func URLHost(s string) (string, bool) {
	if s == "" || len(s) > maxHostBytes+7 {
		return "", false
	}
	host, port := s, ""
	if strings.HasPrefix(s, "[") {
		end := strings.IndexByte(s, ']')
		if end < 0 {
			return "", false
		}
		host, port = s[:end+1], s[end+1:]
		if port != "" && !strings.HasPrefix(port, ":") {
			return "", false
		}
		port = strings.TrimPrefix(port, ":")
		if port == "" && strings.HasSuffix(s, ":") {
			return "", false
		}
	} else if i := strings.LastIndexByte(s, ':'); i >= 0 {
		if strings.Count(s, ":") > 1 {
			// A bare IPv6 address, which has no port; written in brackets,
			// as in a URL.
			h, ok := Host(s)
			if !ok || !strings.Contains(h, ":") {
				return "", false
			}
			return "[" + h + "]", true
		}
		host, port = s[:i], s[i+1:]
		if port == "" {
			return "", false
		}
	}
	h, ok := Host(host)
	if !ok {
		return "", false
	}
	if port == "" {
		if strings.Contains(h, ":") {
			return "[" + h + "]", true
		}
		return h, true
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 || !allDigits(port) || port[0] == '0' {
		return "", false
	}
	if strings.Contains(h, ":") {
		h = "[" + h + "]"
	}
	return h + ":" + port, true
}

func hostLabel(l string) bool {
	if l == "" || len(l) > maxHostLabelBytes || l[0] == '-' || l[len(l)-1] == '-' {
		return false
	}
	for i := range len(l) {
		c := l[i]
		if !asciiAlnum(c) && c != '-' && c != '_' {
			return false
		}
	}
	if len(l) >= 4 && strings.EqualFold(l[:4], "xn--") {
		u, err := idna.Punycode.ToUnicode(strings.ToLower(l))
		if err != nil || u == "" || u == strings.ToLower(l) || confusableMix(u) {
			return false
		}
		for _, r := range u {
			if !unicode.IsLetter(r) && !unicode.IsDigit(r) && !unicode.IsMark(r) && r != '-' {
				return false
			}
		}
	}
	return true
}

// confusableMix reports letters of more than one of the scripts whose
// letters look alike (Latin, Cyrillic, Greek): "gіthub" with a Cyrillic i.
func confusableMix(s string) bool {
	seen := 0
	for _, table := range []*unicode.RangeTable{unicode.Latin, unicode.Cyrillic, unicode.Greek} {
		for _, r := range s {
			if unicode.Is(table, r) {
				seen++
				break
			}
		}
	}
	return seen > 1
}

// invisibleLetters are letters that render as blank.
var invisibleLetters = []rune{0x115F, 0x1160, 0x3164, 0xFFA0, 0x2800}

// maxMarkRun bounds the combining marks on one base character.
const maxMarkRun = 3

func allDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// Name checks a display name: a toolkit, an MCP server, a label, a document
// name. 1 to 128 bytes of valid UTF-8 in NFC form (the result is
// normalised); it starts with a letter or a digit; letters, digits and
// combining marks of any script (at most three marks on one character),
// inner spaces and the punctuation _ - . : / ( ) # +. No control character,
// no format character (a bidirectional override, a zero-width space), no
// letter that renders as blank (the Hangul fillers), no mix of Latin,
// Cyrillic and Greek letters (a look-alike of another name), and none of the
// separators of an export line (| = \ " ' < > @ and line breaks).
func Name(s string) (string, bool) {
	if s == "" || !utf8.ValidString(s) {
		return "", false
	}
	s = norm.NFC.String(s)
	if len(s) > maxNameBytes {
		return "", false
	}
	first, _ := utf8.DecodeRuneInString(s)
	if !unicode.IsLetter(first) && !unicode.IsDigit(first) || s[len(s)-1] == ' ' {
		return "", false
	}
	marks := 0
	for _, r := range s {
		if unicode.IsMark(r) {
			if marks++; marks > maxMarkRun {
				return "", false
			}
			continue
		}
		marks = 0
		switch {
		case slices.Contains(invisibleLetters, r):
			return "", false
		case unicode.IsLetter(r), unicode.IsDigit(r):
		case r == ' ', strings.ContainsRune("_-.:/()#+", r):
		default:
			return "", false
		}
	}
	if confusableMix(s) {
		return "", false
	}
	return s, true
}

// ID checks an opaque reference (a document id, a step reference, a target
// id): 1 to max bytes of ASCII letters, digits and _ . : / ~ + -, starting
// with a letter or a digit. No "@": an id is never an email.
func ID(s string, max int) (string, bool) {
	if s == "" || len(s) > max || !asciiAlnum(s[0]) {
		return "", false
	}
	for i := range len(s) {
		c := s[i]
		if !asciiAlnum(c) && !strings.ContainsRune("_.:/~+-", rune(c)) {
			return "", false
		}
	}
	return s, true
}

// maxBundleIDBytes bounds an app's bundle id (Apple allows 155 characters).
const maxBundleIDBytes = 155

// BundleID checks an app's bundle id (a desktop computer step, ADR-0058
// E9.8b): a reverse-DNS name of 2 to 16 dot-separated segments, each 1 to
// 63 bytes of ASCII letters, digits, hyphens and underscores (macOS apps and
// Windows package families both use them), starting with a letter or a
// digit, at most 155 bytes in all. No path, space or other separator: a
// value that is not this shape (a file path, a window title, a Windows
// application user model id with its `!`) is dropped. The result is lower
// case (bundle ids compare case-insensitively).
func BundleID(s string) (string, bool) {
	if len(s) < 3 || len(s) > maxBundleIDBytes {
		return "", false
	}
	segments := strings.Split(s, ".")
	if len(segments) < 2 || len(segments) > 16 {
		return "", false
	}
	for _, segment := range segments {
		if segment == "" || len(segment) > 63 || !asciiAlnum(segment[0]) {
			return "", false
		}
		for i := range len(segment) {
			if c := segment[i]; !asciiAlnum(c) && c != '-' && c != '_' {
				return "", false
			}
		}
	}
	return strings.ToLower(s), true
}

func isHex(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F'
}

func asciiAlnum(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

// TraceID checks a W3C trace id: 32 hexadecimal digits, not all zero. The
// result is lower case.
func TraceID(s string) (string, bool) {
	if len(s) != 32 {
		return "", false
	}
	zero := true
	for i := range len(s) {
		c := s[i]
		if !isHex(c) {
			return "", false
		}
		if c != '0' {
			zero = false
		}
	}
	if zero {
		return "", false
	}
	return strings.ToLower(s), true
}

// RecordID checks the source record id of an envelope header: the decimal
// row id of a tenant record (a serial column), 1 to 2147483647, no sign and
// no leading zero.
func RecordID(s string) (int64, bool) {
	if s == "" || len(s) > 10 || !allDigits(s) || s[0] == '0' {
		return 0, false
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n < 1 || n > 1<<31-1 {
		return 0, false
	}
	return n, true
}

// SourceRecord is the source record of an envelope header, in one of its
// two forms: ID, the decimal row id of a tenant record (a skill version),
// or UUID, the canonical lower-case uuid of a message group (the record
// Main marks on an attachment or a participant's message; ADR-0058 E1.18b,
// #2652). Exactly one is set.
type SourceRecord struct {
	ID   int64
	UUID string
}

// ParseSourceRecord checks a source record id: a decimal row id (RecordID)
// or a canonical lower-case uuid (8-4-4-4-12 hex digits, no braces, no urn,
// no upper case). The gateway's grammar is the same (signalpub.RecordID).
func ParseSourceRecord(s string) (SourceRecord, bool) {
	if n, ok := RecordID(s); ok {
		return SourceRecord{ID: n}, true
	}
	if canonicalUUID(s) {
		return SourceRecord{UUID: s}, true
	}
	return SourceRecord{}, false
}

// canonicalUUID reports the canonical lower-case text form of a uuid.
func canonicalUUID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i := 0; i < len(s); i++ {
		switch i {
		case 8, 13, 18, 23:
			if s[i] != '-' {
				return false
			}
		default:
			if c := s[i]; (c < '0' || c > '9') && (c < 'a' || c > 'f') {
				return false
			}
		}
	}
	return true
}

// AccountIdentifier checks the identifier a sign-in attempt named, before
// the account lookup: 1 to 320 bytes of valid UTF-8 with no control or
// format character and no space. Passing the grammar keeps nothing: only an
// identifier that matched an existing account is kept, as that account's
// surrogate.
func AccountIdentifier(s string) (string, bool) {
	if s == "" || len(s) > maxAccountBytes || !utf8.ValidString(s) {
		return "", false
	}
	for _, r := range s {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || unicode.IsSpace(r) {
			return "", false
		}
	}
	return s, true
}

// Enum reports whether s is one of the allowed values: a value of the
// registry or of the envelope schema's enumeration.
func Enum[T ~string](s T, allowed []T) bool { return slices.Contains(allowed, s) }

// RouteTable is the set of route templates of a router: the only values a
// route field may hold. Build it once at start-up from the router Main
// serves.
type RouteTable struct{ patterns map[string]struct{} }

// NewRouteTable walks the router with chi.Walk and keeps every pattern in
// the form chi's RoutePattern reports for a matched request.
func NewRouteTable(r chi.Routes) (*RouteTable, error) {
	t := &RouteTable{patterns: map[string]struct{}{}}
	err := chi.Walk(r, func(_ string, pattern string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		t.patterns[routeForm(pattern)] = struct{}{}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return t, nil
}

// Template returns the route template when it is one of the router's
// patterns. A raw path ("/api/v2/conversations/42") is not a template and
// fails.
func (t *RouteTable) Template(s string) (string, bool) {
	if t == nil || s == "" || len(s) > maxRouteBytes || !strings.HasPrefix(s, "/") {
		return "", false
	}
	form := routeForm(s)
	if _, ok := t.patterns[form]; !ok {
		return "", false
	}
	return form, true
}

// Len is the number of templates.
func (t *RouteTable) Len() int {
	if t == nil {
		return 0
	}
	return len(t.patterns)
}

// maxAPIBytes is the length of signal.api (the envelope schema's maxLength).
const maxAPIBytes = 128

// routeOf answers a route-template signal.api: the template when the
// router's table holds it, else a drop. An api that does not start with "/"
// is an operation name, for sanitize's Name grammar: ("", nil).
func (i *Ingester) routeOf(api string) (string, []FieldDrop) {
	if !strings.HasPrefix(api, "/") {
		return "", nil
	}
	if t, ok := i.routes.Load().Template(api); ok && len(t) <= maxAPIBytes {
		return t, nil
	}
	return "", []FieldDrop{{Field: FieldAPI, Reason: DropGrammar}}
}

// RouteShaped reports the shape of a route template as the ledger stores it
// in signal.api: a leading "/", at most maxAPIBytes, and only the bytes a
// chi pattern of this router uses (letters, digits, "_-./:*{}").
func RouteShaped(s string) bool {
	if !strings.HasPrefix(s, "/") || len(s) > maxAPIBytes {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case strings.IndexByte("_-./:*{}", c) >= 0:
		default:
			return false
		}
	}
	return true
}

// routeForm is chi's RoutePattern normal form: "/*/" collapsed, a trailing
// slash removed (chi v5 context.go).
func routeForm(p string) string {
	for strings.Contains(p, "/*/") {
		p = strings.ReplaceAll(p, "/*/", "/")
	}
	if p != "/" {
		p = strings.TrimSuffix(p, "//")
		p = strings.TrimSuffix(p, "/")
	}
	return p
}

// keptValue wraps a grammar: a value that passes it is still refused when
// it holds a finding of the platform secret rules (mask.ContainsSecret, the
// rule set of the excerpt masker and the gateway's secrets detector). A
// signal never carries a secret (ADR-0058 section 7): such a value is
// dropped whole and counted as a grammar drop, never partly masked.
func keptValue(grammar func(string) (string, bool)) func(string) (string, bool) {
	return func(s string) (string, bool) {
		norm, ok := grammar(s)
		if !ok || mask.ContainsSecret(norm) {
			return "", false
		}
		return norm, true
	}
}

// sanitize applies the grammars to the producer's string fields. It returns
// the input with every failing value removed and the drops, in field order.
func sanitize(in Input) (Input, []FieldDrop) {
	var drops []FieldDrop
	drop := func(field, reason string) { drops = append(drops, FieldDrop{Field: field, Reason: reason}) }
	check := func(field string, v *string, grammar func(string) (string, bool)) {
		if *v == "" {
			return
		}
		// Every kept value must also hold no credential (keptValue): the
		// grammars admit a sentence of letters, digits and spaces, which
		// can carry a key.
		if norm, ok := keptValue(grammar)(*v); ok {
			*v = norm
			return
		}
		*v = ""
		drop(field, DropGrammar)
	}
	idOf := func(max int) func(string) (string, bool) {
		return func(s string) (string, bool) { return ID(s, max) }
	}
	if p := in.Provenance; p != nil {
		c := *p
		check(FieldURLHost, &c.URLHost, URLHost)
		check(FieldToolkit, &c.Toolkit, Name)
		check(FieldMCPServer, &c.MCPServer, Name)
		check(FieldDocumentID, &c.DocumentID, Name)
		if c.SourceRecordID != "" {
			if _, ok := ParseSourceRecord(c.SourceRecordID); !ok {
				c.SourceRecordID = ""
				drop(FieldSourceRecordID, DropGrammar)
			}
		}
		in.Provenance = &c
	}
	if len(in.Labels) > 0 {
		kept := make([]string, 0, len(in.Labels))
		for _, l := range in.Labels {
			norm, ok := keptValue(Name)(l)
			switch {
			case !ok:
				drop(FieldLabels, DropGrammar)
			case len(kept) == maxLabels:
				drop(FieldLabels, DropTooMany)
			default:
				kept = append(kept, norm)
			}
		}
		if len(kept) == 0 {
			kept = nil
		}
		in.Labels = kept
	}
	if l := in.Locator; l != nil {
		c := *l
		check(FieldStepRef, &c.StepRef, idOf(256))
		in.Locator = &c
	}
	if ev := in.Evidence; ev != nil {
		c := *ev
		check(FieldEvidenceRef, &c.Ref, idOf(512))
		in.Evidence = &c
	}
	if tg := in.Target; tg != nil {
		// A target is its type and id together: when either fails the whole
		// target is dropped (one drop), so no id is kept with no type or a
		// type with no id. A failing release alone is dropped by itself.
		c := *tg
		if _, ok := keptValue(idOf(64))(c.Type); c.Type != "" && !ok {
			in.Target = nil
			drop(FieldTargetType, DropGrammar)
		} else if _, ok := keptValue(idOf(128))(c.ID); c.ID != "" && !ok {
			in.Target = nil
			drop(FieldTargetID, DropGrammar)
		} else {
			check(FieldTargetRelease, &c.ReleaseID, idOf(128))
			in.Target = &c
		}
	}
	check(FieldTraceID, &in.TraceID, TraceID)
	check(FieldAPI, &in.API, Name)
	if in.SourceService != "" && !slices.Contains(SourceServices, in.SourceService) {
		in.SourceService = ""
		drop(FieldSourceService, DropGrammar)
	}
	// The strings shape-checked before sanitize (checkInputShape) are kept
	// as they are unless they hold a credential: dropped whole, a grammar
	// drop, like every other kept value. A non-person actor without an id
	// is stored as "unknown".
	for _, f := range []struct {
		field string
		v     *string
	}{
		{FieldExecutionID, &in.ExecutionID},
		{FieldActorID, &in.Actor.ID},
		{FieldClientKey, &in.ClientKey},
	} {
		if *f.v != "" && mask.ContainsSecret(*f.v) {
			*f.v = ""
			drop(f.field, DropGrammar)
		}
	}
	if in.AccountIdentifier != "" {
		if _, ok := keptValue(AccountIdentifier)(in.AccountIdentifier); !ok {
			in.AccountIdentifier = ""
			in.AccountIsTarget = false
			drop(FieldAccount, DropGrammar)
		}
	}
	return in, drops
}
