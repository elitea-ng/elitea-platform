// elitea-subapp-host serves the provider SPI for one sub-application.
//
//	ELITEA_SUBAPP=deepwiki|echo|inventory  which application (default: deepwiki)
//	ELITEA_<APP>_RUNNER=unavailable|echo|…  the application's runner; fixture
//	                                and native are DeepWiki's own (legacy is
//	                                retired and refused at start); Inventory's
//	                                engine runner is sidecar (legacy = alias)
//	ELITEA_<APP>_ENGINE_SOCKET      the engine sidecar's Unix socket (native, sidecar)
//	ELITEA_<APP>_DATABASE_URL       the durable invocation store (else in memory);
//	                                DeepWiki's tables are unqualified, Inventory's
//	                                in schema inventory_graph. With it, every
//	                                replica polls, cancels and stops every run
//	ELITEA_<APP>_DATABASE_MAX_CONNS the store's pool ceiling
//	ELITEA_<APP>_TLS_CERTFILE, _TLS_KEYFILE, _TLS_CA_FILE
//	                                the listener's mutual TLS (required)
//	ELITEA_<APP>_PLATFORM_CLIENTS   certificate identities allowed to call the
//	                                listener (required; elitea-main)
//	ELITEA_<APP>_PLATFORM_GRPC_ADDR where it listens (default :9443)
//	ELITEA_<APP>_ADMIN_ADDR         the admin port: /healthz and /readyz,
//	                                plain HTTP (default :9090)
//	ELITEA_<APP>_NATS_URL, _NATS_TLS_{CA,CERT,KEY}_FILE
//	                                the cancel fan-out across replicas
//	ELITEA_<APP>_*                  the host settings under the app's prefix
//
// One binary, one application per process; the prefix keeps each
// application's settings in its own namespace, exactly as the Python shell
// did for DeepWiki.
//
// ONE LISTENER, gRPC OVER MUTUAL TLS (#1359). The provider service (the SPI:
// descriptor, health, slots, invoke, poll, cancel) and the platform
// operations are served on it together, behind a TLS configuration that
// requires and verifies a client certificate at the handshake and an
// allowlist of the certificate identities that may call. The SPI's HTTP
// listener is gone: internal service-to-service traffic is gRPC over mTLS.
//
// The admin port is the one exception, and it serves nothing but health:
// /healthz and /readyz in plain HTTP, for the kubelet and the container
// probe, which present no client certificate. /readyz carries the readiness
// checks — a replica that lost its invocation-store owner claim answers 503
// and leaves the Service.
package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/faults/logx"
	"github.com/elitea-ng/elitea-platform/libs/go/natsconn"
	"github.com/elitea-ng/elitea-platform/libs/go/observability"
	"github.com/elitea-ng/elitea-platform/libs/go/securitysignalclient"
	securityv1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/security/v1"
	"github.com/elitea-ng/elitea-platform/services/elitea-subapp-host/internal/apps"
	"github.com/elitea-ng/elitea-platform/services/elitea-subapp-host/internal/artifacts"
	"github.com/elitea-ng/elitea-platform/services/elitea-subapp-host/internal/cancelbus"
	"github.com/elitea-ng/elitea-platform/services/elitea-subapp-host/internal/spi"
	"google.golang.org/grpc"
)

func main() {
	// The shared handler (FU-299): the same JSON lines and level as before,
	// plus the cause chain, typed-fault fields and support_ref.
	logger := slog.New(logx.Wrap(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}), nil))
	slog.SetDefault(logger)
	if len(os.Args) > 1 && os.Args[1] == "healthcheck" {
		// The container probe. The image is distroless — no shell, no curl —
		// so the binary asks its own admin port's /readyz.
		if err := healthcheck(os.LookupEnv); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	if err := run(logger); err != nil {
		logger.Error("elitea-subapp-host stopped with an error", "error", err)
		os.Exit(1)
	}
}

