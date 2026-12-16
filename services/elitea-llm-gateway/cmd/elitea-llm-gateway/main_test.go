package main

import (
	"context"
	"encoding/json"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/config"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/governance"
	natsinfra "github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/infra/nats"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/server"
)

// TestMainWiring is the "wiring gate": it parses main.go and asserts that each
// must-call lifecycle method is actually invoked somewhere in this package's
// source. Rounds 1-3 of review each re-found a "built but not wired" bug — a
// lifecycle method that existed and unit-tested green but was never called from
// the composition root (GovernanceStore never constructed → image endpoints
// never gated → Drain never called on shutdown). A unit test of the method in
// isolation cannot catch that; this can. If someone deletes one of these calls,
// this test fails with a message naming the missing wiring.
//
// It is a source-level assertion (not a runtime callgraph) so it needs no live
// NATS/DB and runs in the existing `test` CI job in milliseconds.
func TestMainWiring(t *testing.T) {
	// Each entry: the call as it appears in source, and why it must be wired.
	required := []struct {
		call string
		why  string
	}{
		{"llmproxy.WithAgentResolver(", "agent-scoped guardrail rows cannot know the agent of a request — every such row applies its fail mode to every run instead of selecting by agent (ADR-0043 decision 1)"},
		{"llmproxy.WithGuardrailSecrets(", "the guardrail http adapters cannot resolve their auth_secret — every adapter that names one fails, and its row's fail mode refuses or skips the check (ADR-0043 decision 1)"},
		{"llmproxy.WithBudgetGate(", "the budget gate is never attached to the handler — every /llm request would be admitted unconditionally (enforcement silently off)"},
		{"llmproxy.WithModelResolver(", "the model resolver is never attached to the handler — /llm/v1/models advertises nothing AND the inference path stops mapping the advertised model id onto the provider's own model name, so a caller that picks a model from the list sends the provider a name it does not know (issue #317)"},
		{"account.New(", "the Account is never constructed — the gateway runs the zero-provider bootstrap account and cannot resolve ANY provider credential (BFF.6)"},
		{"newCredentialResolver(", "the credential resolver is never built — no provider or guardrail secret can come from elitea-main, and the Account cannot be constructed (issue #2974)"},
		{"account.DialCredentialService(", "the ProviderCredentialService client is never dialled — every provider secret fails with credential_resolver_unavailable (issue #2974)"},
		{"requireCredentialClient(", "the gateway starts without its client certificate for elitea-main — it stays Ready and every model call that needs a secret fails with 502 (issue #2974)"},
		{"warnRetiredVaultKey(", "a retired vault master key left in the environment is never reported — an operator cannot see that it is ignored and must be removed (issue #2974)"},
		{"llmproxy.WithLoopBreakerParams(", "the per-(project_id, model) amplification backstop (spec §2.6 guard #2's implementation) is never armed — unbounded request amplification for one tuple would run unchecked in production"},
		{"logLoopBreakerMode(", "the backstop's mode is never logged at startup — a disarmed or badly-tuned guard would be invisible to operators, which is how it shipped as a de-facto 5 req/s rate limiter (issue #12)"},
		{"hopmarker.New(", "the hop marker is never built, so BOTH halves of hop detection are unarmed — the outbound stamp and the inbound recognition read the same value from this one call, and nothing else constructs it (issue #164)"},
		{"llmproxy.WithHopMarker(", "the inbound half of hop-marker detection is never attached to the handler — the gateway would stamp every outbound provider request and then admit its own request back, so a circular route runs until the amplification backstop happens to fire, which it cannot do at a rate below its threshold (issue #164)"},
		{"workloadidentity.NewADC(", "no token source is built when GATEWAY_WORKLOAD_IDENTITY_ENABLED is true — the probe routes refuse every keyless platform provider, and the Account would build a second, separately cached source"},
		{"workloadidentity.SourceConfigFromEnv(", "GATEWAY_WORKLOAD_IDENTITY_SOURCE is never read — every keyless provider is served from the gcp source whatever the chart selected (issue #3887)"},
		{"workloadidentity.NewFederation(", "no federation is built from the configured source — keyless Bedrock, Azure OpenAI and federated Vertex AI providers are refused (issue #3887)"},
		{"llmproxy.WithWorkloadIdentity(", "the probe routes never learn the keyless mode — Test connection and the model listing refuse a keyless platform provider that serves /llm traffic"},
		{"logWorkloadIdentityMode(", "the keyless mode is never stated at startup — an operator cannot see from the log whether the pod lends its Google identity to platform credentials"},
		{"logHopMarkerMode(", "hop detection's mode is never logged at startup — an install with no GATEWAY_HOP_SECRET is inert, and that is precisely how a previous attempt shipped a guard that defaulted to \"\" and detected nothing anywhere (issue #164)"},
		{"llmproxy.WithAlertEventPublisher(", "budget.soft_alert is never published to gateway.events.* — the 80% alert would be invisible to subscribers (spec §8.3)"},
		{"llmproxy.WithStreamGrace(", "the stream-disconnect grace period is never configured — a client that disconnects mid-stream is billed nothing and the hard budget is bypassable (issue #9)"},
		{"llmproxy.WithStreamDrainLimit(", "abandoned-stream drains are unbounded — a disconnect storm holds unbounded goroutines and provider sockets (issue #9)"},
		{"signalkeys.Load(", "the security signal keys are never read — the content digest key and the gateway signing key stay missing for the life of the process, and gateway_signal_key_state has nothing to report (ADR-0058 E0.14d, #2640)"},
		{"signalKeys.Run(", "the security signal key files are never read again — a key mounted after start-up, or a rotation, is never picked up until a restart (ADR-0058 E0.14d, #2640)"},
		{"signalpub.New(", "the security signal signer is never built — the gateway cannot sign a signal message, and elitea-main refuses every unsigned one (ADR-0058 E1.3, #2344)"},
		{"signalSignMetric(", "gateway_security_signal_sign_total is never served — a gateway that signs nothing because its key is missing is invisible to operators (ADR-0058 E1.3, #2344)"},
		{"signalKeysMetric(", "gateway_signal_key_state is never served — a missing key turns its feature off with nothing an operator can alarm on (ADR-0058 E0.14d, #2640)"},
		{"startupIdentityCheck(", "the identity-secret startup guard is never invoked — the gateway would boot with no identity secret or a weak one, and either refuse every caller or accept forged X-Elitea-Project-Id headers that select any tenant's credentials (issue #11, #2958, #2959)"},
		{"shutdownSequence(", "the shutdown sequence is never invoked — stream grace, HTTP drain, billing drain and NATS close would not run in the one order that loses no spend (issue #9)"},
		{"llmproxy.WithOpsEventPublisher(", "budget.unbilled_stream is never published — a stream the gateway could not bill would be invisible to operators (issue #9)"},
		{"llmproxy.WithRealtimeDialer(", "the realtime route has no provider side — /llm/v1/realtime answers 501 for every caller, so the legacy indexer keeps the second, unmetered LiteLLM data plane this route exists to delete"},
		{"llmproxy.WithRealtimeBudgetRecheck(", "a realtime session is gated ONCE and then runs unbounded — bifrost reports a turn start only for events the only known caller never sends, so the periodic re-check is the ONLY thing that re-asks the budget for a live socket"},
		{"llmproxy.WithRealtimeSessionLimit(", "concurrent realtime sessions are unbounded — a hijacked connection has its deadlines cleared, so no server timeout can ever reap one"},
		{"llmproxy.WithRealtimeOrigins(", "the accept-side Origin allowlist is never configured — a WebSocket handshake is not subject to CORS, so this is the only place the operator's browser-origin policy is applied"},
		{"logRealtimeMode(", "the realtime Origin policy is never stated at startup — a widened allowlist would be invisible to operators, which is the failure logLoopBreakerMode exists to prevent for the other guard"},
		{"rt.CloseRealtimeSessions(", "live realtime sessions are never closed on shutdown — http.Server.Shutdown neither closes nor waits for a hijacked connection, so every rolling deploy would leave sessions running until the pod is killed and their last turn unbilled"},
		{"govStore.Start(", "the recovery reconciler is inert until Start binds its context — CheckBudget would silently skip recovery"},
		{"makeReadyzHandler(", "the NATS circuit-breaker /readyz handler is never mounted — a pod with a dead budget-enforcement path stays in the load-balancer rotation"},
		{"runModelCatalogueSync(", "the model catalogue is never loaded — every model label of gateway_model_requests_total and gateway_tokens_total stays \"other\" for the life of the process (ADR-0058 E8.22, #2694)"},
		{"budgetPendingOpts(", "the boot-window decision is never taken — no spend route is refused while enforcement is configured and unwired ([human decision] 2026-10-16)"},
		{"llmproxy.WithBudgetEnforcementPending(", "the boot window before the recovery loop installs the gate is served unmetered — /readyz says not ready, but /llm shares the listener and the default mTLS chart probes with tcpSocket, so every request in the window ran with no budget check, no rate limit and no billing (live 4.45.1)"},
		{"budgetEnforcementUnwired(", "the /readyz gate for a NATS that never connected is never computed — a pod that boots during a NATS outage serves /llm unmetered, for the life of the process, while reporting ready (issue #304)"},
		{"budgetStartupGate(", "the startup refusal is never computed — a gateway whose GATEWAY_NATS_URL is empty while the database holds enforcing budget rows would start, serve /llm with every authored ceiling ignored, bill nothing, and report ready, because nothing re-dials a URL that was never given and the /readyz gate is scoped to a CONFIGURED NATS (issue #304)"},
		{"startBudgetRecovery(", "budget enforcement never comes back after a NATS outage — server.New dials once, so a pod that boots while NATS is down stays not-ready until an operator restarts it, and they can only do that after NATS returns (issue #315)"},
		{"startRateLimitMonitor(", "the per-minute rate limiter is never bound or probed after startup — a gateway that boots while NATS is down enforces no authored tokens_per_min/requests_per_min ceiling until restarted, and nothing reports the limiter degraded when NATS drops"},
		{`mux.HandleFunc("/healthz"`, "the liveness /healthz route is never mounted — issue #242's healthz/readyz split silently loses liveness, and the chart's livenessProbe would 404 every pod"},
		{`mux.Handle("/metrics"`, "the operator controls have no route — the budget-enforcement gauge and the model-map refusal counters cannot be read, so the alarm for a gateway that enforces nothing (issue #304) cannot be built (issue #465)"},
		{"llmproxy.WithGovernancePolicy(", "the authored governance definitions are never attached to the handler — every model allowlist, MCP allowlist, rate limit, credential rate policy and CEL routing rule in gateway.governance_config would be read and enforced nowhere, which is the state issue #218 exists to end"},
		{"policyStore.Start(", "the definition store never performs its first load and never refreshes — the gateway would hold the Empty snapshot for the life of the process and enforce no authored definition"},
		{"govStore.SetBudgetDefaults(", "an authored budget row is never used as the fallback ceiling — a project with no gateway.project_budget row stays unlimited, so the budget rows on the governance page gate nothing"},
		{"makeGovernanceStatusHandler(", "the operator cannot ask whether a saved definition is actually loaded — a rejected or inert row would be visible only in the logs of whichever pod happened to read it"},
		{"newGatewayGRPC(", "the GatewayService listener is never built — elitea-main reaches /llm and /governance/status over gRPC only (#1359), so every model call would fail"},
		{"eliteaAccount.SetSignalPublisher(", "the egress allowlist refusals of provider credentials are never published — a credential pointed at a host outside the allowlist would be refused with no egress.host_refused (ADR-0058 E3.5b, #2374)"},
		{"allow.WithSignals(", "the gRPC allowlist refusals are never published as edge identity refusals (ADR-0058 E2.4c, #2362)"},
		{"gatewayGRPC.ListenAndServe(", "the GatewayService listener is built but never serves — every elitea-main call to the gateway is refused at connect (#1359)"},
		{"newGatewayServers(", "the gRPC listener is not part of the shutdown sequence — a rolling deploy would cut live streams without draining them, and realtime sessions would never be stopped (#1359)"},
		{"startEgressAllowlistPlane(", "the authored egress_allowlist rows are never bound to the account's egress gate — every row would load, appear on /governance/status and govern nothing, so an on-premise model endpoint would still need a chart edit and a pod restart (gap G6). The same call starts the watcher that rebuilds the vLLM and Ollama provider workers, whose SSRF-safe dialer LATCHES AllowPrivateNetwork when the worker is created"},
		{"drainForShutdown(", "in-flight billing + persist goroutines must be drained before pool.Close() or spend is dropped / a pool races"},
		{"grace.StopStreamGrace(", "phase 1 of shutdown is missing — the stream grace would extend the pod's termination window (issue #9)"},
		{"srv.ShutdownHTTP(", "graceful drain of in-flight SSE streams (§9.5) — without it, deploys truncate live responses"},
		{"srv.Close(", "the NATS client is never closed — and it MUST close after the billing drain, not inside the HTTP shutdown, or in-flight increments hit a dead connection"},
		{"observability.New(", "OpenTelemetry TracerProvider is never initialized — incoming traceparent contexts from elitea-main are dropped and gateway spans are never exported"},
		{"logx.Wrap(", "structured logs lose faults support_ref/cause/code/action enrichment and PII/secret redaction"},
		{"otel.SetTextMapPropagator(", "the W3C TraceContext propagator is never installed — the gateway's outbound calls carry no traceparent"},
		{"poolMetrics(", "the gateway's database pool statistics never reach /metrics — the connection budget dashboard has no gateway series (ADR-0058 E8.23, #2695)"},
		{"llmproxy.NewTracedRouter(", "the provider calls record no span — no trace reaches the provider call and an operator cannot see where a slow or failed model call spent its time (ADR-0058 E8.4, #2437)"},
	}

	// Parse each non-test .go file in this package dir individually. (Avoids
	// parser.ParseDir, deprecated since Go 1.25 — SA1019.)
	fset := token.NewFileSet()
	goFiles, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatalf("glob package dir: %v", err)
	}

	// Collect every selector-call (x.Method(...)) and every bare call (f(...))
	// across the non-test files of package main. A selector call whose first
	// argument is a string literal (e.g. mux.HandleFunc("/healthz", ...)) is
	// ALSO keyed by that literal, so two calls to the same method (mounting
	// two different routes) don't collapse into one indistinguishable key —
	// otherwise deleting the /healthz mount would be invisible as long as
	// /readyz's mux.HandleFunc( call still existed.
	calls := map[string]bool{}
	for _, name := range goFiles {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, perr := parser.ParseFile(fset, name, nil, 0)
		if perr != nil {
			t.Fatalf("parse %s: %v", name, perr)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			ce, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			switch fn := ce.Fun.(type) {
			case *ast.SelectorExpr: // x.Method
				if id, ok := fn.X.(*ast.Ident); ok {
					base := id.Name + "." + fn.Sel.Name + "("
					calls[base] = true
					if len(ce.Args) > 0 {
						if lit, ok := ce.Args[0].(*ast.BasicLit); ok && lit.Kind == token.STRING {
							calls[base+lit.Value] = true
						}
					}
				}
			case *ast.Ident: // bareFunc
				calls[fn.Name+"("] = true
			}
			return true
		})
	}

	for _, r := range required {
		if !calls[r.call] {
			t.Errorf("WIRING GATE: %s is never called from package main — %s.\n"+
				"A lifecycle method that isn't called from the composition root is a "+
				"'built but not wired' bug (this class recurred 3x in review). Wire it in main().",
				r.call, r.why)
		}
	}

	// The gate also holds one decision in place. Issue #465 asked whether the
	// whole expvar surface must be public, and the answer is no: /metrics serves
	// an allowlist (see gatewayMetrics). expvar.Handler() writes every published
	// variable, `cmdline` and `memstats` included, on the same listener that
	// serves /llm.
	forbidden := []struct {
		call string
		why  string
	}{
		{`mux.Handle("/llm/"`, "the /llm surface is served over gRPC only (#1359). Mounting it on the HTTP mux re-opens a second, HTTP way in that the client allowlist of the gRPC listener does not cover"},
		{"propagation.NewCompositeTextMapPropagator(", "ADR-0058 section 11 propagates W3C traceparent and tracestate only. A composite propagator is how baggage came in: a caller could attach key-value data that every later hop carries on (#2437)"},
		{"expvar.Handler(", "expvar.Handler() publishes EVERY variable this process holds, including the process arguments and the memory statistics. /metrics serves a named allowlist instead (issue #465). Add the variable to gatewayMetrics rather than publishing the whole surface"},
	}
	for _, f := range forbidden {
		if calls[f.call] {
			t.Errorf("WIRING GATE: %s is called from package main — %s.", f.call, f.why)
		}
	}
}

