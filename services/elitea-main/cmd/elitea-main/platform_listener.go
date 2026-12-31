package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"strings"

	"google.golang.org/grpc"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/health"
	v2deepwiki "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/deepwiki"
	v2inventory "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/inventory"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/toolkitcatalogue"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/llmproxy"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/runtimecomposition"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/transport/artifactgrpc"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/transport/grpcauth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/transport/internaltoolgrpc"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/transport/modelgrpc"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/transport/runtimegrpc"
	signalreport "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/transport/runtimegrpc/securitysignal"
)

// The platform listener (#1359 D1) is elitea-main's internal gRPC port
// (ELITEA_RUNTIME_PLATFORM_ADDRESS, :9446): the port the worker, the
// DeepWiki/Inventory engines and the sub-application hosts call. It serves
// gRPC only — TLS 1.3, ALPN h2, a runtime-CA client certificate required at
// the handshake — and every call passes grpcauth's per-service allowlist
// (runtimegrpc.PlatformServer). It serves no HTTP: health and metrics stay on
// their own plain-HTTP routes.
//
// Its services, each running the public handler's own route in process so
// that authentication and authorization are one implementation:
//
//   - elitea.llm.v1.ModelService (#1359 U2): the worker's and the engines'
//     model calls through the /llm pipeline (internal/transport/modelgrpc);
//   - elitea.runtime.v1.ArtifactObjectService (#1359 U5): the worker's Office
//     host and indexing source, the engines' artifact-folder ingest and the
//     sub-application hosts' uploads through /api/v2/artifacts
//     (internal/transport/artifactgrpc);
//   - elitea.runtime.v1.InternalToolService (#1359 U5): the worker's internal
//     MCP builders through /app/{project}/mcp and the Inventory engine's
//     source-tool calls through the toolkit test_tool route
//     (internal/transport/internaltoolgrpc).
//
// and, behind ELITEA_SECURITY_SIGNAL_CLIENTS, elitea.security.v1.
// SecuritySignalService (ADR-0058 E2.4a): the sub-application host's and
// the scheduler's security signal reports, stored by Main's ingest
// (internal/transport/runtimegrpc/securitysignal); and, behind
// ELITEA_VECTOR_INTROSPECTION_CLIENTS, elitea-vector's
// elitea.vector.v1.TokenIntrospectionService (ADR-0031) — not a public route
// but the same server the runtime control listener serves, or, with the
// runtime off, one that verifies provider callback tokens only
// (runtimecomposition.NewPlatformVectorIntrospection).

// ModelServiceClientsEnv lists the workload identities admitted to
// elitea.llm.v1.ModelService: the agent worker's and the sub-application
// callback identity the DeepWiki/Inventory engines present, as "dns:<name>"
// or spiffe:// URIs, comma-separated. Required when the platform listener is
// open: a model plane nobody may call is a configuration error.
const ModelServiceClientsEnv = "ELITEA_MODEL_SERVICE_CLIENTS"

// ModelServiceWorkerIdentityEnv names the worker's workload identity among
// the ModelService clients (the chart renders worker.runtimeSession.
// expectedIdentity). A call from it carries the assembler "worker" in the
// signed identity tuple (ADR-0058 E1.19, llmproxy/assembler.go). Empty: no
// call is marked as the worker's.
const ModelServiceWorkerIdentityEnv = "ELITEA_MODEL_SERVICE_WORKER_IDENTITY"

// ModelServiceEngineIdentityEnv names the sub-application callback identity
// among the ModelService clients (the chart renders dns:elitea-subapp-callback
// when DeepWiki or Inventory makes model calls). A call from it whose callback
// execution id verified carries "engine:<grant provider>". Empty: no call is
// marked as an engine's.
const ModelServiceEngineIdentityEnv = "ELITEA_MODEL_SERVICE_ENGINE_IDENTITY"

// GatewaySignAssemblerEnv switches signing the assembler (scheme v3) for the
// gateway: "true" or "false", empty is true. ON by default (ADR-0058 E1.6a,
// #2347): the gateway honours untrusted envelopes and tool results only on
// a request a trusted assembler built, so an unsigned worker call is caller
// text. A gateway older than #3249 refuses v3 with 403: every gateway
// replica must run #3249 or later before this elitea-main starts (upgrade
// note 2026-12-04-2347). "false" signs worker and engine calls v1/v2 byte
// for byte as before.
const GatewaySignAssemblerEnv = "ELITEA_GATEWAY_SIGN_ASSEMBLER"