func run(logger *slog.Logger) (runErr error) {
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()

	obsProvider, err := observability.New(ctx, observability.ConfigFromEnv("elitea-subapp-host", ""))
	if err != nil {
		return fmt.Errorf("initialize observability: %w", err)
	}
	defer func() {
		shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer shutdownCancel()
		if err := obsProvider.Shutdown(shutdownCtx); err != nil {
			logger.Warn("shut down observability", "error", err)
			if runErr == nil {
				runErr = fmt.Errorf("shut down observability: %w", err)
			}
		}
	}()

	host, err := composeHost(os.LookupEnv)
	if err != nil {
		return err
	}
	app, settings := host.app, host.settings
	// The identity secret, before anything is started (#2958, #2959).
	if err := identityStartupCheck(settings, os.LookupEnv); err != nil {
		return err
	}
	// The listener's configuration is checked before anything is started:
	// a host that cannot serve must not reconcile rows or dial NATS first.
	tlsConfig, err := listenerTLS(settings)
	if err != nil {
		return err
	}
	if len(settings.PlatformClients) == 0 {
		return fmt.Errorf("%w: %sPLATFORM_CLIENTS must name the certificate identities allowed to call this host (elitea-main)", spi.ErrConfig, settings.Prefix)
	}
	// The server series of the admin port and the gRPC listener (ADR-0058
	// E8.8) are recorded on the process's meter pipeline.
	options := []spi.Option{spi.WithMetrics(obsProvider)}
	var store *spi.PostgresStore
	if settings.DatabaseURL != "" {
		// The durable store (ADR-0023 H2b): the rows the engine's migrations
		// own, shared by every replica. Orphans of a process that is gone are
		// reconciled before the first call, so no poll answers InProgress for
		// work nobody is doing. A database that is configured and unreachable
		// is a boot failure, not a host that silently runs in memory. The
		// tables are in the application's schema (apps.App.StoreSchema):
		// inventory_graph for Inventory, unqualified for DeepWiki. The
		// schema comes from the registry entry that composeHost resolved,
		// so the application and its tables cannot disagree.
		store, err = spi.NewPostgresStore(ctx, settings.DatabaseURL, "", logger, storeOptions(host)...)
		if err != nil {
			return err
		}
		defer store.Close()
		if reconciled, err := store.Reconcile(ctx); err != nil {
			return fmt.Errorf("reconcile the invocation store: %w", err)
		} else if reconciled > 0 {
			logger.Warn("invocations orphaned by a process that is gone were terminated", "count", reconciled)
		}
		// A lost owner claim refuses new invocations (spi.ErrClaimLost);
		// readiness says so — gRPC Health and the admin port's /readyz, which
		// the kubelet reads — so the replica leaves the Service.
		options = append(options, spi.WithStore(store), spi.WithReadiness(func(context.Context) map[string]bool {
			return map[string]bool{"owner_claim": store.ClaimHeld()}
		}))
	}
	bus, closeBus, err := composeCancelBus(settings, os.LookupEnv, logger)
	if err != nil {
		return err
	}
	defer closeBus()
	if bus != nil {
		options = append(options, spi.WithCancelBus(bus))
	}
	reporter, closeReporter := composeRefusalReporter(settings, logger)
	defer closeReporter()
	if reporter != nil {
		options = append(options, spi.WithRefusalReporter(reporter))
	}
	server, err := spi.NewServer(settings, app, logger, options...)
	if err != nil {
		return err
	}
	if err := server.Start(ctx); err != nil {
		return err
	}
	defer server.Stop()

	grpcServer, listener, err := listen(server, settings, tlsConfig, logger)
	if err != nil {
		return err
	}
	adminListener, err := net.Listen("tcp", settings.AdminAddr)
	if err != nil {
		_ = listener.Close()
		return fmt.Errorf("listen for the admin port on %s: %w", settings.AdminAddr, err)
	}
	admin := &http.Server{
		Handler:           spi.AdminHandler(server),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      10 * time.Second,
	}
	errs := make(chan error, 2)
	go func() {
		if err := admin.Serve(adminListener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errs <- fmt.Errorf("the admin port: %w", err)
		}
	}()
	go func() {
		logger.Info("elitea-subapp-host listening",
			"app", app.Name, "runner", app.Runner.Name(), "addr", listener.Addr().String(), "admin_addr", adminListener.Addr().String(),
			"clients", len(settings.PlatformClients), "identity_verified", settings.IdentitySecret != "",
			"cancel_fanout", bus != nil, "refusal_signals", reporter != nil)
		errs <- grpcServer.Serve(listener)
	}()
	select {
	case <-ctx.Done():
		// First, this replica stops offering its slots to the fleet: from
		// now on fleet admission and the fleet slots report do not count
		// them, so no new generation is admitted on a replica that goes away.
		// This process refuses every new slot holder too, at once: a call
		// already past the listener must not start a full generation here.
		server.Manager().SetAdmitting(false)
		if store != nil {
			admitCtx, admitCancel := context.WithTimeout(context.Background(), 5*time.Second)
			if err := store.SetAdmitting(admitCtx, false); err != nil {
				logger.Warn("could not take this replica out of fleet admission", "error", err)
			}
			admitCancel()
		}
		shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer shutdownCancel()
		stopGRPC(grpcServer, shutdownCtx)
		// No new invocation arrives now. The ones running get the drain
		// before server.Stop (deferred) cancels what is left; a poll or a
		// cancel for them reaches a sibling, which reads the shared store
		// and fans the cancel back here. The admin port stays up, so the
		// in-flight gauge is scraped while it falls.
		drainInvocations(server.Manager(), time.Duration(settings.DrainTimeoutSeconds)*time.Second, logger)
		adminCtx, adminCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer adminCancel()
		_ = admin.Shutdown(adminCtx)
		return nil
	case err := <-errs:
		_ = admin.Close()
		if errors.Is(err, grpc.ErrServerStopped) {
			return nil
		}
		return err
	}
}

