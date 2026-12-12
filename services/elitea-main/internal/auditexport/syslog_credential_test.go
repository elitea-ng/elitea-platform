package auditexport

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"math/big"
	"net"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// startVerifyingSyslogReceiver is a TLS syslog receiver that requires a
// client certificate issued by a CA in clientCAs.
func startVerifyingSyslogReceiver(t *testing.T, clientCAs *x509.CertPool) *tlsSyslogReceiver {
	t.Helper()
	srv := httptest.NewUnstartedServer(nil)
	srv.StartTLS()
	cert := srv.TLS.Certificates[0]
	roots := x509.NewCertPool()
	roots.AddCert(srv.Certificate())
	srv.Close()
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{
		Certificates: []tls.Certificate{cert}, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: clientCAs,
	})
	if err != nil {
		t.Fatal(err)
	}
	r := &tlsSyslogReceiver{ln: ln, roots: roots}
	go r.accept()
	t.Cleanup(func() { _ = ln.Close(); r.kill() })
	return r
}

// syslogSinkWithClientCert builds a sink to r that presents the client
// certificate in pem (none when pem is nil) and trusts roots.
func syslogSinkWithClientCert(t *testing.T, r *tlsSyslogReceiver, pem []byte, roots *x509.CertPool) *SyslogSink {
	t.Helper()
	opts, err := syslogOptions(map[string]any{OptionServerName: "example.com"})
	if err != nil {
		t.Fatal(err)
	}
	dialer, err := guardedDialer([]string{"127.0.0.1"})
	if err != nil {
		t.Fatal(err)
	}
	cfg := SyslogConfig{Target: "syslog+tls://" + r.ln.Addr().String(), Format: FormatCEF, Options: opts,
		Dial: dialer.DialContext, RootCAs: roots, Now: time.Now}
	if pem != nil {
		file := filepath.Join(t.TempDir(), "client.pem")
		if err := os.WriteFile(file, pem, 0o600); err != nil {
			t.Fatal(err)
		}
		source, err := FileTLSClientKey(file, "clientKeyFile", time.Now)
		if err != nil {
			t.Fatal(err)
		}
		cfg.ClientCert = source
	}
	s, err := NewSyslogSink(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close(context.Background()) })
	return s
}

// expiredKeyPEM is a self-signed client certificate whose validity ended
// an hour ago.
func expiredKeyPEM(t *testing.T) ([]byte, *x509.Certificate) {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "elitea-audit-export"},
		NotBefore: time.Now().Add(-48 * time.Hour), NotAfter: time.Now().Add(-time.Hour),
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}, BasicConstraintsValid: true, IsCA: true,
		KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &k.PublicKey, k)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(k)
	if err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	_ = pem.Encode(&b, &pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})
	_ = pem.Encode(&b, &pem.Block{Type: "CERTIFICATE", Bytes: der})
	return b.Bytes(), cert
}

// A receiver that refuses the client certificate (one this sink presents
// that it does not trust, or none where it requires one) refuses the
// credential: the failure classifies as a refused credential, so the sink
// pauses and is never dead-lettered.
func TestASyslogReceiverThatRefusesTheClientCertificatePausesTheSink(t *testing.T) {
	untrusted, _ := testKeyPEM(t, true)
	expired, expiredCert := expiredKeyPEM(t)
	trustsExpired := x509.NewCertPool()
	trustsExpired.AddCert(expiredCert)
	for _, c := range []struct {
		name      string
		pem       []byte
		clientCAs *x509.CertPool
		version   uint16
	}{
		{"an untrusted client certificate, TLS 1.3", untrusted, x509.NewCertPool(), tls.VersionTLS13},
		{"an untrusted client certificate, TLS 1.2", untrusted, x509.NewCertPool(), tls.VersionTLS12},
		{"an expired client certificate", expired, trustsExpired, tls.VersionTLS13},
		{"no client certificate", nil, x509.NewCertPool(), tls.VersionTLS13},
	} {
		r := startVerifyingSyslogReceiver(t, c.clientCAs)
		s := syslogSinkWithClientCert(t, r, c.pem, r.roots)
		s.tlsCfg.MaxVersion = c.version
		// The first Send already fails: no event counts as delivered to a
		// receiver that refused the certificate.
		err := s.Send(context.Background(), testEvents(1, 1))
		if !errors.Is(err, ErrCredentialRefused) || ClassifyFailure(err) != FailureCredentialRefused {
			t.Fatalf("%s: %v (class %s), want a refused credential", c.name, err, ClassifyFailure(err))
		}
		if r.count() != 0 {
			t.Fatalf("%s: the receiver has %d messages", c.name, r.count())
		}
	}
}

// A receiver that accepts the client certificate costs one short read per
// connection and delivers the events.
func TestASyslogReceiverThatAcceptsTheClientCertificateDelivers(t *testing.T) {
	pemKey, cert := testKeyPEM(t, true)
	trusts := x509.NewCertPool()
	trusts.AddCert(cert)
	r := startVerifyingSyslogReceiver(t, trusts)
	s := syslogSinkWithClientCert(t, r, pemKey, r.roots)
	if err := s.Send(context.Background(), testEvents(1, 1)); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the message", func() bool { return r.count() == 1 })
}

// When this sink refuses the receiver's certificate, the receiver did not
// refuse our credential: the failure stays transient, and the sink is not
// paused. So does a receiver that is not there.
func TestASyslogServerCertificateWeDoNotTrustStaysTransient(t *testing.T) {
	r := newTLSSyslogReceiver(t)
	err := syslogSinkWithClientCert(t, r, nil, x509.NewCertPool()).Send(context.Background(), testEvents(1, 1))
	if err == nil || errors.Is(err, ErrCredentialRefused) || ClassifyFailure(err) != FailureTransient {
		t.Fatalf("an untrusted server certificate: %v (class %s), want transient", err, ClassifyFailure(err))
	}
	// Any other alert the receiver sends stays transient too.
	other := &net.OpError{Op: "remote error", Err: remoteAlertForTest(80)} // internal_error
	if got := refusedClientCertificate(other); errors.Is(got, ErrCredentialRefused) {
		t.Fatalf("an internal_error alert is %v, want transient", got)
	}
}

// remoteAlertForTest is a uint8 error, as crypto/tls's unexported alert
// type is.
type remoteAlertForTest uint8

func (remoteAlertForTest) Error() string { return "tls: alert" }
