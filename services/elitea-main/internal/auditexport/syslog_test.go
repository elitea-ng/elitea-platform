package auditexport

// The syslog sink (ADR-0058 E4.5, issue 2392): the target and option rules
// at save and at boot, octet counting, the escaping of hostile values, and
// the replay window on a reconnect, against an in-process TLS receiver.

import (
	"bufio"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"github.com/google/uuid"
	"io"
	"math/big"
	"net"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func syslogDef(target string, options map[string]any) SinkDefinition {
	return SinkDefinition{Name: "siem_syslog", Type: SinkTypeSyslog, Target: target, Format: FormatCEF, Options: options}
}

// A plain TCP or UDP target, and every target that is not syslog+tls, is
// refused at save (an administrator sink) and at boot (the sinks file).
func TestSyslogRefusesPlainTCPAndUDPAtSaveAndAtBoot(t *testing.T) {
	for _, target := range []string{
		"udp://siem.acme.example:514", "tcp://siem.acme.example:514", "syslog://siem.acme.example:514",
		"tls://siem.acme.example:6514", "siem.acme.example:6514", "https://siem.acme.example/in",
		"syslog+tls://user@siem.acme.example:6514", "syslog+tls://siem.acme.example:6514/path", "syslog+tls://siem.acme.example:99999",
	} {
		def := syslogDef(target, nil)
		if err := checkDefinitionFor(SinkOriginAdministrator, &def); err == nil {
			t.Errorf("save: %s was accepted", target)
		}
		entry := `{"secretsDir":"/etc/elitea/audit-export","sinks":[{"name":"siem_syslog","type":"syslog","url":"` + target + `","format":"cef"}]}`
		if _, err := parseSinksFile([]byte(entry)); err == nil || !errors.Is(err, ErrInvalidConfig) {
			t.Errorf("boot: %s = %v", target, err)
		} else if strings.Contains(err.Error(), "user@") {
			t.Errorf("boot: the refusal names the target: %v", err)
		}
	}
	def := syslogDef("syslog+tls://siem.acme.example:6514", nil)
	if err := checkDefinitionFor(SinkOriginAdministrator, &def); err != nil {
		t.Fatalf("a TLS target was refused: %v", err)
	}
	if def.Framing != FramingOctetCounting || def.AuthMode != AuthModeTLS {
		t.Fatalf("defaults framing %q auth %q", def.Framing, def.AuthMode)
	}
	for _, bad := range []SinkDefinition{
		{Name: "s", Type: SinkTypeSyslog, Target: "syslog+tls://siem.acme.example", Format: FormatElitea},
		{Name: "s", Type: SinkTypeSyslog, Target: "syslog+tls://siem.acme.example", Format: FormatCEF, Framing: FramingNDJSON},
		{Name: "s", Type: SinkTypeWebhook, Target: "https://siem.acme.example/in", Format: FormatCEF},
	} {
		if err := checkDefinition(&bad); err == nil {
			t.Errorf("%s with format %s framing %s was accepted", bad.Type, bad.Format, bad.Framing)
		}
	}
	// NewSyslogSink refuses the same at build.
	if _, err := NewSyslogSink(SyslogConfig{Target: "tcp://siem.acme.example:514", Format: FormatCEF}); err == nil {
		t.Fatal("NewSyslogSink accepted plain TCP")
	}
}

// A replay window below the user timeout is refused; the window defaults
// to the user timeout.
func TestSyslogRefusesAReplayWindowBelowTheUserTimeout(t *testing.T) {
	for _, tc := range []struct {
		options map[string]any
		ok      bool
	}{
		{map[string]any{OptionReplayWindow: "30s"}, false},
		{map[string]any{OptionUserTimeout: "90s", OptionReplayWindow: "60s"}, false},
		{map[string]any{OptionUserTimeout: "90s", OptionReplayWindow: "90s"}, true},
		{map[string]any{OptionReplayWindow: "5m"}, true},
		{map[string]any{OptionUserTimeout: "1s"}, false},
		{map[string]any{OptionUserTimeout: "forever"}, false},
		{nil, true},
	} {
		def := syslogDef("syslog+tls://siem.acme.example:6514", tc.options)
		err := checkDefinition(&def)
		if (err == nil) != tc.ok {
			t.Errorf("options %v: %v", tc.options, err)
		}
		if !tc.ok && err != nil && tc.options[OptionReplayWindow] != nil && !strings.Contains(err.Error(), "at least") && !strings.Contains(err.Error(), "duration") {
			t.Errorf("options %v: the refusal does not say why: %v", tc.options, err)
		}
	}
	opts, err := syslogOptions(map[string]any{})
	if err != nil || opts.UserTimeout != 60*time.Second || opts.ReplayWindow != 60*time.Second {
		t.Fatalf("defaults %+v %v", opts, err)
	}
	if _, err := NewSyslogSink(SyslogConfig{Target: "syslog+tls://siem.acme.example", Format: FormatCEF,
		Dial: (&net.Dialer{}).DialContext, Options: SyslogOptions{UserTimeout: time.Minute, ReplayWindow: time.Second}}); err == nil {
		t.Fatal("NewSyslogSink accepted a replay window below the user timeout")
	}
}

// The SD-ID: the default, an override with an enterprise number, and the
// refusal of a name without "@" (reserved for IANA).
func TestSyslogStructuredDataID(t *testing.T) {
	for id, ok := range map[string]bool{
		"acme@99999": true, "audit@1.3.6": true, "acme": false, "timeQuality": false, "a b@1": false,
		`a"b@1`: false, "a]b@1": false, "a=b@1": false, "acme@": false, "acme@x": false, strings.Repeat("a", 30) + "@12": false,
	} {
		def := syslogDef("syslog+tls://siem.acme.example", map[string]any{OptionStructuredDataID: id})
		if err := checkDefinition(&def); (err == nil) != ok {
			t.Errorf("structured_data_id %q: %v", id, err)
		}
	}
	if !validSDID(DefaultStructuredDataID) {
		t.Fatal("the default SD-ID is not valid")
	}
}

// The message a sink sends carries the registered publisher number (issue
// 3613) when structured_data_id is unset, and the operator's SD-ID, as it is,
// when it is set: the RFC 5612 documentation number is never the default.
func TestSyslogMessageCarriesTheStructuredDataID(t *testing.T) {
	for _, tc := range []struct {
		options map[string]any
		want    string
	}{
		{nil, "[elitea@44984 event_id="},
		{map[string]any{OptionStructuredDataID: "elitea@32473"}, "[elitea@32473 event_id="},
		{map[string]any{OptionStructuredDataID: "acme@99999"}, "[acme@99999 event_id="},
	} {
		s := testSyslogSink(t, FormatJSON, tc.options)
		msg, err := s.message(testEvents(1, 1)[0])
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(msg), tc.want) {
			t.Errorf("options %v: the message does not carry %q: %s", tc.options, tc.want, msg)
		}
	}
}

