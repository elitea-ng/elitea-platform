package main

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"
)

// retiredVaultKeySentinel is the value the start-up test gives the retired
// vault master key. It must never appear in a log line.
const retiredVaultKeySentinel = "retired-vault-key-sentinel-6b1d"

// assertRetiredVaultKeyIgnored checks the log of a gateway that started with
// the retired key set: exactly one "ignored" warning, and no value.
func assertRetiredVaultKeyIgnored(t *testing.T, log string) {
	t.Helper()
	if strings.Contains(log, retiredVaultKeySentinel) {
		t.Fatalf("the gateway logged the retired vault key value:\n%s", log)
	}
	warnings := 0
	for _, line := range strings.Split(log, "\n") {
		var rec struct {
			Level    string `json:"level"`
			Msg      string `json:"msg"`
			Variable string `json:"variable"`
		}
		if json.Unmarshal([]byte(line), &rec) != nil {
			continue
		}
		if rec.Level == "WARN" && strings.Contains(rec.Msg, "IGNORED") && rec.Variable == retiredVaultKeyEnv {
			warnings++
		}
	}
	if warnings != 1 {
		t.Fatalf("the gateway logged %d \"ignored\" warnings for the retired vault key, want 1:\n%s", warnings, log)
	}
}

// TestRetiredVaultKeyIsIgnoredAtStartup: the warning reports presence only
// and never reads the value into the log (issue #2974). The running-binary
// half is in TestMetricsRoute_IsServedByTheRunningGateway.
func TestRetiredVaultKeyIsIgnoredAtStartup(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&buf, nil))
	warnRetiredVaultKey(logger, func(name string) (string, bool) {
		if name == retiredVaultKeyEnv {
			return retiredVaultKeySentinel, true
		}
		return "", false
	})
	assertRetiredVaultKeyIgnored(t, buf.String())

	buf.Reset()
	warnRetiredVaultKey(logger, func(string) (string, bool) { return "", false })
	if buf.Len() != 0 {
		t.Fatalf("a warning without the variable set: %s", buf.String())
	}
}