// These tests guard the SHUTDOWN WIRING, not the drain logic in isolation. A
// unit test proving Handler.DrainBilling()/GovernanceStore.Drain() work does NOT
// catch a future edit that stops main() from calling them — that
// "built-but-not-wired" gap recurred three times in review. drainForShutdown is
// the extracted, testable seam that main() calls.

type spyBillingDrainer struct {
	order *[]string
}

func (s *spyBillingDrainer) DrainBilling() { *s.order = append(*s.order, "billing") }

type spyGovDrainer struct {
	order *[]string
}

func (s *spyGovDrainer) Drain() { *s.order = append(*s.order, "gov") }

// TestDrainForShutdown_DrainsBothInOrder is the regression guard: if a refactor
// drops either drain call or reverses the order, this fails.
func TestDrainForShutdown_DrainsBothInOrder(t *testing.T) {
	var order []string
	drainForShutdown(&spyBillingDrainer{&order}, &spyGovDrainer{&order})

	if len(order) != 2 {
		t.Fatalf("expected both drains to run, got %v", order)
	}
	if order[0] != "billing" || order[1] != "gov" {
		t.Fatalf("drain order = %v, want [billing gov] — billing MUST drain before gov "+
			"so in-flight UpdateUsage calls finish before the store's persist WaitGroup closes", order)
	}
}

