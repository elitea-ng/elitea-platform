// signal_keys_test.go — ADR-0058 E0.14d (#2640). The gateway starts and
// serves a model call with either security signal key absent, and with both,
// and gateway_signal_key_state on the running gateway's /metrics names the
// missing key. These tests build and start the real binary: a handler test
// cannot prove that main() keeps serving without a key.
package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"

	gatewayv1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/gateway/v1"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/grpcapi"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/llmproxy"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/signalkeys"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/signalpub"
)

const signalKeysIdentitySecret = "signal-keys-test-identity-0123456789"

// mtlsPair is a throwaway CA with a gateway server certificate and an
// elitea-main client certificate.
type mtlsPair struct {
	env    []string
	client *tls.Config
}

func newMTLSPair(t *testing.T) mtlsPair {
	t.Helper()
	dir := t.TempDir()
	caPub, caKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	caTemplate := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "signal keys test CA"},
		NotBefore: now.Add(-time.Minute), NotAfter: now.Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTemplate, caTemplate, caPub, caKey)
	if err != nil {
		t.Fatal(err)
	}
	ca, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatal(err)
	}
	issue := func(serial int64, dns string, usage x509.ExtKeyUsage) ([]byte, ed25519.PrivateKey) {
		pub, key, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		der, err := x509.CreateCertificate(rand.Reader, &x509.Certificate{
			SerialNumber: big.NewInt(serial), DNSNames: []string{dns},
			NotBefore: now.Add(-time.Minute), NotAfter: now.Add(time.Hour),
			KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{usage},
		}, ca, pub, caKey)
		if err != nil {
			t.Fatal(err)
		}
		return der, key
	}
	write := func(name, kind string, der []byte) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: der}), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	serverDER, serverKey := issue(2, "elitea-llm-gateway", x509.ExtKeyUsageServerAuth)
	serverPKCS8, err := x509.MarshalPKCS8PrivateKey(serverKey)
	if err != nil {
		t.Fatal(err)
	}
	clientDER, clientKey := issue(3, "elitea-main", x509.ExtKeyUsageClientAuth)
	roots := x509.NewCertPool()
	roots.AddCert(ca)
	return mtlsPair{
		env: []string{
			"GATEWAY_TLS_CA_FILE=" + write("ca.crt", "CERTIFICATE", caDER),
			"GATEWAY_TLS_CERT_FILE=" + write("tls.crt", "CERTIFICATE", serverDER),
			"GATEWAY_TLS_KEY_FILE=" + write("tls.key", "PRIVATE KEY", serverPKCS8),
			"GATEWAY_GRPC_ADDR=127.0.0.1:0",
			"GATEWAY_GRPC_CLIENTS=dns:elitea-main",
			// The credential service client is required at start-up (#2974).
			"GATEWAY_CREDENTIAL_TLS_CA_FILE=" + filepath.Join(dir, "ca.crt"),
			// A GUID names the public project, so the start does not wait for an
			// elitea-main that these tests do not run (an empty setting asks it).
			"ELITEA_AI_PROJECT_ID=0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d",
			"GATEWAY_CREDENTIAL_TLS_CERT_FILE=" + filepath.Join(dir, "tls.crt"),
			"GATEWAY_CREDENTIAL_TLS_KEY_FILE=" + filepath.Join(dir, "tls.key"),
		},
		client: &tls.Config{
			MinVersion:   tls.VersionTLS13,
			Certificates: []tls.Certificate{{Certificate: [][]byte{clientDER}, PrivateKey: clientKey}},
			RootCAs:      roots,
			ServerName:   "elitea-llm-gateway",
		},
	}
}