// Octet counting counts the octets of the UTF-8 message, not characters.
func TestSyslogOctetCountingCountsBytesOfMultibyteValues(t *testing.T) {
	for _, msg := range []string{"plain", "Grüße", "日本語のテキスト", "emoji 🔐 done", ""} {
		frame := octetFrame([]byte(msg))
		n, rest, ok := strings.Cut(string(frame), " ")
		if !ok || n != strconv.Itoa(len(msg)) || rest != msg {
			t.Errorf("%q framed as %q", msg, frame)
		}
	}
	s := testSyslogSink(t, FormatJSON, nil)
	e := testEvents(1, 1)[0]
	e.Action = "GET /файлы/日本"
	msg, err := s.message(e)
	if err != nil {
		t.Fatal(err)
	}
	frame := octetFrame(msg)
	n, _, _ := strings.Cut(string(frame), " ")
	if n != strconv.Itoa(len(msg)) || len(msg) == len([]rune(string(msg))) {
		t.Fatalf("frame length %s for %d bytes", n, len(msg))
	}
}

// hostileValues are the outsider-chosen strings of decision 7.
var hostileValues = map[string]string{
	"pipes":       "a|b|c",
	"equals":      "k=v x=y",
	"backslashes": `C:\path\to\` + `\`,
	"line breaks": "first\nsecond\r\nthird",
	"controls":    "nul\x00bel\x07esc\x1bdel\x7fc1\u0085ls\u2028",
	"forged act":  "harmless act=forged",
	"forged sd":   `x"] [forged@1 a="b`,
	"forged hdr":  "value\n<14>1 2026-12-12T00:00:00Z evil app - - - forged record",
	"multibyte":   "Grüße 🔐",
}

// The CEF line: every hostile value is escaped where it goes, no forged
// key or header field appears, and the line holds no line break.
func TestCEFEscapesHostileValues(t *testing.T) {
	for name, v := range hostileValues {
		e := testEvents(1, 1)[0]
		e.Action, e.Actor.ID, e.EventType = v, v, v
		line := CEFLine(e)
		if strings.ContainsAny(line, "\r\n\x00") || strings.ContainsFunc(line, isControl) {
			t.Errorf("%s: the line holds a control character: %q", name, line)
		}
		fields := splitCEFHeader(t, line)
		if len(fields) != 8 {
			t.Errorf("%s: %d header fields, want 8: %q", name, len(fields), line)
			continue
		}
		ext := parseCEFExtension(t, fields[7])
		if ext["act"] != strings.NewReplacer("\n", " ", "\r", " ").Replace(dropControls(v)) && ext["act"] != unescapedLineBreaks(v) {
			t.Errorf("%s: act = %q", name, ext["act"])
		}
		if _, forged := ext["forged"]; forged {
			t.Errorf("%s: a forged key: %v", name, ext)
		}
		want := []string{"rt", "externalId", "cat", "act", "outcome", "suid", "cs1Label", "cs1", "cn2Label", "cn2"}
		for k := range ext {
			if !contains(want, k) {
				t.Errorf("%s: unexpected key %q in %v", name, k, ext)
			}
		}
	}
}

// The RFC 5424 message: a hostile value in a structured data parameter
// is escaped, the MSG holds no control character, and the message is one
// record.
func TestSyslogMessageEscapesHostileValues(t *testing.T) {
	for _, format := range []string{FormatCEF, FormatJSON} {
		s := testSyslogSink(t, format, nil)
		for name, v := range hostileValues {
			e := testEvents(1, 1)[0]
			e.EventType, e.Action, e.Actor.ID = v, v, v
			msg, err := s.message(e)
			if err != nil {
				t.Fatal(err)
			}
			text := string(msg)
			if strings.ContainsFunc(text, isControl) {
				t.Errorf("%s/%s: control character in %q", format, name, text)
			}
			elements, msgPart := parseRFC5424SD(t, text)
			if len(elements) != 1 || elements[0].id != DefaultStructuredDataID || elements[0].params["event_type"] != dropAllControls(v) {
				t.Errorf("%s/%s: structured data %+v from %q", format, name, elements, text)
			}
			if format == FormatCEF && !strings.HasPrefix(msgPart, "CEF:0|") {
				t.Errorf("%s/%s: the MSG is not the CEF line: %q", format, name, msgPart)
			}
			if format == FormatJSON {
				body := text[strings.Index(text, utf8BOM)+len(utf8BOM):]
				var back Event
				if err := json.Unmarshal([]byte(body), &back); err != nil || back.EventID != e.EventID {
					t.Errorf("%s: the JSON body does not parse: %v", name, err)
				}
			}
		}
	}
}

// The CEF mapping written in the audit event schema reference is the one
// CEFExtensions writes: every key of the writer is in the table, and every
// row of the table names a key the writer can write.
func TestCEFMappingMatchesTheSchemaReference(t *testing.T) {
	page, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "apps", "elitea-docs", "src", "content", "docs", "reference", "audit-event-schema.mdx"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(page)
	start := strings.Index(text, "### CEF mapping")
	if start < 0 {
		t.Fatal("the reference has no CEF mapping section")
	}
	section := text[start:]
	if end := strings.Index(section[4:], "\n## "); end > 0 {
		section = section[:end+4]
	}
	documented := map[string]bool{}
	for _, line := range strings.Split(section, "\n") {
		if strings.HasPrefix(line, "| `") {
			for _, key := range strings.Split(strings.SplitN(line, "|", 3)[1], ",") {
				documented[strings.Trim(key, " `")] = true
			}
		}
	}
	ten := int64(10)
	project := uuid.MustParse("6f1d4a52-2c3b-4e8a-9d57-0a1b2c3d4e5f")
	full := Event{Time: "2026-12-12T09:00:00Z", EventID: "e1", EventType: "security_signal.access.authn_failed", Source: SourceSecuritySignal,
		Action: "signin", Outcome: OutcomeDeny, DeliverySeq: &ten, Tenant: TenantOfGUID(project),
		Actor:       Actor{Type: "user", ID: "user:00000000-0000-0000-0000-000000000000-0000-0000-0000-000000000007", Email: "a@acme.example"},
		Target:      &Target{Type: "project", ID: "42"},
		Signal:      &Signal{Type: "access.authn_failed", Category: "access", Severity: "high", Disposition: "refused", API: "/api/v2/x", ClientAddress: "203.0.113.0/24"},
		Chain:       &Chain{Partition: "0", Sequence: 9, Status: "broken_since=8"},
		Correlation: &Correlation{TraceID: "t1"}}
	keys := map[string]bool{}
	for _, x := range CEFExtensions(full) {
		keys[x.key] = true
	}
	single := full
	sig := *full.Signal
	sig.ClientAddress = "203.0.113.7"
	single.Signal = &sig
	for _, x := range CEFExtensions(single) {
		keys[x.key] = true
	}
	for k := range keys {
		if !documented[k] {
			t.Errorf("the writer writes %s, which the reference does not document", k)
		}
	}
	for k := range documented {
		if !keys[k] && !strings.HasPrefix(k, "CEF:") {
			t.Errorf("the reference documents %s, which the writer never writes", k)
		}
	}
}

