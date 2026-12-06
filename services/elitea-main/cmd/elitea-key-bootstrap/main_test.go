package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/keys"
)

const testNamespace = "elitea"

// fakeAPI implements GET and POST on /api/v1/namespaces/<ns>/secrets the way
// the API server does: a POST of a name that exists is a 409 and stores
// nothing. Every request is recorded by method.
type fakeAPI struct {
	mu      sync.Mutex
	secrets map[string]*secret
	methods []string
	// created counts the successful POSTs by Secret name.
	created map[string]int
	// conflictWith: a POST of this name stores the given Secret instead (a
	// run that won the race) and answers 409.
	conflictWith map[string]*secret
	// failPost answers every POST with this code and echoes the request
	// body, as a careless server might.
	failPost int
	// failGet answers every GET with this code.
	failGet int
	// holdGets: the first holdGets GETs wait until that many have arrived,
	// so every racing run reads the Secret as absent before any POST.
	holdGets int
	gets     int
	release  chan struct{}
}

func newFakeAPI() *fakeAPI {
	return &fakeAPI{secrets: map[string]*secret{}, created: map[string]int{}, conflictWith: map[string]*secret{}}
}

func (f *fakeAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "Bearer test-token" {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	prefix := "/api/v1/namespaces/" + testNamespace + "/secrets"
	if !strings.HasPrefix(r.URL.Path, prefix) {
		http.NotFound(w, r)
		return
	}
	name := strings.TrimPrefix(strings.TrimPrefix(r.URL.Path, prefix), "/")
	f.mu.Lock()
	f.methods = append(f.methods, r.Method)
	f.mu.Unlock()
	switch {
	case r.Method == http.MethodGet && name != "":
		f.wait()
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.failGet != 0 {
			writeStatus(w, f.failGet, "Forbidden", "secrets \""+name+"\" is forbidden")
			return
		}
		s, ok := f.secrets[name]
		if !ok {
			writeStatus(w, http.StatusNotFound, "NotFound", "secrets \""+name+"\" not found")
			return
		}
		_ = json.NewEncoder(w).Encode(s)
	case r.Method == http.MethodPost && name == "":
		body, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.failPost != 0 {
			w.WriteHeader(f.failPost)
			_, _ = w.Write(body)
			return
		}
		var s secret
		if err := json.Unmarshal(body, &s); err != nil || s.Metadata.Namespace != testNamespace {
			writeStatus(w, http.StatusBadRequest, "BadRequest", "bad secret")
			return
		}
		if won, ok := f.conflictWith[s.Metadata.Name]; ok {
			f.secrets[s.Metadata.Name] = won
			delete(f.conflictWith, s.Metadata.Name)
		}
		if _, ok := f.secrets[s.Metadata.Name]; ok {
			writeStatus(w, http.StatusConflict, "AlreadyExists", "secrets \""+s.Metadata.Name+"\" already exists")
			return
		}
		f.secrets[s.Metadata.Name] = &s
		f.created[s.Metadata.Name]++
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write(body)
	default:
		writeStatus(w, http.StatusMethodNotAllowed, "MethodNotAllowed", r.Method)
	}
}

func (f *fakeAPI) wait() {
	f.mu.Lock()
	if f.holdGets == 0 {
		f.mu.Unlock()
		return
	}
	f.gets++
	if f.release == nil {
		f.release = make(chan struct{})
	}
	release := f.release
	if f.gets == f.holdGets {
		f.holdGets = 0
		close(release)
	}
	f.mu.Unlock()
	<-release
}

func writeStatus(w http.ResponseWriter, code int, reason, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]any{"kind": "Status", "status": "Failure", "reason": reason, "message": message, "code": code})
}

func (f *fakeAPI) snapshot() map[string]map[string][]byte {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := map[string]map[string][]byte{}
	for name, s := range f.secrets {
		data := map[string][]byte{}
		for k, v := range s.Data {
			data[k] = bytes.Clone(v)
		}
		out[name] = data
	}
	return out
}

