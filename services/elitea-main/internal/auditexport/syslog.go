package auditexport

// The syslog sink (ADR-0058 section 6 "Sink types, formats and
// authentication" and "Delivery, per sink type", story E4.5, issue 2392).
//
// A syslog sink writes RFC 5424 messages over TLS (RFC 5425) with octet
// counting ("<length> <message>", the length in octets of the UTF-8
// message). There is no UDP and no plain TCP: the target is
// syslog+tls://host:port, and another scheme is refused at save and at
// boot. The server certificate is always verified (the system roots, or
// options.caFile of an operator sink); an optional client certificate is
// the sealed client_key of an administrator sink or the mounted
// clientKeyFile of an operator sink. Every connection dials through the
// audit export egress guard, as the webhook does.
//
// Two formats: cef (a CEF:0 line as the MSG) and json (the elitea.audit.v1
// envelope event as the MSG). Every value an event carries passes an
// escape function before it reaches a line (cef.go, syslog_format.go):
// there is no concatenation of an event field into a line.
//
// Delivery is best effort with a replay window. Syslog has no application
// acknowledgement: the events of a Send are settled once their bytes were
// written to the TLS connection. The socket sets TCP_USER_TIMEOUT (60
// seconds by default; elsewhere than Linux a write deadline of the same
// length), so the kernel gives up on a peer that stopped acknowledging
// within it. Bytes written in that time may never have reached the
// receiver, so the sink keeps the events written in the last replay window
// (at least the user timeout) in a ring bounded by count and by bytes
// (maxReplayEvents, maxReplayBytes), and on every reconnect it
// writes them again before anything new. Duplicates are expected: the
// receiver deduplicates on event_id. The ring is in memory: after a restart
// of Main the guarantee is the cursor only.

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// The formats, framing and auth mode of the syslog type.
const (
	FormatCEF            = "cef"
	FormatJSON           = "json"
	FramingOctetCounting = "octet_counting"
	// AuthModeTLS is the server certificate check, with an optional
	// client certificate (the only mode of the syslog type).
	AuthModeTLS = "tls"
)

// SyslogScheme is the one target scheme of the syslog type.
const SyslogScheme = "syslog+tls"

// The options of a syslog sink.
const (
	OptionUserTimeout      = "user_timeout"
	OptionReplayWindow     = "replay_window"
	OptionStructuredDataID = "structured_data_id"
	OptionSyslogHostname   = "hostname"
	OptionSyslogAppName    = "app_name"
	OptionSyslogFacility   = "facility"
	OptionServerName       = "server_name"
	// OptionCAFile names an absolute path of a PEM bundle of the
	// receiver's CA (an operator sink only). Unset, the system roots.
	OptionCAFile = "caFile"
	// OptionClientKeyFile names a file of the mounted Secret with the PEM
	// client key and certificate (shared with the OAuth2 key file name).
	OptionClientKeyFile = OptionOAuth2KeyFile
)

// SecretClientKey is the sealed PEM client key and certificate of an
// administrator syslog sink.
const SecretClientKey = "client_key"

// The defaults and bounds of a syslog sink.
const (
	DefaultUserTimeout  = 60 * time.Second
	MinUserTimeout      = 5 * time.Second
	MaxUserTimeout      = 10 * time.Minute
	MaxReplayWindow     = time.Hour
	DefaultSyslogApp    = "elitea"
	DefaultSyslogHost   = "elitea"
	DefaultSyslogFacil  = 13 // log audit (RFC 5424 table 1)
	maxSyslogMessage    = 64 << 10
	maxReplayEvents     = 50_000
	maxReplayBytes      = 64 << 20
	defaultSyslogPort   = "6514"
	syslogDialTimeout   = 10 * time.Second
	syslogSendBatchSize = 500
)

// DefaultStructuredDataID is the SD-ID of the event's structured data:
// RFC 5424 section 7.2.2 needs name@<private enterprise number>, and 44984
// is the IANA Private Enterprise Number of the product's publisher (EPAM
// Systems, https://www.iana.org/assignments/enterprise-numbers/). It replaced
// 32473, the RFC 5612 documentation number, in issue 3613.
// options.structured_data_id replaces it for a receiver that requires its own
// namespace, and a value set there is kept as it is.
const DefaultStructuredDataID = "elitea@44984"

var syslogOptionKeys = []string{OptionUserTimeout, OptionReplayWindow, OptionStructuredDataID, OptionSyslogHostname,
	OptionSyslogAppName, OptionSyslogFacility, OptionServerName, OptionCAFile, OptionEgressAllowlist}

