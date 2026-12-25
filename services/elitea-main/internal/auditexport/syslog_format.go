package auditexport

// The writers of the syslog sink (ADR-0058 E4.5, issue 2392, decision 7
// "Strings that an outsider chooses"): the RFC 5424 message and the CEF
// line. Several event fields come from an outsider (a host name, a route
// template, an account identifier), so every value reaches a line through
// an escape function of the place it goes to, never by concatenation:
//
//   - a structured data parameter value escapes '"', '\' and ']' (RFC 5424
//     section 6.3.3), and control characters become a space;
//   - a CEF header field escapes '\' and '|', and a line break or another
//     control character becomes a space (CEF may not break a header);
//   - a CEF extension value escapes '\' and '=', writes a line break as \n
//     or \r, and drops other control characters;
//   - the MSG part holds no control character: the JSON encoder escapes
//     C0 inside strings and escapeJSONControls writes DEL and C1 as \u
//     escapes, and the CEF writer above removes them.
//
// The keys, the header names and the structure are the writer's own
// constants. The mapping is documented in the audit event schema reference
// (CEF mapping), and cef_test.go checks the two agree.

import (
	"encoding/json"
	"fmt"
	"net/netip"
	"strconv"
	"strings"
	"time"
)

// utf8BOM marks a MSG as UTF-8 (RFC 5424 section 6.4).
const utf8BOM = "\xef\xbb\xbf"

// The CEF header constants.
const (
	cefVendor        = "Elitea"
	cefProduct       = "Elitea AI"
	cefDeviceVersion = SchemaVersion
)

// syslogSeverity is the RFC 5424 severity of an event: a signal's
// severity, and informational (6) for the other sources, notice (5) when
// the outcome is a denial or a failure.
func syslogSeverity(e Event) int {
	if e.Signal != nil {
		switch e.Signal.Severity {
		case "critical":
			return 2
		case "high":
			return 3
		case "medium":
			return 4
		case "low":
			return 5
		default:
			return 6
		}
	}
	if e.Outcome == OutcomeDeny || e.Outcome == OutcomeFailure {
		return 5
	}
	return 6
}

// cefSeverity is the CEF severity (0 to 10) of an event.
func cefSeverity(e Event) int {
	if e.Signal != nil {
		switch e.Signal.Severity {
		case "critical":
			return 10
		case "high":
			return 8
		case "medium":
			return 5
		case "low":
			return 3
		default:
			return 1
		}
	}
	if e.Outcome == OutcomeDeny || e.Outcome == OutcomeFailure {
		return 4
	}
	return 1
}

// message writes the RFC 5424 message of one event:
//
//	<PRI>1 TIMESTAMP HOSTNAME APP-NAME - MSGID [SD-ID params] MSG
//
// MSGID is the event's source; MSG is the CEF line or the JSON envelope
// event. A message over 64 KiB is refused (a receiver truncates it).
func (s *SyslogSink) message(e Event) ([]byte, error) {
	body, err := s.body(e)
	if err != nil {
		return nil, err
	}
	o := s.cfg.Options
	var b strings.Builder
	b.WriteByte('<')
	b.WriteString(strconv.Itoa(o.Facility*8 + syslogSeverity(e)))
	b.WriteString(">1 ")
	b.WriteString(syslogTimestamp(e.Time))
	b.WriteByte(' ')
	b.WriteString(o.Hostname)
	b.WriteByte(' ')
	b.WriteString(o.AppName)
	b.WriteString(" - ")
	b.WriteString(syslogToken(string(e.Source), 32))
	b.WriteByte(' ')
	writeStructuredData(&b, o.StructuredDataID, structuredParams(e))
	b.WriteByte(' ')
	b.WriteString(body)
	if b.Len() > maxSyslogMessage {
		return nil, fmt.Errorf("the event's syslog message is larger than %d bytes", maxSyslogMessage)
	}
	return []byte(b.String()), nil
}

// body writes the MSG part in the sink's format.
func (s *SyslogSink) body(e Event) (string, error) {
	if s.cfg.Format == FormatCEF {
		return CEFLine(e), nil
	}
	raw, err := json.Marshal(e)
	if err != nil {
		return "", fmt.Errorf("encode the event: %w", err)
	}
	// The encoder escapes C0 controls, U+2028 and U+2029 inside a string
	// and writes no line break, so the JSON is one line. It leaves DEL and
	// the C1 controls raw; they are written as \u escapes here, so the MSG
	// holds no control character and decodes to the same event as the
	// webhook body. The BOM marks the MSG as UTF-8 (RFC 5424 section 6.4).
	return utf8BOM + escapeJSONControls(raw), nil
}