// ArtifactServiceClientsEnv lists the identities admitted to
// elitea.runtime.v1.ArtifactObjectService: the worker's and the
// sub-application callback identity (the DeepWiki/Inventory hosts and
// engines). Empty serves no artifact service: every artifact call is refused.
const ArtifactServiceClientsEnv = "ELITEA_ARTIFACT_SERVICE_CLIENTS"

// InternalToolServiceClientsEnv lists the identities admitted to
// elitea.runtime.v1.InternalToolService: the worker's, and the
// sub-application callback identity when the Inventory engine makes source
// calls. Empty serves no internal-tool service.
const InternalToolServiceClientsEnv = "ELITEA_INTERNAL_TOOL_SERVICE_CLIENTS"

// SecuritySignalClientsEnv lists the identities admitted to
// elitea.security.v1.SecuritySignalService (ADR-0058 E2.4a, #2360): the
// sub-application callback identity the host presents and, later, the
// scheduler's (E3.12). Empty serves no report service: nobody may report.
const SecuritySignalClientsEnv = "ELITEA_SECURITY_SIGNAL_CLIENTS"

// platformClients is the raw allowlist of each platform service.
type platformClients struct {
	Model string
	// ModelWorker and ModelEngine are the assembler peers of ModelService.
	ModelWorker string
	ModelEngine string
	// SignAssembler is the raw GatewaySignAssemblerEnv value.
	SignAssembler  string
	Artifact       string
	InternalTool   string
	SecuritySignal string
	// ProviderCredential is the raw ProviderCredentialServiceClientsEnv
	// value (issue #2973).
	ProviderCredential string
}

// platformClientsFromEnv reads the allowlists.
func platformClientsFromEnv(getenv func(string) string) platformClients {
	return platformClients{
		Model:          getenv(ModelServiceClientsEnv),
		ModelWorker:    strings.TrimSpace(getenv(ModelServiceWorkerIdentityEnv)),
		ModelEngine:    strings.TrimSpace(getenv(ModelServiceEngineIdentityEnv)),
		SignAssembler:  strings.TrimSpace(getenv(GatewaySignAssemblerEnv)),
		Artifact:       getenv(ArtifactServiceClientsEnv),
		InternalTool:   getenv(InternalToolServiceClientsEnv),
		SecuritySignal: getenv(SecuritySignalClientsEnv),

		ProviderCredential: getenv(ProviderCredentialServiceClientsEnv),
	}
}

// assemblerPeers are the ModelService peers whose calls carry an assembler:
// none while GatewaySignAssemblerEnv is "false", so every call is signed
// v1/v2. Unset is on.
func assemblerPeers(clients platformClients) (llmproxy.AssemblerPeers, error) {
	switch clients.SignAssembler {
	case "false":
		return llmproxy.AssemblerPeers{}, nil
	case "", "true":
		return llmproxy.AssemblerPeers{Worker: clients.ModelWorker, Engine: clients.ModelEngine}, nil
	default:
		return llmproxy.AssemblerPeers{}, fmt.Errorf("%s must be \"true\" or \"false\", got %q", GatewaySignAssemblerEnv, clients.SignAssembler)
	}
}

// withSecuritySignalReports appends the security signal report service when
// ELITEA_SECURITY_SIGNAL_CLIENTS names someone; otherwise services are
// returned unchanged. sink stores the reports (reportsink.Sink); a list that
// names someone with no sink (no database, no ingester) is a configuration
// error rather than a service that refuses every report.
func withSecuritySignalReports(services []runtimegrpc.PlatformService, raw string, sink signalreport.Ingester) ([]runtimegrpc.PlatformService, error) {
	clients, ok, err := optionalAllowlist(SecuritySignalClientsEnv, raw)
	if err != nil || !ok {
		return services, err
	}
	if sink == nil {
		return nil, fmt.Errorf("%s names clients but the security signal ingester is not available", SecuritySignalClientsEnv)
	}
	server, err := signalreport.NewServer(signalreport.Config{Ingester: sink, Clients: clients})
	if err != nil {
		return nil, err
	}
	return append(services, server.PlatformService()), nil
}

// platformServices are the gRPC services the platform listener serves beside
// grpc.health.v1. Each names its fully qualified service, the workload
// identities allowed to call it, and how it registers. publicHandler is the
// public HTTP handler whose routes the services run. ModelService is
// required; the artifact and internal-tool services register only when their
// list names someone (an entry that is not an identity is refused either way).
func platformServices(publicHandler http.Handler, clients platformClients, logger *slog.Logger) ([]runtimegrpc.PlatformService, error) {
	return platformServicesWithInternalHandlers(publicHandler, nil, nil, nil, nil, nil, clients, logger)
}