// sdNameRe is an RFC 5424 SD-NAME: 1 to 32 printable US-ASCII characters
// but '=', ' ', ']', '"' and '@'.
var sdNameRe = regexp.MustCompile(`^[!#-<>-?A-\\^-~]{1,32}$`)

// enterpriseRe is a private enterprise number (with optional sub-ids).
var enterpriseRe = regexp.MustCompile(`^[0-9]+(\.[0-9]+)*$`)

// validSDID reports whether id is an RFC 5424 SD-ID of the form
// name@<enterprise number>, at most 32 characters. An SD-ID without "@" is
// reserved for IANA and refused.
func validSDID(id string) bool {
	name, number, ok := strings.Cut(id, "@")
	return ok && len(id) <= 32 && sdNameRe.MatchString(name) && enterpriseRe.MatchString(number)
}

// syslogHeaderRe is a HOSTNAME or APP-NAME: printable US-ASCII, no space.
var syslogHeaderRe = regexp.MustCompile(`^[!-~]{1,48}$`)

// SyslogOptions are the parsed options of a syslog sink.
type SyslogOptions struct {
	UserTimeout      time.Duration
	ReplayWindow     time.Duration
	StructuredDataID string
	Hostname         string
	AppName          string
	Facility         int
	ServerName       string
	CAFile           string
}

// syslogOptions parses and checks the options. Errors name the option.
func syslogOptions(options map[string]any) (SyslogOptions, error) {
	out := SyslogOptions{UserTimeout: DefaultUserTimeout, StructuredDataID: DefaultStructuredDataID,
		Hostname: DefaultSyslogHost, AppName: DefaultSyslogApp, Facility: DefaultSyslogFacil}
	duration := func(key string, dst *time.Duration, lo, hi time.Duration) error {
		raw, present := options[key]
		if !present {
			return nil
		}
		s, _ := raw.(string)
		d, err := time.ParseDuration(s)
		if err != nil || d < lo || d > hi {
			return definitionError("options.%s must be a duration from %s to %s (for example \"60s\")", key, lo, hi)
		}
		*dst = d
		return nil
	}
	if err := duration(OptionUserTimeout, &out.UserTimeout, MinUserTimeout, MaxUserTimeout); err != nil {
		return SyslogOptions{}, err
	}
	out.ReplayWindow = out.UserTimeout
	if err := duration(OptionReplayWindow, &out.ReplayWindow, time.Second, MaxReplayWindow); err != nil {
		return SyslogOptions{}, err
	}
	if out.ReplayWindow < out.UserTimeout {
		return SyslogOptions{}, definitionError("options.%s must be at least options.%s (%s): bytes written within the user timeout may never have reached the receiver, and only the replay window sends them again", OptionReplayWindow, OptionUserTimeout, out.UserTimeout)
	}
	if raw, present := options[OptionStructuredDataID]; present {
		s, _ := raw.(string)
		if !validSDID(s) {
			return SyslogOptions{}, definitionError("options.%s must be an RFC 5424 SD-ID of the form name@<enterprise number> (an SD-ID without @ is reserved for IANA)", OptionStructuredDataID)
		}
		out.StructuredDataID = s
	}
	for key, dst := range map[string]*string{OptionSyslogHostname: &out.Hostname, OptionSyslogAppName: &out.AppName} {
		if raw, present := options[key]; present {
			s, _ := raw.(string)
			if !syslogHeaderRe.MatchString(s) {
				return SyslogOptions{}, definitionError("options.%s must be 1 to 48 printable ASCII characters without a space", key)
			}
			*dst = s
		}
	}
	if raw, present := options[OptionSyslogFacility]; present {
		n, ok := intOption(raw)
		if !ok || n < 0 || n > 23 {
			return SyslogOptions{}, definitionError("options.%s must be an RFC 5424 facility, 0 to 23 (13, log audit, by default)", OptionSyslogFacility)
		}
		out.Facility = n
	}
	if raw, present := options[OptionServerName]; present {
		s, _ := raw.(string)
		if !allowedHostRe.MatchString(strings.ToLower(s)) || strings.HasPrefix(s, "*.") {
			return SyslogOptions{}, definitionError("options.%s must be the host name the receiver's certificate names", OptionServerName)
		}
		out.ServerName = s
	}
	if raw, present := options[OptionCAFile]; present {
		s, _ := raw.(string)
		if s == "" || !filepath.IsAbs(s) || filepath.Clean(s) != s {
			return SyslogOptions{}, definitionError("options.%s must be an absolute, clean path of a PEM CA bundle on the pod", OptionCAFile)
		}
		out.CAFile = s
	}
	return out, nil
}