// drainInvocations waits up to timeout for manager's in-flight invocations
// to end. Zero waits for nothing.
func drainInvocations(manager *spi.Manager, timeout time.Duration, logger *slog.Logger) {
	running := manager.InFlight()
	if running == 0 || timeout <= 0 {
		return
	}
	logger.Info("draining in-flight invocations", "count", running, "timeout", timeout)
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	if err := manager.WaitIdle(ctx); err != nil {
		logger.Warn("the drain ended with invocations still running; they are cancelled", "count", manager.InFlight())
	}
}

// listen builds the host's gRPC listener (spi.NewGRPCServer) and opens its
// port.
func listen(server *spi.Server, settings spi.Settings, tlsConfig *tls.Config, logger *slog.Logger) (*grpc.Server, net.Listener, error) {
	grpcServer, err := spi.NewGRPCServer(server, settings.PlatformClients, tlsConfig, logger)
	if err != nil {
		return nil, nil, err
	}
	listener, err := net.Listen("tcp", settings.PlatformGRPCAddr)
	if err != nil {
		return nil, nil, fmt.Errorf("listen for gRPC on %s: %w", settings.PlatformGRPCAddr, err)
	}
	return grpcServer, listener, nil
}

// composeRefusalReporter reports the listener's refused calls to Main's
// security signal service (ADR-0058 E2.4d, #2363) over the callback hop the
// host already has: <PREFIX>ARTIFACT_SERVICE_URL, Main's platform listener,
// with the callback client certificate. Without the address, or with a
// callback that cannot be dialled, the host runs and refuses exactly as
// before and reports nothing (logged). The connection is lazy: Main being
// down or refusing a report drops it, counted, and never delays a call.
// The returned close hands on what the aggregator holds, drains the client
// within a bound and closes the connection.
func composeRefusalReporter(settings spi.Settings, logger *slog.Logger) (spi.RefusalReporter, func()) {
	if strings.TrimSpace(settings.ArtifactServiceURL) == "" {
		logger.Info("refusal signals are off (no ARTIFACT_SERVICE_URL): refused calls are logged, not reported",
			"set", settings.Prefix+"ARTIFACT_SERVICE_URL")
		return nil, func() {}
	}
	conn, err := artifacts.Dial(settings.Callback())
	if err != nil {
		logger.Warn("refusal signals are off: the callback to Main cannot be dialled", "error", err)
		return nil, func() {}
	}
	client, err := securitysignalclient.New(securitysignalclient.Config{
		Client: securityv1.NewSecuritySignalServiceClient(conn), Logger: logger,
	})
	if err != nil {
		_ = conn.Close()
		logger.Warn("refusal signals are off", "error", err)
		return nil, func() {}
	}
	aggregator := securitysignalclient.NewAggregator(client, securitysignalclient.AggregatorConfig{})
	return aggregator, func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = aggregator.Close(ctx)
		if err := client.Close(ctx); err != nil {
			logger.Warn("refusal signals still queued at shutdown were dropped", "error", err)
		}
		_ = conn.Close()
	}
}