func dropControls(v string) string {
	return strings.Map(func(r rune) rune {
		if r != '\n' && r != '\r' && isControl(r) {
			return -1
		}
		return r
	}, v)
}

func unescapedLineBreaks(v string) string { return dropControls(v) }

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

// splitCEFHeader splits a CEF line at unescaped pipes, up to the
// extension (the eighth field).
func splitCEFHeader(t *testing.T, line string) []string {
	t.Helper()
	var fields []string
	var cur strings.Builder
	for i := 0; i < len(line); i++ {
		c := line[i]
		if len(fields) == 7 {
			cur.WriteString(line[i:])
			break
		}
		switch {
		case c == '\\' && i+1 < len(line):
			cur.WriteByte(line[i+1])
			i++
		case c == '|':
			fields = append(fields, cur.String())
			cur.Reset()
		default:
			cur.WriteByte(c)
		}
	}
	return append(fields, cur.String())
}

// parseCEFExtension parses key=value pairs the way a CEF reader does: a
// key starts after a space and ends at an unescaped '='.
func parseCEFExtension(t *testing.T, ext string) map[string]string {
	t.Helper()
	out := map[string]string{}
	var key string
	var val strings.Builder
	flush := func() {
		if key != "" {
			v := strings.TrimRight(val.String(), " ")
			v = strings.NewReplacer(`\n`, "\n", `\r`, "\r").Replace(v)
			out[key] = v
		}
		val.Reset()
	}
	i := 0
	for i < len(ext) {
		// A key: letters and digits up to an unescaped '='.
		j := i
		for j < len(ext) && (ext[j] >= 'a' && ext[j] <= 'z' || ext[j] >= 'A' && ext[j] <= 'Z' || ext[j] >= '0' && ext[j] <= '9') {
			j++
		}
		if j < len(ext) && ext[j] == '=' && j > i && (i == 0 || ext[i-1] == ' ') {
			flush()
			key = ext[i:j]
			i = j + 1
			continue
		}
		if ext[i] == '\\' && i+1 < len(ext) && (ext[i+1] == '=' || ext[i+1] == '\\') {
			val.WriteByte(ext[i+1])
			i += 2
			continue
		}
		val.WriteByte(ext[i])
		i++
	}
	flush()
	return out
}