// intOption reads a JSON number (float64) or an int as an int.
func intOption(raw any) (int, bool) {
	switch v := raw.(type) {
	case float64:
		if v != float64(int(v)) {
			return 0, false
		}
		return int(v), true
	case int:
		return v, true
	default:
		return 0, false
	}
}

func checkSyslogOptions(options map[string]any) error {
	if err := checkWebhookOptions(options); err != nil {
		return err
	}
	_, err := syslogOptions(options)
	return err
}

// checkSyslogTarget refuses every target but syslog+tls://host[:port]: no
// UDP, no plain TCP, no path, no credentials.
func checkSyslogTarget(target string, options map[string]any) error {
	u, err := url.Parse(target)
	if err != nil || u.Scheme != SyslogScheme {
		return definitionError("url of type syslog must be %s://host:port (RFC 5425, syslog over TLS); UDP and plain TCP are refused", SyslogScheme)
	}
	if u.Host == "" || u.Hostname() == "" || u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" ||
		strings.ContainsAny(target, "?#") {
		return definitionError("url of type syslog must be %s://host:port with no credentials, path, query or fragment", SyslogScheme)
	}
	if p := u.Port(); p != "" {
		if n, err := strconv.Atoi(p); err != nil || n < 1 || n > 65535 {
			return definitionError("url of type syslog has an invalid port")
		}
	}
	return nil
}

// checkSyslogOrigin refuses what only an operator sink may name.
func checkSyslogOrigin(origin string, def *SinkDefinition) error {
	if def.Type != SinkTypeSyslog || origin == SinkOriginOperator {
		return nil
	}
	if _, present := def.Options[OptionCAFile]; present {
		return definitionError("options.%s reads a file on the pod, which only an operator sink may do", OptionCAFile)
	}
	return nil
}

// syslogAddr is the host:port a target dials (port 6514 by default, RFC
// 5425).
func syslogAddr(target string) (host, addr string, err error) {
	u, err := url.Parse(target)
	if err != nil {
		return "", "", definitionError("url of type syslog does not parse")
	}
	port := u.Port()
	if port == "" {
		port = defaultSyslogPort
	}
	return u.Hostname(), net.JoinHostPort(u.Hostname(), port), nil
}

// SyslogConfig configures a SyslogSink.
type SyslogConfig struct {
	// Target is syslog+tls://host:port.
	Target  string
	Format  string
	Options SyslogOptions
	// Dial dials the TCP connection: the audit export egress guard.
	Dial func(ctx context.Context, network, addr string) (net.Conn, error)
	// RootCAs verifies the server; nil the system roots.
	RootCAs *x509.CertPool
	// ClientCert is the optional client certificate, asked for on every
	// handshake: a mounted file is read again at most every 30 seconds, so
	// a rotated certificate is used on the next connection.
	ClientCert func(context.Context) (ClientKey, error)
	Logger     *slog.Logger
	Now        func() time.Time
}

// SyslogSink writes RFC 5424 messages over TLS.
type SyslogSink struct {
	cfg    SyslogConfig
	host   string
	addr   string
	tlsCfg *tls.Config

	mu   sync.Mutex
	conn net.Conn
	// ring is the replay window: the framed messages of the events written
	// in the last ReplayWindow, oldest first, from ring[head]. ringBytes is
	// the size of the live frames.
	ring      []ringEntry
	head      int
	ringBytes int
	// replayed counts the messages the reconnects wrote again (tests).
	replayed int
}

type ringEntry struct {
	at    time.Time
	frame []byte
}