// TestDrainForShutdown_NilGovStore covers the enforcement-disabled path, where
// buildGovernance returns a typed-nil *GovernanceStore. drainForShutdown must
// still drain billing and must NOT panic dereferencing the nil store.
func TestDrainForShutdown_NilGovStore(t *testing.T) {
	var order []string
	var nilStore *governance.GovernanceStore // typed nil, as the disabled path passes
	drainForShutdown(&spyBillingDrainer{&order}, nilStore)

	if len(order) != 1 || order[0] != "billing" {
		t.Fatalf("with a nil gov store, only billing should drain; got %v", order)
	}
}

// --- /healthz liveness contract tests -----------------------------------------
//
// /healthz must always be 200 while the process is alive: no dependency
// calls, no NATS ping, nothing that a NATS blip could fail (issue #242 — the
// chart used to point both liveness and readiness at the NATS-checked
// endpoint, so a blip got the pod restarted instead of just drained from
// Service endpoints).

func TestHealthz_AlwaysReturns200(t *testing.T) {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)

	livenessHandler(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("body is not valid JSON: %s", rec.Body.String())
	}
	if body["status"] != "ok" {
		t.Errorf("status = %q, want %q", body["status"], "ok")
	}
}

// --- /readyz response contract tests --------------------------------------
//
// This is the dependency-checked probe that used to be mounted at /healthz.