func platformServicesWithInternalHandlers(publicHandler, admitHandler, skillFileHandler, governedProviders http.Handler, oboValidator internaltoolgrpc.OBOValidator, adminTools internaltoolgrpc.AdminToolExecutor, clients platformClients, logger *slog.Logger) ([]runtimegrpc.PlatformService, error) {
	models, err := grpcauth.NewAllowlist(strings.Split(clients.Model, ","))
	if errors.Is(err, grpcauth.ErrNoClients) && credentialOnlyListener(clients) {
		// The gateway-only listener (issue #2973): the runtime is off, so no
		// worker calls ModelService, and the listener serves the provider
		// credential service alone. withProviderCredentials adds it.
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", ModelServiceClientsEnv, err)
	}
	for env, identity := range map[string]string{ModelServiceWorkerIdentityEnv: clients.ModelWorker, ModelServiceEngineIdentityEnv: clients.ModelEngine} {
		if identity == "" {
			continue
		}
		if _, err := grpcauth.NewAllowlist([]string{identity}); err != nil {
			return nil, fmt.Errorf("%s: %w", env, err)
		}
	}
	peers, err := assemblerPeers(clients)
	if err != nil {
		return nil, err
	}
	if logger != nil {
		logger.Info("model service assembler signing", "enabled", clients.SignAssembler != "false",
			"setting", GatewaySignAssemblerEnv)
	}
	modelServer, err := modelgrpc.NewServer(publicHandler, logger, modelgrpc.WithAssemblerPeers(peers))
	if err != nil {
		return nil, err
	}
	services := []runtimegrpc.PlatformService{modelServer.PlatformService(models)}

	artifacts, ok, err := optionalAllowlist(ArtifactServiceClientsEnv, clients.Artifact)
	if err != nil {
		return nil, err
	}
	if ok {
		server, err := artifactgrpc.NewServer(publicHandler, logger)
		if err != nil {
			return nil, err
		}
		services = append(services, server.PlatformService(artifacts))
	}
	tools, ok, err := optionalAllowlist(InternalToolServiceClientsEnv, clients.InternalTool)
	if err != nil {
		return nil, err
	}
	if ok {
		server, err := internaltoolgrpc.NewServer(publicHandler, logger)
		if err != nil {
			return nil, err
		}
		if admitHandler != nil {
			server.WithAdmitLaunchHandler(admitHandler)
		}
		if skillFileHandler != nil {
			server.WithSkillFileHandler(skillFileHandler)
		}
		if oboValidator != nil {
			server.WithInternalOBO(oboValidator)
			// The admin assistant's tools (ADR-0064 section 4): the run's bearer
			// names the person, the grant credential of the turn is the other
			// half. Without a verifier of runs, the two RPCs refuse every call.
			if runs, ok := oboValidator.(internaltoolgrpc.RunActorValidator); ok && adminTools != nil {
				server.WithAdminTools(adminTools, runs)
			}
		}
		server.WithProviderFacades(agentProviderFacades()...)
		// A governed run's index reads (#4015, ADR-0039 A1.6): nil where no
		// governed run can be served, and the bridge then refuses them.
		if governedProviders != nil {
			server.WithGovernedProviderHandler(governedProviders)
		}
		services = append(services, server.PlatformService(tools))
	}
	return services, nil
}