// NewSyslogSink validates the configuration.
func NewSyslogSink(cfg SyslogConfig) (*SyslogSink, error) {
	if err := checkSyslogTarget(cfg.Target, nil); err != nil { // the options are checked by syslogOptions
		return nil, err
	}
	if cfg.Format != FormatCEF && cfg.Format != FormatJSON {
		return nil, fmt.Errorf("syslog sink: format must be %s or %s", FormatCEF, FormatJSON)
	}
	if cfg.Dial == nil {
		return nil, errors.New("syslog sink needs a dialer (the egress guard)")
	}
	if cfg.Options.UserTimeout <= 0 || cfg.Options.ReplayWindow < cfg.Options.UserTimeout {
		return nil, errors.New("syslog sink: the replay window must be at least the user timeout")
	}
	if cfg.Options.StructuredDataID == "" || cfg.Options.AppName == "" || cfg.Options.Hostname == "" {
		return nil, errors.New("syslog sink: the options must be parsed by syslogOptions")
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	host, addr, err := syslogAddr(cfg.Target)
	if err != nil {
		return nil, err
	}
	serverName := host
	if cfg.Options.ServerName != "" {
		serverName = cfg.Options.ServerName
	}
	tlsCfg := &tls.Config{MinVersion: tls.VersionTLS12, ServerName: serverName, RootCAs: cfg.RootCAs}
	if source := cfg.ClientCert; source != nil {
		tlsCfg.GetClientCertificate = func(info *tls.CertificateRequestInfo) (*tls.Certificate, error) {
			k, err := source(info.Context())
			if err != nil {
				return nil, err
			}
			return k.tlsCertificate(), nil
		}
	}
	return &SyslogSink{cfg: cfg, host: host, addr: addr, tlsCfg: tlsCfg}, nil
}

// Name is the sink's type name; the factory gives it the record's.
func (*SyslogSink) Name() string { return "syslog" }

// Close closes the connection.
func (s *SyslogSink) Close(context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.dropConn()
}

func (s *SyslogSink) dropConn() error {
	if s.conn == nil {
		return nil
	}
	err := s.conn.Close()
	s.conn = nil
	return err
}

// Send writes the events in order and settles each once its bytes were
// written to the TLS connection. An event the format cannot write is
// refused on its own (*PermanentError). A write that fails drops the
// connection: the next Send reconnects and writes the replay window again
// before anything new.
func (s *SyslogSink) Send(ctx context.Context, events []Event) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	settled := 0
	for start := 0; start < len(events); start += syslogSendBatchSize {
		end := min(start+syslogSendBatchSize, len(events))
		n, err := s.sendChunk(ctx, events[start:end])
		settled += n
		if err != nil {
			return withSettled(settled, err)
		}
	}
	return nil
}

func (s *SyslogSink) sendChunk(ctx context.Context, events []Event) (int, error) {
	frames := make([][]byte, 0, len(events))
	for i, e := range events {
		msg, err := s.message(e)
		if err != nil {
			if n, werr := s.write(ctx, frames); werr != nil {
				return n, werr
			}
			return len(frames), &PermanentError{Err: err, Events: events[i : i+1]}
		}
		frames = append(frames, octetFrame(msg))
	}
	return s.write(ctx, frames)
}

// write writes frames, one at a time, reconnecting first when needed, and
// answers how many were written.
func (s *SyslogSink) write(ctx context.Context, frames [][]byte) (int, error) {
	if len(frames) == 0 {
		return 0, nil
	}
	if err := s.connect(ctx); err != nil {
		return 0, err
	}
	for i, frame := range frames {
		if err := s.writeFrame(ctx, frame); err != nil {
			return i, err
		}
		s.remember(frame)
	}
	return len(frames), nil
}

// writeFrame writes one frame under the user timeout as a write deadline
// (the fallback where TCP_USER_TIMEOUT does not exist, and a bound on a
// TLS write that the kernel buffer would block).
func (s *SyslogSink) writeFrame(ctx context.Context, frame []byte) error {
	// A socket deadline is on the real clock, whatever the sink's clock
	// (which times the replay window) says.
	deadline := time.Now().Add(s.cfg.Options.UserTimeout)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	_ = s.conn.SetWriteDeadline(deadline)
	if _, err := s.conn.Write(frame); err != nil {
		_ = s.dropConn()
		// In TLS 1.3 the server checks the client certificate after the
		// client's handshake is done, so its alert can come on a write.
		return refusedClientCertificate(fmt.Errorf("syslog sink: write to %s: %w", s.addr, err))
	}
	return nil
}