type fakePinger struct {
	err error
}

func (f *fakePinger) Ping(_ context.Context) error { return f.err }

// wired is the enforcementUnwired argument for a gateway whose budget
// enforcement IS wired. makeReadyzHandler takes a function and not a bool
// because a background re-dial clears that state while the process runs
// (issue #315).
func wired() bool { return false }

func TestReadyz_PingFailureReturns503(t *testing.T) {
	h := makeReadyzHandler(&fakePinger{err: errors.New("breaker open")}, wired)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/readyz", nil)

	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", ct)
	}
	var body struct {
		Status string            `json:"status"`
		Checks map[string]string `json:"checks"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("body is not valid JSON: %s", rec.Body.String())
	}
	if body.Status != "not_ready" {
		t.Errorf("status = %q, want %q", body.Status, "not_ready")
	}
	if body.Checks["nats"] != "unavailable" {
		t.Errorf("checks[nats] = %q, want %q", body.Checks["nats"], "unavailable")
	}
}

func TestReadyz_PingOKReturns200(t *testing.T) {
	h := makeReadyzHandler(&fakePinger{err: nil}, wired)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/readyz", nil)

	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	var body struct {
		Status string            `json:"status"`
		Checks map[string]string `json:"checks"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("body is not valid JSON: %s", rec.Body.String())
	}
	if body.Status != "ready" {
		t.Errorf("status = %q, want %q", body.Status, "ready")
	}
	if body.Checks["nats"] != "ok" {
		t.Errorf("checks[nats] = %q, want %q", body.Checks["nats"], "ok")
	}
}