// composeCancelBus connects the cancel fan-out when <PREFIX>NATS_URL is set.
// Without it cancels stay on the replica they land on, which is correct for
// one replica and is logged, because with more a cancel can miss its run.
func composeCancelBus(settings spi.Settings, lookup spi.Lookup, logger *slog.Logger) (spi.CancelBus, func(), error) {
	if settings.NATSURL == "" {
		logger.Warn("the cancel fan-out is off (no NATS_URL): a cancel reaches only the replica it lands on; set it when running more than one replica",
			"set", settings.Prefix+"NATS_URL")
		return nil, func() {}, nil
	}
	app := appKey(settings.Prefix)
	env := func(name string) (string, bool) { return lookup(name) }
	var material natsconn.Material
	var err error
	// One literal prefix per application that has a NATS identity, so the
	// chart's render test (deploy/helm/tests/render-nats-security.sh) can read
	// which <PREFIX>_NATS_TLS_* names the code builds.
	switch app {
	case "deepwiki":
		material, err = natsconn.FromEnv(deepwikiNATSPrefix, env)
	case "inventory":
		material, err = natsconn.FromEnv(inventoryNATSPrefix, env)
	default:
		err = fmt.Errorf("%s has no NATS identity; unset %sNATS_URL", app, settings.Prefix)
	}
	if err != nil {
		return nil, nil, fmt.Errorf("%w: %v", spi.ErrConfig, err)
	}
	conn, err := cancelbus.Connect(cancelbus.Config{URL: settings.NATSURL, Material: material, App: app}, logger)
	if err != nil {
		return nil, nil, err
	}
	bus, err := cancelbus.New(conn, app, logger)
	if err != nil {
		conn.Close()
		return nil, nil, err
	}
	return bus, func() { _ = conn.Drain() }, nil
}

// The NATS environment prefixes of the two applications with a NATS
// identity (natsconn.SubappIdentity).
const (
	deepwikiNATSPrefix  = "ELITEA_DEEPWIKI"
	inventoryNATSPrefix = "ELITEA_INVENTORY"
)

// appKey is the application's subject token, from its settings prefix:
// ELITEA_DEEPWIKI_ → deepwiki.
func appKey(prefix string) string {
	return strings.ToLower(strings.Trim(strings.TrimPrefix(prefix, "ELITEA_"), "_"))
}

// stopGRPC drains a gRPC server, then stops it at the deadline.
func stopGRPC(server *grpc.Server, ctx context.Context) {
	done := make(chan struct{})
	go func() { server.GracefulStop(); close(done) }()
	select {
	case <-done:
	case <-ctx.Done():
		server.Stop()
	}
}

// healthcheck asks the admin port's /readyz on loopback: healthy when the
// host serves and every readiness check passes (an owner claim held).
func healthcheck(lookup spi.Lookup) error {
	_, settings, err := compose(lookup)
	if err != nil {
		return err
	}
	_, port, err := net.SplitHostPort(settings.AdminAddr)
	if err != nil {
		return fmt.Errorf("admin address %q: %w", settings.AdminAddr, err)
	}
	client := &http.Client{Timeout: 2 * time.Second}
	response, err := client.Get("http://" + net.JoinHostPort("127.0.0.1", port) + "/readyz")
	if err != nil {
		return err
	}
	defer func() { _ = response.Body.Close() }()
	body, _ := io.ReadAll(io.LimitReader(response.Body, 1024))
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("readyz answered %d: %s", response.StatusCode, strings.TrimSpace(string(body)))
	}
	return nil
}