// testSyslogSink is a sink that never dials (message tests only).
func testSyslogSink(t *testing.T, format string, options map[string]any) *SyslogSink {
	t.Helper()
	opts, err := syslogOptions(options)
	if err != nil {
		t.Fatal(err)
	}
	s, err := NewSyslogSink(SyslogConfig{Target: "syslog+tls://siem.acme.example:6514", Format: format, Options: opts,
		Dial: func(context.Context, string, string) (net.Conn, error) { return nil, errors.New("no dial") }})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// tlsSyslogReceiver is an in-process RFC 5425 receiver: it reads
// octet-counted frames and records each message.
type tlsSyslogReceiver struct {
	ln    net.Listener
	roots *x509.CertPool
	mu    sync.Mutex
	msgs  []string
	conns []net.Conn
	peers []*x509.Certificate
}

func newTLSSyslogReceiver(t *testing.T) *tlsSyslogReceiver {
	t.Helper()
	return startTLSSyslogReceiver(t, false)
}

// newTLSSyslogReceiverRequiringClientCert asks every client for a
// certificate and records the one each connection presented.
func newTLSSyslogReceiverRequiringClientCert(t *testing.T) *tlsSyslogReceiver {
	t.Helper()
	return startTLSSyslogReceiver(t, true)
}

func startTLSSyslogReceiver(t *testing.T, clientCert bool) *tlsSyslogReceiver {
	t.Helper()
	srv := httptest.NewUnstartedServer(nil)
	srv.StartTLS()
	cert := srv.TLS.Certificates[0]
	roots := x509.NewCertPool()
	roots.AddCert(srv.Certificate())
	srv.Close()
	cfg := &tls.Config{Certificates: []tls.Certificate{cert}}
	if clientCert {
		cfg.ClientAuth = tls.RequireAnyClientCert
	}
	ln, err := tls.Listen("tcp", "127.0.0.1:0", cfg)
	if err != nil {
		t.Fatal(err)
	}
	r := &tlsSyslogReceiver{ln: ln, roots: roots}
	go r.accept()
	t.Cleanup(func() { _ = ln.Close(); r.kill() })
	return r
}

func (r *tlsSyslogReceiver) accept() {
	for {
		conn, err := r.ln.Accept()
		if err != nil {
			return
		}
		r.mu.Lock()
		r.conns = append(r.conns, conn)
		r.mu.Unlock()
		go func() {
			if tc, ok := conn.(*tls.Conn); ok {
				if tc.Handshake() == nil {
					if peers := tc.ConnectionState().PeerCertificates; len(peers) > 0 {
						r.mu.Lock()
						r.peers = append(r.peers, peers[0])
						r.mu.Unlock()
					}
				}
			}
			r.read(conn)
		}()
	}
}

func (r *tlsSyslogReceiver) read(conn net.Conn) {
	br := bufio.NewReader(conn)
	for {
		n, err := br.ReadString(' ')
		if err != nil {
			return
		}
		size, err := strconv.Atoi(strings.TrimSuffix(n, " "))
		if err != nil {
			return
		}
		buf := make([]byte, size)
		if _, err := io.ReadFull(br, buf); err != nil {
			return
		}
		r.mu.Lock()
		r.msgs = append(r.msgs, string(buf))
		r.mu.Unlock()
	}
}

// kill closes every connection from the receiver's side.
// peerCerts are the client certificates the connections presented.
func (r *tlsSyslogReceiver) peerCerts() []*x509.Certificate {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]*x509.Certificate(nil), r.peers...)
}

