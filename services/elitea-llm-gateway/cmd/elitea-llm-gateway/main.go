// Command elitea-llm-gateway is the standalone LLM gateway service. It embeds
// bifrost/core and serves the /llm surface as N stateless replicas,
// coordinating shared state through NATS JetStream.
//
// This entrypoint stands up the module on Go 1.27 with the §9.5 deployment
// settings (long shutdown drain, disabled SSE write timeout, tuned pools). The
// /llm chi handler is mounted below, and server.New connects the hardened NATS
// budget-path client when GATEWAY_NATS_URL is set (design §8; the connection is
// non-fatal at startup — the tiered-hybrid FSM owns degraded-mode policy).
//
// FIX #0: when NATS and DB are both available the governance engine (failmode +
// GovernanceStore + cost.Calculator) is assembled and wired into the handler
// via WithBudgetGate. When either is absent, enforcement is DISABLED with a
// loud startup warning.
// FIX #7: cfg.NATSDegradedCapUSD is converted to int64 nano-USD and set on
// failmode.Params.DegradedCapNano before the GovernanceStore is constructed.
// FIX #9: startup guard — GATEWAY_IDENTITY_SECRET must be set, otherwise the
// HMAC is bypassable. Issue #11 widened that guard to the credential-backed
// Account, and #2959 made it unconditional: the secret is required and must
// be strong (see startupIdentityCheck).
package main

import (
	"context"
	"encoding/json"
	"errors"
	"expvar"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"

	"github.com/maximhq/bifrost/core/schemas"

	"github.com/elitea-ng/elitea-platform/libs/go/faults/logx"
	"github.com/elitea-ng/elitea-platform/libs/go/observability"
	"github.com/elitea-ng/elitea-platform/libs/go/secretstrength"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/account"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/api"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/config"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/cost"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/failmode"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/governance"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/grpcapi"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/hopmarker"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/infra/nats"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/llmproxy"
	gatewaymetrics "github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/metrics"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/policy"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/requestlog"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/server"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/signalkeys"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/signalpub"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/workloadidentity"
)