// syslogTimestamp is the event time as an RFC 5424 TIMESTAMP (RFC 3339
// with at most microseconds), or the NILVALUE when it does not parse.
func syslogTimestamp(raw string) string {
	t, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return "-"
	}
	return t.UTC().Format("2006-01-02T15:04:05.000000Z07:00")
}

// syslogToken is a header field: printable ASCII without a space, at most
// n characters; anything else becomes '_' (NILVALUE when empty).
func syslogToken(v string, n int) string {
	if v == "" {
		return "-"
	}
	out := make([]byte, 0, min(len(v), n))
	for i := 0; i < len(v) && len(out) < n; i++ {
		c := v[i]
		if c < '!' || c > '~' {
			c = '_'
		}
		out = append(out, c)
	}
	return string(out)
}

// sdParam is one structured data parameter: a constant name, a value.
type sdParam struct{ name, value string }

// structuredParams are the parameters of the event's structured data, in
// a fixed order; an empty value is left out.
func structuredParams(e Event) []sdParam {
	params := []sdParam{
		{"event_id", e.EventID},
		{"event_type", e.EventType},
		{"source", string(e.Source)},
		{"outcome", e.Outcome},
	}
	if e.DeliverySeq != nil {
		params = append(params, sdParam{"delivery_seq", strconv.FormatInt(*e.DeliverySeq, 10)})
	}
	if e.Signal != nil {
		params = append(params, sdParam{"signal_type", e.Signal.Type}, sdParam{"severity", e.Signal.Severity})
	}
	if e.Chain != nil {
		params = append(params, sdParam{"chain_partition", e.Chain.Partition}, sdParam{"chain_sequence", strconv.FormatInt(e.Chain.Sequence, 10)})
	}
	out := params[:0]
	for _, p := range params {
		if p.value != "" {
			out = append(out, p)
		}
	}
	return out
}

// writeStructuredData writes one SD-ELEMENT. The SD-ID and the parameter
// names are checked constants; every value passes sdEscape.
func writeStructuredData(b *strings.Builder, id string, params []sdParam) {
	b.WriteByte('[')
	b.WriteString(id)
	for _, p := range params {
		b.WriteByte(' ')
		b.WriteString(p.name)
		b.WriteString(`="`)
		b.WriteString(sdEscape(p.value))
		b.WriteByte('"')
	}
	b.WriteByte(']')
}

