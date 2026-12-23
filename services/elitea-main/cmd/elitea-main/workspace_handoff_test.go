package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
)

type encryptionStub struct {
	storage.ObjectStore
	confirmed bool
	err       error
}

func (s encryptionStub) DefaultEncryptionConfirmed(context.Context) (bool, error) {
	return s.confirmed, s.err
}

// The attestation applies ONLY to a backend that cannot report its
// encryption. A backend that reports no rule, or fails, is refused whatever
// the operator says, and the default is a refusal.
func TestCheckWorkspaceEncryption(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	unreportable := fmt.Errorf("s3: %w", storage.ErrEncryptionUnreportable)
	type plain struct{ storage.ObjectStore }
	for _, tc := range []struct {
		name     string
		store    storage.ObjectStore
		attested bool
		want     string
	}{
		{"a reported rule", encryptionStub{confirmed: true}, false, workspaceEncryptionConfirmed},
		{"a reported rule, attested too", encryptionStub{confirmed: true}, true, workspaceEncryptionConfirmed},
		{"no rule", encryptionStub{}, false, workspaceEncryptionRefused},
		{"no rule, attested", encryptionStub{}, true, workspaceEncryptionRefused},
		{"an error, attested", encryptionStub{err: fmt.Errorf("access denied")}, true, workspaceEncryptionRefused},
		{"cannot report", encryptionStub{err: unreportable}, false, workspaceEncryptionRefused},
		{"cannot report, attested", encryptionStub{err: unreportable}, true, workspaceEncryptionAttested},
		{"no check at all, attested", plain{}, true, workspaceEncryptionAttested},
		{"through the instrumented wrapper", storage.Instrument(encryptionStub{err: unreportable}, "s3"), true, workspaceEncryptionAttested},
	} {
		if got := checkWorkspaceEncryption(context.Background(), tc.store, tc.attested, logger, "default"); got != tc.want {
			t.Fatalf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
	for _, tc := range []struct{ a, b, want string }{
		{workspaceEncryptionConfirmed, workspaceEncryptionConfirmed, workspaceEncryptionConfirmed},
		{workspaceEncryptionConfirmed, workspaceEncryptionAttested, workspaceEncryptionAttested},
		{workspaceEncryptionAttested, workspaceEncryptionRefused, workspaceEncryptionRefused},
		{workspaceEncryptionRefused, workspaceEncryptionConfirmed, workspaceEncryptionRefused},
	} {
		if got := combineWorkspaceEncryption(tc.a, tc.b); got != tc.want {
			t.Fatalf("combine(%s, %s) = %s, want %s", tc.a, tc.b, got, tc.want)
		}
	}
}

func TestWorkspaceStorageFromEnvReadsTheAttestation(t *testing.T) {
	lookup := func(values map[string]string) func(string) (string, bool) {
		return func(key string) (string, bool) { value, ok := values[key]; return value, ok }
	}
	inputs, err := workspaceStorageFromEnv(context.Background(), storage.Config{Container: "elitea"}, lookup(map[string]string{}), nil)
	if err != nil || inputs.EncryptionAttested {
		t.Fatalf("unset = %+v, %v; want not attested (the default refuses)", inputs, err)
	}
	inputs, err = workspaceStorageFromEnv(context.Background(), storage.Config{Container: "elitea"},
		lookup(map[string]string{workspaceEncryptionAttestedEnv: "true"}), nil)
	if err != nil || !inputs.EncryptionAttested {
		t.Fatalf("true = %+v, %v; want attested", inputs, err)
	}
	if _, err := workspaceStorageFromEnv(context.Background(), storage.Config{Container: "elitea"},
		lookup(map[string]string{workspaceEncryptionAttestedEnv: "yes please"}), nil); err == nil ||
		!strings.Contains(err.Error(), workspaceEncryptionAttestedEnv) {
		t.Fatalf("an invalid value = %v, want a startup error naming the variable", err)
	}
}

func TestWorkspaceStorageFromEnvReadsTheExecutorFlag(t *testing.T) {
	lookup := func(values map[string]string) func(string) (string, bool) {
		return func(key string) (string, bool) { value, ok := values[key]; return value, ok }
	}
	cfg := storage.Config{Container: "elitea"}
	for raw, want := range map[string]*bool{"": nil, "true": boolRef(true), "false": boolRef(false)} {
		inputs, err := workspaceStorageFromEnv(context.Background(), cfg, lookup(map[string]string{workspaceExecutorConfiguredEnv: raw}), nil)
		if err != nil || (want == nil) != (inputs.ExecutorConfigured == nil) ||
			(want != nil && *want != *inputs.ExecutorConfigured) {
			t.Fatalf("%q = %+v, %v; want %v", raw, inputs.ExecutorConfigured, err, want)
		}
	}
	if _, err := workspaceStorageFromEnv(context.Background(), cfg,
		lookup(map[string]string{workspaceExecutorConfiguredEnv: "maybe"}), nil); err == nil ||
		!strings.Contains(err.Error(), workspaceExecutorConfiguredEnv) {
		t.Fatalf("an invalid value = %v, want a startup error naming the variable", err)
	}
}

func boolRef(value bool) *bool { return &value }

func TestWorkspaceStorageFromEnvReadsTheMaxPushChain(t *testing.T) {
	lookup := func(values map[string]string) func(string) (string, bool) {
		return func(key string) (string, bool) { value, ok := values[key]; return value, ok }
	}
	cfg := storage.Config{Container: "elitea"}
	for raw, want := range map[string]int{"": 0, "8": 8, "32": 32} {
		inputs, err := workspaceStorageFromEnv(context.Background(), cfg, lookup(map[string]string{workspaceMaxPushChainEnv: raw}), nil)
		if err != nil || inputs.MaxPushChain != want {
			t.Fatalf("%q = %d, %v; want %d", raw, inputs.MaxPushChain, err, want)
		}
	}
	for _, raw := range []string{"0", "33", "many"} {
		if _, err := workspaceStorageFromEnv(context.Background(), cfg,
			lookup(map[string]string{workspaceMaxPushChainEnv: raw}), nil); err == nil ||
			!strings.Contains(err.Error(), workspaceMaxPushChainEnv) {
			t.Fatalf("%q = %v, want a startup error naming the variable", raw, err)
		}
	}
}