func main() {
	cfg, cfgErr := config.FromEnv()

	level := new(slog.LevelVar)
	level.Set(parseLevel(cfg.LogLevel))
	logger := slog.New(logx.Wrap(newPostgresRedactingHandler(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: level})), describeForLog))
	slog.SetDefault(logger)

	// A configuration value that must never fall back to a default is wrong:
	// stop. Today that is LLM_BUDGET_EXPECTED_REPLICAS, which divides the
	// NATS-down degraded cap (human decision, DECISIONS.md 2026-10-22).
	if cfgErr != nil {
		slog.Error("FATAL: refusing to start", "err", cfgErr)
		os.Exit(1)
	}

	// Issue #2974: the gateway holds no vault key. elitea-main answers every
	// provider and guardrail secret. A master key still in the environment
	// is ignored; one warning says so, without the value.
	warnRetiredVaultKey(logger, os.LookupEnv)

	// The gateway's client of elitea-main's ProviderCredentialService is its
	// only secret source (issue #2974): all three certificate files are
	// required, and they must load (newCredentialResolver).
	if err := requireCredentialClient(cfg); err != nil {
		slog.Error("FATAL: refusing to start", "err", err)
		os.Exit(1)
	}

	// The literal-credential mode (#2964): an unknown value stops start-up
	// rather than silently accepting plaintext credentials. The Account
	// applies it to the rows it selects (issue #2974).
	rejectLiterals, err := account.RejectLiteralCredentialsFromEnv(os.Getenv)
	if err != nil {
		slog.Error("FATAL: refusing to start", "err", err)
		os.Exit(1)
	}

	// The identity secret and the hop secret, before any key is derived from
	// either (the metered admission key, the hop marker) and before anything
	// is opened or served (#2958, #2959).
	if err := startupIdentityCheck(cfg.IdentitySecret, cfg.HopSecret); err != nil {
		slog.Error("FATAL: refusing to start", "err", err)
		os.Exit(1)
	}

	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()

	// ADR-0058 section 11: W3C traceparent and tracestate only. Baggage is
	// never read or written, so no caller can attach key-value data that
	// every later hop carries on.
	otel.SetTextMapPropagator(propagation.TraceContext{})
	obsProvider, err := observability.New(ctx, observability.ConfigFromEnv("elitea-llm-gateway", ""))
	if err != nil {
		logger.Error("FATAL: failed to initialize observability", "err", err)
		os.Exit(1)
	}

	// Base mux, passed to the server as its http.Handler; the /llm chi router
	// is mounted below once the embedded bifrost client is available. /healthz
	// (process liveness, no dependency calls) is mounted immediately below;
	// /readyz is registered further down, once govStore exists, so it can
	// probe the NATS circuit breaker.
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", livenessHandler)

	// Issue #465: mount the operator controls on THIS mux. expvar publishes
	// /debug/vars on http.DefaultServeMux, which this process never serves, so
	// every published variable was unreadable. /metrics serves an allowlist —
	// see gatewayMetrics for why the full expvar surface stays unpublished.

	// The public project, settled with elitea-main (an empty or old-number
	// ELITEA_AI_PROJECT_ID means what the upgrade stored, which only elitea-main
	// may read). It comes before everything that reads cfg.PublicProjectID.
	if err := settlePublicProject(ctx, &cfg, logger); err != nil {
		if errors.Is(err, context.Canceled) {
			logger.Info("stopped while waiting for elitea-main to name the public project")
			return
		}
		slog.Error("FATAL: refusing to start", "err", err)
		os.Exit(1)
	}

	// Open the Postgres pool BEFORE the server: it backs the Account's row
	// selection (BFF.6), the governance/failmode store (FIX #0), and the
	// synthetic /llm/v1/models resolver. The pool MUST live for the entire
	// server lifetime — closing it while the server is running would break
	// in-flight credential resolution, governance reads, and model lookups.
	//
	// A configured-but-unreachable database is non-fatal: the /v1/models
	// surface reports an empty set, the governance engine is not wired
	// (enforcement disabled with a loud warning), and the gateway keeps the
	// zero-provider bootstrap account.
	var (
		pool          *pgxpool.Pool
		modelResolver *llmproxy.ModelResolver
	)
	poolConfig, err := databasePoolConfig(cfg.DatabaseURL, os.LookupEnv)
	if errors.Is(err, errDatabaseMaxConns) {
		slog.Error("FATAL: refusing to start", "err", err)
		os.Exit(1)
	}
	if err == nil {
		pool, err = pgxpool.NewWithConfig(ctx, poolConfig)
	}
	if err != nil {
		logger.Warn("database pool unavailable; provider credentials, models resolver and budget enforcement disabled", "err", err)
		pool = nil
	} else {
		// Defer pool.Close outside the if-block so it is ALWAYS called at
		// process exit, whether governance is wired or not.
		defer pool.Close()

		modelResolver = llmproxy.NewModelResolver(llmproxy.ModelResolverConfig{
			DB:              llmproxy.NewModelPoolQuerier(pool),
			Logger:          logger,
			PublicProjectID: cfg.PublicProjectIDString(),
		})
		// ADR-0058 E8.22: the model label of the provider families is
		// limited to the configured catalogue; off the request path.
		go runModelCatalogueSync(ctx, pool, logger)
	}

	// ISSUE #164: the hop marker, built from its OWN key material.
	//
	// GATEWAY_HOP_SECRET, never cfg.IdentitySecret and never derived from it:
	// the marker is stamped on every outbound provider request, and a provider
	// api_base is tenant-authored, so the marker is published to addresses a
	// tenant chooses. The key that signs the X-Elitea-* identity headers must
	// not travel there, and rotating the marker must not force an identity
	// rotation.
	//
	// It is built HERE, before both halves that use it — the Account stamps it
	// outbound, the Handler recognises it inbound — so the two can never be
	// armed with different values.
	hopMarker := hopmarker.New([]byte(cfg.HopSecret))
	logHopMarkerMode(logger, hopMarker.Armed())

	// ADR-0058 E0.14d (#2640): the security signal keys, the content digest
	// key and the signing key. Unlike the identity secret above, a missing
	// or invalid key never stops the gateway: Load never fails, the feature
	// that needs the key is off, one log line per change of state, and
	// gateway_signal_key_state on /metrics reports it. The files are read
	// again every 30 seconds, so a key mounted later is picked up.
	signalKeys := signalkeys.Load(signalkeys.Config{Lookup: os.LookupEnv, Logger: logger})
	go signalKeys.Run(ctx)
	// ADR-0058 E1.3 (#2344): the signer of the security signal messages
	// the gateway publishes; elitea-main refuses a message it cannot
	// verify. With no signing key it is off and signs nothing. The
	// publisher (E1.4a, #2345) takes this signer;
	// gateway_security_signal_sign_total counts its results.
	signalSigner := signalpub.New(signalKeys.Signer())

	// Keyless PLATFORM credentials (GATEWAY_WORKLOAD_IDENTITY_ENABLED). ONE
	// token source serves both halves — the Account for /llm traffic and the
	// Handler for the probe routes — so a token cached for an audience is
	// cached once, and neither half can be armed with a different source. nil
	// when the mode is off: nothing can then mint a platform token.
	//
	// The SOURCE (GATEWAY_WORKLOAD_IDENTITY_SOURCE, issue #3887) decides where
	// the gateway's identity comes from. An unknown source, or one whose
	// injected variables are missing, stops the gateway here rather than at
	// the first chat. The Google token source exists for the gcp source only.
	var (
		identityTokens     workloadidentity.Tokens
		identityFederation *workloadidentity.Federation
	)
	if cfg.WorkloadIdentityEnabled {
		source, err := workloadidentity.SourceConfigFromEnv(os.Getenv)
		if err != nil {
			logger.Error("workload identity source is not usable", "err", err)
			os.Exit(1)
		}
		if source.Kind == workloadidentity.SourceGCP {
			identityTokens = workloadidentity.NewADC()
		}
		identityFederation = workloadidentity.NewFederation(workloadidentity.FederationConfig{
			Source: source, IDTokens: identityTokens, Logger: logger,
		})
	}
	logWorkloadIdentityMode(logger, cfg.WorkloadIdentityEnabled, cfg.PublicProjectIDString(), identityFederation.Source().Kind)

	// BFF.6: assemble the Account (BF0.2-account) so bifrost can resolve real
	// per-project provider credentials. Without a pool the
	// gateway keeps the zero-provider bootstrap account — it will start, but
	// every provider call fails until the database returns.
	var acct schemas.Account
	// egressPolicy backs /llm/v1/check_connection (#319): it needs the exact
	// same egress-allowlist decision GetKeysForProvider applies to persisted
	// credentials, for a credential under test that has no row yet. nil (no
	// pool) leaves the endpoint refusing every request — fail closed, not
	// silently unchecked.
	var egressPolicy llmproxy.EgressPolicy
	// eliteaAccount is the same value as acct, kept in its concrete type and in
	// this scope so the governance plane can be bound to its egress gate once
	// the policy store exists (gap G6). The two lifecycles are independent: the
	// account is a hard dependency of bifrost.Init, the policy store is
	// optional and is built later.
	var eliteaAccount *account.EliteaAccount
	// credentialResolver answers the provider and guardrail secrets: elitea-
	// main's ProviderCredentialService (issue #2974). The connection is lazy:
	// an unreachable elitea-main fails the first call that needs a secret
	// (credential_resolver_unavailable), not the start-up.
	credentialResolver, credentialConn, rerr := newCredentialResolver(cfg, logger)
	if rerr != nil {
		slog.Error("FATAL: refusing to start", "err", rerr)
		os.Exit(1)
	}
	if credentialConn != nil {
		defer func() { _ = credentialConn.Close() }()
	}
	if pool != nil {
		eliteaAcct, aerr := account.New(account.Config{
			DB:                  account.NewPoolQuerier(pool),
			Resolver:            credentialResolver,
			RejectLiterals:      rejectLiterals,
			ProviderConcurrency: cfg.ProviderConcurrency,
			SelfOrigins:         cfg.SelfLLMOrigins,
			EgressAllowlist:     cfg.EgressAllowlist,
			PublicProjectID:     cfg.PublicProjectIDString(),
			HopMarker:           hopMarker,
			// The flag AND the source: the Account refuses every keyless row
			// unless both are set (internal/account/workload_identity.go).
			WorkloadIdentityEnabled: cfg.WorkloadIdentityEnabled,
			Federation:              identityFederation,
			IdentityTokens:          identityTokens,
			Logger:                  logger,
		})
		if aerr != nil {
			slog.Error("FATAL: Account init failed", "err", aerr)
			os.Exit(1)
		}
		acct = eliteaAcct
		egressPolicy = eliteaAcct
		eliteaAccount = eliteaAcct
		if len(cfg.SelfLLMOrigins) == 0 {
			logger.Warn("GATEWAY_SELF_LLM_ORIGINS is empty — the request-time SELF_REFERENTIAL_CREDENTIAL guard (spec §2.6 guard #1) is inert")
		}
		// Issue #13 / gap G6: the egress policy has two independent switches and
		// an operator must not have to read the code to learn which is armed.
		// GATEWAY_EGRESS_ALLOWLIST is only the BOOTSTRAP FLOOR now; authored
		// `egress_allowlist` governance rows are unioned with it at runtime, and
		// the log line after the policy store starts reports the merged state.
		if eliteaAcct.EgressAllowlistConfigured() {
			logger.Info("EGRESS ALLOWLIST FLOOR ARMED: tenant-authored api_base hosts are restricted to "+
				"GATEWAY_EGRESS_ALLOWLIST plus any authored egress_allowlist row",
				"entries", len(cfg.EgressAllowlist))
		} else {
			logger.Warn("GATEWAY_EGRESS_ALLOWLIST is empty — tenant-authored api_base hosts are UNRESTRICTED until " +
				"an admin authors an egress_allowlist row. bifrost's SSRF-safe dialer stays on for every provider, " +
				"so self-hosted vLLM/Ollama on a private network does NOT work until an entry names that private " +
				"host or CIDR (issue #13, gap G6)")
		}
		// Issue #316: say whether platform-shared models are reachable. With the
		// scope off, a project sees only its own credentials, so a deployment
		// that runs on shared models alone has no usable model at all.
		if id := cfg.PublicProjectIDString(); id != "" {
			logger.Info("SHARED MODEL SCOPE ARMED: the gateway also reads the public project's shared credentials and models",
				"public_project_id", id)
		} else {
			logger.Warn("ELITEA_AI_PROJECT_ID is unset — platform-shared models are UNREACHABLE. " +
				"Each project can use only its own credentials and models (issue #316)")
		}
		logger.Info("Account ENABLED: provider secrets come from elitea-main's ProviderCredentialService",
			"self_origins", len(cfg.SelfLLMOrigins))
	} else {
		logger.Warn("PROVIDER CREDENTIALS DISABLED: no database pool — gateway runs the zero-provider bootstrap account")
	}

	srv, err := server.New(ctx, cfg, logger, level, acct, mux)
	if err != nil {
		slog.Error("failed to initialise gateway", "err", err)
		os.Exit(1)
	}

	// FIX #0: assemble and wire the governance engine when both NATS and DB
	// are available. When either is absent, enforcement is DISABLED.
	//
	// Fix round-3 #1: hoist govStore to a scope visible at shutdown so
	// govStore.Drain() can be called in the graceful shutdown path.
	//
	// plane holds the store for the three readers that are NOT this goroutine:
	// /readyz, the shutdown drain, and the recovery loop that can install a
	// store after boot (issue #315, budget_recovery.go).
	plane := &enforcementPlane{cfg: cfg}
	var (
		budgetOpts []llmproxy.HandlerOption
		govStore   *governance.GovernanceStore
		// signalResolver fills the application id of a security signal
		// (#2345): the agent resolver below, when there is a database.
		signalResolver signalpub.AgentResolver
	)
	nc := srv.NATS()
	if nc != nil && pool != nil {
		var calcResult *cost.Calculator
		var govErr error
		govStore, calcResult, govErr = buildGovernance(ctx, cfg, nc, pool, logger)
		if govErr != nil {
			logger.Error("BUDGET ENFORCEMENT DISABLED: governance assembly failed", "err", govErr)
			govStore = nil // ensure nil so drain is skipped on error path
		} else {
			budgetOpts = append(budgetOpts, llmproxy.WithBudgetGate(govStore, calcResult))
			plane.install(govStore)
			logger.Info("budget enforcement ENABLED", "nats_url", cfg.NATSURL)
			recordBudgetEnforcementEnabled(true)
		}
	} else {
		logger.Warn("BUDGET ENFORCEMENT DISABLED: " + budgetDisabledReason(cfg, nc, pool))
		recordBudgetEnforcementEnabled(false)
	}

	// Issue #304: the startup gate. It runs HERE — after the wiring block above
	// decided whether the gate exists, and long before the listener opens near
	// the end of main — so a refused process answers no request at all.
	//
	// It reads plane.current() and not the local govStore because those two can
	// already differ: install() is a compare-and-swap and the plane is what
	// every later reader uses. See budget_startup_gate.go for the three states
	// and which of them each mode refuses.
	if err := budgetStartupGate(ctx, cfg, logger, plane.current() != nil, pool); err != nil {
		logger.Error("FATAL: refusing to start", "err", err)
		os.Exit(1)
	}

	// The NATS circuit-breaker state is invisible to Kubernetes readiness
	// probes unless /readyz surfaces it: without this, a pod whose
	// budget-enforcement path is dead (breaker open/half-open) stays in the
	// load-balancer rotation. /healthz (liveness) stays unconditional so a
	// NATS blip does not get the pod restarted — only removed from Service
	// endpoints — see issue #242. govStore is nil when enforcement is
	// disabled, in which case the route reports ready unconditionally.
	//
	// Issue #304: "unconditionally" was wrong for one specific case — NATS
	// CONFIGURED but never reachable, so server.New left the client nil and
	// govStore was never built. That pod serves /llm with no budget gate and
	// no billing (server.New connects once; nats.MaxReconnects(-1) only ever
	// resurrects a connection that succeeded at least once), yet reported ready.
	//
	// This is NOT a new fail-open/closed policy — it removes an inconsistency.
	// Lose NATS one second AFTER boot and Ping already fails, so /readyz
	// already answers 503 and the pod already drains, in EVERY fail mode. Lose
	// it one second BEFORE boot and the same outage produced the opposite
	// outcome: ready, serving, unmetered. The gate below makes the two agree.
	//
	// Issue #315 made the state TEMPORARY: startBudgetRecovery re-dials NATS
	// and installs enforcement on the running gateway, which clears this gate
	// without a restart. The gate is therefore read per request, not decided
	// once here.
	//
	// Scoped to GATEWAY_NATS_URL being set, so the NATS-less dev/CI posture
	// (URL unset ⇒ enforcement deliberately off) still reports ready.
	if plane.unwired() {
		logger.Error("READINESS GATED: budget enforcement is configured but was not wired; /readyz will report not_ready",
			"reason", budgetDisabledReason(cfg, nc, pool))
	}
	budgetOpts = append(budgetOpts, budgetPendingOpts(cfg, plane, nc, pool, logger)...)

	// The authored-governance plane (issue #218). It is a SEPARATE wiring from
	// the budget engine above and has different preconditions:
	//
	//   - It needs only a DATABASE POOL. A gateway with no NATS still enforces
	//     model allowlists, MCP allowlists, routing rules and rate policy; only
	//     the per-minute rate limits need a counter.
	//   - It survives a NATS-less deployment, which the budget engine does not.
	//
	// Wiring them together would have made every authored control depend on
	// NATS, which is how the definitions came to be enforced nowhere.
	var (
		policyStore   *policy.Store
		policyLimiter *policy.Limiter
	)
	if pool != nil {
		policyStore = policy.NewStore(policy.Config{
			DB:              policy.NewPoolQuerier(pool),
			Logger:          logger,
			RefreshInterval: cfg.GovernanceRefresh,
		})
		// Start performs the FIRST load synchronously, so the gateway is
		// enforcing what an operator authored before it serves a request.
		policyStore.Start(ctx)

		// GAP G6: hand the account the runtime half of its egress allowlist.
		// The bind happens AFTER the first load, so the merged list is complete
		// before the listener opens, and BEFORE any request, so no credential is
		// ever judged against the environment floor alone.
		//
		// Without this line the `egress_allowlist` rows load, appear on
		// /governance/status and govern nothing — the same shape of gap the
		// whole governance-definition plane was written to remove.
		startEgressAllowlistPlane(ctx, egressPlane{
			account: eliteaAccount,
			source:  policyStore,
			core:    srv.Core(),
			logger:  logger,
		})

		// The limiter always exists when there is a database. Its counter is
		// bound now if NATS is up, otherwise by the rate-limit monitor
		// (rate_limit_monitor.go) when NATS comes up, so limits recover without
		// a restart. Bind probes immediately, so the limiter only reports
		// enforced after a successful counter read.
		// One agent resolver serves the agent throttles (ADR-0041 decision 4)
		// and the agent-scoped guardrails (ADR-0043 decision 1). It reads the
		// run's agent from elitea_runtime.agent_execution_jobs on this same
		// pool and needs no NATS, so agent-scoped guardrails apply on a
		// gateway without NATS.
		agentResolver := policy.NewAgentResolver(policy.NewPostgresAgentLookup(pool), logger, nil)
		policyLimiter = policy.NewLimiter(policy.LimiterConfig{
			Subject:  nats.RateLimitSubject,
			Logger:   logger,
			Resolver: agentResolver,
		})
		budgetOpts = append(budgetOpts, llmproxy.WithAgentResolver(agentResolver))
		signalResolver = agentResolver
		if policyStore.Current().HasAgentGuardrails() {
			logger.Info("GUARDRAIL AGENT SCOPE ENABLED: agent-scoped guardrail rows resolve the run's agent from " +
				"the database, with or without NATS. A failed lookup applies the row's fail mode. " +
				"GET /governance/status reports guardrail_agent_scope")
		}
		if rc, ok := nc.(policy.RateCounter); ok && nc != nil {
			policyLimiter.Bind(rc)
			logger.Info("GOVERNANCE ENFORCEMENT ENABLED: authored definitions are read from "+
				"gateway.governance_config, and per-minute rate limits run on the shared NATS counter",
				"refresh", cfg.GovernanceRefresh)
		} else {
			logger.Warn("GOVERNANCE RATE LIMITS DISABLED: no NATS counter is available, so an authored " +
				"tokens_per_min or requests_per_min ceiling is loaded and NOT enforced (fail-open). Every other " +
				"authored control — model allowlists, MCP allowlists, routing rules, rate policy — is in force. " +
				"If GATEWAY_NATS_URL is set they are enabled automatically when NATS becomes reachable. " +
				"GET /governance/status reports this as rate_limits_enforceable=false")
		}
		var usage llmproxy.BudgetUsageReader
		if govStore != nil {
			usage = govStore
			// An authored budget row becomes the FALLBACK ceiling for a project
			// with no gateway.project_budget row. Without this the budget rows
			// on the governance page would load, appear in /governance/status,
			// and gate nothing — the same shape of gap the whole issue is about.
			govStore.SetBudgetDefaults(policyBudgetDefaults{store: policyStore})
		}
		budgetOpts = append(budgetOpts, llmproxy.WithGovernancePolicy(policyStore, policyLimiter, usage))
	} else {
		logger.Warn("GOVERNANCE ENFORCEMENT DISABLED: no database pool, so no authored governance definition " +
			"is read or enforced")
	}

	// Mounted here, after the limiter exists, so both can report its state.
	natsConfigured := cfg.NATSURL != ""
	metricsExtra := append(
		rateLimitsMetric(policyLimiter, natsConfigured, rateRules(policyStore)),
		signalKeysMetric(signalKeys),
		signalSignMetric(signalSigner))
	// ADR-0058 E8.23: the pool statistics, pool="gateway" (none without a
	// database pool).
	metricsExtra = append(metricsExtra, poolMetrics(pool)...)
	mux.Handle("/metrics", makeMetricsHandler(gatewayMetrics(metricsExtra...)))
	// /readyz reads the LIVE enforcement plane (plane, plane.unwired), not the
	// store this goroutine saw at boot: the monitor's NATS recovery can install
	// enforcement while the process runs, and a pod that recovers must return
	// to the rotation without a restart (issue #315).
	//
	// Passing govStore straight into the pinger parameter puts a typed nil
	// *GovernanceStore into a non-nil interface, so makeReadyzHandler's
	// `p != nil` guard stays true and this dispatches to Ping. That used to
	// panic — every /readyz request, whenever GATEWAY_NATS_URL was unset
	// (the standard local/dev posture AND the pre-NATS window in a cluster) —
	// but Ping itself is now nil-receiver safe (see GovernanceStore.Ping),
	// which is the one guard this needs: any future caller that boxes a typed
	// nil *GovernanceStore into an interface is covered too, not just this
	// call site. Measured against the standalone compose stack.
	mux.HandleFunc("/readyz", makeReadyzHandler(plane, plane.unwired, rateLimitsCheck(policyLimiter, natsConfigured, rateRules(policyStore))))

	// The operator's answer to "is the rule I saved actually in force?". It is
	// served by GatewayService.GovernanceStatus (grpc_listener.go), the one
	// way elitea-main reaches this process.
	governanceStatus := makeGovernanceStatusHandler(policyStore, policyLimiter, cfg.PublicProjectIDString(), cfg.WorkloadIdentityEnabled, eliteaAccount)

	// The soft-alert event publisher (gateway.events.*, spec §8.3) rides the
	// same NATS connection as the budget counters; without NATS the alert
	// still logs but nothing is published.
	if nc != nil {
		budgetOpts = append(budgetOpts, llmproxy.WithAlertEventPublisher(nc))
		// budget.unbilled_stream rides the same connection but a DIFFERENT,
		// operator-only subject: a tenant must not be told in real time which
		// of its streams the gateway failed to bill (gateway-review).
		budgetOpts = append(budgetOpts, llmproxy.WithOpsEventPublisher(nc))
	}

	// Issue #12: the per-(project_id, model) backstop's numbers are operator
	// settings, and the resulting mode is logged ONCE here. It was a hardcoded
	// 5 req/s + 30 s lockout armed in production under the name
	// "circular-routing guard #2" — it does no hop detection at all, and a
	// 50-VU run against a single tuple measured 99.96% HTTP 429. An operator
	// must be able to see, from the startup log alone, whether it is armed and
	// at what numbers.
	breakerParams := llmproxy.LoopBreakerParams{
		Threshold: cfg.LoopBreakerThreshold,
		Window:    cfg.LoopBreakerWindow,
		OpenFor:   cfg.LoopBreakerOpenFor,
	}
	logLoopBreakerMode(logger, breakerParams)

	// Mount the /llm dialect surface over the embedded bifrost/core client.
	// WithLoopBreakerParams arms the amplification backstop (spec §2.6 guard
	// #2's implementation) — it MUST be present in production wiring;
	// TestMainWiring asserts it.
	// WithHopMarker arms the INBOUND half of hop-marker detection (issue
	// #164) — the actual anti-circular-routing mechanism, as distinct from the
	// backstop above, which counts requests and detects no hop at all. The
	// outbound half is the same marker handed to account.New. Both halves take
	// the SAME *hopmarker.Marker, so neither can be armed without the other;
	// TestMainWiring asserts this call.
	// WithStreamGrace / WithStreamDrainLimit arm the disconnect-billing path
	// (issue #9): a streamed response whose client vanishes keeps its provider
	// stream alive for a bounded grace period so the authoritative usage
	// trailer can still be billed, with the concurrent drains bounded. Without
	// this wiring a mid-stream disconnect is free inference — a hard-budget
	// bypass; TestMainWiring asserts both are present.
	// The realtime WebSocket route (issue #323 follow-up). Its four options are
	// all load-bearing and TestMainWiring asserts each of them:
	//   - WithRealtimeDialer      without it the route answers 501 to every
	//                             session elitea-main's /llm edge forwards.
	//   - WithRealtimeBudgetRecheck  a session is otherwise gated ONCE for its
	//                             whole life; bifrost's turn-start signal is one
	//                             the route's original caller never sent.
	//   - WithRealtimeSessionLimit   a hijacked connection has no server-side
	//                             timeout, so nothing else bounds the pool.
	//   - WithRealtimeOrigins     a WebSocket handshake is not subject to CORS.
	handlerOpts := append(
		[]llmproxy.HandlerOption{
			llmproxy.WithModelResolver(modelResolver),
			llmproxy.WithLoopBreakerParams(breakerParams),
			llmproxy.WithHopMarker(hopMarker),
			llmproxy.WithStreamGrace(cfg.StreamGrace),
			llmproxy.WithStreamDrainLimit(cfg.StreamDrainLimit),
			llmproxy.WithEgressPolicy(egressPolicy),
			llmproxy.WithGuardrailSecrets(guardrailSecretResolver(credentialResolver)),
			llmproxy.WithWorkloadIdentity(cfg.WorkloadIdentityEnabled, cfg.PublicProjectIDString(), identityTokens,
				identityFederation),
			llmproxy.WithRealtimeDialer(llmproxy.NewBifrostRealtimeDialer(srv.Core(), logger)),
			llmproxy.WithRealtimeBudgetRecheck(cfg.RealtimeBudgetRecheck),
			llmproxy.WithRealtimeSessionLimit(cfg.RealtimeMaxSessions),
			llmproxy.WithRealtimeOrigins(cfg.RealtimeAllowedOrigins),
		},
		budgetOpts...,
	)
	// The metered-call API (#1238) prices tool operations from
	// gateway.metered_operation_prices. With governance wired it uses the
	// budget plane's calculator; this one serves a gateway with a database and
	// no NATS, whose metered calls are then admitted ungoverned, as its model
	// calls are. With no database every metered operation is unpriced and
	// refused.
	if pool != nil {
		handlerOpts = append(handlerOpts, llmproxy.WithMeteredPrices(cost.New(cost.Config{
			DB:     cost.NewPoolQuerier(pool),
			Logger: logger,
		})))
		// A settle retry that reaches another replica is answered as a
		// duplicate when the first settle's ledger row is already written,
		// so the edge audits a call once.
		handlerOpts = append(handlerOpts, llmproxy.WithMeteredLedger(&llmproxy.PoolMeteredLedger{Pool: pool}))
	}
	// ADR-0058 E1.4a (#2345): the asynchronous security signal publisher.
	// Nothing on the request path waits for it; nil without NATS.
	signalPublisher := buildSignalPublisher(natsConfigured, srv.NATS, signalSigner, signalResolver, logger)
	handlerOpts = append(handlerOpts, llmproxy.WithSignalPublisher(signalPublisher))
	// ADR-0058 E1.6b (#2647): the keyed digest of untrusted content on a
	// prompt-injection signal, with the content digest key (none while the
	// key is missing).
	handlerOpts = append(handlerOpts, llmproxy.WithContentDigestKeys(signalKeys))
	// ADR-0058 E1.10c (#2651): the per-type count of signals never
	// published, written to the database for elitea-main's
	// platform.signal_dropped; off the request path.
	stopFailureFlush := startFailureFlusher(signalPublisher, pool, logger)
	// ADR-0058 E3.5b (#2374): the egress allowlist refusals of provider
	// credentials, limited per credential and host; stopped (and its open
	// windows published) before the publisher stops. A nil account (no
	// database) refuses nothing and publishes nothing.
	stopEgressSignals := eliteaAccount.SetSignalPublisher(signalPublisher)
	logger.Info("stream disconnect billing configured",
		"grace", cfg.StreamGrace, "drain_max_inflight", cfg.StreamDrainLimit)
	logRealtimeMode(logger, cfg)
	// ADR-0058 E1.19: the engines whose signed assembler is trusted.
	logger.Info("first-party engines configured", "engines", cfg.FirstPartyEngines)
	handlerOpts = append(handlerOpts, llmproxy.WithFirstPartyEngines(cfg.FirstPartyEngines))
	handler := llmproxy.NewHandler(
		// ADR-0058 E8.4: one span per provider call, a child of the
		// request span; bounded attributes only (provider_span.go).
		llmproxy.NewTracedRouter(llmproxy.NewBifrostRouter(srv.Core())),
		logger,
		[]byte(cfg.IdentitySecret),
		handlerOpts...,
	)
	// The per-request log (shared migration 0099). It records one row per
	// request the gateway serves — billed or not, succeeded or not — which is
	// the question gateway.llm_usage_events cannot answer, because a billing
	// delta rides only a BILLED request.
	//
	// Built over the same pool the credentials and models resolver use. A nil
	// pool yields a nil recorder and the middleware becomes a pass-through, so
	// the zero-provider bootstrap posture keeps working with no log rather than
	// failing to start.
	//
	// It NEVER stores request or response content — see internal/requestlog.
	requestLogger := requestlog.New(requestlog.NewStore(pool), logger)
	if requestLogger != nil {
		logger.Info("request log ENABLED",
			"default_retention", requestlog.RetentionWindow.String(), "retention_source", "elitea_runtime.retention_policy (gateway_request_log)",
			"buffer", requestlog.BufferSize)
	} else {
		logger.Warn("request log DISABLED: no database pool — the admin Logs view will be empty")
	}

	// #1359: the /llm surface is served over gRPC only. The router is the
	// same one the HTTP listener used to mount; GatewayService runs it in
	// process, so every gate and the request log above still apply. The HTTP
	// mux keeps /healthz, /readyz and /metrics and nothing else.
	// ResolveModelRows reads the same resolver GET /llm/v1/models reads. A nil
	// *ModelResolver must not become a non-nil interface, so it is passed only
	// when there is a database.
	var modelRows grpcapi.ModelRows
	if modelResolver != nil {
		modelRows = modelResolver
	}
	gatewayGRPC, err := newGatewayGRPC(cfg, api.NewRouterWithLog(handler, requestLogger), governanceStatus, modelRows, signalPublisher, logger)
	if err != nil {
		slog.Error("FATAL: refusing to start: the GatewayService gRPC listener cannot be built", "err", err)
		os.Exit(1)
	}

	// Issue #315: recover budget enforcement when NATS returns.
	//
	// It runs AFTER the handler exists, because the install target IS the
	// running handler. A gateway that boots during a NATS outage would
	// otherwise enforce nothing until an operator restarts it, and they can
	// only do that after NATS is back — so the outage and the restart never
	// overlap and the pod stays out of service for the whole window.
	//
	// The call is a no-op on every other posture: enforcement already wired,
	// GATEWAY_NATS_URL unset, or no database pool.
	// ONE background NATS loop serves both the per-minute rate limiter and the
	// budget gate's recovery: it owns the timeout-bounded re-dial, binds and
	// probes the limiter, and calls the budget recovery as a subscriber. The
	// limiter does not depend on the budget engine (it comes back even if the
	// gate was installed elsewhere or fails to assemble).
	rlMonitor := &rateLimitMonitor{srv: srv, limiter: policyLimiter, logger: logger, interval: rateLimitProbeInterval}
	startBudgetRecovery(ctx, budgetRecovery{
		cfg:     cfg,
		srv:     srv,
		pool:    pool,
		plane:   plane,
		handler: handler,
		policy:  policyStore,
		logger:  logger,
		hub:     rlMonitor,
	})
	// The credential change events (issue #3515) subscribe through the same
	// loop, so a NATS that comes up late still delivers them.
	startCredentialChanges(rlMonitor, srv, credentialResolver, modelResolver, natsConfigured, logger)
	startRateLimitMonitor(ctx, rlMonitor, natsConfigured)

	errCh := make(chan error, 2)
	go func() { errCh <- srv.ListenAndServe() }()
	go func() { errCh <- gatewayGRPC.ListenAndServe() }()

	// A serve error must NOT skip the shutdown sequence: in-flight streams may
	// still hold recovered provider usage, and exiting straight from here drops
	// it (and leaks the NATS client). Record the failure, run the sequence, then
	// exit non-zero.
	failed := false
	select {
	case err := <-errCh:
		if err != nil {
			slog.Error("gateway server error", "err", err)
			failed = true
		}
	case <-ctx.Done():
		slog.Info("shutdown signal received")
	}

	// plane.current() and not govStore: a background re-dial can install the
	// store after this goroutine passed the wiring block, and the drain has to
	// see the store the handler actually billed through (issue #315).
	if err := shutdownSequence(context.Background(), handler,
		signalFlushingServers{httpShutdowner: newGatewayServers(srv, gatewayGRPC, cfg.ShutdownTimeout), signals: signalPublisher, stopFlush: stopFailureFlush, beforeStop: stopEgressSignals},
		handler, handler, plane.current()); err != nil {
		slog.Error("gateway shutdown error", "err", err)
		failed = true
	}

	// The request log drains AFTER the sequence, and deliberately OUTSIDE it.
	//
	// shutdownSequence is the one ordering in which no SPEND is lost, and every
	// step in it earned its place from a reproduced money loss. A log is not
	// spend: nothing downstream reconciles against it, and delaying the billing
	// drain to write log rows would trade money for telemetry. Here, the HTTP
	// surface has already quiesced, so no further record can be produced and
	// the drain has a fixed amount of work.
	//
	// It IS drained rather than discarded: what is buffered describes the last
	// second of traffic, which is exactly the window an operator investigating a
	// crash-loop is looking for. The bound keeps a wedged database from holding
	// the process open past its termination window.
	drainCtx, cancelDrain := context.WithTimeout(context.Background(), 5*time.Second)
	requestLogger.Stop(drainCtx)
	cancelDrain()

	if !shutdownObservability(obsProvider, logger) {
		failed = true
	}

	if failed {
		os.Exit(1)
	}
}

