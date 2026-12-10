package main

import (
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/runtimecomposition"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/transport/runtimegrpc"
)

// With the runtime plane off and the LLM gateway on (issue #2973), the chart
// opens only the platform listener. The init container installs its three
// TLS files and nothing else, and the listener loads them.
func TestInstallPlatformListenerMaterialWithTheRuntimeOff(t *testing.T) {
	fixture := newMaterialFixture(t)
	pod := newDeployment(t, fixture, secretVolumeMode)
	pod.environment = map[string]string{
		"ELITEA_RUNTIME_PLATFORM_ADDRESS":            "127.0.0.1:9446",
		"ELITEA_RUNTIME_PLATFORM_TLS_CERT_FILE":      pod.path("content-server.crt"),
		"ELITEA_RUNTIME_PLATFORM_TLS_KEY_FILE":       pod.path("content-server.key"),
		"ELITEA_RUNTIME_PLATFORM_TLS_CLIENT_CA_FILE": pod.path(caName),
	}
	written, err := install(pod.source, pod.lookup)
	if err != nil {
		t.Fatalf("install the platform listener material: %v", err)
	}
	got := map[string]bool{}
	for _, path := range written {
		got[path] = true
	}
	for _, path := range []string{pod.path("content-server.crt"), pod.path("content-server.key"), pod.path(caName)} {
		if !got[path] {
			t.Errorf("%s was not installed: %v", path, written)
		}
	}
	// With no runtime plane, a Secret that lacks the runtime's own files is
	// complete: only the listener's files are required.
	for _, name := range []string{signingKeyName, keyringName, "control-server.key", "output-server.key"} {
		removeSecretKey(t, pod, name)
	}
	if _, err := install(pod.source, pod.lookup); err != nil {
		t.Fatalf("install with the listener files only: %v", err)
	}
	config, err := runtimecomposition.ConfigFromEnv(pod.lookup)
	if err != nil {
		t.Fatal(err)
	}
	if config.Enabled || config.PlatformAddress == "" {
		t.Fatalf("config = enabled %v, platform %q", config.Enabled, config.PlatformAddress)
	}
	if _, err := runtimegrpc.LoadPlatformServerTLSConfig(config.PlatformTLS); err != nil {
		t.Fatalf("load the installed platform listener TLS: %v", err)
	}
}

// With the runtime off, an absent material Secret (an optional volume
// mounts empty) installs nothing and is not an error; a Secret with only
// some of the three files still is.
func TestPlatformOnlyMaterialMayBeAbsentButNotPartial(t *testing.T) {
	fixture := newMaterialFixture(t)
	pod := newDeployment(t, fixture, secretVolumeMode)
	pod.environment = map[string]string{
		"ELITEA_RUNTIME_PLATFORM_ADDRESS":            "127.0.0.1:9446",
		"ELITEA_RUNTIME_PLATFORM_TLS_CERT_FILE":      pod.path("content-server.crt"),
		"ELITEA_RUNTIME_PLATFORM_TLS_KEY_FILE":       pod.path("content-server.key"),
		"ELITEA_RUNTIME_PLATFORM_TLS_CLIENT_CA_FILE": pod.path(caName),
	}
	removeSecretKey(t, pod, "content-server.key")
	if _, err := install(pod.source, pod.lookup); err == nil {
		t.Fatal("a Secret with two of the three listener files was accepted")
	}
	empty := t.TempDir()
	written, err := install(empty, pod.lookup)
	if err != nil || len(written) != 0 {
		t.Fatalf("an absent Secret: installed %v, %v", written, err)
	}
	// With the runtime on, an empty source is still an error.
	on := newDeployment(t, fixture, secretVolumeMode)
	if _, err := install(t.TempDir(), on.lookup); err == nil {
		t.Fatal("the runtime plane installed from an empty source")
	}
}
