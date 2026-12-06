package main

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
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