// The four seams shutdownSequence drives. They are interfaces so the ordering
// can be asserted by executing it (TestShutdownSequence), not by reading
// main.go's source — the textual guard that preceded this could not see an
// os.Exit sitting between two calls, and missed a live regression.
type (
	streamGraceStopper interface{ StopStreamGrace() }
	// realtimeCloser ends live WebSocket sessions. It is its OWN seam and not
	// part of streamGraceStopper: a session is not a stream drain, and the two
	// run in different phases for different reasons (llmproxy/realtime.go,
	// CloseRealtimeSessions).
	realtimeCloser interface{ CloseRealtimeSessions(context.Context) }
	httpShutdowner interface {
		ShutdownHTTP(context.Context) error
		Close()
	}
)

// shutdownSequence runs the ONE ordering in which no spend is lost:
//
//  1. ShutdownHTTP     — the request surface quiesces and live SSE streams
//     settle. Billing is open, NATS is up, AND the stream grace is still armed,
//     so a client that disconnects during the drain is billed exactly as it
//     would be on a normal day.
//  2. StopStreamGrace  — only now do in-flight drains stop waiting for provider
//     usage trailers, so the grace cannot extend the pod's termination window
//     past this point. Billing stays OPEN.
//  3. CloseRealtimeSessions — live WebSocket sessions end. They are hijacked
//     connections, so ShutdownHTTP neither closed nor waited for them, and
//     their last turn still has to bill.
//  4. drainForShutdown — billing goroutines, then the governance store's
//     persist goroutines.
//  5. Close            — NATS last, once no further increment can be issued.
//
// StopStreamGrace MUST NOT be hoisted above ShutdownHTTP. It both sets
// drainsClosing and closes the drainClosing channel, so running it first gives
// every stream that disconnects during the ~150 s HTTP drain grace=0 and cuts
// every parked drain — turning disconnect billing OFF for the whole duration of
// every rolling deploy, which is precisely the issue-#9 bypass. That regression
// shipped once (review round 3) and was invisible to a test that observed the
// usage chunk before the failing write, so the drain never participated.
//
// Every step earned its place from a reproduced money loss; see
// DECISIONS.md 2026-08-05. A failed HTTP shutdown does NOT abort the sequence:
// a drain that timed out is when pending spend is most likely, not least. The
// error is returned so the caller can still exit non-zero.
func shutdownSequence(
	ctx context.Context,
	grace streamGraceStopper,
	srv httpShutdowner,
	rt realtimeCloser,
	h billingDrainer,
	gov govDrainer,
) error {
	var err error
	if srv != nil {
		// §9.5: ≥150s ceiling applied inside ShutdownHTTP. The grace stays
		// armed throughout: drains are detached goroutines, not HTTP requests,
		// so they do not extend this call.
		err = srv.ShutdownHTTP(ctx)
	}
	if grace != nil {
		grace.StopStreamGrace()
	}
	if rt != nil {
		// AFTER ShutdownHTTP because http.Server.Shutdown neither closes nor
		// waits for a hijacked connection, so nothing else ends a session.
		// BEFORE the billing drain because a session's LAST turn spawns its
		// billing goroutine as it closes, and that goroutine needs billing open
		// and NATS live — the same reason a recovered stream trailer is billed
		// before billing closes.
		closeCtx, cancel := context.WithTimeout(ctx, llmproxy.RealtimeCloseTimeout)
		rt.CloseRealtimeSessions(closeCtx)
		cancel()
	}
	drainForShutdown(h, gov)
	if srv != nil {
		srv.Close()
	}
	return err
}