func (r *tlsSyslogReceiver) kill() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, c := range r.conns {
		_ = c.Close()
	}
	r.conns = nil
}

func (r *tlsSyslogReceiver) eventIDs() map[string]int {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := map[string]int{}
	for _, m := range r.msgs {
		i := strings.Index(m, `event_id="`)
		if i < 0 {
			continue
		}
		rest := m[i+len(`event_id="`):]
		out[rest[:strings.IndexByte(rest, '"')]]++
	}
	return out
}

func (r *tlsSyslogReceiver) count() int { r.mu.Lock(); defer r.mu.Unlock(); return len(r.msgs) }

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func tlsTestSink(t *testing.T, r *tlsSyslogReceiver, now func() time.Time, window time.Duration) *SyslogSink {
	t.Helper()
	opts, err := syslogOptions(map[string]any{OptionReplayWindow: window.String(), OptionServerName: "example.com"})
	if err != nil {
		t.Fatal(err)
	}
	dialer, err := guardedDialer([]string{"127.0.0.1"})
	if err != nil {
		t.Fatal(err)
	}
	s, err := NewSyslogSink(SyslogConfig{Target: "syslog+tls://" + r.ln.Addr().String(), Format: FormatCEF, Options: opts,
		Dial: dialer.DialContext, RootCAs: r.roots, Now: now})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close(context.Background()) })
	return s
}