func (f *fakeAPI) count(method string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, m := range f.methods {
		if m == method {
			n++
		}
	}
	return n
}

// cluster is the fake API behind TLS with a service account directory, so a
// test runs the binary's whole path (runMain) as a pod would.
type cluster struct {
	api   *fakeAPI
	saDir string
	host  string
	port  string
}

func newCluster(t *testing.T, api *fakeAPI) *cluster {
	t.Helper()
	srv := httptest.NewTLSServer(api)
	t.Cleanup(srv.Close)
	dir := t.TempDir()
	ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	for name, content := range map[string][]byte{"token": []byte("test-token\n"), "ca.crt": ca, "namespace": []byte(testNamespace)} {
		if err := os.WriteFile(filepath.Join(dir, name), content, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	host, port, err := net.SplitHostPort(strings.TrimPrefix(srv.URL, "https://"))
	if err != nil {
		t.Fatal(err)
	}
	return &cluster{api: api, saDir: dir, host: host, port: port}
}

// defaultEnv names every group: main, gateway and two sinks.
var defaultEnv = map[string]string{
	mainSecretEnv:       "elitea-signal-keys",
	gatewaySecretEnv:    "elitea-gateway-signal-keys",
	sinkNamesEnv:        "siem-a, siem-b",
	sinkSecretPrefixEnv: "elitea-signal-sink-",
}

// run runs the binary's path once and returns the exit code and the output.
func (c *cluster) run(t *testing.T, env map[string]string, args ...string) (int, string) {
	t.Helper()
	var out bytes.Buffer
	code := c.runTo(&out, env, args...)
	return code, out.String()
}

func (c *cluster) runTo(out io.Writer, env map[string]string, args ...string) int {
	lookup := func(name string) (string, bool) {
		switch name {
		case "KUBERNETES_SERVICE_HOST":
			return c.host, true
		case "KUBERNETES_SERVICE_PORT":
			return c.port, true
		}
		v, ok := env[name]
		return v, ok
	}
	logger := slog.New(slog.NewJSONHandler(out, nil))
	return runMain(context.Background(), args, lookup, c.saDir, logger)
}

func TestRunningTwiceLeavesTheFirstKeysUnchanged(t *testing.T) {
	c := newCluster(t, newFakeAPI())
	if code, out := c.run(t, defaultEnv); code != 0 {
		t.Fatalf("first run exit %d\n%s", code, out)
	}
	first := c.api.snapshot()
	if len(first) != 4 {
		t.Fatalf("first run created %d Secrets, want 4 (main, gateway, two sinks): %v", len(first), keysOf(first))
	}
	postsBefore := c.api.count(http.MethodPost)

	code, out := c.run(t, defaultEnv)
	if code != 0 {
		t.Fatalf("second run exit %d\n%s", code, out)
	}
	if n := c.api.count(http.MethodPost) - postsBefore; n != 0 {
		t.Errorf("the second run sent %d POSTs, want none", n)
	}
	for _, m := range []string{http.MethodPut, http.MethodPatch, http.MethodDelete} {
		if n := c.api.count(m); n != 0 {
			t.Errorf("the runs sent %d %s requests, want none", n, m)
		}
	}
	second := c.api.snapshot()
	for name, data := range first {
		for key, value := range data {
			if !bytes.Equal(second[name][key], value) {
				t.Errorf("%s/%s changed between runs", name, key)
			}
		}
	}
	if !strings.Contains(out, "nothing to do") {
		t.Errorf("the second run does not report the Secrets as present:\n%s", out)
	}
}

func keysOf[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

func TestAConflictOnCreateCountsAsDone(t *testing.T) {
	api := newFakeAPI()
	// Another run creates the gateway Secret between our GET and our POST.
	winner := newGenerator(nil, nil)
	gw, err := (&bootstrapper{keys: winner, cfg: config{}}).generateGateway()
	if err != nil {
		t.Fatal(err)
	}
	api.conflictWith["elitea-gateway-signal-keys"] = &secret{APIVersion: "v1", Kind: "Secret", Metadata: secretMeta{Name: "elitea-gateway-signal-keys", Namespace: testNamespace}, Data: gw}
	c := newCluster(t, api)
	code, out := c.run(t, defaultEnv)
	if code != 0 {
		t.Fatalf("exit %d, want 0\n%s", code, out)
	}
	if !strings.Contains(out, "already exists") {
		t.Errorf("the output does not report the Secret as already existing:\n%s", out)
	}
	got := c.api.snapshot()
	if !bytes.Equal(got["elitea-gateway-signal-keys"][gatewaySigningKey], gw[gatewaySigningKey]) {
		t.Error("the racing run's gateway key was replaced")
	}
	// The main Secret carries the winner's public key, not the loser's.
	if !matchesGateway(got["elitea-signal-keys"][mainGatewayPublicKeys], gw[gatewaySigningKey]) {
		t.Error("the main Secret's gateway public keys do not match the gateway Secret that won the race")
	}
}

func TestTwoRacingRunsCreateOneSecretPerGroup(t *testing.T) {
	const runs = 4
	api := newFakeAPI()
	api.holdGets = runs // every run reads the gateway Secret as absent
	c := newCluster(t, api)
	var wg sync.WaitGroup
	codes := make([]int, runs)
	outs := make([]bytes.Buffer, runs)
	for n := range runs {
		wg.Go(func() { codes[n] = c.runTo(&outs[n], defaultEnv) })
	}
	wg.Wait()
	for n, code := range codes {
		if code != 0 {
			t.Fatalf("run %d exit %d\n%s", n, code, outs[n].String())
		}
	}
	api.mu.Lock()
	created := map[string]int{}
	for k, v := range api.created {
		created[k] = v
	}
	api.mu.Unlock()
	for _, name := range []string{"elitea-signal-keys", "elitea-gateway-signal-keys", "elitea-signal-sink-siem-a", "elitea-signal-sink-siem-b"} {
		if created[name] != 1 {
			t.Errorf("%s was created %d times, want exactly once", name, created[name])
		}
	}
	conflicts := 0
	for n := range outs {
		conflicts += strings.Count(outs[n].String(), "a racing run created it")
	}
	if conflicts < runs-1 {
		t.Errorf("%d runs reported a racing create, want at least %d (the gateway Secret)", conflicts, runs-1)
	}
	got := api.snapshot()
	if !matchesGateway(got["elitea-signal-keys"][mainGatewayPublicKeys], got["elitea-gateway-signal-keys"][gatewaySigningKey]) {
		t.Error("after the race the main Secret's gateway public keys do not match the gateway Secret")
	}
}

func TestAnExistingSecretWithAKeyMissingIsLeftUnchanged(t *testing.T) {
	api := newFakeAPI()
	hmac, err := newGenerator(nil, nil).symmetric()
	if err != nil {
		t.Fatal(err)
	}
	partial := map[string][]byte{mainHMACKey: hmac, mainGatewayPublicKeys: []byte("not a key file")}
	api.secrets["elitea-signal-keys"] = &secret{APIVersion: "v1", Kind: "Secret", Metadata: secretMeta{Name: "elitea-signal-keys", Namespace: testNamespace}, Data: partial}
	c := newCluster(t, api)
	code, out := c.run(t, map[string]string{mainSecretEnv: "elitea-signal-keys", gatewaySecretEnv: "elitea-gateway-signal-keys"})
	if code != 0 {
		t.Fatalf("exit %d, want 0\n%s", code, out)
	}
	got := api.snapshot()["elitea-signal-keys"]
	if len(got) != len(partial) || !bytes.Equal(got[mainHMACKey], hmac) {
		t.Errorf("the existing Secret was changed: keys %v", keysOf(got))
	}
	for _, want := range []string{mainSigningKey + ": missing", mainGatewayPublicKeys + ": unreadable"} {
		if !strings.Contains(out, want) {
			t.Errorf("the output does not report %q:\n%s", want, out)
		}
	}
	if api.created["elitea-signal-keys"] != 0 {
		t.Error("the main Secret was created over an existing one")
	}
}

func TestAMainSecretThatDoesNotHoldTheGatewayKeyIsReported(t *testing.T) {
	api := newFakeAPI()
	g := newGenerator(nil, nil)
	hmac, _ := g.symmetric()
	signing, _, _ := g.ed25519Pair()
	_, otherPublic, _ := g.ed25519Pair()
	api.secrets["elitea-signal-keys"] = &secret{Metadata: secretMeta{Name: "elitea-signal-keys"}, Data: map[string][]byte{
		mainHMACKey: hmac, mainSigningKey: signing, mainGatewayPublicKeys: otherPublic,
	}}
	c := newCluster(t, api)
	code, out := c.run(t, map[string]string{mainSecretEnv: "elitea-signal-keys", gatewaySecretEnv: "elitea-gateway-signal-keys"})
	if code != 0 {
		t.Fatalf("exit %d\n%s", code, out)
	}
	if !strings.Contains(out, "does not hold the public key of the gateway signing key") {
		t.Errorf("the mismatch is not reported:\n%s", out)
	}
	if !bytes.Equal(api.snapshot()["elitea-signal-keys"][mainGatewayPublicKeys], otherPublic) {
		t.Error("the main Secret was changed")
	}
}

// writeKeys writes a Secret's data as the files a mount would show.
func writeKeys(t *testing.T, dir string, data map[string][]byte) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, value := range data {
		if err := os.WriteFile(filepath.Join(dir, name), value, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestGeneratedKeysLoadThroughTheLoaders(t *testing.T) {
	c := newCluster(t, newFakeAPI())
	if code, out := c.run(t, defaultEnv); code != 0 {
		t.Fatalf("exit %d\n%s", code, out)
	}
	got := c.api.snapshot()
	root := t.TempDir()
	mainDir, sinkDir := filepath.Join(root, "main"), filepath.Join(root, "sinks")
	writeKeys(t, mainDir, got["elitea-signal-keys"])
	writeKeys(t, sinkDir, got["elitea-signal-sink-siem-a"])
	writeKeys(t, sinkDir, got["elitea-signal-sink-siem-b"])
	env := map[string]string{
		keys.HMACKeyFileEnv:           filepath.Join(mainDir, mainHMACKey),
		keys.SigningKeyFileEnv:        filepath.Join(mainDir, mainSigningKey),
		keys.GatewayPublicKeysFileEnv: filepath.Join(mainDir, mainGatewayPublicKeys),
		keys.SinkKeysDirEnv:           sinkDir,
		keys.SinkNamesEnv:             "siem-a,siem-b",
	}
	set := keys.Load(keys.Config{
		Lookup: func(name string) (string, bool) { v, ok := env[name]; return v, ok },
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	for _, e := range set.KeyPosture() {
		if e.State != keys.StatePresent || len(e.KeyIDs) != 1 {
			t.Errorf("posture %s %s: state %s reason %s ids %v, want present with one key", e.Kind, e.Sink, e.State, e.Reason, e.KeyIDs)
		}
	}
	digest, err := set.DigestKeys()
	if err != nil || len(digest) != 1 || len(digest[0].Secret) < keys.MinSecretBytes {
		t.Fatalf("deployment HMAC key: %v", err)
	}
	if raw, err := base64.StdEncoding.DecodeString(string(digest[0].Secret)); err != nil || len(raw) != 32 {
		t.Errorf("the generated secret is not 32 bytes written in base64 (%d bytes)", len(raw))
	}
	for _, sink := range []string{"siem-a", "siem-b"} {
		if _, err := set.PseudonymKeys(sink); err != nil {
			t.Errorf("sink %s: %v", sink, err)
		}
	}

	// Main's signing key: the generated private key signs what its public
	// key verifies.
	msg := []byte("checkpoint")
	sig, err := set.Signer().Sign(msg)
	if err != nil {
		t.Fatal(err)
	}
	pubs, err := set.Signer().PublicKeys()
	if err != nil {
		t.Fatal(err)
	}
	if err := keys.Verify(pubs, msg, sig); err != nil {
		t.Errorf("Main's signature does not verify: %v", err)
	}

	// The gateway's keys: the content digest key parses, and the signing
	// key's signature verifies with the public keys in Main's Secret, and a
	// changed byte does not.
	gw := got["elitea-gateway-signal-keys"]
	if _, err := keys.ParseSymmetric(gw[gatewayContentDigestKey]); err != nil {
		t.Errorf("content digest key: %v", err)
	}
	private, err := keys.ParsePrivate(gw[gatewaySigningKey])
	if err != nil {
		t.Fatal(err)
	}
	gwSig := keys.Signature{KeyID: private[0].ID, Bytes: ed25519.Sign(private[0].Key, msg)}
	gwPubs, err := set.GatewayPublicKeys()
	if err != nil {
		t.Fatal(err)
	}
	if err := keys.Verify(gwPubs, msg, gwSig); err != nil {
		t.Errorf("the gateway's signature does not verify with the public keys in Main: %v", err)
	}
	if err := keys.Verify(gwPubs, []byte("checkpoinT"), gwSig); err == nil {
		t.Error("a changed message verifies")
	}
}

// secretsIn lists every form a key could leak in: the file, each secret and
// its decoded bytes in hex and base64, and each line of each PEM body.
func secretsIn(t *testing.T, all map[string]map[string][]byte) []string {
	t.Helper()
	var out []string
	for _, data := range all {
		for _, value := range data {
			out = append(out, string(value))
			var doc struct {
				Keys []struct {
					Secret     string `json:"secret"`
					PrivateKey string `json:"private_key"`
					PublicKey  string `json:"public_key"`
				} `json:"keys"`
			}
			if err := json.Unmarshal(value, &doc); err != nil {
				t.Fatal(err)
			}
			for _, k := range doc.Keys {
				if k.Secret != "" {
					raw, _ := base64.StdEncoding.DecodeString(k.Secret)
					out = append(out, k.Secret, hex.EncodeToString(raw), base64.RawURLEncoding.EncodeToString(raw))
				}
				if k.PrivateKey != "" {
					block, _ := pem.Decode([]byte(k.PrivateKey))
					out = append(out, base64.StdEncoding.EncodeToString(block.Bytes), hex.EncodeToString(block.Bytes[len(block.Bytes)-32:]))
					for line := range strings.SplitSeq(k.PrivateKey, "\n") {
						if len(line) > 16 && !strings.HasPrefix(line, "-----") {
							out = append(out, line)
						}
					}
				}
			}
			// The whole file as the API carries it.
			out = append(out, base64.StdEncoding.EncodeToString(value))
		}
	}
	return out
}

func TestNoKeyBytesInAnyOutput(t *testing.T) {
	var outputs []string
	var created []map[string]map[string][]byte
	capture := func(c *cluster, env map[string]string, args ...string) int {
		code, out := c.run(t, env, args...)
		outputs = append(outputs, out)
		return code
	}

	// Create, then rerun (exists).
	c := newCluster(t, newFakeAPI())
	for _, run := range []string{"create", "rerun"} {
		if capture(c, defaultEnv) != 0 {
			t.Fatalf("%s must exit 0", run)
		}
	}
	created = append(created, c.api.snapshot())

	// A racing run (409) and a mismatch report.
	api := newFakeAPI()
	gw, _ := (&bootstrapper{keys: newGenerator(nil, nil)}).generateGateway()
	api.conflictWith["elitea-gateway-signal-keys"] = &secret{Metadata: secretMeta{Name: "elitea-gateway-signal-keys"}, Data: gw}
	c = newCluster(t, api)
	if capture(c, defaultEnv) != 0 {
		t.Fatal("a 409 must exit 0")
	}
	created = append(created, c.api.snapshot())

	// A dry run.
	c = newCluster(t, newFakeAPI())
	if capture(c, defaultEnv, "-dry-run") != 0 {
		t.Fatal("dry run must exit 0")
	}

	// A server that refuses the POST and echoes the Secret it was sent.
	failing := newFakeAPI()
	failing.failPost = http.StatusUnprocessableEntity
	c = newCluster(t, failing)
	var echoed bytes.Buffer
	code := c.runTo(&echoed, defaultEnv)
	outputs = append(outputs, echoed.String())
	if code != 1 {
		t.Fatalf("a refused POST must exit 1, got %d\n%s", code, echoed.String())
	}
	if !strings.Contains(echoed.String(), "422") {
		t.Errorf("the refusal is not reported with its status:\n%s", echoed.String())
	}

	// The echoed body is not in the fake's store; generate what the failing
	// run sent by capturing the request instead.
	sent := &recordingAPI{}
	b := &bootstrapper{api: sent, cfg: config{namespace: testNamespace, mainSecret: "m", gatewaySecret: "g"}, logger: slog.New(slog.NewJSONHandler(&echoed, nil)), keys: newGenerator(nil, nil)}
	if _, err := b.run(context.Background()); err == nil {
		t.Fatal("the recording API refuses every POST")
	} else {
		outputs = append(outputs, err.Error())
	}
	outputs = append(outputs, echoed.String())
	created = append(created, map[string]map[string][]byte{"sent": sent.sent})

	all := strings.Join(outputs, "\n")
	for _, set := range created {
		for _, leak := range secretsIn(t, set) {
			if strings.Contains(all, leak) {
				t.Fatalf("the output holds key material (%d bytes of it)", len(leak))
			}
		}
	}
	if strings.Contains(all, "BEGIN PRIVATE KEY") || strings.Contains(all, `"keys":[{`) {
		t.Fatal("the output holds a key file")
	}
	if !strings.Contains(outputs[3], "would be created") || !strings.Contains(outputs[3], mainHMACKey) {
		t.Errorf("the dry run does not name what it would create:\n%s", outputs[3])
	}
}

// recordingAPI answers GET as absent and refuses every POST after recording
// the Secret's data, with an error that a careless client might have built
// from the body.
type recordingAPI struct {
	sent map[string][]byte
}

func (r *recordingAPI) get(context.Context, string, string) (*secret, error) { return nil, errNotFound }

func (r *recordingAPI) create(_ context.Context, s *secret) error {
	r.sent = map[string][]byte{}
	for k, v := range s.Data {
		r.sent[k] = v
	}
	return apiError(http.MethodPost, "/api/v1/namespaces/x/secrets", http.StatusUnprocessableEntity, mustJSON(s))
}

func mustJSON(v any) []byte {
	b, _ := json.Marshal(v)
	return b
}

func TestDryRunCreatesNothing(t *testing.T) {
	c := newCluster(t, newFakeAPI())
	code, out := c.run(t, map[string]string{mainSecretEnv: "elitea-signal-keys", dryRunEnv: "true"})
	if code != 0 {
		t.Fatalf("exit %d\n%s", code, out)
	}
	if n := c.api.count(http.MethodPost); n != 0 {
		t.Errorf("a dry run sent %d POSTs", n)
	}
	if !strings.Contains(out, "elitea-signal-keys") || !strings.Contains(out, mainSigningKey) {
		t.Errorf("the dry run does not name the Secret and its keys:\n%s", out)
	}
}

func TestDryRunNamesAGatewayPublicKeyARealRunWouldLeaveOut(t *testing.T) {
	api := newFakeAPI()
	digest, _ := newGenerator(nil, nil).symmetric()
	api.secrets["elitea-gateway-signal-keys"] = &secret{Metadata: secretMeta{Name: "elitea-gateway-signal-keys"}, Data: map[string][]byte{
		gatewayContentDigestKey: digest, gatewaySigningKey: []byte("damaged"),
	}}
	c := newCluster(t, api)
	env := map[string]string{mainSecretEnv: "elitea-signal-keys", gatewaySecretEnv: "elitea-gateway-signal-keys"}
	code, out := c.run(t, env, "-dry-run")
	if code != 0 {
		t.Fatalf("exit %d\n%s", code, out)
	}
	if !strings.Contains(out, mainGatewayPublicKeys+": would be left out") {
		t.Errorf("the dry run does not say the gateway public keys would be left out:\n%s", out)
	}
	// The real run does leave them out, and reports it.
	code, out = c.run(t, env)
	if code != 0 {
		t.Fatalf("exit %d\n%s", code, out)
	}
	if _, ok := api.snapshot()["elitea-signal-keys"][mainGatewayPublicKeys]; ok {
		t.Error("the real run wrote gateway public keys it could not derive")
	}
	if !strings.Contains(out, mainGatewayPublicKeys+": missing") {
		t.Errorf("the real run does not report the missing key:\n%s", out)
	}
}

func TestAPIFailureExitsOne(t *testing.T) {
	api := newFakeAPI()
	api.failGet = http.StatusForbidden
	c := newCluster(t, api)
	code, out := c.run(t, defaultEnv)
	if code != 1 {
		t.Fatalf("exit %d, want 1\n%s", code, out)
	}
	if !strings.Contains(out, "403 Forbidden") {
		t.Errorf("the refusal is not named:\n%s", out)
	}
}

// The exit classes under ELITEA_KEY_BOOTSTRAP_ON_API_FAILURE (E0.14c,
// #2639): continue turns only a Kubernetes API failure (exit 1) into 0; a
// configuration error exits 2 and an existing Secret with a key missing
// exits 0 (reported by name) in both modes.
func TestOnAPIFailureChangesOnlyTheAPIFailureExit(t *testing.T) {
	withMode := func(env map[string]string, mode string) map[string]string {
		out := map[string]string{}
		for k, v := range env {
			out[k] = v
		}
		if mode != "" {
			out[onAPIFailureEnv] = mode
		}
		return out
	}
	for _, tc := range []struct {
		mode          string
		apiFailure    int
		noAPI         int
		configuration int
		incomplete    int
	}{
		{"", 1, 1, 2, 0},
		{"abort", 1, 1, 2, 0},
		{"continue", 0, 0, 2, 0},
		{"CONTINUE", 0, 0, 2, 0},
	} {
		t.Run("mode="+tc.mode, func(t *testing.T) {
			// A refusal from the API server.
			api := newFakeAPI()
			api.failGet = http.StatusForbidden
			c := newCluster(t, api)
			code, out := c.run(t, withMode(defaultEnv, tc.mode))
			if code != tc.apiFailure {
				t.Errorf("API refusal: exit %d, want %d\n%s", code, tc.apiFailure, out)
			}
			if !strings.Contains(out, "403 Forbidden") {
				t.Errorf("API refusal: the failure is not logged:\n%s", out)
			}
			if tc.apiFailure == 0 && !strings.Contains(out, "stay missing") {
				t.Errorf("continue does not say the keys stay missing:\n%s", out)
			}
			if len(api.created) != 0 {
				t.Errorf("API refusal: created %v", api.created)
			}

			// No Kubernetes API at all (no service account token).
			c = newCluster(t, newFakeAPI())
			if err := os.Remove(filepath.Join(c.saDir, "token")); err != nil {
				t.Fatal(err)
			}
			if code, out := c.run(t, withMode(defaultEnv, tc.mode)); code != tc.noAPI {
				t.Errorf("no API: exit %d, want %d\n%s", code, tc.noAPI, out)
			}

			// A configuration error: a sink name that is not a DNS label.
			c = newCluster(t, newFakeAPI())
			bad := withMode(defaultEnv, tc.mode)
			bad[sinkNamesEnv] = "Bad_Sink"
			if code, out := c.run(t, bad); code != tc.configuration {
				t.Errorf("configuration error: exit %d, want %d\n%s", code, tc.configuration, out)
			}
			if len(c.api.methods) != 0 {
				t.Error("a configuration error reached the API")
			}

			// An existing Secret with a key missing: left alone, named, exit 0.
			api = newFakeAPI()
			api.secrets["elitea-signal-keys"] = &secret{APIVersion: "v1", Kind: "Secret",
				Metadata: secretMeta{Name: "elitea-signal-keys", Namespace: testNamespace},
				Data:     map[string][]byte{mainHMACKey: []byte("not a key file")}}
			c = newCluster(t, api)
			code, out = c.run(t, withMode(map[string]string{mainSecretEnv: "elitea-signal-keys"}, tc.mode))
			if code != tc.incomplete {
				t.Errorf("incomplete Secret: exit %d, want %d\n%s", code, tc.incomplete, out)
			}
			if !strings.Contains(out, mainSigningKey+": missing") {
				t.Errorf("incomplete Secret: the missing key is not named:\n%s", out)
			}
		})
	}
}

func TestConfiguration(t *testing.T) {
	ns := func() (string, error) { return "from-pod", nil }
	cases := []struct {
		name string
		env  map[string]string
		args []string
		ok   bool
	}{
		{"no group", map[string]string{}, nil, false},
		{"main only", map[string]string{mainSecretEnv: "a"}, nil, true},
		{"flag wins", map[string]string{mainSecretEnv: "Bad_Name"}, []string{"-main-secret", "a"}, true},
		{"bad secret name", map[string]string{mainSecretEnv: "Bad_Name"}, nil, false},
		{"bad sink name", map[string]string{sinkNamesEnv: "Bad", sinkSecretPrefixEnv: "p-"}, nil, false},
		{"sinks without a prefix", map[string]string{sinkNamesEnv: "a"}, nil, false},
		{"two groups, one Secret", map[string]string{mainSecretEnv: "a", gatewaySecretEnv: "a"}, nil, false},
		{"a sink Secret that is the main Secret", map[string]string{mainSecretEnv: "p-a", sinkNamesEnv: "a", sinkSecretPrefixEnv: "p-"}, nil, false},
		{"bad dry run value", map[string]string{mainSecretEnv: "a", dryRunEnv: "maybe"}, nil, false},
		{"the dry run flag wins over a bad environment value", map[string]string{mainSecretEnv: "a", dryRunEnv: "maybe"}, []string{"-dry-run=false"}, true},
		{"stray argument", map[string]string{mainSecretEnv: "a"}, []string{"extra"}, false},
		{"on API failure continue", map[string]string{mainSecretEnv: "a", onAPIFailureEnv: "continue"}, nil, true},
		{"on API failure abort", map[string]string{mainSecretEnv: "a", onAPIFailureEnv: "abort"}, nil, true},
		{"bad on API failure value", map[string]string{mainSecretEnv: "a", onAPIFailureEnv: "ignore"}, nil, false},
		{"the on API failure flag wins", map[string]string{mainSecretEnv: "a", onAPIFailureEnv: "ignore"}, []string{"-on-api-failure", "continue"}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := parseConfig(tc.args, func(n string) (string, bool) { v, ok := tc.env[n]; return v, ok }, ns)
			if (err == nil) != tc.ok {
				t.Fatalf("err = %v, want ok %v", err, tc.ok)
			}
			if err == nil && cfg.namespace != "from-pod" {
				t.Errorf("namespace %q, want the pod's", cfg.namespace)
			}
		})
	}
	// A configuration error exits 2 before any API call.
	c := newCluster(t, newFakeAPI())
	if code, out := c.run(t, map[string]string{}); code != 2 {
		t.Errorf("no group: exit %d, want 2\n%s", code, out)
	}
	if len(c.api.methods) != 0 {
		t.Error("a configuration error reached the API")
	}
}