// startupIdentityCheck returns a non-nil error when the gateway must not
// start with the identity material it was given. main() turns the error into
// a FATAL log + exit(1) BEFORE any key is derived and before the listener is
// created.
//
// GATEWAY_IDENTITY_SECRET is REQUIRED, whatever else is configured (#2959).
// The signed X-Elitea-* identity headers select the tenant: the Account
// selects that project's provider credentials from them (issue #11) and
// elitea-main answers their secrets for that project only (issue #2974), budget enforcement charges that project (FIX #9), and
// the metered admissions are keyed from the secret. The proxy serves in every
// deployment, so there is no shape in which an unverified identity is safe.
// The older rule required the secret only when a database or NATS was
// configured; the verifier now refuses every identity when the secret is
// empty, so a gateway without one could serve nothing anyway.
//
// The value must also be strong (#2958): at least secretstrength.MinBytes,
// not a placeholder, not a value published in the repository.
//
// GATEWAY_HOP_SECRET stays optional (an unset value is the documented
// UNARMED posture, see logHopMarkerMode). A value that IS set must be strong
// too: a guessable marker key lets anyone mint the marker.
//
// No error repeats a value.
func startupIdentityCheck(identitySecret, hopSecret string) error {
	if err := secretstrength.Check("GATEWAY_IDENTITY_SECRET", identitySecret); err != nil {
		return fmt.Errorf("%w. It signs the X-Elitea-* identity headers elitea-main sends, and the gateway "+
			"refuses every unsigned identity; set the SAME value on elitea-main", err)
	}
	if err := secretstrength.CheckIfSet("GATEWAY_HOP_SECRET", hopSecret); err != nil {
		return err
	}
	return nil
}