// connect dials when there is no connection, and writes the replay window
// again on a new one.
func (s *SyslogSink) connect(ctx context.Context) error {
	if s.conn != nil {
		return nil
	}
	dialCtx, cancel := context.WithTimeout(ctx, syslogDialTimeout)
	defer cancel()
	raw, err := s.cfg.Dial(dialCtx, "tcp", s.addr)
	if err != nil {
		return fmt.Errorf("syslog sink: dial %s: %w", s.addr, err)
	}
	if err := setUserTimeout(raw, s.cfg.Options.UserTimeout); err != nil {
		s.cfg.Logger.Warn("auditexport: the syslog socket's TCP user timeout could not be set; the write deadline bounds it", "sink_target", s.host, "err", err)
	}
	cfg, asked := s.connTLS()
	conn := tls.Client(raw, cfg)
	if err := conn.HandshakeContext(dialCtx); err != nil {
		_ = raw.Close()
		return refusedClientCertificate(fmt.Errorf("syslog sink: TLS handshake with %s: %w", s.addr, err))
	}
	if err := awaitClientCertificateVerdict(conn, *asked); err != nil {
		_ = raw.Close()
		return refusedClientCertificate(fmt.Errorf("syslog sink: TLS handshake with %s: %w", s.addr, err))
	}
	s.conn = conn
	s.expire()
	for _, entry := range s.ring[s.head:] {
		if err := s.writeFrame(ctx, entry.frame); err != nil {
			return fmt.Errorf("syslog sink: replay after reconnect: %w", err)
		}
		s.replayed++
	}
	return nil
}

// remember adds a written frame to the replay window and drops what fell
// out of it. The ring is bounded by time, by count (maxReplayEvents) and by
// size (maxReplayBytes): the oldest frames go first.
func (s *SyslogSink) remember(frame []byte) {
	s.ring = append(s.ring, ringEntry{at: s.cfg.Now(), frame: frame})
	s.ringBytes += len(frame)
	s.expire()
	for s.ringLen() > maxReplayEvents || s.ringBytes > maxReplayBytes {
		s.dropOldest()
	}
	s.compact()
}

// ringLen is the number of live frames.
func (s *SyslogSink) ringLen() int { return len(s.ring) - s.head }

func (s *SyslogSink) expire() {
	cut := s.cfg.Now().Add(-s.cfg.Options.ReplayWindow)
	for s.ringLen() > 0 && s.ring[s.head].at.Before(cut) {
		s.dropOldest()
	}
}

// dropOldest drops the oldest live frame and its reference.
func (s *SyslogSink) dropOldest() {
	s.ringBytes -= len(s.ring[s.head].frame)
	s.ring[s.head] = ringEntry{}
	s.head++
}

// compact moves the live frames to the front once the dropped prefix is
// at least as long as they are, so each frame is copied O(1) times on
// average.
func (s *SyslogSink) compact() {
	if s.head == 0 || s.head < s.ringLen() {
		return
	}
	n := copy(s.ring, s.ring[s.head:])
	clear(s.ring[n:])
	s.ring = s.ring[:n]
	s.head = 0
}

// octetFrame frames a message for octet counting (RFC 6587 section 3.4.1,
// RFC 5425 section 4.3): the decimal length in octets, a space, the
// message.
func octetFrame(msg []byte) []byte {
	out := make([]byte, 0, len(msg)+8)
	out = strconv.AppendInt(out, int64(len(msg)), 10)
	out = append(out, ' ')
	return append(out, msg...)
}

// loadCAFile reads a PEM CA bundle.
func loadCAFile(path string) (*x509.CertPool, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("options.%s cannot be read", OptionCAFile)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(raw) {
		return nil, fmt.Errorf("options.%s holds no PEM certificate", OptionCAFile)
	}
	return pool, nil
}

// tlsCertificate is the TLS client certificate of a client key document.
func (k ClientKey) tlsCertificate() *tls.Certificate {
	return &tls.Certificate{Certificate: k.der, PrivateKey: k.signer, Leaf: k.cert}
}

// sealedClientCert parses an administrator sink's optional client_key
// (absent: no client certificate, nil). A stored value that does not parse
// fails the build: the sink never connects without the certificate it was
// given.
func sealedClientCert(raw []byte) (func(context.Context) (ClientKey, error), error) {
	if len(raw) == 0 {
		return nil, nil
	}
	k, err := parseTLSClientKey(raw)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", SecretClientKey, err)
	}
	return func(context.Context) (ClientKey, error) { return k, nil }, nil
}

// buildSyslog builds an operator syslog sink, its client certificate from
// the mounted clientKeyFile.
func (f *SinkFactory) buildSyslog(def SinkDefinition) (builtSink, error) {
	var cert func(context.Context) (ClientKey, error)
	if path := secretPath(f.SecretsDir, def, OptionClientKeyFile); path != "" {
		var err error
		if cert, err = FileTLSClientKey(path, fmt.Sprintf("sink %q %s", def.Name, OptionClientKeyFile), nil); err != nil {
			return builtSink{}, err
		}
	}
	return f.newSyslogSink(def, cert)
}