// After the receiver drops the connection, the next Send reconnects and
// writes the replay window again before the new events: the receiver has
// every event, with duplicates. Events older than the window are not
// sent again.
func TestSyslogReplaysTheWindowOnReconnect(t *testing.T) {
	r := newTLSSyslogReceiver(t)
	now := time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	s := tlsTestSink(t, r, clock, 2*time.Minute)
	ctx := context.Background()
	old := testEvents(1, 1)
	if err := s.Send(ctx, old); err != nil {
		t.Fatal(err)
	}
	now = now.Add(3 * time.Minute)
	recent := testEvents(3, 2)
	if err := s.Send(ctx, recent); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "4 messages", func() bool { return r.count() == 4 })
	r.kill()
	// The sink learns of the drop on a write; the events after it are sent
	// on a new connection, behind the replayed window.
	next := testEvents(2, 5)
	var err error
	for i := 0; i < 50; i++ {
		if err = s.Send(ctx, next); err == nil && s.replayed > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, "every event", func() bool {
		ids := r.eventIDs()
		for _, e := range append(recent, next...) {
			if ids[e.EventID] == 0 {
				return false
			}
		}
		return true
	})
	ids := r.eventIDs()
	if ids[old[0].EventID] != 1 {
		t.Fatalf("an event older than the window was sent %d times", ids[old[0].EventID])
	}
	for _, e := range recent {
		if ids[e.EventID] < 2 {
			t.Fatalf("event %s inside the window was not replayed (%d)", e.EventID, ids[e.EventID])
		}
	}
}

// The ring is bounded: by the window and by a count.
func TestSyslogReplayRingIsBounded(t *testing.T) {
	now := time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)
	s := testSyslogSink(t, FormatCEF, nil)
	s.cfg.Now = func() time.Time { return now }
	for i := 0; i < maxReplayEvents+10; i++ {
		s.remember([]byte("x"))
	}
	if s.ringLen() != maxReplayEvents {
		t.Fatalf("ring %d, want %d", s.ringLen(), maxReplayEvents)
	}
	// The dropped prefix is compacted away, never kept growing.
	if len(s.ring) > 2*maxReplayEvents {
		t.Fatalf("the ring's backing slice holds %d entries for %d live", len(s.ring), s.ringLen())
	}
	now = now.Add(s.cfg.Options.ReplayWindow + time.Second)
	s.remember([]byte("y"))
	if s.ringLen() != 1 || s.ringBytes != 1 {
		t.Fatalf("ring %d (%d bytes) after the window, want 1", s.ringLen(), s.ringBytes)
	}
	for _, e := range s.ring[:s.head] {
		if e.frame != nil {
			t.Fatal("a dropped frame is still referenced")
		}
	}
}

// The ring is bounded by size too: large frames are dropped oldest first
// once maxReplayBytes is reached, whatever the window and the count say.
func TestSyslogReplayRingIsBoundedBySize(t *testing.T) {
	now := time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)
	s := testSyslogSink(t, FormatCEF, nil)
	s.cfg.Now = func() time.Time { return now }
	frame := make([]byte, maxSyslogMessage)
	for i := 0; i < 2*maxReplayBytes/maxSyslogMessage; i++ {
		s.remember(frame)
	}
	if s.ringBytes > maxReplayBytes || s.ringBytes != s.ringLen()*maxSyslogMessage {
		t.Fatalf("ring holds %d bytes in %d frames, cap %d", s.ringBytes, s.ringLen(), maxReplayBytes)
	}
	if s.ringLen() != maxReplayBytes/maxSyslogMessage {
		t.Fatalf("ring %d frames, want %d", s.ringLen(), maxReplayBytes/maxSyslogMessage)
	}
}

// The json MSG decodes to the same event as the webhook body: DEL and C1
// controls, which json.Marshal leaves raw, are written as escapes, not
// dropped, and the MSG holds no control character.
func TestSyslogJSONKeepsC1ControlsAsEscapes(t *testing.T) {
	s := testSyslogSink(t, FormatJSON, nil)
	e := testEvents(1, 1)[0]
	e.Action = "next\u0085line\u007fdel\u009bcsi"
	body, err := s.body(e)
	if err != nil {
		t.Fatal(err)
	}
	if strings.ContainsFunc(body, isControl) {
		t.Fatalf("the MSG holds a control character: %q", body)
	}
	var back Event
	if err := json.Unmarshal([]byte(strings.TrimPrefix(body, utf8BOM)), &back); err != nil {
		t.Fatal(err)
	}
	if back.Action != e.Action {
		t.Fatalf("action %q, want %q", back.Action, e.Action)
	}
}