// signalKeyFiles writes a content digest key file and a signing key file in
// the documented formats and returns their paths.
func signalKeyFiles(t *testing.T) (digest, signing string) {
	t.Helper()
	dir := t.TempDir()
	raw := make([]byte, 32)
	_, _ = rand.Read(raw)
	digestDoc, _ := json.Marshal(map[string]any{"keys": []map[string]string{{
		"id": "dig-1", "secret": base64.StdEncoding.EncodeToString(raw), "created": "2026-12-01T00:00:00Z",
	}}})
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	signingDoc, _ := json.Marshal(map[string]any{"keys": []map[string]string{{
		"id": "sig-1", "private_key": string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})), "created": "2026-12-01T00:00:00Z",
	}}})
	digest, signing = filepath.Join(dir, "content-digest-key.json"), filepath.Join(dir, "signing-key.json")
	for path, content := range map[string][]byte{digest: digestDoc, signing: signingDoc} {
		if err := os.WriteFile(path, content, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return digest, signing
}

// environWithout is the process environment without the signal key
// variables, so a developer's shell cannot decide a case.
func environWithout() []string {
	var out []string
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, signalkeys.ContentDigestKeyFileEnv+"=") || strings.HasPrefix(kv, signalkeys.SigningKeyFileEnv+"=") {
			continue
		}
		out = append(out, kv)
	}
	return out
}

