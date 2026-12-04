package main

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/llmproxy"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/runtimecomposition"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/transport/runtimegrpc"
	signalreport "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/transport/runtimegrpc/securitysignal"
)

// The platform listener used to serve the public HTTP handler with the
// caller's identity headers stripped and /internal refused (the retired
// platform-edge's floor). It is gRPC-only now (#1359 D1): no route of the
// public handler — /internal included — and no caller-chosen header reaches
// anything on it. internal/transport/runtimegrpc/platform_server_test.go holds
// that gate over real TLS (HTTP/1.1 refused, per-service allowlist, health
// only to verified peers); this file holds the composition root to it.
func TestPlatformListenerRegistersOnlyAllowlistedServices(t *testing.T) {
	all := "dns:elitea-worker, spiffe://elitea.test/sa/agent-worker"
	services, err := platformServices(http.NotFoundHandler(), platformClients{Model: all, Artifact: all, InternalTool: all}, nil)
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, service := range services {
		if service.Name == "" || !service.Clients.Configured() || service.Register == nil {
			t.Errorf("platform service %+v is not fully declared", service)
		}
		names[service.Name] = true
		// The break-glass operator commands (ADR-0059 R2.13, R2.6a) run in
		// the workload only: no gRPC service reaches them.
		if lower := strings.ToLower(service.Name); strings.Contains(lower, "breakglass") ||
			strings.Contains(lower, "break_glass") || strings.Contains(lower, "sealed") {
			t.Errorf("platform service %s exposes break-glass over gRPC", service.Name)
		}
		if !service.Clients.Allows("dns:elitea-worker") || service.Clients.Allows("dns:elitea-scheduler") {
			t.Errorf("platform service %s does not admit exactly the configured clients", service.Name)
		}
	}
	for _, name := range []string{"elitea.llm.v1.ModelService", "elitea.runtime.v1.ArtifactObjectService", "elitea.runtime.v1.InternalToolService"} {
		if !names[name] {
			t.Errorf("%s is not registered on the platform listener: %v", name, names)
		}
	}
}

// The artifact and internal-tool services are optional: an empty list serves
// none (its calls are refused), but an entry that is not an identity is a
// boot error naming the variable.
func TestPlatformListenerOptionalServices(t *testing.T) {
	services, err := platformServices(http.NotFoundHandler(), platformClients{Model: "dns:elitea-worker"}, nil)
	if err != nil || len(services) != 1 {
		t.Fatalf("services %v, err %v", services, err)
	}
	for env, clients := range map[string]platformClients{
		ArtifactServiceClientsEnv:     {Model: "dns:elitea-worker", Artifact: "elitea-worker"},
		InternalToolServiceClientsEnv: {Model: "dns:elitea-worker", InternalTool: "elitea-worker"},
	} {
		if _, err := platformServices(http.NotFoundHandler(), clients, nil); err == nil || !strings.Contains(err.Error(), env) {
			t.Errorf("%s: err=%v", env, err)
		}
	}
}

// A platform listener with no ModelService clients would serve a model plane
// nobody may call: boot refuses it, naming the variable.
func TestPlatformListenerRefusesNoModelServiceClients(t *testing.T) {
	for _, clients := range []string{"", " , ", "elitea-worker"} {
		if _, err := platformServices(http.NotFoundHandler(), platformClients{Model: clients}, nil); err == nil ||
			!strings.Contains(err.Error(), ModelServiceClientsEnv) {
			t.Errorf("clients %q: err=%v", clients, err)
		}
	}
}

// The assembler peers (ADR-0058 E1.19) are read from their variables, and
// a value that is not a workload identity is a boot error naming it. Empty
// is allowed: no peer is mapped.
func TestPlatformListenerAssemblerPeers(t *testing.T) {
	env := map[string]string{
		ModelServiceClientsEnv:        "dns:elitea-worker",
		ModelServiceWorkerIdentityEnv: " spiffe://elitea/ns/x/sa/agent-worker ",
		ModelServiceEngineIdentityEnv: "dns:elitea-subapp-callback",
	}
	clients := platformClientsFromEnv(func(name string) string { return env[name] })
	if clients.ModelWorker != "spiffe://elitea/ns/x/sa/agent-worker" || clients.ModelEngine != "dns:elitea-subapp-callback" {
		t.Fatalf("clients = %+v", clients)
	}
	// The switch is on by default (#2347): the worker and engine peers carry
	// their assembler.
	if peers, err := assemblerPeers(clients); err != nil || peers.Worker != clients.ModelWorker || peers.Engine != clients.ModelEngine {
		t.Fatalf("default peers = %+v, %v", peers, err)
	}
	// "false" turns it off: no peer carries an assembler, so worker and
	// engine calls are signed v1/v2 as before.
	env[GatewaySignAssemblerEnv] = " false "
	if peers, err := assemblerPeers(platformClientsFromEnv(func(name string) string { return env[name] })); err != nil || peers != (llmproxy.AssemblerPeers{}) {
		t.Fatalf("off peers = %+v, %v", peers, err)
	}
	env[GatewaySignAssemblerEnv] = " true "
	clients = platformClientsFromEnv(func(name string) string { return env[name] })
	peers, err := assemblerPeers(clients)
	if err != nil || peers.Worker != clients.ModelWorker || peers.Engine != clients.ModelEngine {
		t.Fatalf("on peers = %+v, %v", peers, err)
	}
	for _, bad := range []string{"yes", "1", "TRUE", "on"} {
		clients.SignAssembler = bad
		if _, err := platformServices(http.NotFoundHandler(), clients, nil); err == nil || !strings.Contains(err.Error(), GatewaySignAssemblerEnv) {
			t.Errorf("%q: err=%v", bad, err)
		}
	}
	clients.SignAssembler = "true"
	if _, err := platformServices(http.NotFoundHandler(), clients, nil); err != nil {
		t.Fatal(err)
	}
	for envName, bad := range map[string]platformClients{
		ModelServiceWorkerIdentityEnv: {Model: "dns:elitea-worker", ModelWorker: "agent-worker"},
		ModelServiceEngineIdentityEnv: {Model: "dns:elitea-worker", ModelEngine: "elitea-subapp-callback"},
	} {
		if _, err := platformServices(http.NotFoundHandler(), bad, nil); err == nil || !strings.Contains(err.Error(), envName) {
			t.Errorf("%s: err=%v", envName, err)
		}
	}
}