// logHopMarkerMode states, once at startup, whether hop-marker detection — the
// actual anti-circular-routing mechanism — is armed (issue #164).
//
// It exists for the failure this project has already shipped twice: a guard
// that reads as present in the code, is believed to be on, and is inert in
// every install because its key defaulted to "". An operator must be able to
// answer "is loop detection running?" from the startup log alone, without
// reading the chart or the source.
//
// The ARMED line names no key material and no marker value. The marker is
// published to every upstream anyway, but a startup log is read and copied in
// places a provider request is not.
func logHopMarkerMode(logger *slog.Logger, armed bool) {
	if !armed {
		logger.Warn("HOP DETECTION UNARMED: GATEWAY_HOP_SECRET is empty, so no hop marker is set on outbound " +
			"provider requests and no re-entering request is recognised. A credential api_base that routes back " +
			"into this platform's /llm surface is then caught only by the SELF_REFERENTIAL_CREDENTIAL origin " +
			"match (guard #1, which needs GATEWAY_SELF_LLM_ORIGINS) and bounded only by the amplification " +
			"backstop, which does no hop detection at all (issue #164)")
		return
	}
	logger.Info("HOP DETECTION ARMED: every outbound provider request carries the hop marker, and an inbound "+
		"request that already carries this deployment's marker is refused with 400 circular_routing_detected. "+
		"A routing loop is contained on its first re-entry (issue #164)",
		"header", hopmarker.Header)
}

// logWorkloadIdentityMode states, once at startup, whether the pod lends its
// own Google identity to keyless platform credentials. The mode is the one
// deliberate exception to "never use ambient identity", so it is logged like
// the other guards: an operator must see it from the log alone.
func logWorkloadIdentityMode(logger *slog.Logger, enabled bool, publicProjectID string, source workloadidentity.SourceKind) {
	if !enabled {
		logger.Info("WORKLOAD IDENTITY OFF: every credential with auth_mode=workload_identity is refused " +
			"(WORKLOAD_IDENTITY_NOT_ALLOWED). Set GATEWAY_WORKLOAD_IDENTITY_ENABLED=true to arm it")
		return
	}
	if publicProjectID == "" {
		logger.Warn("WORKLOAD IDENTITY ARMED BUT INERT: ELITEA_AI_PROJECT_ID is unset, so no credential is a " +
			"platform credential and every auth_mode=workload_identity row is still refused")
		return
	}
	logger.Info("WORKLOAD IDENTITY ARMED: shared credentials of the public project with "+
		"auth_mode=workload_identity authenticate with this pod's own identity, from the named source. Tenant "+
		"credentials are still refused", "public_project_id", publicProjectID, "source", string(source))
}

// logLoopBreakerMode states, once at startup, whether the per-(project, model)
// amplification backstop is armed and with what numbers (issue #12).
//
// Two failure modes this exists to prevent, both of which have happened here:
// a guard that is silently DISARMED while operators believe it is on, and a
// guard that is silently armed at numbers ordinary traffic trips. It resolves
// the same "unset ⇒ default" rules newLoopBreaker applies, so what is logged is
// what is enforced rather than the raw env values.
func logLoopBreakerMode(logger *slog.Logger, p llmproxy.LoopBreakerParams) {
	if p.Threshold < 0 {
		logger.Warn("LOOP BREAKER DISARMED: LLM_LOOP_BREAKER_THRESHOLD is negative — no per-(project, model) " +
			"amplification backstop is active on this replica (issue #12)")
		return
	}
	threshold := p.Threshold
	if threshold == 0 {
		threshold = llmproxy.DefaultLoopBreakerThreshold
	}
	window := p.Window
	if window <= 0 {
		window = llmproxy.DefaultLoopBreakerWindow
	}
	openFor := p.OpenFor
	if openFor <= 0 {
		openFor = llmproxy.DefaultLoopBreakerOpenFor
	}
	logger.Info("LOOP BREAKER ARMED: per-(project_id, model) amplification backstop — NOT a loop detector "+
		"(it does no hop detection; see issue #12). Requests for one tuple above the threshold within the "+
		"window are rejected with 429 for the open duration.",
		"threshold", threshold, "window", window, "open_for", openFor)
}

// buildGovernance assembles the full governance engine (failmode primitives +
// GovernanceStore + cost.Calculator) and calls Start before returning.
//
// FIX #7: cfg.NATSDegradedCapUSD (float64 USD) is converted to int64 nano-USD
// and set on failmode.Params.DegradedCapNano so the fleet-wide degraded cap is
// enforced by the FSM (previously it was silently 0 — never set). Each replica
// admits failmode.PerReplicaShare(cap, ExpectedReplicas) of it.
func buildGovernance(
	ctx context.Context,
	cfg config.Config,
	nc server.NATSClient,
	pool *pgxpool.Pool,
	logger *slog.Logger,
) (*governance.GovernanceStore, *cost.Calculator, error) {
	// FIX #7: convert the float64 USD cap to int64 nano-USD.
	var degradedCapNano int64
	if cfg.NATSDegradedCapUSD > 0 {
		degradedCapNano = int64(math.Round(cfg.NATSDegradedCapUSD * float64(failmode.NanoUSD)))
	}
	// The per-request reservation against the share, same conversion. 0 makes
	// GovernanceStore use failmode.DefaultDegradedReservationNano.
	var degradedReservationNano int64
	if cfg.NATSDegradedReservationUSD > 0 {
		degradedReservationNano = int64(math.Round(cfg.NATSDegradedReservationUSD * float64(failmode.NanoUSD)))
	}

	// A configured cap whose per-replica share cannot cover one reservation:
	// every degraded call would be refused. Fail closed stays; say so once.
	warnDegradedShareBelowReservation(cfg, logger)

	db := failmode.NewPoolDB(pool)
	fmStore := failmode.NewStore(db)
	degraded := failmode.NewDegradedCounters()

	// The concrete *nats.Client satisfies failmode.Counter (ReadBudget,
	// IncrBudgetIdempotent, BudgetSubject). server.NATSClient declares all
	// three so the interface assertion is safe.
	counter, ok := nc.(failmode.Counter)
	if !ok {
		return nil, nil, fmt.Errorf("NATS client does not implement failmode.Counter; expected *nats.Client")
	}
	rec := failmode.NewReconciler(db, counter, degraded, logger)

	params := failmode.Params{
		Mode:             failmode.FailMode(cfg.NATSFailMode),
		PGFreshness:      cfg.PGFreshnessMin,
		ExpectedReplicas: cfg.ExpectedReplicas,
		DegradedCapNano:  degradedCapNano, // FIX #7
		// DECISIONS.md 2026-10-22: what one admitted NATS-down request holds.
		DegradedReservationNano: degradedReservationNano,
		DegradedMaxDuration:     cfg.NATSDegradedMaxDuration, // FIX #8 consumed by GovernanceStore
	}
	if params.Mode == "" {
		params.Mode = failmode.ModeTieredHybrid
	}
	if params.ExpectedReplicas < 1 {
		// main refuses such a value at boot (expectedReplicas). This floor is a
		// second guard for a caller that builds a Config by hand.
		params.ExpectedReplicas = 1
	}

	// governance.NewGovernanceStore accepts its own unexported natsClient
	// interface; *nats.Client from srv.NATS() satisfies it. Go's structural
	// typing allows passing server.NATSClient here because all required methods
	// are present (IncrBudget, IncrBudgetIdempotent, ReadBudget, PublishDelta,
	// TryAlertCooldown, OnBreakerStateChange, BreakerState).
	govStore := governance.NewGovernanceStore(nc, fmStore, degraded, rec, params, logger)
	govStore.Start(ctx)

	calc := cost.New(cost.Config{
		DB:     cost.NewPoolQuerier(pool),
		Logger: logger,
	})

	return govStore, calc, nil
}

