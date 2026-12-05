package main

import (
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/securitysignalclient"
	"github.com/elitea-ng/elitea-platform/services/elitea-subapp-host/internal/spi"
)

// ADR-0058 E2.4d (#2363): the host reports refused calls only when it has
// Main's address; without it, or with a callback it cannot dial, it serves
// as before and reports nothing. Main being down never holds shutdown.
func TestTheRefusalReporterIsOptional(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	settingsOf := func(pairs map[string]string) spi.Settings {
		t.Helper()
		s, err := spi.SettingsFromEnv("ELITEA_DEEPWIKI_", lookup(pairs))
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	if r, closeIt := composeRefusalReporter(settingsOf(nil), logger); r != nil {
		t.Fatal("a reporter without Main's address")
	} else {
		closeIt()
	}
	if r, closeIt := composeRefusalReporter(settingsOf(map[string]string{
		"ELITEA_DEEPWIKI_ARTIFACT_SERVICE_URL": "127.0.0.1:1", "ELITEA_DEEPWIKI_CALLBACK_CA_FILE": "/nonexistent-ca.pem",
	}), logger); r != nil {
		t.Fatal("a reporter over a callback that cannot be dialled")
	} else {
		closeIt()
	}
	r, closeIt := composeRefusalReporter(settingsOf(map[string]string{"ELITEA_DEEPWIKI_ARTIFACT_SERVICE_URL": "127.0.0.1:1"}), logger)
	if r == nil {
		t.Fatal("no reporter with Main's address")
	}
	r.Offer(securitysignalclient.Signal{Type: "access.authn_failed", Disposition: "rejected", ClientKey: "127.0.0.1"})
	started := time.Now()
	closeIt()
	if elapsed := time.Since(started); elapsed > 10*time.Second {
		t.Fatalf("shutdown waited %v for an unreachable Main", elapsed)
	}
}