func TestReadyz_NilPingerReturns200(t *testing.T) {
	h := makeReadyzHandler(nil, wired)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/readyz", nil)

	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
}

// TestReadyz_TypedNilGovStoreReturns200 is the regression guard for the panic
// that TestReadyz_NilPingerReturns200 could not see. That test passes an
// UNTYPED nil, so the handler's `p != nil` guard short-circuits and Ping is
// never called. The disabled-enforcement path passes a typed nil
// *GovernanceStore instead (GATEWAY_NATS_URL unset), which lives in a NON-nil
// interface — the guard fell through and Ping dereferenced a nil receiver, so
// every /readyz request panicked. Measured against the standalone compose
// stack, where /healthz (the pre-split, NATS-checked route) returned an empty
// reply.
//
// This mirrors TestDrainForShutdown_NilGovStore, which already covers the same
// typed-nil hazard on the drain path.
func TestReadyz_TypedNilGovStoreReturns200(t *testing.T) {
	var nilStore *governance.GovernanceStore // typed nil, as the disabled path passes
	h := makeReadyzHandler(nilStore, wired)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/readyz", nil)

	h.ServeHTTP(rec, req) // panicked before the fix

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
}

// TestStartupIdentityCheck pins the start-up rule for the identity and hop
// secrets (#2958, #2959). The identity secret is required in EVERY shape:
// the old rule exempted a gateway with no database and no NATS, and the
// verifier now refuses every identity without a secret, so that row must
// refuse too. Weak values (short, placeholder, blank) are refused for both
// secrets; an unset hop secret is the documented unarmed posture.
func TestStartupIdentityCheck(t *testing.T) {
	strong := "Zq3v8KJ1m2N4p6R8t0V2x4Z6b8D0f2H4j6L8n0P2r4T="
	otherStrong := "Hn7cWm1Qe5Ry9Ui3Op7As1Df5Gh9Jk3Lz7Xc1Vb5Nm="
	cases := []struct {
		name     string
		identity string
		hop      string
		wantErr  string
	}{
		{name: "no identity secret, no database, no NATS", identity: "", wantErr: "GATEWAY_IDENTITY_SECRET"},
		{name: "blank identity secret", identity: "   ", wantErr: "GATEWAY_IDENTITY_SECRET"},
		{name: "short identity secret", identity: "0123456789", wantErr: "GATEWAY_IDENTITY_SECRET"},
		{name: "placeholder identity secret", identity: "changeme", wantErr: "GATEWAY_IDENTITY_SECRET"},
		{name: "strong identity, hop unset (unarmed)", identity: strong},
		{name: "strong identity, short hop", identity: strong, hop: "hop", wantErr: "GATEWAY_HOP_SECRET"},
		{name: "strong identity, blank hop", identity: strong, hop: "  ", wantErr: "GATEWAY_HOP_SECRET"},
		{name: "strong identity, strong hop", identity: strong, hop: otherStrong},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := startupIdentityCheck(tc.identity, tc.hop)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("startupIdentityCheck = %v, want nil", err)
				}
				return
			}
			if err == nil {
				t.Fatal("startupIdentityCheck = nil, want a FATAL error")
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error must name %s; got %q", tc.wantErr, err)
			}
			for _, v := range []string{tc.identity, tc.hop} {
				if len(strings.TrimSpace(v)) >= 8 && strings.Contains(err.Error(), v) {
					t.Fatalf("error repeats a secret value: %q", err)
				}
			}
		})
	}
}

