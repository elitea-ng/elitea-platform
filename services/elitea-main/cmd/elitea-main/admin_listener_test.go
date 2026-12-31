package main

import (
	"context"
	"errors"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/health"
)

func adminLookup(value string, set bool) func(string) (string, bool) {
	return func(key string) (string, bool) {
		if key == adminAddressEnv {
			return value, set
		}
		return "", false
	}
}

func TestConfiguredAdminAddress(t *testing.T) {
	for name, tc := range map[string]struct {
		value string
		set   bool
		want  string
	}{
		"unset keeps the default": {set: false, want: ":8081"},
		"empty keeps the default": {value: "", set: true, want: ":8081"},
		"an override":             {value: "127.0.0.1:18081", set: true, want: "127.0.0.1:18081"},
		"off":                     {value: "off", set: true, want: ""},
		"OFF":                     {value: "OFF", set: true, want: ""},
	} {
		got, err := configuredAdminAddress(adminLookup(tc.value, tc.set), ":8080")
		if err != nil || got != tc.want {
			t.Errorf("%s: got %q, %v; want %q", name, got, err, tc.want)
		}
	}
	for _, bad := range []string{"localhost", ":0", ":65536", ":08081", ":abc", ":8081\nspoof", ":8080"} {
		if _, err := configuredAdminAddress(adminLookup(bad, true), ":8080"); err == nil {
			t.Errorf("admin address %q was accepted", bad)
		}
	}
}

// The admin listener never shares the public port, whatever the host part.
func TestAdminAddressRefusesThePublicPort(t *testing.T) {
	if _, err := configuredAdminAddress(adminLookup("127.0.0.1:9000", true), "0.0.0.0:9000"); err == nil {
		t.Fatal("the public port was accepted for the admin listener")
	}
}

// The three servers are one lifecycle: the admin listener serves, and
// Shutdown stops it with the others.
func TestApplicationServersRunAndStopTheAdminListener(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	_ = listener.Close()

	public := newHTTPServer("127.0.0.1:0", http.NotFoundHandler())
	admin := newAdminServer(address, health.Deps{}, nil)
	servers := applicationServers{public: public, admin: admin}
	done := make(chan error, 1)
	go func() { done <- servers.ListenAndServe() }()

	var response *http.Response
	deadline := time.Now().Add(5 * time.Second)
	for {
		response, err = http.Get("http://" + address + "/healthz")
		if err == nil || time.Now().After(deadline) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err != nil {
		t.Fatalf("the admin listener never answered: %v", err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("admin /healthz = %d", response.StatusCode)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := servers.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	select {
	case err := <-done:
		if !errors.Is(err, http.ErrServerClosed) {
			t.Fatalf("ListenAndServe = %v, want http.ErrServerClosed", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("ListenAndServe did not return after Shutdown")
	}
}

func freeAddress(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	_ = listener.Close()
	return address
}

func statusOf(t *testing.T, url string) int {
	t.Helper()
	response, err := http.Get(url)
	if err != nil {
		return 0
	}
	_ = response.Body.Close()
	return response.StatusCode
}

func waitUntilTrue(t *testing.T, what string, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !condition() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// A port the admin listener cannot bind is an error in the log, not the end of
// the process: the public API keeps serving, and the probe port stays dark.
func TestAdminBindFailureDoesNotStopThePublicListener(t *testing.T) {
	blocker, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = blocker.Close() }()
	publicAddress := freeAddress(t)
	gate := &health.Gate{}
	servers := applicationServers{
		public: newHTTPServer(publicAddress, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })),
		admin:  newAdminServer(blocker.Addr().String(), health.Deps{}, gate),
		gate:   gate,
	}
	done := make(chan error, 1)
	go func() { done <- servers.ListenAndServe() }()
	waitUntilTrue(t, "the public listener", func() bool { return statusOf(t, "http://"+publicAddress+"/") == http.StatusNoContent })
	select {
	case err := <-done:
		t.Fatalf("ListenAndServe returned %v: a failed admin bind stopped the process", err)
	case <-time.After(300 * time.Millisecond):
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := servers.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
}

// The admin /readyz says no until the public listener is bound, yes while it
// serves, and no again as soon as shutdown starts.
func TestAdminReadyzFollowsThePublicListener(t *testing.T) {
	publicAddress, adminAddress := freeAddress(t), freeAddress(t)
	gate := &health.Gate{}
	admin := newAdminServer(adminAddress, health.Deps{}, gate)
	public := newHTTPServer(publicAddress, http.NotFoundHandler())

	// Admin alone is up first: the public listener is not bound yet.
	adminDone := make(chan error, 1)
	go func() { adminDone <- admin.ListenAndServe() }()
	waitUntilTrue(t, "the admin listener", func() bool { return statusOf(t, "http://"+adminAddress+"/healthz") == http.StatusOK })
	if got := statusOf(t, "http://"+adminAddress+"/readyz"); got != http.StatusServiceUnavailable {
		t.Fatalf("/readyz before the public listener is bound = %d, want 503", got)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = admin.Shutdown(ctx)
	if err := <-adminDone; !errors.Is(err, http.ErrServerClosed) {
		t.Fatalf("admin listener stopped with %v, want http.ErrServerClosed", err)
	}

	servers := applicationServers{public: public, admin: newAdminServer(adminAddress, health.Deps{}, gate), gate: gate}
	done := make(chan error, 1)
	go func() { done <- servers.ListenAndServe() }()
	waitUntilTrue(t, "readiness", func() bool { return statusOf(t, "http://"+adminAddress+"/readyz") == http.StatusOK })
	if got := statusOf(t, "http://"+publicAddress+"/"); got != http.StatusNotFound {
		t.Fatalf("public listener answered %d", got)
	}
	// The drain starts: the gate closes before the listeners stop.
	gate.MarkDraining()
	if got := statusOf(t, "http://"+adminAddress+"/readyz"); got != http.StatusServiceUnavailable {
		t.Fatalf("/readyz after shutdown started = %d, want 503", got)
	}
	if err := servers.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	if err := <-done; !errors.Is(err, http.ErrServerClosed) {
		t.Fatalf("ListenAndServe = %v, want http.ErrServerClosed", err)
	}
}

// The admin port may not be any other port this process listens on.
func TestAdminAddressRefusesTheOtherListenerPorts(t *testing.T) {
	lookup := func(env, value string) func(string) (string, bool) {
		return func(name string) (string, bool) {
			switch name {
			case adminAddressEnv:
				return ":9100", true
			case env:
				return value, true
			}
			return "", false
		}
	}
	for _, env := range otherListenerEnvs {
		if _, err := configuredAdminAddress(lookup(env, ":9100"), ":8080"); err == nil || !strings.Contains(err.Error(), env) {
			t.Errorf("a clash with %s = %v, want an error naming it", env, err)
		}
		if _, err := configuredAdminAddress(lookup(env, ":9101"), ":8080"); err != nil {
			t.Errorf("%s on another port was refused: %v", env, err)
		}
	}
	for _, port := range []string{"9443", "9444", "9445", "9446"} {
		get := func(name string) (string, bool) {
			if name == adminAddressEnv {
				return ":" + port, true
			}
			return "", false
		}
		if _, err := configuredAdminAddress(get, ":8080"); err == nil {
			t.Errorf("runtime listener port %s was accepted", port)
		}
	}
}
