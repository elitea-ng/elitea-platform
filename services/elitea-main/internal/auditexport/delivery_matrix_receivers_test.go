package auditexport

// The receivers of the delivery matrix (delivery_matrix_integration_test.go):
// each row's real sink in front of an exporttest receiver, or of an
// in-process RFC 5425 receiver, through a stable TCP forwarder. A sink keeps
// its configured target, as in production; stopping the receiver makes every
// connection to the target fail (the forwarder accepts and closes), and the
// restored receiver is reached at the same target.

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/observability"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auditexport/exporttest"
)

// forwarder is a stable loopback address in front of a backend whose own
// address changes on a restart. It forwards bytes, so TLS passes through.
type forwarder struct {
	ln      net.Listener
	backend func() string // host:port, "" while down
	mu      sync.Mutex
	conns   []net.Conn
}

func newForwarder(t *testing.T, backend func() string) *forwarder {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f := &forwarder{ln: ln, backend: backend}
	go f.serve()
	t.Cleanup(func() { _ = ln.Close(); f.drop() })
	return f
}

func (f *forwarder) addr() string { return f.ln.Addr().String() }

func (f *forwarder) serve() {
	for {
		client, err := f.ln.Accept()
		if err != nil {
			return
		}
		go f.forward(client)
	}
}

func (f *forwarder) forward(client net.Conn) {
	addr := f.backend()
	if addr == "" {
		_ = client.Close()
		return
	}
	server, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err != nil {
		_ = client.Close()
		return
	}
	f.mu.Lock()
	f.conns = append(f.conns, client, server)
	f.mu.Unlock()
	done := make(chan struct{}, 2)
	pipe := func(dst, src net.Conn) {
		_, _ = io.Copy(dst, src)
		done <- struct{}{}
	}
	go pipe(server, client)
	go pipe(client, server)
	<-done
	_ = client.Close()
	_ = server.Close()
}

// drop closes every forwarded connection: a killed receiver drops its
// connections from its side.
func (f *forwarder) drop() {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.conns {
		_ = c.Close()
	}
	f.conns = nil
}

// hostPort is the host:port of a receiver's URL, "" when it has none.
func hostPort(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return u.Host
}

// stoppable is a receiver of exporttest.
type stoppable interface {
	Stop(t *testing.T) error
	Restart(t *testing.T)
	URL() string
}

// forwardedTo puts a receiver behind a forwarder and returns its stable URL
// and the kill and restore switches. down is read by the backend so a
// stopped receiver is not dialled at its old address.
func forwardedTo(t *testing.T, r stoppable) (stableURL string, stop, restart func()) {
	t.Helper()
	var down atomic.Bool
	f := newForwarder(t, func() string {
		if down.Load() {
			return ""
		}
		return hostPort(r.URL())
	})
	return "http://" + f.addr(), func() {
			down.Store(true)
			_ = r.Stop(t) // reports the listener already closed by the server's Close
			f.drop()
		}, func() {
			r.Restart(t)
			down.Store(false)
		}
}

// webhookDeliveries reads the events of the recorded batches: the envelope
// event's event_id and delivery_seq, or for ocsf metadata.uid and
// unmapped.delivery_seq.
func webhookDeliveries(t *testing.T, batches []exporttest.WebhookBatch) []matrixDelivery {
	t.Helper()
	var out []matrixDelivery
	for _, b := range batches {
		for _, e := range b.Events {
			out = append(out, decodeDelivery(t, []byte(e.Body)))
		}
	}
	return out
}

func decodeDelivery(t *testing.T, raw []byte) matrixDelivery {
	t.Helper()
	var e struct {
		EventID     string `json:"event_id"`
		DeliverySeq int64  `json:"delivery_seq"`
		Metadata    struct {
			UID string `json:"uid"`
		} `json:"metadata"`
		Unmapped struct {
			DeliverySeq int64 `json:"delivery_seq"`
		} `json:"unmapped"`
	}
	if err := json.Unmarshal(raw, &e); err != nil {
		t.Fatalf("a received event is not JSON: %v", err)
	}
	if e.EventID == "" {
		return matrixDelivery{eventID: e.Metadata.UID, seq: e.Unmapped.DeliverySeq}
	}
	return matrixDelivery{eventID: e.EventID, seq: e.DeliverySeq}
}