// agentProviderFacades are the provider facades the worker → provider bridge
// (InternalToolService.ListProviderTools/InvokeProviderTool, #3992) routes to,
// each with the toolkit types agents and chats run through it. The list is the
// allowlist: a type not named here is refused. `wiki_query` is DeepWiki's
// project-wide resolver (#4015, #3994 L10): agents get its read tools only,
// never delete_wiki. Inventory's ingestion family `inventory` is not
// agent-facing and stays out. The worker's capability snapshot lists the same
// types (TestAgentProviderTypesAreTheWorkerSnapshots).
func agentProviderFacades() []internaltoolgrpc.ProviderFacade {
	return []internaltoolgrpc.ProviderFacade{
		{
			InvokePath: v2deepwiki.InvokePath, InvocationPath: v2deepwiki.InvocationPath,
			Types: []string{toolkitcatalogue.ProviderToolTypeWikisQuery, toolkitcatalogue.ProviderToolTypeWikiQuery},
			// The wiki query tools answer from a generated wiki; none writes.
			// search_wiki and read_wiki_page (#4012) read its section index,
			// search_code (#4015) its indexed code, search_symbols (#3994 L4)
			// its symbol index; read_source (#3994 L1) reads a cited file at
			// the wiki's commit. wiki_query's three read tools resolve a
			// project's wiki, then ask it.
			ReadOnlyTools: map[string][]string{
				toolkitcatalogue.ProviderToolTypeWikisQuery: {
					"ask", "deep_research", "search_wiki", "read_wiki_page", "search_code", "search_symbols", "read_source",
				},
				toolkitcatalogue.ProviderToolTypeWikiQuery: wikiQueryAgentTools,
			},
			// delete_wiki deletes a wiki of the project: an owner's action on
			// the wiki page, never an agent's.
			AgentTools: map[string][]string{toolkitcatalogue.ProviderToolTypeWikiQuery: wikiQueryAgentTools},
		},
		{
			InvokePath: v2inventory.InvokePath, InvocationPath: v2inventory.InvocationPath, Types: []string{toolkitcatalogue.ProviderToolTypeInventorySearch},
			// The search family reads a built graph; building and editing a
			// graph are the `inventory` family's, which agents do not get.
			// read_file and search_code (#4008) read the sources' files on
			// demand, as Ask does, and store nothing.
			ReadOnlyTools: map[string][]string{toolkitcatalogue.ProviderToolTypeInventorySearch: {
				"search_knowledge_graph", "get_entity_details", "get_related_entities",
				"query_graph", "list_entity_types", "investigate", "read_file", "search_code", "get_entity_content", "get_index_status",
			}},
		},
	}
}

// wikiQueryAgentTools are the wiki_query tools agents get (#4015): the
// resolver's reads. delete_wiki is withheld from the listing and refused.
var wikiQueryAgentTools = []string{"list_wikis", "resolve_and_ask", "resolve_and_deep_research"}

// credentialOnlyListener is a listener whose only caller is the LLM gateway:
// no ModelService clients and no artifact or internal-tool clients, but a
// provider credential list. An entry that is not an identity is refused
// later, naming its variable.
func credentialOnlyListener(clients platformClients) bool {
	return strings.Trim(clients.Model, ", ") == "" &&
		strings.Trim(clients.Artifact, ", ") == "" &&
		strings.Trim(clients.InternalTool, ", ") == "" &&
		strings.Trim(clients.ProviderCredential, ", ") != ""
}

// withVectorIntrospection appends elitea-vector's token introspection to the
// platform services when ELITEA_VECTOR_INTROSPECTION_CLIENTS names someone;
// otherwise services are returned unchanged.
func withVectorIntrospection(
	services []runtimegrpc.PlatformService,
	config runtimecomposition.Config,
	runtime *runtimecomposition.Runtime,
	dependencies runtimecomposition.PlatformVectorIntrospection,
) ([]runtimegrpc.PlatformService, error) {
	service, ok, err := runtimecomposition.NewPlatformVectorIntrospection(config, runtime, dependencies)
	if err != nil {
		return nil, fmt.Errorf("compose vector token introspection: %w", err)
	}
	if ok {
		services = append(services, service)
	}
	return services, nil
}

// optionalAllowlist parses a list that may be empty: (_, false, nil) when it
// names nobody.
func optionalAllowlist(env, raw string) (grpcauth.Allowlist, bool, error) {
	allowlist, err := grpcauth.NewAllowlist(strings.Split(raw, ","))
	if errors.Is(err, grpcauth.ErrNoClients) {
		return grpcauth.Allowlist{}, false, nil
	}
	if err != nil {
		return grpcauth.Allowlist{}, false, fmt.Errorf("%s: %w", env, err)
	}
	return allowlist, true, nil
}