// newSyslogSink builds a syslog sink over the audit export egress guard.
func (f *SinkFactory) newSyslogSink(def SinkDefinition, cert func(context.Context) (ClientKey, error)) (builtSink, error) {
	opts, err := syslogOptions(def.Options)
	if err != nil {
		return builtSink{}, fmt.Errorf("sink %q: %w", def.Name, err)
	}
	dialer, err := guardedDialer(optionStrings(def.Options, OptionEgressAllowlist))
	if err != nil {
		return builtSink{}, fmt.Errorf("sink %q: options.%s: %w", def.Name, OptionEgressAllowlist, err)
	}
	var roots *x509.CertPool
	if opts.CAFile != "" {
		if roots, err = loadCAFile(opts.CAFile); err != nil {
			return builtSink{}, fmt.Errorf("sink %q: %w", def.Name, err)
		}
	}
	sink, err := NewSyslogSink(SyslogConfig{Target: def.Target, Format: def.Format, Options: opts, Dial: dialer.DialContext,
		RootCAs: roots, ClientCert: cert, Logger: f.logger()})
	if err != nil {
		return builtSink{}, fmt.Errorf("sink %q: %w", def.Name, err)
	}
	return builtSink{sink: named(sink, def.Name), close: sink.Close}, nil
}

// The TLS alerts (RFC 8446 section 6.2) with which a syslog receiver refuses
// the certificate this sink presents. A receiver that sends one refuses the
// credential, as a 401 does on the webhook: the sink pauses (E4.16) and
// rotating the client certificate resumes it.
var clientCertificateAlerts = map[uint8]bool{
	42:  true, // bad_certificate
	44:  true, // certificate_revoked
	45:  true, // certificate_expired
	48:  true, // unknown_ca
	49:  true, // access_denied
	116: true, // certificate_required
}

// refusedClientCertificate wraps err in ErrCredentialRefused when the
// receiver sent one of clientCertificateAlerts. Only an alert the receiver
// sent counts: crypto/tls reports it as a *net.OpError "remote error" around
// the alert code. When this sink refuses the receiver's certificate, that
// is not the receiver refusing our credential, and the failure stays
// transient. So does any other handshake or network failure.
func refusedClientCertificate(err error) error {
	var op *net.OpError
	if !errors.As(err, &op) || op.Op != "remote error" || op.Err == nil {
		return err
	}
	code := reflect.ValueOf(op.Err)
	if code.Kind() != reflect.Uint8 || !clientCertificateAlerts[uint8(code.Uint())] {
		return err
	}
	return fmt.Errorf("%w: %w", ErrCredentialRefused, err)
}

// clientCertificateVerdictWait bounds the read after a TLS 1.3 handshake in
// which the receiver asked for a client certificate. In TLS 1.3 the client's
// handshake ends before the receiver has checked the certificate, so a
// refusal comes as an alert after it. Without this read, the events written
// next would count as delivered although the receiver refused them.
const clientCertificateVerdictWait = 250 * time.Millisecond

// connTLS is the configuration of one connection. asked is set when the
// receiver asks for a client certificate.
func (s *SyslogSink) connTLS() (*tls.Config, *bool) {
	asked := new(bool)
	cfg := s.tlsCfg.Clone()
	present := s.tlsCfg.GetClientCertificate
	cfg.GetClientCertificate = func(info *tls.CertificateRequestInfo) (*tls.Certificate, error) {
		*asked = true
		if present == nil {
			return &tls.Certificate{}, nil
		}
		return present(info)
	}
	return cfg, asked
}

// awaitClientCertificateVerdict reads once, for a short time, after a TLS
// 1.3 handshake in which the receiver asked for a client certificate. A
// syslog receiver sends no data: a timeout means that it accepted the
// certificate, and an alert that it refused it. TLS 1.2 checks the
// certificate inside the handshake, so it needs no read.
func awaitClientCertificateVerdict(conn *tls.Conn, asked bool) error {
	if !asked || conn.ConnectionState().Version < tls.VersionTLS13 {
		return nil
	}
	_ = conn.SetReadDeadline(time.Now().Add(clientCertificateVerdictWait))
	defer func() { _ = conn.SetReadDeadline(time.Time{}) }()
	var one [1]byte
	_, err := conn.Read(one[:])
	var timeout net.Error
	if err == nil || errors.As(err, &timeout) && timeout.Timeout() {
		return nil
	}
	return err
}