// refuseEvent refuses an event in either form: the envelope's event_id,
// or an ocsf event's uid (metadata.uid; finding_info.uid is the same id).
func refuseEvent(r *exporttest.WebhookReceiver, eventID string) {
	r.RefuseBodyContaining(`"event_id":"`+eventID+`"`, http.StatusBadRequest)
	r.RefuseBodyContaining(`"uid":"`+eventID+`"`, http.StatusBadRequest) // ocsf: metadata.uid
}

// matrixWebhook is a webhook with one attempt per offer: the relay and the
// pipeline own the retry.
func matrixWebhook(t *testing.T, cfg WebhookConfig) Sink {
	t.Helper()
	cfg.Client = allowLoopback(t)
	cfg.MaxAttempts = 1
	cfg.Sleep = func(context.Context, time.Duration) error { return nil }
	sink, err := NewWebhookSink(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return sink
}

func otlpTarget(t *testing.T) *matrixTarget {
	t.Helper()
	r := exporttest.NewOTLPReceiver(t)
	target, stop, restart := forwardedTo(t, r)
	exporter, err := observability.NewLogsExporter(context.Background(), observability.LogsConfig{
		ServiceName: "elitea-main-test", Endpoint: target, Protocol: observability.LogsProtocolHTTP,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = exporter.Shutdown(context.Background()) })
	sink, err := NewOTLPSink(exporter)
	if err != nil {
		t.Fatal(err)
	}
	refused := make([]int, 1000)
	for i := range refused {
		refused[i] = http.StatusUnauthorized
	}
	return &matrixTarget{sink: sink, stop: stop, restart: restart,
		refuse: func(on bool) {
			// The collector answers 401 (an expired API key in the headers)
			// until it accepts again.
			if on {
				r.SetStatus(refused...)
			} else {
				r.SetStatus()
			}
		},
		received: func() []matrixDelivery {
			var out []matrixDelivery
			for _, e := range r.AllEvents(t) {
				seq, _ := strconv.ParseInt(e.Attributes["elitea.audit.delivery_seq"], 10, 64)
				out = append(out, matrixDelivery{eventID: e.EventID, seq: seq})
			}
			return out
		}}
}

// hmacWebhookTarget is a signed webhook of format and framing; a refused
// credential is a key the receiver does not hold (it answers 401).
func hmacWebhookTarget(t *testing.T, format, framing string) *matrixTarget {
	t.Helper()
	r := exporttest.NewWebhookReceiver(t, exporttest.SigningKey{ID: matrixKey.ID, Secret: matrixKey.Secret, Created: matrixKey.Created})
	target, stop, restart := forwardedTo(t, r)
	key := &rotatingSigningKey{}
	key.v.Store(&matrixKey)
	sink := matrixWebhook(t, WebhookConfig{URL: target, Keys: key.source(), Format: format, Framing: framing})
	return &matrixTarget{sink: sink, stop: stop, restart: restart,
		refuse: func(on bool) {
			if on {
				key.v.Store(&matrixUnknownKey)
			} else {
				key.v.Store(&matrixKey)
			}
		},
		refuseContent: func(id string) { refuseEvent(r, id) },
		received:      func() []matrixDelivery { return webhookDeliveries(t, r.Batches()) }}
}

// staticHeaderTarget is a webhook that sends an intake key, signed too
// when hmac; a refused credential is a key the intake no longer takes.
func staticHeaderTarget(t *testing.T, hmac bool) *matrixTarget {
	t.Helper()
	var r *exporttest.WebhookReceiver
	mode := AuthModeStaticHeader
	creds := WebhookCredentials{}
	if hmac {
		mode = AuthModeStaticHeaderHMAC
		r = exporttest.NewWebhookReceiver(t, exporttest.SigningKey{ID: matrixKey.ID, Secret: matrixKey.Secret, Created: matrixKey.Created})
		creds.Keys = fixedKeys(matrixKey)
	} else {
		r = exporttest.NewWebhookReceiver(t)
		r.AcceptUnsigned()
	}
	const good = "matrix-intake-key-0123456789"
	r.RequireHeader(pauseHeader, good)
	key := &rotatingKey{v: good}
	creds.Headers = key.source()
	auth, err := WebhookAuthenticators(mode, creds)
	if err != nil {
		t.Fatal(err)
	}
	target, stop, restart := forwardedTo(t, r)
	sink := matrixWebhook(t, WebhookConfig{URL: target, Keys: creds.Keys, Authenticators: auth})
	return &matrixTarget{sink: sink, stop: stop, restart: restart,
		refuse: func(on bool) {
			if on {
				key.set("an-expired-intake-key-0123456789")
			} else {
				key.set(good)
			}
		},
		refuseContent: func(id string) { refuseEvent(r, id) },
		received:      func() []matrixDelivery { return webhookDeliveries(t, r.Batches()) }}
}

// hecTarget is a splunk_hec sink to the HEC mock; a refused credential is
// a token the mock does not take (401 code 3).
func hecTarget(t *testing.T, ack string) *matrixTarget {
	t.Helper()
	mock := exporttest.NewHECReceiver(t, hecTestToken)
	if ack == AckOff {
		mock.AckDisabled()
	}
	target, stop, restart := forwardedTo(t, mock)
	var token atomic.Value
	token.Store(hecTestToken)
	auth, err := WebhookAuthenticators(AuthModeHECToken, WebhookCredentials{HECToken: func(context.Context) (SecretValue, error) {
		return NewSecretValue(token.Load().(string)), nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	sink := matrixWebhook(t, WebhookConfig{URL: target + "/services/collector/event", Authenticators: auth,
		Format: FormatSplunkHEC, HEC: &HECOptions{Ack: ack, AckTimeout: DefaultAckTimeout}})
	return &matrixTarget{sink: sink, stop: stop, restart: restart,
		refuse: func(on bool) {
			if on {
				token.Store("an-expired-hec-token-0000-0000-000000")
			} else {
				token.Store(hecTestToken)
			}
		},
		refuseContent: mock.RefuseEvent,
		received: func() []matrixDelivery {
			var out []matrixDelivery
			for _, e := range mock.Events() {
				out = append(out, decodeDelivery(t, e.Event))
			}
			return out
		}}
}

// oauth2Target is a webhook with OAuth2 client credentials to a bearer
// intake; a refused credential is an intake that refuses every token
// (401 on the request and on the one refreshed retry).
func oauth2Target(t *testing.T) *matrixTarget {
	t.Helper()
	endpoint := exporttest.NewTokenEndpoint(t, testOAuthClientID)
	endpoint.RequireSecret(testOAuthSecret)
	intake := exporttest.NewBearerIntake(t, endpoint)
	target, stop, restart := forwardedTo(t, intake)
	auth, err := NewOAuth2Authenticator(OAuth2Config{
		Options:     OAuth2Options{TokenURL: endpoint.URL(), ClientID: testOAuthClientID, ClientAuth: OAuth2ClientSecret},
		Credentials: secretCreds(testOAuthSecret), Client: endpoint.Client(),
	})
	if err != nil {
		t.Fatal(err)
	}
	sink := matrixWebhook(t, WebhookConfig{URL: target, Authenticators: []Authenticator{auth}, Framing: FramingJSONArray})
	return &matrixTarget{sink: sink, stop: stop, restart: restart,
		refuse:        intake.RefuseAll,
		refuseContent: func(id string) { refuseEvent(intake.WebhookReceiver, id) },
		received:      func() []matrixDelivery { return webhookDeliveries(t, intake.Batches()) }}
}

// matrixSyslog is an in-process RFC 5425 receiver that verifies the
// client certificate and can be stopped and restored on a new port.
type matrixSyslog struct {
	cert  tls.Certificate
	roots *x509.CertPool
	// trusted is the pool the receiver verifies client certificates with;
	// an empty pool refuses the sink's certificate.
	trusted atomic.Pointer[x509.CertPool]

	mu    sync.Mutex
	ln    net.Listener
	conns []net.Conn
	msgs  []string
}

func newMatrixSyslog(t *testing.T, clientCert *x509.Certificate) *matrixSyslog {
	t.Helper()
	srv := httptest.NewUnstartedServer(nil)
	srv.StartTLS()
	r := &matrixSyslog{cert: srv.TLS.Certificates[0], roots: x509.NewCertPool()}
	r.roots.AddCert(srv.Certificate())
	srv.Close()
	pool := x509.NewCertPool()
	pool.AddCert(clientCert)
	r.trusted.Store(pool)
	r.Restart(t)
	t.Cleanup(func() { _ = r.Stop(t) })
	return r
}

// URL is the receiver's address as a URL ("" while stopped).
func (r *matrixSyslog) URL() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.ln == nil {
		return ""
	}
	return "tcp://" + r.ln.Addr().String()
}

// Stop closes the listener and every connection; the messages are kept.
func (r *matrixSyslog) Stop(*testing.T) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.killLocked()
	if r.ln == nil {
		return nil
	}
	err := r.ln.Close()
	r.ln = nil
	return err
}

func (r *matrixSyslog) killLocked() {
	for _, c := range r.conns {
		_ = c.Close()
	}
	r.conns = nil
}

// Restart listens again on a new port.
func (r *matrixSyslog) Restart(t *testing.T) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	r.mu.Lock()
	r.ln = ln
	r.mu.Unlock()
	go r.accept(ln)
}

func (r *matrixSyslog) accept(ln net.Listener) {
	for {
		raw, err := ln.Accept()
		if err != nil {
			return
		}
		conn := tls.Server(raw, &tls.Config{Certificates: []tls.Certificate{r.cert},
			ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: r.trusted.Load()})
		r.mu.Lock()
		r.conns = append(r.conns, conn)
		r.mu.Unlock()
		go r.read(conn)
	}
}

func (r *matrixSyslog) read(conn net.Conn) {
	defer func() { _ = conn.Close() }()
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

// refuse makes the receiver refuse (or trust again) the client
// certificate; open connections are dropped, so the next one is verified.
func (r *matrixSyslog) refuse(on bool, cert *x509.Certificate) {
	pool := x509.NewCertPool()
	if !on {
		pool.AddCert(cert)
	}
	r.trusted.Store(pool)
	r.mu.Lock()
	r.killLocked()
	r.mu.Unlock()
}

var sdEventID = regexp.MustCompile(`event_id="([^"]*)"`)
var sdDeliverySeq = regexp.MustCompile(`delivery_seq="([0-9]+)"`)

// syslogDeliveries reads the event_id and delivery_seq of each message's
// structured data.
func syslogDeliveries(msgs []string) []matrixDelivery {
	var out []matrixDelivery
	for _, m := range msgs {
		id := sdEventID.FindStringSubmatch(m)
		if id == nil {
			continue
		}
		d := matrixDelivery{eventID: id[1]}
		if seq := sdDeliverySeq.FindStringSubmatch(m); seq != nil {
			d.seq, _ = strconv.ParseInt(seq[1], 10, 64)
		}
		out = append(out, d)
	}
	return out
}

// syslogTarget is a syslog sink of format with a client certificate to the
// in-process receiver. The sink's own clock is the real one: the replay
// window is what recovers the bytes written to a receiver that was killed,
// and the outage here lasts far less than it.
func syslogTarget(t *testing.T, format string) *matrixTarget {
	t.Helper()
	pemKey, cert := testKeyPEM(t, true)
	r := newMatrixSyslog(t, cert)
	var down atomic.Bool
	f := newForwarder(t, func() string {
		if down.Load() {
			return ""
		}
		return hostPort(r.URL())
	})
	file := filepath.Join(t.TempDir(), "client.pem")
	if err := os.WriteFile(file, pemKey, 0o600); err != nil {
		t.Fatal(err)
	}
	source, err := FileTLSClientKey(file, "clientKeyFile", time.Now)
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
	sink, err := NewSyslogSink(SyslogConfig{Target: "syslog+tls://" + f.addr(), Format: format, Options: opts,
		Dial: dialer.DialContext, RootCAs: r.roots, ClientCert: source, Now: time.Now})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sink.Close(context.Background()) })
	return &matrixTarget{sink: sink,
		stop: func() {
			down.Store(true)
			_ = r.Stop(t)
			f.drop()
		},
		restart: func() {
			r.Restart(t)
			down.Store(false)
		},
		refuse: func(on bool) {
			r.refuse(on, cert)
			f.drop()
		},
		received: func() []matrixDelivery {
			r.mu.Lock()
			defer r.mu.Unlock()
			return syslogDeliveries(r.msgs)
		}}
}