// waitForLogAddr reads the address of the first JSON log line with msg.
func waitForLogAddr(t *testing.T, log *safeBuffer, msg string) string {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		for _, line := range strings.Split(log.String(), "\n") {
			var rec struct {
				Msg  string `json:"msg"`
				Addr string `json:"addr"`
			}
			if json.Unmarshal([]byte(line), &rec) == nil && rec.Msg == msg {
				if _, port, err := net.SplitHostPort(rec.Addr); err == nil && port != "0" {
					return rec.Addr
				}
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("the gateway did not log %q in 30s\nlog:\n%s", msg, log.String())
	return ""
}

// listModels makes the model call elitea-main makes for the model list, over
// the gRPC listener with mutual TLS and a signed identity.
func listModels(t *testing.T, addr string, clientTLS *tls.Config) int32 {
	t.Helper()
	conn, err := grpc.NewClient(addr, grpc.WithTransportCredentials(credentials.NewTLS(clientTLS)))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	signed := http.Header{}
	llmproxy.SignIdentityHeaders(signed, []byte(signalKeysIdentitySecret), "00000000-0000-0000-0000-000000000005", "00000000-0000-0000-0000-000000000001", "", "")
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	ctx = metadata.AppendToOutgoingContext(ctx,
		"x-elitea-project-id", "00000000-0000-0000-0000-000000000005", "x-elitea-user-id", "00000000-0000-0000-0000-000000000001",
		"x-elitea-identity-signature", signed.Get("X-Elitea-Identity-Signature"))
	resp, err := gatewayv1.NewGatewayServiceClient(conn).ListModels(ctx, &gatewayv1.ListModelsRequest{Request: &gatewayv1.HttpRequest{
		Head: &gatewayv1.HttpRequestHead{Method: http.MethodGet, Path: "/llm/v1/models"},
	}})
	if err != nil {
		t.Fatalf("ListModels: %v", err)
	}
	return resp.GetResponse().GetHead().GetStatusCode()
}

// TestTheGatewayServesWithEachSignalKeyAbsent starts the gateway with the
// content digest key absent, with the signing key absent, with both absent
// and with both present. Each time it serves a model call, and its scrape
// reports `missing` (0) for an absent key and `present` (1) for the other.
func TestTheGatewayServesWithEachSignalKeyAbsent(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "elitea-llm-gateway")
	build := exec.CommandContext(t.Context(), "go", "build", "-o", bin, ".")
	build.Env = append(os.Environ(), "GOWORK=off")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build the gateway: %v\n%s", err, out)
	}
	digest, signing := signalKeyFiles(t)
	keyBytes := []string{}
	for _, path := range []string{digest, signing} {
		raw, _ := os.ReadFile(path)
		var doc struct {
			Keys []map[string]string `json:"keys"`
		}
		_ = json.Unmarshal(raw, &doc)
		for _, field := range []string{"secret", "private_key"} {
			if v := doc.Keys[0][field]; v != "" {
				keyBytes = append(keyBytes, v)
				for line := range strings.SplitSeq(v, "\n") {
					if len(line) > 16 && !strings.HasPrefix(line, "-----") {
						keyBytes = append(keyBytes, line)
					}
				}
			}
		}
	}

	cases := []struct {
		name          string
		env           []string
		digestState   int
		signingState  int
		missingLogged []signalkeys.Kind
	}{
		{"content digest key absent", []string{signalkeys.SigningKeyFileEnv + "=" + signing}, 0, 1, []signalkeys.Kind{signalkeys.KindGatewayContentDigest}},
		{"signing key absent", []string{signalkeys.ContentDigestKeyFileEnv + "=" + digest}, 1, 0, []signalkeys.Kind{signalkeys.KindGatewaySigning}},
		{"both absent", nil, 0, 0, []signalkeys.Kind{signalkeys.KindGatewayContentDigest, signalkeys.KindGatewaySigning}},
		{"both present", []string{signalkeys.ContentDigestKeyFileEnv + "=" + digest, signalkeys.SigningKeyFileEnv + "=" + signing}, 1, 1, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pair := newMTLSPair(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			gw := exec.CommandContext(ctx, bin)
			gw.Env = append(append(append(environWithout(), pair.env...),
				"GATEWAY_HTTP_ADDR=127.0.0.1:0",
				"GATEWAY_IDENTITY_SECRET="+signalKeysIdentitySecret,
				"GATEWAY_NATS_URL=",
			), tc.env...)
			out := &safeBuffer{}
			gw.Stdout, gw.Stderr = out, out
			if err := gw.Start(); err != nil {
				t.Fatalf("start the gateway: %v", err)
			}
			t.Cleanup(func() {
				cancel()
				_ = gw.Wait()
			})

			httpAddr := waitForListenAddr(t, out)
			waitForLiveness(t, "http://"+httpAddr+"/healthz", out)
			grpcAddr := waitForLogAddr(t, out, grpcapi.ListeningMsg)
			if status := listModels(t, grpcAddr, pair.client); status != http.StatusOK {
				t.Fatalf("the model call answered %d, want 200\nlog:\n%s", status, out.String())
			}

			status, body := scrapeServed(t, "http://"+httpAddr+"/metrics", out)
			if status != http.StatusOK {
				t.Fatalf("GET /metrics: %d", status)
			}
			for kind, want := range map[signalkeys.Kind]int{signalkeys.KindGatewayContentDigest: tc.digestState, signalkeys.KindGatewaySigning: tc.signingState} {
				line := metricSignalKeyState + `{key="` + string(kind) + `"} `
				if !strings.Contains(body, line+strconv.Itoa(want)+"\n") {
					t.Errorf("the scrape does not report %s%d:\n%s", line, want, body)
				}
			}
			// The sign counter is served whether or not a key is held (E1.3, #2344).
			if !strings.Contains(body, metricSignalSign+`{result="signed"} 0`+"\n") || !strings.Contains(body, metricSignalSign+`{result="key_missing"} 0`+"\n") {
				t.Errorf("the scrape does not serve %s:\n%s", metricSignalSign, body)
			}
			// The publisher (E1.4a, #2345): with no NATS there is none, nothing
			// is published, and both of its counters are served at zero.
			for _, line := range []string{signalpub.MetricDropped + " 0\n", signalpub.MetricPublishFailed + `{type="content.provider_refusal",stream="signal"} 0` + "\n"} {
				if !strings.Contains(body, line) {
					t.Errorf("the scrape does not serve %q:\n%s", line, body)
				}
			}
			log := out.String()
			if !strings.Contains(log, "security signals are not published: GATEWAY_NATS_URL is unset") {
				t.Errorf("the gateway without NATS does not say that it publishes no signal:\n%s", log)
			}
			for _, kind := range tc.missingLogged {
				if !strings.Contains(log, `"key":"`+string(kind)+`","state":"missing"`) {
					t.Errorf("no log line names the missing %s key:\n%s", kind, log)
				}
			}
			for _, leak := range keyBytes {
				if strings.Contains(log, leak) || strings.Contains(body, leak) {
					t.Fatal("the log or the scrape holds key material")
				}
			}
		})
	}
}
