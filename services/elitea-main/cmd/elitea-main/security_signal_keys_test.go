package main

// Main starts and serves with each of its security signal keys absent in
// turn (ADR-0058 "Key bootstrap", issue #2560): the composition root builds
// the keys and the ingester, a request is served, and KeyPosture names
// exactly the missing key. No key absent is ever a reason to stop.

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/health"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/keys"
)

// keyFiles writes a complete set of Main's key files and returns the
// environment that names them; the operator sink is "siem".
func keyFiles(t *testing.T) (env map[string]string, files map[keys.Kind]string) {
	t.Helper()
	dir := t.TempDir()
	created := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC).Format(time.RFC3339)
	write := func(name, field, material string) string {
		raw, err := json.Marshal(map[string]any{"keys": []map[string]string{{"id": "k1", field: material, "created": created}}})
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	privDER, _ := x509.MarshalPKCS8PrivateKey(priv)
	pubDER, _ := x509.MarshalPKIXPublicKey(priv.Public())
	sinks := filepath.Join(dir, "sinks")
	if err := os.Mkdir(sinks, 0o700); err != nil {
		t.Fatal(err)
	}
	files = map[keys.Kind]string{
		keys.KindDeploymentHMAC: write("hmac.json", "secret", strings.Repeat("h", 32)),
		keys.KindSigning:        write("signing.json", "private_key", string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: privDER}))),
		keys.KindGatewaySigning: write("gateway.json", "public_key", string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: pubDER}))),
		keys.KindSinkPseudonym:  write("sinks/siem.json", "secret", strings.Repeat("p", 32)),
	}
	env = map[string]string{
		keys.HMACKeyFileEnv:           files[keys.KindDeploymentHMAC],
		keys.SigningKeyFileEnv:        files[keys.KindSigning],
		keys.GatewayPublicKeysFileEnv: files[keys.KindGatewaySigning],
		keys.SinkKeysDirEnv:           sinks,
		keys.SinkNamesEnv:             "siem",
	}
	return env, files
}

// serveReadiness serves one request through the readiness routes Main
// mounts, with no database: what an orchestrator asks of a starting Main.
func serveReadiness(t *testing.T) int {
	t.Helper()
	checks := mainReadinessChecks(nil, nil, staticRunners(nil))
	monitor, err := health.NewMonitor(checks, slog.New(slog.DiscardHandler), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	code, _ := readyz(t, health.Deps{Checks: checks, Monitor: monitor})
	return code
}

func notPresent(posture []keys.Entry) []string {
	var out []string
	for _, e := range posture {
		if e.State != keys.StatePresent {
			out = append(out, fmt.Sprintf("%s/%s", e.Kind, e.Sink))
		}
	}
	return out
}

func TestMainStartsAndServesWithEachKeyAbsentInTurn(t *testing.T) {
	for _, kind := range []keys.Kind{keys.KindDeploymentHMAC, keys.KindSigning, keys.KindGatewaySigning, keys.KindSinkPseudonym} {
		t.Run(string(kind)+" absent", func(t *testing.T) {
			env, files := keyFiles(t)
			if err := os.Remove(files[kind]); err != nil {
				t.Fatal(err)
			}
			signals := mustInstallSecuritySignals(t, func(k string) (string, bool) { v, ok := env[k]; return v, ok }, false)
			t.Cleanup(signals.uninstall)

			if code := serveReadiness(t); code != http.StatusOK {
				t.Fatalf("readiness %d with the %s key absent", code, kind)
			}
			want := string(kind) + "/"
			if kind == keys.KindSinkPseudonym {
				want += "siem"
			}
			if got := notPresent(signals.keys.KeyPosture()); len(got) != 1 || got[0] != want {
				t.Fatalf("KeyPosture names %v, want exactly %s", got, want)
			}
			_, err := securitysignal.DedupKey(signals.keys, securitysignal.DedupFields{Type: securitysignal.TypeSignalDropped})
			if hmacAbsent := kind == keys.KindDeploymentHMAC; (err != nil) != hmacAbsent {
				t.Fatalf("the ingester's key source with the %s key absent: %v", kind, err)
			}
		})
	}
}

// A fresh install whose bootstrap Job has not run: no key, no variable.
// Main still starts and serves, and every key is named.
func TestMainStartsAndServesWithEveryKeyAbsent(t *testing.T) {
	signals := mustInstallSecuritySignals(t, func(k string) (string, bool) {
		if k == keys.SinkNamesEnv {
			return "siem", true
		}
		return "", false
	}, false)
	t.Cleanup(signals.uninstall)
	if code := serveReadiness(t); code != http.StatusOK {
		t.Fatalf("readiness %d with every key absent", code)
	}
	got := notPresent(signals.keys.KeyPosture())
	want := []string{"deployment_hmac/", "signing/", "gateway_signing/", "sink_pseudonym/siem"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("KeyPosture names %v, want %v", got, want)
	}
}

// With every key present, the posture names none.
func TestMainKeyPostureWithEveryKeyPresent(t *testing.T) {
	env, _ := keyFiles(t)
	signals := mustInstallSecuritySignals(t, func(k string) (string, bool) { v, ok := env[k]; return v, ok }, false)
	t.Cleanup(signals.uninstall)
	if got := notPresent(signals.keys.KeyPosture()); len(got) != 0 {
		t.Fatalf("KeyPosture names %v with every key present", got)
	}
}

// fakeBeginner counts transactions and fails each, so an episode stays
// pending.
type fakeBeginner struct {
	mu      sync.Mutex
	calls   int
	stopped bool
	late    bool
}

func (f *fakeBeginner) Begin(context.Context) (pgx.Tx, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if f.stopped {
		f.late = true
	}
	return nil, errors.New("database unavailable")
}

// The key timer raises a pending dropped episode at once, raises it once
// more on shutdown, and is joined by stop: nothing touches the database
// after stop returns (the pool closes right after it).
func TestSecuritySignalKeyTimerRaisesAndIsJoined(t *testing.T) {
	signals := mustInstallSecuritySignals(t, func(string) (string, bool) { return "", false }, true)
	t.Cleanup(signals.uninstall)
	// One drop: the deployment key is missing. A non-nil transaction is
	// enough, as the key check refuses before any statement.
	_, err := signals.ingester.Ingest(context.Background(), struct{ pgx.Tx }{}, securitysignal.Input{
		EventID: "00000000-0000-4000-8000-000000000001", Time: time.Now(),
		Actor: securitysignal.InputActor{Type: "system", ID: "scheduler"},
		Type:  "platform.inspection_disabled", Disposition: securitysignal.DispositionObserved,
	})
	if !errors.Is(err, securitysignal.ErrNoDigestKey) {
		t.Fatalf("ingest without the key: %v", err)
	}
	db := &fakeBeginner{}
	stop := startSecuritySignalKeys(context.Background(), signals, db, slog.New(slog.DiscardHandler))
	deadline := time.Now().Add(5 * time.Second)
	for {
		db.mu.Lock()
		n := db.calls
		db.mu.Unlock()
		if n >= 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the pending episode was not raised at start")
		}
		time.Sleep(10 * time.Millisecond)
	}
	stop()
	db.mu.Lock()
	calls := db.calls
	db.stopped = true
	db.mu.Unlock()
	if calls < 2 {
		t.Fatalf("%d raises, want the first one and the final one on shutdown", calls)
	}
	time.Sleep(50 * time.Millisecond)
	db.mu.Lock()
	defer db.mu.Unlock()
	if db.late {
		t.Fatal("the database was used after stop returned")
	}
}