// budgetEnforcementUnwired reports whether this process was CONFIGURED to
// enforce budgets but could not wire enforcement at startup (issue #304).
//
// GATEWAY_NATS_URL being set is the operator's statement that this deployment
// enforces budgets; a nil govStore is the statement that it does not. When the
// two disagree the pod is serving /llm with no budget gate and no billing, and
// it will keep doing so until it is restarted — server.New dials NATS exactly
// once, and nothing rebuilds govStore afterwards. Callers use this to gate
// /readyz so the pod drains instead of silently serving unmetered traffic.
//
// govStore is a concrete pointer rather than an interface on purpose: the
// caller's variable is a typed *governance.GovernanceStore, and taking it as
// an interface here would reintroduce the typed-nil-in-non-nil-interface trap
// that already produced a /readyz panic once.
func budgetEnforcementUnwired(cfg config.Config, govStore *governance.GovernanceStore) bool {
	return cfg.NATSURL != "" && govStore == nil
}

// budgetPendingOpts is the composition root's boot-window decision ([human
// decision] DECISIONS.md 2026-10-16). It returns the handler option that
// refuses every /llm spend route with 503 nats_unavailable, or nothing.
//
// Readiness alone never kept traffic out of this window: /llm shares the
// listener, the default chart probes the mTLS gateway with tcpSocket and never
// reads /readyz, and a direct caller ignores readiness. So the handler refuses
// spend while enforcement is configured and unwired, unless the operator chose
// LLM_BUDGET_REQUIRE_ENFORCEMENT=off (serve unmetered on purpose). A wired
// gateway, and one with no GATEWAY_NATS_URL, get no option.
//
// The log says how long the refusal lasts. With a database pool the recovery
// loop installs the gate when NATS answers. With NO pool the loop cannot run
// (startBudgetRecovery returns at once: governance needs the pool), so the
// refusal lasts until the process restarts with a working DATABASE_URL. It
// stays fail-closed in that case on purpose.
func budgetPendingOpts(
	cfg config.Config,
	plane *enforcementPlane,
	nc server.NATSClient,
	pool *pgxpool.Pool,
	logger *slog.Logger,
) []llmproxy.HandlerOption {
	if !plane.unwired() {
		return nil
	}
	reason := budgetDisabledReason(cfg, nc, pool)
	if !pendingRefusesSpend(cfg) {
		logger.Warn("BUDGET ENFORCEMENT PENDING, NOT REFUSED: LLM_BUDGET_REQUIRE_ENFORCEMENT=off, "+
			"so /llm requests are served with no budget check and no billing until the gate is installed",
			"reason", reason)
		return nil
	}
	until := "until NATS is reachable and the recovery loop installs the gate"
	if pool == nil {
		until = "until the gateway restarts with a working DATABASE_URL: the governance engine needs the " +
			"database, so the recovery loop cannot install the gate"
	}
	logger.Error("BUDGET ENFORCEMENT PENDING: /llm spend routes answer 503 nats_unavailable "+until+
		"; no request is served unmetered", "reason", reason)
	return []llmproxy.HandlerOption{llmproxy.WithBudgetEnforcementPending()}
}

// pendingRefusesSpend reports whether an unwired gateway refuses /llm spend
// routes until the recovery loop installs the gate (live 4.45.1). Only the
// documented opt-out, LLM_BUDGET_REQUIRE_ENFORCEMENT=off, serves them unmetered.
// ("on" never gets here: the startup gate refuses to start an unwired process.)
func pendingRefusesSpend(cfg config.Config) bool {
	return cfg.RequireBudgetEnforcement != config.RequireEnforcementOff
}

// budgetDisabledReason returns a human-readable explanation for why enforcement
// is off (for the startup warning log line).
func budgetDisabledReason(cfg config.Config, nc server.NATSClient, pool *pgxpool.Pool) string {
	if cfg.NATSURL == "" && pool == nil {
		return "NATSURL/DB not configured"
	}
	if cfg.NATSURL == "" {
		return "GATEWAY_NATS_URL not configured"
	}
	if nc == nil {
		return "NATS client unavailable at startup (connect failed)"
	}
	if pool == nil {
		return "DATABASE_URL not configured or DB pool unavailable"
	}
	return "unknown reason"
}