// Every connection dials through the egress guard: a loopback receiver
// without an egress allowlist entry is refused, and the server certificate
// is always verified.
func TestSyslogDialsThroughTheGuardAndVerifiesTheServer(t *testing.T) {
	r := newTLSSyslogReceiver(t)
	f := &SinkFactory{}
	def := syslogDef("syslog+tls://"+r.ln.Addr().String(), nil)
	if err := checkDefinition(&def); err != nil {
		t.Fatal(err)
	}
	built, err := f.buildSyslog(def)
	if err != nil {
		t.Fatal(err)
	}
	if err := built.sink.Send(context.Background(), testEvents(1, 1)); err == nil || !strings.Contains(err.Error(), "refused") {
		t.Fatalf("a loopback target without the allowlist = %v", err)
	}
	// Allowed by the guard, but the certificate is not trusted.
	def.Options = map[string]any{OptionEgressAllowlist: []any{"127.0.0.1"}}
	built, err = f.buildSyslog(def)
	if err != nil {
		t.Fatal(err)
	}
	err = built.sink.Send(context.Background(), testEvents(1, 1))
	var unknown x509.UnknownAuthorityError
	if !errors.As(err, &unknown) && !strings.Contains(err.Error(), "certificate") {
		t.Fatalf("an untrusted server certificate = %v", err)
	}
	if r.count() != 0 {
		t.Fatal("a message reached an unverified receiver")
	}
}

// An administrator syslog sink: no caFile (a pod path), an optional sealed
// client_key, and the client certificate is presented.
func TestSyslogAdministratorSinkSecretsAndOptions(t *testing.T) {
	def := syslogDef("syslog+tls://siem.acme.example:6514", map[string]any{OptionCAFile: "/etc/ssl/siem.pem"})
	if err := checkDefinitionFor(SinkOriginAdministrator, &def); err == nil {
		t.Fatal("an administrator sink named a CA file")
	}
	def = syslogDef("syslog+tls://siem.acme.example:6514", nil)
	if err := checkDefinitionFor(SinkOriginAdministrator, &def); err != nil {
		t.Fatal(err)
	}
	if len(requiredSealedSecretNames(def)) != 0 || sealedSecretUnread(def, SecretClientKey) || !sealedSecretUnread(def, SecretHMACKeys) {
		t.Fatal("the syslog sink's sealed secrets: client_key is optional and the only one")
	}
	keyPEM, _ := testKeyPEM(t, true)
	if err := parseSealedSecret(SecretClientKey, keyPEM); err != nil {
		t.Fatal(err)
	}
	if cert, err := sealedClientCert(keyPEM); err != nil || cert == nil {
		t.Fatalf("the sealed client certificate: %v", err)
	}
	if cert, err := sealedClientCert(nil); err != nil || cert != nil {
		t.Fatal("no sealed client certificate is no certificate")
	}
	// A stored value that no longer parses fails the build, never a sink
	// that connects without its certificate.
	if _, err := sealedClientCert([]byte("not a key document")); err == nil || !strings.Contains(err.Error(), SecretClientKey) {
		t.Fatalf("a bad sealed client_key = %v", err)
	}
	// An operator sink reads clientKeyFile.
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "syslog-client.pem"), keyPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	def = syslogDef("syslog+tls://siem.acme.example:6514", map[string]any{OptionClientKeyFile: "syslog-client.pem"})
	if err := checkDefinition(&def); err != nil {
		t.Fatal(err)
	}
	built, err := (&SinkFactory{SecretsDir: dir}).buildSyslog(def)
	if err != nil {
		t.Fatal(err)
	}
	if s := built.sink.(recordNamedSink).Sink.(*SyslogSink); s.tlsCfg.GetClientCertificate == nil {
		t.Fatal("the client certificate is not presented")
	}
}

// The syslog client certificate takes any key crypto/tls signs with (P-384
// and Ed25519 here); the OAuth2 assertion key stays RSA or P-256.
func TestSyslogClientKeyTakesTLSKeyTypes(t *testing.T) {
	p384, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	_, ed, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	for name, priv := range map[string]crypto.Signer{"P-384": p384, "Ed25519": ed} {
		doc := keyDocument(t, priv)
		if err := parseSealedSecret(SecretClientKey, doc); err != nil {
			t.Fatalf("%s syslog client_key: %v", name, err)
		}
		if err := parseSealedSecret(SecretOAuthClientKey, doc); err == nil {
			t.Fatalf("%s was taken as an OAuth2 assertion key", name)
		}
	}
}