// newPlatformServer builds the platform listener, or returns nil when the
// configuration names no address. The runtime plane is not required: every
// service runs the public handler's routes in process.
func newPlatformServer(config runtimecomposition.Config, services func() ([]runtimegrpc.PlatformService, error)) (*runtimegrpc.PlatformServer, error) {
	if config.PlatformAddress == "" {
		return nil, nil
	}
	platform, err := services()
	if err != nil {
		return nil, err
	}
	if len(platform) == 0 {
		// Only the gateway-only listener can get here (platformServices
		// requires ModelService otherwise), and only when the provider
		// credential service was not composed (no vault key ring). An open
		// port that serves nothing is not opened.
		slog.Warn("platform listener not opened: it serves no service", "address", config.PlatformAddress)
		return nil, nil
	}
	tlsConfig, err := runtimegrpc.LoadPlatformServerTLSConfig(config.PlatformTLS)
	if err != nil {
		return nil, err
	}
	return runtimegrpc.NewPlatformServer(runtimegrpc.PlatformServerConfig{
		Address: config.PlatformAddress,
		TLS:     tlsConfig,
		Policy:  runtimegrpc.DefaultPlatformGRPCPolicy(),
	}, platform...)
}

// platformLifecycle is the part of *runtimegrpc.PlatformServer the
// application lifecycle drives.
type platformLifecycle interface {
	ListenAndServe() error
	Shutdown(context.Context) error
}

// applicationServers runs the public server and, when present, the platform
// listener and the admin listener as ONE lifecycle component: serveApplication
// drains them together within one deadline, and any one failing stops all.
type applicationServers struct {
	public   *http.Server
	platform platformLifecycle
	admin    *http.Server
	// gate is the admin /readyz gate: opened once the public listener is
	// bound, closed when shutdown starts. Nil with no admin listener.
	gate *health.Gate
}

func (servers applicationServers) ListenAndServe() error {
	if servers.platform == nil && servers.admin == nil {
		return servers.public.ListenAndServe()
	}
	results := make(chan error, 2)
	go func() { results <- servers.servePublic() }()
	if servers.platform != nil {
		go func() { results <- platformServeResult(servers.platform.ListenAndServe()) }()
	}
	if servers.admin != nil {
		// The probe listener is a convenience for the cluster, not part of
		// the service: when it cannot bind or stops, an error is logged and the
		// public API keeps serving. Its /readyz then does not answer, which is
		// the honest state for a pod whose probe cannot be read.
		go func() {
			if err := servers.admin.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
				slog.Error("admin listener stopped; the public listener keeps serving and the readiness probe will fail", "addr", servers.admin.Addr, "err", err)
			}
		}()
	}
	// The first of the others to stop decides; serveApplication then shuts
	// all down. The other result lands in the buffered channel and is dropped.
	return <-results
}

// servePublic binds the public address, opens the readiness gate and serves.
// The gate opens after the bind, so the admin /readyz never says yes for a
// port that is not listening, and it needs no request through that port.
func (servers applicationServers) servePublic() error {
	if servers.gate == nil {
		return servers.public.ListenAndServe()
	}
	address := servers.public.Addr
	if address == "" {
		address = ":http"
	}
	listener, err := net.Listen("tcp", address)
	if err != nil {
		return err
	}
	servers.gate.MarkServing()
	return servers.public.Serve(listener)
}

// platformServeResult speaks the gRPC server's "stopped" in the public
// server's terms. grpc.Server.Serve returns nil (or ErrServerStopped) after
// a Stop: that is the drain, not a failure, and serveApplication recognises
// a drain by http.ErrServerClosed.
func platformServeResult(err error) error {
	if err == nil || errors.Is(err, grpc.ErrServerStopped) {
		return http.ErrServerClosed
	}
	return err
}

func (servers applicationServers) Shutdown(ctx context.Context) error {
	if servers.gate != nil {
		servers.gate.MarkDraining()
	}
	if servers.platform == nil && servers.admin == nil {
		return shutdownPublic(ctx, servers.public)
	}
	errs := make(chan error, 3)
	pending := 1
	go func() { errs <- shutdownPublic(ctx, servers.public) }()
	if servers.platform != nil {
		pending++
		go func() { errs <- servers.platform.Shutdown(ctx) }()
	}
	if servers.admin != nil {
		pending++
		go func() { errs <- shutdownPublic(ctx, servers.admin) }()
	}
	var all []error
	for range pending {
		all = append(all, <-errs)
	}
	return errors.Join(all...)
}

// shutdownPublic stops admitting and waits for the open requests, then, at
// the drain deadline, closes the connections still open. http.Server.Shutdown
// does not: it returns at the deadline and leaves an SSE stream running, so
// its handler would still hold a database connection while the pools close
// and the stream would end only when the process does, with a reset rather
// than a close.
func shutdownPublic(ctx context.Context, public *http.Server) error {
	err := public.Shutdown(ctx)
	if err != nil && ctx.Err() != nil {
		return errors.Join(err, public.Close())
	}
	return err
}