func parseLevel(s string) slog.Level {
	switch s {
	case "debug":
		return slog.LevelDebug
	case "warn":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}

// metricBudgetEnforcementEnabled is the name of the budget-enforcement gauge.
const metricBudgetEnforcementEnabled = "gateway_budget_enforcement_enabled"

// budgetEnforcementEnabled is the budget-enforcement gauge (Fix round-3 #9).
// It is set once at startup. The gateway serves it on GET /metrics, so an
// operator can alarm on the value 0.
//
//	gateway_budget_enforcement_enabled == 1 → enforcement active
//	gateway_budget_enforcement_enabled == 0 → enforcement DISABLED (loud startup warning already logged)
//
// Issue #465: this gauge had NO route for its whole life. expvar registers
// /debug/vars on http.DefaultServeMux, and this process never serves that mux.
// The alarm this gauge exists for could not be built. That mattered most for
// issue #304: a gateway that starts while NATS is unreachable enforces nothing
// for the life of the process, and this gauge is the control that reports it.
var budgetEnforcementEnabled = expvar.NewInt(metricBudgetEnforcementEnabled)

// recordBudgetEnforcementEnabled sets the gauge. Called once at startup
// after governance assembly succeeds or fails.
func recordBudgetEnforcementEnabled(enabled bool) {
	if enabled {
		budgetEnforcementEnabled.Set(1)
	} else {
		budgetEnforcementEnabled.Set(0)
	}
}

// rateRules reports how many per-minute rate-limit rules are authored right
// now (live snapshot). 0 when there is no governance store.
func rateRules(store *policy.Store) func() int {
	return func() int {
		if store == nil {
			return 0
		}
		return store.Current().RateLimitCount()
	}
}

// rateLimitsCheck builds the /readyz detail for the limiter. It is
// informational and never changes the status code. configured is whether NATS
// is configured at all: a deployment that deliberately runs without NATS is
// reported as off, not as an outage. With no rate-limit rule authored, an
// unenforced counter loses nothing, so it is reported as such rather than as a
// problem.
func rateLimitsCheck(l *policy.Limiter, configured bool, rules func() int) func() (string, string) {
	return func() (string, string) {
		if l == nil {
			return "", ""
		}
		if !configured {
			return "rate_limits", "off (not configured)"
		}
		st := l.Status()
		if st == policy.RateStatusEnforced {
			return "", ""
		}
		if rules != nil && rules() == 0 {
			return "rate_limits", string(st) + " (no rules authored)"
		}
		return "rate_limits", string(st)
	}
}

// rateLimitsMetric returns two gauges, exported only when NATS is configured
// (a deliberate NATS-less deployment would otherwise look like a permanent
// outage):
//
//   - gateway_rate_limits_enforced is COUNTER HEALTH, not "limits matter":
//     1 when the limiter is bound and the monitor's last probe succeeded, 0 when
//     unbound or degraded (requests are admitted fail-open).
//   - gateway_rate_limit_rules is how many rate-limit rules are authored.
//
// Alert on rules > 0 AND enforced == 0: enforced == 0 alone is harmless when no
// rule exists.
func rateLimitsMetric(l *policy.Limiter, configured bool, rules func() int) []gatewayMetric {
	if l == nil || !configured {
		return nil
	}
	return []gatewayMetric{{
		name: metricRateLimitsEnforced,
		kind: "gauge",
		help: "Rate-limit counter health: 1 when the NATS counter is bound and the last probe succeeded, 0 when unbound or degraded (fail-open). Alert on gateway_rate_limit_rules > 0 and this == 0.",
		v: expvar.Func(func() any {
			if l.Status() == policy.RateStatusEnforced {
				return 1
			}
			return 0
		}),
	}, {
		name: metricRateLimitRules,
		kind: "gauge",
		help: "Number of per-minute rate-limit rules currently authored in gateway.governance_config.",
		v:    expvar.Func(func() any { return rules() }),
	}}
}

const metricRateLimitRules = "gateway_rate_limit_rules"
const metricRateLimitsEnforced = "gateway_rate_limits_enforced"

// gatewayMetric is one variable that GET /metrics serves.
type gatewayMetric struct {
	name string
	// kind is the Prometheus metric type: "gauge" or "counter".
	kind string
	help string
	v    expvar.Var
	// samples, when set, writes one labelled line per sample in place of
	// the single unlabelled value of v.
	samples func() []metricSample
	// floatSamples, when set, is samples with a float value (the pool
	// families, ADR-0058 E8.23: the acquire wait time is in seconds).
	floatSamples func() []floatSample
	// family, when set, is a labelled family of internal/metrics (a
	// counter or a histogram, ADR-0058 E1.10a) that writes its own HELP,
	// TYPE and series; v is unused.
	family *gatewaymetrics.Family
}

// metricSample is one labelled line of a gatewayMetric.
type metricSample struct {
	// labels is the rendered label set, such as `key="gateway_signing"`.
	labels string
	value  int
}

// floatSample is one labelled line of a gatewayMetric with a float value.
type floatSample struct {
	labels string
	value  float64
}

// metricSignalKeyState is the name of the security signal key gauge.
const metricSignalKeyState = "gateway_signal_key_state"

// signalKeysMetric is gateway_signal_key_state{key}: 1 present, 0 missing,
// -1 invalid, one line per key (ADR-0058 E0.14d, #2640). The label is a key
// kind, a closed set; no key byte or path is ever a label.
func signalKeysMetric(keys *signalkeys.Set) gatewayMetric {
	samples := func() []metricSample {
		var out []metricSample
		for _, e := range keys.States() {
			out = append(out, metricSample{labels: `key="` + string(e.Kind) + `"`, value: e.State.GaugeValue()})
		}
		return out
	}
	return gatewayMetric{
		name: metricSignalKeyState,
		kind: "gauge",
		help: "State of each security signal key of the gateway: 1 present, 0 missing, -1 invalid. A key that is not present turns its feature off; model calls are served.",
		v: expvar.Func(func() any {
			out := map[string]int{}
			for _, sample := range samples() {
				out[sample.labels] = sample.value
			}
			return out
		}),
		samples: samples,
	}
}

// metricSignalSign is the name of the security signal sign counter.
const metricSignalSign = "gateway_security_signal_sign_total"

// signalSignMetric is gateway_security_signal_sign_total{result}: the
// security signal messages the signer was asked to sign, by result
// (signed, key_missing, bad_message; ADR-0058 E1.3, #2344). The label is a
// closed set; no key byte, signature or message content is ever a label.
func signalSignMetric(signer *signalpub.Signer) gatewayMetric {
	samples := func() []metricSample {
		counts := signer.Counts()
		out := make([]metricSample, 0, len(signalpub.Results))
		for _, r := range signalpub.Results {
			out = append(out, metricSample{labels: `result="` + r + `"`, value: int(counts[r])})
		}
		return out
	}
	return gatewayMetric{
		name: metricSignalSign,
		kind: "counter",
		help: "Security signal messages the gateway was asked to sign, by result: signed, key_missing (no signing key: nothing is signed, elitea-main refuses unsigned messages), bad_message.",
		v: expvar.Func(func() any {
			out := map[string]int{}
			for _, sample := range samples() {
				out[sample.labels] = sample.value
			}
			return out
		}),
		samples: samples,
	}
}

// gatewayMetrics lists every variable GET /metrics serves, in a fixed order.
//
// The list is an ALLOWLIST, and that is the answer to the second half of issue
// #465: /debug/vars must NOT be public. expvar.Handler() writes every variable
// the process publishes, which includes `cmdline` (the process arguments) and
// `memstats`, plus anything any dependency publishes. This route writes the
// gateway's own controls and nothing else.
//
// The listener that serves this route also serves /llm. In the shipped
// deployment that listener is a ClusterIP Service with mutual TLS, and the
// edge proxies only the /llm paths, so /metrics is reachable from inside the
// cluster and not from a tenant.
//
// The model-map names come from llmproxy.ModelMapMetricNames, so the package
// that publishes a counter also states its name. Nothing here copies a name
// from another file.
func gatewayMetrics(extra ...gatewayMetric) []gatewayMetric {
	metrics := []gatewayMetric{{
		name: metricBudgetEnforcementEnabled,
		kind: "gauge",
		help: "1 when this gateway enforces budgets. 0 when enforcement is off.",
		v:    budgetEnforcementEnabled,
	}}
	metrics = append(metrics, extra...)
	// The SSE gauge the HPA has always named and nothing ever published.
	// `kind: "gauge"` is load-bearing: every other entry here is a counter, and
	// a Prometheus Adapter rule that rate()s a gauge produces a number that
	// bears no relation to concurrent streams.
	for _, name := range llmproxy.SSEMetricNames() {
		metrics = append(metrics, gatewayMetric{
			name: name,
			kind: "gauge",
			help: "Concurrent /llm SSE streams this process is serving. The signal llmGateway.autoscaling scales on.",
			v:    expvar.Get(name),
		})
	}
	for _, name := range llmproxy.ModelMapMetricNames() {
		metrics = append(metrics, gatewayMetric{
			name: name,
			kind: "counter",
			help: "Count of requests the model map refused because it could not read the project model set.",
			v:    expvar.Get(name),
		})
	}
	// ADR-0043: the guardrail verdicts that were dropped unwritten. A failed
	// INSERT is retried and held (ADR-0058 E1.1); only an overflow of the held
	// queue, a row the database refuses permanently, or the queue left at a
	// clean shutdown drops. The request log rows of the same batch are
	// written, so the request log counters do not show this loss.
	metrics = append(metrics, gatewayMetric{
		name: llmproxy.MetricGuardrailAgentUnresolved,
		kind: "counter",
		help: "Count of agent-scoped guardrail rows that could not be evaluated because the agent of the run could not be read. A closed row refused the request; an open row was skipped.",
		v:    expvar.Get(llmproxy.MetricGuardrailAgentUnresolved),
	}, gatewayMetric{
		name: requestlog.MetricGuardrailVerdictWriteFailures,
		kind: "counter",
		help: "Count of guardrail verdicts dropped unwritten: a failed INSERT is retried and held for the next batch; only an overflow of the held queue (oldest first, not counted while the table is missing), a row the database refuses permanently, or the queue left at shutdown drops. A crash is not counted.",
		v:    expvar.Get(requestlog.MetricGuardrailVerdictWriteFailures),
	}, gatewayMetric{
		// ADR-0058 E1.1: the verdict INSERTs whose outcome was unknown (the
		// connection failed after the statement was sent) and that were
		// written again; each may have left a duplicate with the same event_id.
		name: requestlog.MetricGuardrailVerdictUnknownOutcome,
		kind: "counter",
		help: "Count of guardrail verdict INSERTs retried after an unknown outcome (the connection failed after the statement was sent). Each may leave duplicate verdict rows with the same event_id; readers that join on event_id see one fact.",
		v:    expvar.Get(requestlog.MetricGuardrailVerdictUnknownOutcome),
	}, gatewayMetric{
		// ADR-0058 E1.1: the request-log records a full buffer dropped.
		name: requestlog.MetricRequestLogDropped,
		kind: "counter",
		help: "Count of request-log records dropped because the bounded request-log buffer was full. A dropped row is also a lost table backstop for a refused request's security signal.",
		v:    expvar.Get(requestlog.MetricRequestLogDropped),
	})
	// Issue #323: the audio money-path controls. An audio provider may sell by
	// the second or by the character, not by the token. The gateway prices all
	// three, but only from the catalog, so a model with no catalog audio rate is
	// still delivered and billed as zero. These counters are the only things
	// that say so out loud. The names come from the package that publishes them.
	for _, name := range llmproxy.AudioMetricNames() {
		metrics = append(metrics, gatewayMetric{
			name: name,
			kind: "counter",
			help: audioMetricHelp(name),
			v:    expvar.Get(name),
		})
	}
	// Issue 1969: the image money-path controls. An image billed on the flat
	// per-image ESTIMATE has no catalog price. The counter is how an operator
	// sees that a model needs one.
	for _, name := range llmproxy.ImageMetricNames() {
		metrics = append(metrics, gatewayMetric{
			name: name,
			kind: "counter",
			help: imageMetricHelp(name),
			v:    expvar.Get(name),
		})
	}
	// The price-catalog schema controls. A gateway pod that rolls out ahead of
	// elitea-migrate reads a gateway_models table with no audio price columns.
	// The catalog SELECT degrades to the pre-0086 statement so TOKEN pricing
	// survives the skew, and these two say the skew is happening: without them
	// the only signal is one log line per model per cache TTL. The name, the
	// kind and the help all come from the package that publishes the variable,
	// so a gauge cannot be scraped here as a counter.
	for _, m := range cost.Metrics() {
		metrics = append(metrics, gatewayMetric{
			name: m.Name,
			kind: m.Kind,
			help: m.Help,
			v:    expvar.Get(m.Name),
		})
	}
	// The realtime session controls. gateway_realtime_turns_unpriced_total is
	// the one that matters most: a transcription-intent turn reports usage that
	// bifrost's own extractor cannot read, and a turn nobody could price must be
	// a number an operator sees rather than a silent zero. The names come from
	// the package that publishes them.
	for _, name := range llmproxy.RealtimeMetricNames() {
		metrics = append(metrics, gatewayMetric{
			name: name,
			kind: "counter",
			help: realtimeMetricHelp(name),
			v:    expvar.Get(name),
		})
	}
	// Issue #515: the budget-outage controls. A row that the recovery pass owns
	// holds back the durable spend for its scope, and before these two lines
	// nothing outside the log said so. The name and the value both come from
	// the failmode package, which publishes them.
	metrics = append(metrics,
		gatewayMetric{
			name: failmode.MetricBudgetOutageRows,
			kind: "gauge",
			help: "Accumulator rows the gateway recovery pass still owns. Above zero, the durable spend for those scopes does not advance.",
			v:    expvar.Get(failmode.MetricBudgetOutageRows),
		},
		gatewayMetric{
			name: failmode.MetricBudgetRecoveryFailuresTotal,
			kind: "counter",
			help: "Count of scopes a recovery pass could not reconcile. The rows stay held until a later pass succeeds.",
			v:    expvar.Get(failmode.MetricBudgetRecoveryFailuresTotal),
		},
	)
	// ADR-0058 E1.4a (#2345): the security signal publisher's plain
	// counters.
	metrics = append(metrics, signalPublisherMetrics()...)
	// ADR-0058 E1.10a (#2351): the labelled families (requests, latency,
	// refusals by reason, guardrail outcomes, publish failures by type).
	// Every label value is from a closed set; no identity is ever a label.
	for _, f := range gatewaymetrics.Families() {
		metrics = append(metrics, gatewayMetric{name: f.Name, kind: f.Kind, help: f.Help, family: f})
	}
	return metrics
}

// imageMetricHelp returns the help text for one image counter. Its default is a
// generic sentence, never an empty string, for the reason audioMetricHelp gives.
func imageMetricHelp(name string) string {
	switch name {
	case llmproxy.MetricImageFallbackEstimate:
		return "Count of image requests billed at the flat per-image ESTIMATE, because the provider reported no token usage and the catalog holds no per-image price for the model. Add a price for the model."
	case llmproxy.MetricImageBudgetRefused:
		return "Count of image requests refused before dispatch because the estimated cost did not fit in the remaining project or member budget."
	default:
		return "An image money-path counter published by the llmproxy package."
	}
}

// audioMetricHelp returns the help text for one audio counter.
//
// The default is a generic sentence and NOT an empty string on purpose. A new
// counter that reaches AudioMetricNames before it reaches this switch must
// still scrape: TestGatewayMetrics_EveryListedMetricIsPublished refuses an
// empty help text, so an empty default would turn a missing sentence into a
// red build for a control that works.
func audioMetricHelp(name string) string {
	switch name {
	case llmproxy.MetricAudioUnpriced:
		return "Count of audio responses the gateway could not price, because the provider reported no usable usage or the catalog carries no rate for the units it reported. Each one billed zero."
	case llmproxy.MetricAudioNonTokenBasis:
		return "Count of requests a non-token rate priced: a per-second or per-character catalog rate, not a per-token one."
	case llmproxy.MetricAudioRefusedUnpricedModel:
		return "Count of audio requests refused before dispatch because the project has a budget and the catalog carries no rate for the model."
	default:
		return "An audio money-path counter published by the llmproxy package."
	}
}

// realtimeMetricHelp returns the help text for one realtime counter. Its
// default is a generic sentence, never an empty string, for the reason
// audioMetricHelp gives: a counter that reaches the name list before it reaches
// this switch must still scrape.
func realtimeMetricHelp(name string) string {
	switch name {
	case llmproxy.MetricRealtimeSessionsOpened:
		return "Count of realtime WebSocket sessions that passed admission and completed the upgrade."
	case llmproxy.MetricRealtimeRefusedUnpricedModel:
		return "Count of realtime upgrades refused because the price catalogue holds no rate for the model. An unpriced session has no natural bound, so it is refused rather than billed as zero."
	case llmproxy.MetricRealtimeRefusedCapacity:
		return "Count of realtime upgrades refused because the global or per-project session pool was full."
	case llmproxy.MetricRealtimeTurnsBilled:
		return "Count of realtime turns whose usage reached the authoritative budget counter."
	case llmproxy.MetricRealtimeTurnsUnpriced:
		return "Count of realtime turns that ended with no usable usage, so nothing was billed for them."
	case llmproxy.MetricRealtimeTurnsRefused:
		return "Count of realtime turn starts the gateway did not forward to the provider because the budget gate did not admit them. Read gateway_realtime_frames_dropped_total beside it: the only known caller sends no turn-start event."
	case llmproxy.MetricRealtimeSessionsClosedBudget:
		return "Count of realtime sessions the budget gate closed: an exhausted budget, or too many consecutive gate outages."
	case llmproxy.MetricRealtimeFramesDropped:
		return "Count of client frames a realtime session did not forward to the provider because the budget gate was refusing. This is the number of frames a refusal really stopped; the turns counter cannot report it for a caller that sends no turn-start event."
	case llmproxy.MetricRealtimeTurnBasisMismatch:
		return "Count of realtime turns whose usage arrived on a price basis the catalogue does not carry for that model. Such a turn bills nothing, so this is the only signal that an admitted session bills zero."
	case llmproxy.MetricRealtimeTurnsUnbilled:
		return "Count of realtime turns whose provider-reported spend was dropped because billing was already draining."
	case llmproxy.MetricRealtimeSessionsClosedModel:
		return "Count of realtime sessions closed because a client frame asked the provider for a model that admission refused."
	default:
		return "A realtime session counter published by the llmproxy package."
	}
}

// logRealtimeMode states the realtime route's operator settings once at
// startup. The Origin policy is the half that must never be silent: an empty
// allowlist is the SECURE default (same-origin only), and an operator who
// widened it has to be able to see that from the log alone.
func logRealtimeMode(logger *slog.Logger, cfg config.Config) {
	if len(cfg.RealtimeAllowedOrigins) == 0 {
		logger.Info("REALTIME ROUTE ARMED: browser origins are restricted to the gateway's own host "+
			"(a WebSocket handshake is not subject to CORS, so this is the secure default). "+
			"Set LLM_REALTIME_ALLOWED_ORIGINS to admit a browser origin.",
			"budget_recheck", cfg.RealtimeBudgetRecheck, "max_sessions", cfg.RealtimeMaxSessions)
		return
	}
	logger.Warn("REALTIME ROUTE ARMED WITH A WIDENED ORIGIN POLICY: the listed browser origins may open "+
		"/llm/v1/realtime cross-site with the user's ambient credentials.",
		"origins", strings.Join(cfg.RealtimeAllowedOrigins, ","),
		"budget_recheck", cfg.RealtimeBudgetRecheck, "max_sessions", cfg.RealtimeMaxSessions)
}

// makeMetricsHandler answers GET /metrics with the given variables, in the
// Prometheus text exposition format. That format is what an operator's alarm
// reads, and the gateway published no metrics route before issue #465.
//
// A variable that is not published writes an `# UNPUBLISHED` comment line. It
// does not write nothing: a name that silently disappears from a scrape looks
// the same as a control that reports zero, and this repository has lost several
// controls that way. TestGatewayMetrics_EveryListedMetricIsPublished fails
// before an operator ever sees such a line.
func makeMetricsHandler(metrics []gatewayMetric) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var b strings.Builder
		for _, m := range metrics {
			if m.family != nil {
				m.family.Write(&b)
				continue
			}
			if m.v == nil {
				b.WriteString("# UNPUBLISHED " + m.name + "\n")
				continue
			}
			b.WriteString("# HELP " + m.name + " " + m.help + "\n")
			b.WriteString("# TYPE " + m.name + " " + m.kind + "\n")
			if m.samples != nil {
				for _, sample := range m.samples() {
					b.WriteString(m.name + "{" + sample.labels + "} " + strconv.Itoa(sample.value) + "\n")
				}
				continue
			}
			if m.floatSamples != nil {
				for _, sample := range m.floatSamples() {
					b.WriteString(m.name + "{" + sample.labels + "} " + strconv.FormatFloat(sample.value, 'g', -1, 64) + "\n")
				}
				continue
			}
			b.WriteString(m.name + " " + m.v.String() + "\n")
		}
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, b.String())
	}
}