// composed is what composeHost resolves from the environment: the served
// application, its settings, and the registry entry it came from.
type composed struct {
	app      spi.App
	settings spi.Settings
	entry    apps.App
}

// storeOptions are the durable store's options for the composed host: the
// pool ceiling, the application's schema and the replica's slots.
func storeOptions(host composed) []spi.StoreOption {
	return []spi.StoreOption{
		spi.WithMaxConns(host.settings.DatabaseMaxConns),
		spi.WithSchema(host.entry.StoreSchema),
		spi.WithReplicaSlots(host.settings.MaxParallelWorkers),
	}
}

// compose is composeHost without the registry entry.
func compose(lookup spi.Lookup) (spi.App, spi.Settings, error) {
	host, err := composeHost(lookup)
	return host.app, host.settings, err
}

// composeHost picks the application and its runner from the environment.
// Both come out of the registry (internal/apps): the application by its
// ELITEA_SUBAPP key, the runner by name from the set that application
// serves. Nothing here knows which applications exist. The caller reads
// everything else about the application (its store schema) from the entry
// returned here, and does not read ELITEA_SUBAPP again.
func composeHost(lookup spi.Lookup) (composed, error) {
	key, _ := lookup("ELITEA_SUBAPP")
	entry, err := apps.Lookup(key)
	if err != nil {
		return composed{}, err
	}
	settings, err := spi.SettingsFromEnv(entry.EnvPrefix, lookup)
	if err != nil {
		return composed{}, err
	}
	runnerName, _ := lookup(entry.EnvPrefix + "RUNNER")
	runnerName = strings.TrimSpace(runnerName)
	if runnerName == "" {
		runnerName = "unavailable"
	}
	stepRaw, _ := lookup(entry.EnvPrefix + "FIXTURE_STEP_SECONDS")
	step := time.Second
	if stepRaw != "" {
		parsed, err := time.ParseDuration(strings.TrimSpace(stepRaw) + "s")
		if err != nil || parsed < 0 {
			return composed{}, fmt.Errorf("%w: %sFIXTURE_STEP_SECONDS must be a number of seconds, got %q", spi.ErrConfig, entry.EnvPrefix, stepRaw)
		}
		step = parsed
	}
	runner, err := entry.Runner(runnerName, settings, step)
	if err != nil {
		return composed{}, err
	}
	return composed{app: entry.Compose(runner), settings: settings, entry: entry}, nil
}

// listenerTLS builds the listener's TLS: the server certificate and, from
// the client CA, RequireAndVerifyClientCert — the mutual-TLS terminus. All
// three files are required: the listener serves nothing in the clear.
func listenerTLS(settings spi.Settings) (*tls.Config, error) {
	if !settings.TerminatesMTLS() {
		return nil, fmt.Errorf("%w: %sTLS_CERTFILE, %sTLS_KEYFILE and %sTLS_CA_FILE are required: the host serves gRPC over mutual TLS only",
			spi.ErrConfig, settings.Prefix, settings.Prefix, settings.Prefix)
	}
	certificate, err := tls.LoadX509KeyPair(settings.TLSCertFile, settings.TLSKeyFile)
	if err != nil {
		return nil, fmt.Errorf("load the server certificate: %w", err)
	}
	pem, err := os.ReadFile(settings.TLSCAFile)
	if err != nil {
		return nil, fmt.Errorf("read the client CA: %w", err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pem) {
		return nil, fmt.Errorf("%w: %s holds no certificate", spi.ErrConfig, settings.TLSCAFile)
	}
	return &tls.Config{
		Certificates: []tls.Certificate{certificate},
		ClientCAs:    pool,
		ClientAuth:   tls.RequireAndVerifyClientCert,
		MinVersion:   tls.VersionTLS12,
	}, nil
}
