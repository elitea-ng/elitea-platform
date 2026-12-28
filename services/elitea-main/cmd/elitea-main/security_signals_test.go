package main

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/posture"
)

// mustInstallSecuritySignals is installSecuritySignals for a test whose
// environment is valid.
func mustInstallSecuritySignals(t testing.TB, lookup func(string) (string, bool), oneShot bool) *securitySignals {
	t.Helper()
	s, err := installSecuritySignals(lookup, oneShot)
	if err != nil {
		t.Fatalf("installSecuritySignals: %v", err)
	}
	return s
}

// A logger derived before slog.SetDefault writes through the default that is
// set later, with its attributes and groups.
func TestCurrentDefaultHandlerFollowsALaterDefault(t *testing.T) {
	previous := slog.Default()
	t.Cleanup(func() { slog.SetDefault(previous) })

	derived := slog.New(currentDefaultHandler{}).With("component", "securitysignal").WithGroup("signal")
	var out bytes.Buffer
	slog.SetDefault(slog.New(slog.NewJSONHandler(&out, &slog.HandlerOptions{Level: slog.LevelDebug})))
	derived.Log(context.Background(), slog.LevelWarn, "dropped", "type", "access.admin_role_changed")

	got := out.String()
	for _, want := range []string{`"component":"securitysignal"`, `"signal":{"type":"access.admin_role_changed"}`, `"msg":"dropped"`} {
		if !strings.Contains(got, want) {
			t.Fatalf("record %s does not hold %s", got, want)
		}
	}
}

// A bad main.securitySignals value stops the start with the variable and
// the chart key named (ADR-0058 E0.10b); nothing is installed.
func TestInstallSecuritySignalsRefusesABadChartValue(t *testing.T) {
	for name, value := range map[string]string{
		"ELITEA_SECURITY_SIGNALS_DEFAULT_IDENTITY_MODE":     "anonymous",
		"ELITEA_SECURITY_SIGNALS_COALESCING_WINDOW_SECONDS": "-5",
		"ELITEA_SECURITY_SIGNALS_ADDRESS_LEDGER_DELAY":      "1h",
	} {
		s, err := installSecuritySignals(func(k string) (string, bool) {
			if k == name {
				return value, true
			}
			return "", false
		}, true)
		if err == nil || s != nil || !strings.Contains(err.Error(), name) || !strings.Contains(err.Error(), "main.securitySignals.") {
			t.Errorf("%s=%s: %v", name, value, err)
		}
	}
	s := mustInstallSecuritySignals(t, func(k string) (string, bool) {
		if k == "ELITEA_SECURITY_SIGNALS_ROW_CAP_PER_KEY" {
			return "25", true
		}
		return "", false
	}, true)
	t.Cleanup(s.uninstall)
	if s.config.RowCaps.PerKey != 25 || s.rules == nil || s.rules.LongestWindow() <= 0 {
		t.Fatalf("the configuration was not kept: %+v", s.config.RowCaps)
	}
}

// The proxy configuration switches the client-keyed rule halves (ADR-0058
// E2.8): the posture names them until the trusted proxy CIDRs are set; a
// deployment without installed signals is a no-op.
func TestTheTrustedProxyCIDRsSwitchTheClientKeyedRules(t *testing.T) {
	s := mustInstallSecuritySignals(t, func(string) (string, bool) { return "", false }, true)
	if len(s.rules.Posture()) != 1 {
		t.Fatalf("posture %+v before the proxy configuration, want the client-keyed rules off", s.rules.Posture())
	}
	setSecuritySignalClientKeysTrusted(s, true)
	if p := s.rules.Posture(); len(p) != 0 {
		t.Fatalf("posture %+v with trusted proxy CIDRs", p)
	}
	setSecuritySignalClientKeysTrusted(nil, true)
}

// The store switch is applied (#3317): with main.securitySignals.enabled
// false the installed ingester refuses a non-floor signal with
// store_disabled before any statement (a nil transaction is never reached),
// and the posture sources carry the switch, so the posture shows it off.
// With the switch unset nothing changes.
func TestTheStoreSwitchReachesIngestAndThePosture(t *testing.T) {
	nonFloor := securitysignal.Input{
		EventID: uuid.NewString(), Time: time.Now().UTC(), ProjectID: objectids.ProjectIDFromTestNumber(7),
		Actor: securitysignal.InputActor{Type: "user", UserID: objectids.UserIDFromTestNumber(11), Role: "affected"},
		Type:  "access.authz_denied", Disposition: securitysignal.DispositionRejected,
	}
	// Each install in its own subtest: its Cleanup uninstalls it before the
	// next one installs (the audit observer is process-wide).
	t.Run("off", func(t *testing.T) {
		off := mustInstallSecuritySignals(t, func(k string) (string, bool) {
			if k == securitysignal.EnabledEnv {
				return "false", true
			}
			return "", false
		}, true)
		t.Cleanup(off.uninstall)
		_, err := off.ingester.Ingest(context.Background(), nil, nonFloor)
		var re *securitysignal.RejectError
		if !errors.As(err, &re) || re.Reason != securitysignal.ReasonStoreDisabled {
			t.Fatalf("a non-floor signal with the store off: %v, want refused %s", err, securitysignal.ReasonStoreDisabled)
		}
		entries := posture.Read(context.Background(), securitySignalPostureSources(off, nil, nil)).Entries
		if len(entries) == 0 || entries[0].Reason != posture.ReasonStoreDisabled {
			t.Fatalf("posture with the store off: %+v", entries)
		}
	})
	t.Run("unset", func(t *testing.T) {
		on := mustInstallSecuritySignals(t, func(string) (string, bool) { return "", false }, true)
		t.Cleanup(on.uninstall)
		if securitySignalPostureSources(on, nil, nil).StoreDisabled {
			t.Fatal("the store reads off with the switch unset")
		}
		_, err := on.ingester.Ingest(context.Background(), nil, nonFloor)
		var re *securitysignal.RejectError
		if errors.As(err, &re) && re.Reason == securitysignal.ReasonStoreDisabled {
			t.Fatalf("refused for the store with the switch unset: %v", err)
		}
	})
}