// rotatingSigningKey is the HMAC key a row signs with; the operator
// rotates it.
type rotatingSigningKey struct{ v atomic.Pointer[SigningKey] }

func (k *rotatingSigningKey) source() KeySource {
	return func() ([]SigningKey, error) { return []SigningKey{*k.v.Load()}, nil }
}

var (
	matrixKey = SigningKey{ID: "matrix-1", Secret: []byte("matrix-signing-secret-matrix-signing"), Created: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)}
	// matrixUnknownKey is a key the receiver does not hold: it answers 401.
	matrixUnknownKey = SigningKey{ID: "matrix-unknown", Secret: []byte("a-key-the-receiver-does-not-hold-00"), Created: matrixKey.Created}
)

// syslogNGTarget is a syslog sink of format to the real syslog-ng of the
// audit-export-syslog job (syslog_integration_test.go). Killing it
// restarts the container, so its connections drop from the receiver's
// side; its records file outlives the restart. The sink's APP-NAME is its
// own, and only the records with it are read.
func syslogNGTarget(t *testing.T, r syslogNG, format string) *matrixTarget {
	t.Helper()
	engine := os.Getenv("ELITEA_TEST_SYSLOG_ENGINE")
	if engine == "" {
		engine = "docker"
	}
	// The container is stopped while down and started on restore: a
	// restart in one step would be an outage too short to see.
	container := func(verb string) {
		if out, err := exec.Command(engine, verb, r.container).CombinedOutput(); err != nil {
			t.Fatalf("%s the receiver: %v: %s", verb, err, out)
		}
	}
	app := fmt.Sprintf("matrix%d", time.Now().UnixNano()%1_000_000_000_000)
	return &matrixTarget{sink: r.sink(t, format, map[string]any{OptionSyslogAppName: app}), external: true,
		stop: func() { container("stop") },
		restart: func() {
			container("start")
			deadline := time.Now().Add(30 * time.Second)
			for {
				conn, err := tls.Dial("tcp", r.addr, &tls.Config{RootCAs: r.roots, ServerName: "syslog-ng.test"})
				if err == nil {
					_ = conn.Close()
					return
				}
				if time.Now().After(deadline) {
					t.Fatalf("syslog-ng did not come back: %v", err)
				}
				time.Sleep(200 * time.Millisecond)
			}
		},
		received: func() []matrixDelivery {
			var out []matrixDelivery
			key := "_SDATA." + DefaultStructuredDataID + "."
			for _, rec := range r.records(t) {
				id := rec[key+"event_id"]
				if id == "" || rec["PROGRAM"] != app {
					continue
				}
				seq, _ := strconv.ParseInt(rec[key+"delivery_seq"], 10, 64)
				out = append(out, matrixDelivery{eventID: id, seq: seq})
			}
			return out
		}}
}