// --- issue #304: a gateway that boots without NATS must not report ready ----
//
// What this catches, and why the tests above could not.
//
// TestReadyz_TypedNilGovStoreReturns200 asserts that a nil govStore reports
// ready. That is correct for the posture it was written for (GATEWAY_NATS_URL
// unset — enforcement deliberately off) and wrong for the one below
// (GATEWAY_NATS_URL SET, the connect failed): same nil govStore, opposite
// correct answer. Nothing distinguished the two, so a pod that booted during a
// NATS outage stayed in rotation serving /llm with no budget gate and no
// billing — for the life of the process, because server.New dials once and
// nothing re-wires enforcement afterwards.
//
// This drives the REAL startup path rather than hand-setting the flag: it
// builds a Server through server.New with a connector that fails exactly the
// way an unreachable NATS fails, then feeds the resulting (nil) client into
// the same decision main() makes. Set the connector to succeed, or unset the
// URL, and the pod is ready again — so the test discriminates the outage from
// the deliberate-dev posture rather than asserting a constant.
func TestReadyz_NATSConfiguredButUnreachableAtStartupIsNotReady(t *testing.T) {
	cases := []struct {
		name          string
		natsURL       string
		connectErr    error
		wantUnwired   bool
		wantStatus    int
		wantBodyState string
	}{
		{
			name:          "configured NATS unreachable at boot",
			natsURL:       "nats://nats.invalid:4222",
			connectErr:    errors.New("dial tcp: connection refused"),
			wantUnwired:   true,
			wantStatus:    http.StatusServiceUnavailable,
			wantBodyState: "not_ready",
		},
		{
			// The dev/CI posture (issue #242's nil-govStore case) must be
			// untouched: no NATS configured means enforcement is off on
			// purpose, and the pod is legitimately ready.
			name:          "NATS deliberately not configured",
			natsURL:       "",
			connectErr:    nil,
			wantUnwired:   false,
			wantStatus:    http.StatusOK,
			wantBodyState: "ready",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := config.Config{
				HTTPAddr:            "127.0.0.1:0",
				InitialPoolSize:     1,
				ProviderConcurrency: 1,
				NATSURL:             tc.natsURL,
			}
			logger := slog.New(slog.NewTextHandler(io.Discard, nil))
			srv, err := server.New(
				context.Background(), cfg, logger, new(slog.LevelVar), nil, http.NewServeMux(),
				server.WithNATSConnector(func(context.Context, natsinfra.Config) (server.NATSClient, error) {
					return nil, tc.connectErr
				}),
			)
			if err != nil {
				t.Fatalf("server.New: %v", err)
			}
			t.Cleanup(func() { _ = srv.Shutdown(context.Background()) })

			// main() builds governance only when srv.NATS() != nil, so an
			// unreachable NATS leaves a nil *GovernanceStore here — the exact
			// typed nil the composition root passes on.
			if srv.NATS() != nil {
				t.Fatalf("srv.NATS() = non-nil, want nil for this fixture")
			}
			var govStore *governance.GovernanceStore

			// The composition root reads the same predicate through the
			// atomic holder, so the fixture builds one here too.
			plane := &enforcementPlane{cfg: cfg}
			plane.install(govStore)
			if plane.unwired() != tc.wantUnwired {
				t.Fatalf("enforcementPlane.unwired = %v, want %v", plane.unwired(), tc.wantUnwired)
			}
			if unwired := budgetEnforcementUnwired(cfg, govStore); unwired != tc.wantUnwired {
				t.Fatalf("budgetEnforcementUnwired = %v, want %v", unwired, tc.wantUnwired)
			}

			rec := httptest.NewRecorder()
			makeReadyzHandler(plane, plane.unwired).ServeHTTP(
				rec, httptest.NewRequest(http.MethodGet, "/readyz", nil))

			if rec.Code != tc.wantStatus {
				t.Fatalf("/readyz status = %d, want %d (body %s)", rec.Code, tc.wantStatus, rec.Body.String())
			}
			var body struct {
				Status string            `json:"status"`
				Checks map[string]string `json:"checks"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatalf("body is not valid JSON: %s", rec.Body.String())
			}
			if body.Status != tc.wantBodyState {
				t.Errorf("status = %q, want %q", body.Status, tc.wantBodyState)
			}
			// The reason must be legible to whoever is looking at a drained
			// pod: "nats: unavailable" would send them to the breaker, which
			// is a different failure with a different remedy.
			if tc.wantUnwired && body.Checks["budget_enforcement"] != "unwired" {
				t.Errorf("checks[budget_enforcement] = %q, want %q",
					body.Checks["budget_enforcement"], "unwired")
			}
		})
	}
}