// sdEscape escapes a PARAM-VALUE: '"', '\' and ']' take a backslash, a
// control character becomes a space, and invalid UTF-8 the replacement
// character.
func sdEscape(v string) string {
	v = strings.ToValidUTF8(v, "�")
	var b strings.Builder
	for _, r := range v {
		switch {
		case r == '"' || r == '\\' || r == ']':
			b.WriteByte('\\')
			b.WriteRune(r)
		case isControl(r):
			b.WriteByte(' ')
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// isControl reports a C0 or C1 control character, DEL, or a Unicode line
// or paragraph separator.
func isControl(r rune) bool {
	return r < 0x20 || (r >= 0x7f && r <= 0x9f) || r == ' ' || r == ' '
}

// escapeJSONControls writes every control character json.Marshal left
// raw (DEL, C1) as a \uXXXX escape. Such a rune occurs only inside a JSON
// string (the encoder writes none outside one), where the escape is the
// same value. Invalid UTF-8 cannot occur: the encoder replaced it.
func escapeJSONControls(raw []byte) string {
	text := string(raw)
	if !strings.ContainsFunc(text, isControl) {
		return text
	}
	var b strings.Builder
	b.Grow(len(text) + 16)
	for _, r := range text {
		if isControl(r) {
			fmt.Fprintf(&b, `\u%04x`, r)
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// cefHeaderEscape escapes a CEF header field: '\' and '|' take a
// backslash; a line break or another control character becomes a space.
func cefHeaderEscape(v string) string {
	v = strings.ToValidUTF8(v, "�")
	var b strings.Builder
	for _, r := range v {
		switch {
		case r == '\\' || r == '|':
			b.WriteByte('\\')
			b.WriteRune(r)
		case isControl(r):
			b.WriteByte(' ')
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// cefExtensionEscape escapes a CEF extension value: '\' and '=' take a
// backslash, a line feed is \n and a carriage return \r, and every other
// control character is dropped.
func cefExtensionEscape(v string) string {
	v = strings.ToValidUTF8(v, "�")
	var b strings.Builder
	for _, r := range v {
		switch {
		case r == '\\' || r == '=':
			b.WriteByte('\\')
			b.WriteRune(r)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\r':
			b.WriteString(`\r`)
		case isControl(r):
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// cefExt is one CEF extension: a constant key, a value.
type cefExt struct{ key, value string }

// CEFExtensions are the extensions of an event, in the documented order;
// an empty value is left out. The keys and labels are the mapping of the
// audit event schema reference.
func CEFExtensions(e Event) []cefExt {
	var ext []cefExt
	add := func(key, value string) {
		if value != "" {
			ext = append(ext, cefExt{key, value})
		}
	}
	if t, err := time.Parse(time.RFC3339Nano, e.Time); err == nil {
		add("rt", strconv.FormatInt(t.UnixMilli(), 10))
	}
	add("externalId", e.EventID)
	category := string(e.Source)
	if e.Signal != nil {
		category = e.Signal.Category
	}
	add("cat", category)
	add("act", e.Action)
	add("outcome", e.Outcome)
	add("suid", e.Actor.ID)
	add("suser", e.Actor.Email)
	add("cs1Label", "actorType")
	add("cs1", e.Actor.Type)
	if e.Signal != nil {
		add("reason", e.Signal.Disposition)
		add("request", e.Signal.API)
		addClientAddress(add, e.Signal.ClientAddress)
	}
	if e.Target != nil {
		add("cs2Label", "target")
		add("cs2", targetText(*e.Target))
	}
	if e.Tenant.ProjectID != nil {
		// cs1 to cs6 are taken, and a GUID does not fit cn1, so the project
		// is a vendor key (CEF allows them) with no label.
		add("eliteaProjectId", e.Tenant.ProjectID.String())
	}
	if e.DeliverySeq != nil {
		add("cn2Label", "deliverySeq")
		add("cn2", strconv.FormatInt(*e.DeliverySeq, 10))
	}
	if e.Chain != nil {
		add("cs3Label", "chainPartition")
		add("cs3", e.Chain.Partition)
		add("cn3Label", "chainSequence")
		add("cn3", strconv.FormatInt(e.Chain.Sequence, 10))
		add("cs5Label", "chainStatus")
		add("cs5", e.Chain.Status)
	}
	if e.Correlation != nil {
		add("cs6Label", "traceId")
		add("cs6", e.Correlation.TraceID)
	}
	return pruneLabels(ext)
}

// addClientAddress writes src for a single address, or the truncated
// prefix (the /24 or /48 of the export setting) as cs4.
func addClientAddress(add func(string, string), address string) {
	if address == "" {
		return
	}
	if a, err := netip.ParseAddr(address); err == nil {
		add("src", a.String())
		return
	}
	if p, err := netip.ParsePrefix(address); err == nil {
		add("cs4Label", "clientNetwork")
		add("cs4", p.String())
	}
}

// pruneLabels drops a csN/cnN label whose value was empty.
func pruneLabels(ext []cefExt) []cefExt {
	present := map[string]bool{}
	for _, x := range ext {
		present[x.key] = true
	}
	out := ext[:0]
	for _, x := range ext {
		if base, ok := strings.CutSuffix(x.key, "Label"); ok && !present[base] {
			continue
		}
		out = append(out, x)
	}
	return out
}

func targetText(t Target) string {
	parts := make([]string, 0, 3)
	for _, v := range []string{t.Type, t.ID, t.Name} {
		if v != "" {
			parts = append(parts, v)
		}
	}
	return strings.Join(parts, ":")
}

// CEFLine writes the CEF:0 line of an event:
//
//	CEF:0|Elitea|Elitea AI|elitea.audit.v2|<event_type>|<name>|<severity>|<extensions>
//
// The name is the signal type of a signal, else the action.
func CEFLine(e Event) string {
	name := e.Action
	if e.Signal != nil {
		name = e.Signal.Type
	}
	if name == "" {
		name = e.EventType
	}
	var b strings.Builder
	b.WriteString("CEF:0|")
	for _, field := range []string{cefVendor, cefProduct, cefDeviceVersion, e.EventType, name} {
		b.WriteString(cefHeaderEscape(field))
		b.WriteByte('|')
	}
	b.WriteString(strconv.Itoa(cefSeverity(e)))
	b.WriteByte('|')
	for i, x := range CEFExtensions(e) {
		if i > 0 {
			b.WriteByte(' ')
		}
		b.WriteString(x.key)
		b.WriteByte('=')
		b.WriteString(cefExtensionEscape(x.value))
	}
	return b.String()
}