// billingDrainer / govDrainer are the minimal shutdown-drain surfaces of
// *llmproxy.Handler and *governance.GovernanceStore, extracted so the shutdown
// WIRING is testable (see drainForShutdown + its test).
type billingDrainer interface{ DrainBilling() }
type govDrainer interface{ Drain() }

// drainForShutdown drains in-flight work in the order that avoids dropped spend
// and Add-after-Wait on the governance persist WaitGroup:
//  1. billing goroutines (they may still call the store's UpdateUsage), then
//  2. the governance store's persist goroutines.
//
// Must run between srv.ShutdownHTTP() (so streams settling in the HTTP drain
// window can still bill) and srv.Close() (so increments still have a live NATS
// client) — see shutdownSequence. gov may be nil when budget enforcement is
// disabled.
func drainForShutdown(h billingDrainer, gov govDrainer) {
	if h != nil {
		h.DrainBilling()
	}
	// A nil *GovernanceStore stored in a non-nil interface must be treated as
	// absent (enforcement disabled path passes a typed-nil).
	if gov != nil {
		if gs, ok := gov.(*governance.GovernanceStore); ok && gs == nil {
			return
		}
		gov.Drain()
	}
}

type pinger interface {
	Ping(context.Context) error
}

// healthStatus mirrors elitea-main's health.Status shape
// (internal/api/health/handler.go) so both services' probes look the same to
// an operator reading a JSON body.
type healthStatus struct {
	Status string            `json:"status"`
	Checks map[string]string `json:"checks,omitempty"`
}

func writeHealthJSON(w http.ResponseWriter, code int, v healthStatus) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

// livenessHandler answers /healthz: process-liveness only, no dependency
// calls, always 200 while the server loop is alive. A NATS blip must not
// fail this — that is what /readyz is for (issue #242).
func livenessHandler(w http.ResponseWriter, _ *http.Request) {
	writeHealthJSON(w, http.StatusOK, healthStatus{Status: "ok"})
}

// makeReadyzHandler answers /readyz: the dependency-checked probe. p is the
// NATS circuit breaker (govStore); a nil p means budget enforcement is
// disabled, so readiness is unconditional. This is the handler that used to
// be mounted at /healthz.
//
// enforcementUnwired (issue #304) is the one case a nil p must NOT be read as
// "deliberately disabled": NATS was configured and the connect failed at boot.
// It is a FUNCTION and not a bool because that state is no longer permanent —
// a background re-dial installs enforcement and clears it while the process
// runs (issue #315), and a pod that stayed not-ready after recovering would
// make the recovery worthless. A nil function reads as "wired".
//
// It is checked BEFORE the p == nil guard because the disabled path passes a
// typed-nil *GovernanceStore, which is non-nil as an interface and whose Ping
// is nil-receiver safe and returns success.
func makeReadyzHandler(p pinger, enforcementUnwired func() bool, details ...func() (string, string)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// Informational checks never change the status code: degraded rate
		// limits fail open by policy, so they must not pull a pod from rotation.
		addDetails := func(h healthStatus) healthStatus {
			for _, d := range details {
				if k, v := d(); k != "" {
					if h.Checks == nil {
						h.Checks = map[string]string{}
					}
					h.Checks[k] = v
				}
			}
			return h
		}
		if enforcementUnwired != nil && enforcementUnwired() {
			writeHealthJSON(w, http.StatusServiceUnavailable, addDetails(healthStatus{
				Status: "not_ready",
				Checks: map[string]string{"budget_enforcement": "unwired"},
			}))
			return
		}
		if p == nil {
			writeHealthJSON(w, http.StatusOK, addDetails(healthStatus{Status: "ready"}))
			return
		}
		if err := p.Ping(r.Context()); err != nil {
			writeHealthJSON(w, http.StatusServiceUnavailable, addDetails(healthStatus{
				Status: "not_ready",
				Checks: map[string]string{"nats": "unavailable"},
			}))
			return
		}
		writeHealthJSON(w, http.StatusOK, addDetails(healthStatus{
			Status: "ready",
			Checks: map[string]string{"nats": "ok"},
		}))
	}
}