func testPlatformServices() ([]runtimegrpc.PlatformService, error) {
	return platformServices(http.NotFoundHandler(), platformClients{Model: "dns:elitea-worker"}, nil)
}

func TestNoPlatformListenerWithoutConfiguration(t *testing.T) {
	for name, config := range map[string]runtimecomposition.Config{
		"runtime on, no addr":  {Enabled: true},
		"runtime off, no addr": {},
	} {
		server, err := newPlatformServer(config, testPlatformServices)
		if err != nil || server != nil {
			t.Fatalf("%s: server=%v err=%v", name, server, err)
		}
	}
}

func TestPlatformListenerRefusesUnreadableMaterial(t *testing.T) {
	config := runtimecomposition.Config{Enabled: true, PlatformAddress: ":9446"}
	config.PlatformTLS.CertificateChainPath = "/nonexistent/content-server.crt"
	config.PlatformTLS.PrivateKeyPath = "/nonexistent/content-server.key"
	config.PlatformTLS.ClientCAPath = "/nonexistent/runtime-ca.crt"
	if _, err := newPlatformServer(config, testPlatformServices); err == nil {
		t.Fatal("a platform listener started without readable TLS material")
	}
}

type failingPlatform struct{ err error }

func (p failingPlatform) ListenAndServe() error          { return p.err }
func (p failingPlatform) Shutdown(context.Context) error { return nil }

// One failing listener stops the pair, and Shutdown drains both.
func TestApplicationServersStopTogether(t *testing.T) {
	public := newHTTPServer("127.0.0.1:0", http.NotFoundHandler())
	bindFailure := errors.New("listen for the platform listener: address in use")
	servers := applicationServers{public: public, platform: failingPlatform{err: bindFailure}}
	done := make(chan error, 1)
	go func() { done <- servers.ListenAndServe() }()
	select {
	case err := <-done:
		if !errors.Is(err, bindFailure) {
			t.Fatalf("ListenAndServe = %v, want the platform listener's failure", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a failing platform listener did not stop the pair")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := servers.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
}

// A gRPC server's stop is a drain, which serveApplication recognises by
// http.ErrServerClosed; anything else stays a failure.
func TestPlatformServeResultIsADrainAfterStop(t *testing.T) {
	for _, stopped := range []error{nil, grpc.ErrServerStopped} {
		if err := platformServeResult(stopped); !errors.Is(err, http.ErrServerClosed) {
			t.Errorf("platformServeResult(%v) = %v, want http.ErrServerClosed", stopped, err)
		}
	}
	failure := errors.New("accept: too many open files")
	if err := platformServeResult(failure); !errors.Is(err, failure) {
		t.Errorf("platformServeResult kept %v as %v", failure, err)
	}
}

type reportSink struct{}

func (reportSink) Report(context.Context, []signalreport.Signal) (int, error) { return 0, nil }

// The security signal report service (ADR-0058 E2.4a) registers only when
// ELITEA_SECURITY_SIGNAL_CLIENTS names someone, needs a sink then, and
// refuses an entry that is not an identity, naming the variable.
func TestSecuritySignalReportServiceRegistration(t *testing.T) {
	base := []runtimegrpc.PlatformService{{Name: "base"}}
	services, err := withSecuritySignalReports(base, "", nil)
	if err != nil || len(services) != 1 {
		t.Fatalf("an empty list: %v %v", services, err)
	}
	if _, err := withSecuritySignalReports(base, "dns:elitea-subapp-callback", nil); err == nil ||
		!strings.Contains(err.Error(), SecuritySignalClientsEnv) {
		t.Fatalf("a list with no sink: %v", err)
	}
	if _, err := withSecuritySignalReports(base, "elitea-subapp-callback", reportSink{}); err == nil ||
		!strings.Contains(err.Error(), SecuritySignalClientsEnv) {
		t.Fatalf("an entry that is not an identity: %v", err)
	}
	services, err = withSecuritySignalReports(base, "dns:elitea-subapp-callback", reportSink{})
	if err != nil || len(services) != 2 {
		t.Fatalf("a named reporter: %v %v", services, err)
	}
	added := services[1]
	if added.Name != "elitea.security.v1.SecuritySignalService" || !added.Clients.Allows("dns:elitea-subapp-callback") ||
		added.Clients.Allows("dns:elitea-worker") {
		t.Fatalf("registered %+v", added)
	}
	if got := platformClientsFromEnv(func(name string) string {
		if name == SecuritySignalClientsEnv {
			return "dns:x"
		}
		return ""
	}).SecuritySignal; got != "dns:x" {
		t.Fatalf("read %q from %s", got, SecuritySignalClientsEnv)
	}
}

// Without an ingester or a database there is no sink: the registration
// above then refuses a named list instead of serving a dead service.
func TestSecuritySignalReportSinkNeedsIngesterAndDatabase(t *testing.T) {
	if securitySignalReportSink(nil, nil) != nil {
		t.Fatal("a sink without signals")
	}
	if securitySignalReportSink(&securitySignals{}, nil) != nil {
		t.Fatal("a sink without an ingester")
	}
}