// keyDocument is a PEM private key and a self-signed certificate of it.
func keyDocument(t *testing.T, priv crypto.Signer) []byte {
	t.Helper()
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(7), Subject: pkix.Name{CommonName: "syslog-client"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, priv.Public(), priv)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	return append(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})...)
}

// A rotated clientKeyFile is presented on the next connection: the file is
// read on the handshake (at most every 30 seconds), not once at build.
func TestSyslogClientCertificateFileIsReadAgainOnReconnect(t *testing.T) {
	r := newTLSSyslogReceiverRequiringClientCert(t)
	dir := t.TempDir()
	file := filepath.Join(dir, "syslog-client.pem")
	first, firstCert := testKeyPEM(t, true)
	if err := os.WriteFile(file, first, 0o600); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	source, err := FileTLSClientKey(file, "clientKeyFile", clock)
	if err != nil {
		t.Fatal(err)
	}
	opts, err := syslogOptions(map[string]any{OptionServerName: "example.com"})
	if err != nil {
		t.Fatal(err)
	}
	dialer, err := guardedDialer([]string{"127.0.0.1"})
	if err != nil {
		t.Fatal(err)
	}
	s, err := NewSyslogSink(SyslogConfig{Target: "syslog+tls://" + r.ln.Addr().String(), Format: FormatCEF, Options: opts,
		Dial: dialer.DialContext, RootCAs: r.roots, ClientCert: source, Now: clock})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close(context.Background()) })
	if err := s.Send(context.Background(), testEvents(1, 1)); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the first peer certificate", func() bool { return len(r.peerCerts()) == 1 })
	second, secondCert := testKeyPEM(t, false)
	if err := os.WriteFile(file, second, 0o600); err != nil {
		t.Fatal(err)
	}
	now = now.Add(31 * time.Second)
	r.kill()
	_ = s.dropConn()
	if err := s.Send(context.Background(), testEvents(1, 2)); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the second peer certificate", func() bool { return len(r.peerCerts()) == 2 })
	got := r.peerCerts()
	if !got[0].Equal(firstCert) || !got[1].Equal(secondCert) {
		t.Fatal("the reconnect did not present the rotated client certificate")
	}
}

// dropAllControls is what sdEscape leaves of a value once unescaped: a
// control character is a space.
func dropAllControls(v string) string {
	return strings.Map(func(r rune) rune {
		if isControl(r) {
			return ' '
		}
		return r
	}, v)
}

type sdElement struct {
	id     string
	params map[string]string
}

// parseRFC5424SD parses the header and the STRUCTURED-DATA of a message
// (RFC 5424 section 6) and answers the elements and the MSG.
func parseRFC5424SD(t *testing.T, msg string) ([]sdElement, string) {
	t.Helper()
	rest := msg
	for i := 0; i < 6; i++ { // PRI+VERSION, TIMESTAMP, HOSTNAME, APP-NAME, PROCID, MSGID
		_, after, ok := strings.Cut(rest, " ")
		if !ok {
			t.Fatalf("short header: %q", msg)
		}
		rest = after
	}
	var out []sdElement
	for strings.HasPrefix(rest, "[") {
		end := strings.IndexAny(rest, " ]")
		el := sdElement{id: rest[1:end], params: map[string]string{}}
		rest = rest[end:]
		for strings.HasPrefix(rest, " ") {
			eq := strings.IndexByte(rest, '=')
			name := rest[1:eq]
			if rest[eq+1] != '"' {
				t.Fatalf("parameter %s not quoted: %q", name, msg)
			}
			var val strings.Builder
			j := eq + 2
			for ; j < len(rest) && rest[j] != '"'; j++ {
				if rest[j] == '\\' && j+1 < len(rest) && strings.IndexByte(`"\\]`, rest[j+1]) >= 0 {
					j++
				}
				val.WriteByte(rest[j])
			}
			el.params[name] = val.String()
			rest = rest[j+1:]
		}
		if !strings.HasPrefix(rest, "]") {
			t.Fatalf("unterminated element: %q", msg)
		}
		rest = rest[1:]
		out = append(out, el)
	}
	return out, strings.TrimPrefix(rest, " ")
}
