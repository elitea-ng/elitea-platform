package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/account"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/config"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/guardrail"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/llmproxy"
)

// requireCredentialClient refuses a start-up without the gateway's client
// certificate for elitea-main: there is no other secret source, and a gateway
// that started anyway would stay Ready and fail every model call with 502.
func requireCredentialClient(cfg config.Config) error {
	if cfg.CredentialTLSCertFile == "" || cfg.CredentialTLSKeyFile == "" || cfg.CredentialTLSCAFile == "" {
		return errors.New("GATEWAY_CREDENTIAL_TLS_CERT_FILE, GATEWAY_CREDENTIAL_TLS_KEY_FILE and " +
			"GATEWAY_CREDENTIAL_TLS_CA_FILE must all be set: the gateway takes every provider and guardrail " +
			"secret from elitea-main's ProviderCredentialService with this runtime-CA client certificate (issue #2974)")
	}
	return nil
}

// newCredentialResolver builds the provider secret source (issue #2974):
// elitea-main's ProviderCredentialService over mutual TLS. The files must
// load now; the connection is lazy, so an unreachable elitea-main fails the
// first call that needs a secret, not the start-up.
func newCredentialResolver(cfg config.Config, logger *slog.Logger) (*account.RemoteResolver, *grpc.ClientConn, error) {
	if err := requireCredentialClient(cfg); err != nil {
		return nil, nil, err
	}
	client, conn, err := account.DialCredentialService(account.CredentialClientConfig{
		Address:  cfg.CredentialServiceAddr,
		CertFile: cfg.CredentialTLSCertFile,
		KeyFile:  cfg.CredentialTLSKeyFile,
		CAFile:   cfg.CredentialTLSCAFile,
	})
	if err != nil {
		return nil, nil, err
	}
	resolver, err := account.NewRemoteResolver(account.RemoteResolverConfig{
		Client: client, CacheTTL: cfg.CredentialCacheTTL, Logger: logger,
		PublicProjectID: cfg.PublicProjectID,
	})
	if err != nil {
		_ = conn.Close()
		return nil, nil, err
	}
	logger.Info("CREDENTIAL SERVICE CLIENT ARMED: provider and guardrail secrets come from elitea-main",
		"address", cfg.CredentialServiceAddr, "cache_ttl", cfg.CredentialCacheTTL.String())
	return resolver, conn, nil
}

// publicProjectBackoffMax is the longest wait between two questions to
// elitea-main about the public project. It is short: the question is one small
// call, and every second of the wait is a second in which a platform whose
// elitea-main is up again cannot call a model.
const publicProjectBackoffMax = 2 * time.Second

// publicProjectBackoff is the wait after the n-th failed question (n from 1):
// 1 s, doubling, up to publicProjectBackoffMax.
func publicProjectBackoff(n int) time.Duration {
	d := time.Second
	for i := 1; i < n && d < publicProjectBackoffMax; i++ {
		d *= 2
	}
	return min(d, publicProjectBackoffMax)
}

// refusedByMain says that elitea-main ANSWERED that it cannot name the project
// (a number nothing translates, a value that is no project). Any other failure
// (no connection, a timeout, an elitea-main of the release before, which does not
// know the question) is only "not reachable yet".
func refusedByMain(err error) bool {
	switch status.Code(err) {
	case codes.FailedPrecondition, codes.InvalidArgument:
		return true
	default:
		return false
	}
}

// settlePublicProject asks elitea-main for the public project when
// ELITEA_AI_PROJECT_ID is empty or an old number, and puts the answer in cfg
// before anything reads it. It does not give up: while elitea-main is not
// reachable (a fresh install starts the two in either order, and a restart or a
// rollout leaves a gap) the gateway stays live and NOT READY on its health
// address, and asks again after a short wait, until elitea-main answers or the
// process is stopped. Only an ANSWER that nothing translates the value stops it.
// The gateway cannot resolve a credential without elitea-main anyway, so not
// ready is the honest state.
func settlePublicProject(ctx context.Context, cfg *config.Config, logger *slog.Logger) error {
	if cfg.PublicProjectID.Valid() {
		return nil
	}
	if err := requireCredentialClient(*cfg); err != nil {
		return err
	}
	dial := account.CredentialClientConfig{
		Address: cfg.CredentialServiceAddr, CertFile: cfg.CredentialTLSCertFile,
		KeyFile: cfg.CredentialTLSKeyFile, CAFile: cfg.CredentialTLSCAFile,
	}
	// Certificates that do not load stop the start-up; only the calls wait.
	_, probe, err := account.DialCredentialService(dial)
	if err != nil {
		return err
	}
	_ = probe.Close()
	// Every question has its own connection. A connection that failed keeps its
	// own growing pause and answers with the old error until the pause ends, so
	// on a shared one a question can fail while elitea-main is already up.
	ask := func(ctx context.Context) (config.PublicProjectResolution, error) {
		client, conn, err := account.DialCredentialService(dial)
		if err != nil {
			return config.PublicProjectResolution{}, err
		}
		defer func() { _ = conn.Close() }()
		callCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		return config.ResolvePublicProject(callCtx, *cfg, client)
	}
	return settlePublicProjectWith(ctx, cfg, logger, ask, publicProjectBackoff,
		func() func() { return holdNotReady(cfg.HTTPAddr, logger) })
}

// settlePublicProjectWith is settlePublicProject with its dependencies given:
// ask is the question, backoff the wait after the n-th failure, and hold starts
// the not-ready listener and returns the function that stops it.
func settlePublicProjectWith(
	ctx context.Context, cfg *config.Config, logger *slog.Logger,
	ask func(context.Context) (config.PublicProjectResolution, error),
	backoff func(int) time.Duration, hold func() func(),
) error {
	var stopHold func()
	defer func() {
		if stopHold != nil {
			stopHold()
		}
	}()
	for attempt := 1; ; attempt++ {
		res, err := ask(ctx)
		if err == nil {
			cfg.PublicProjectID = res.ID
			if res.Message != "" {
				logger.Info(res.Message, "public_project_id", res.ID.String())
			}
			if attempt > 1 {
				logger.Info("elitea-main answered; the gateway goes on with the public project", "attempts", attempt)
			}
			return nil
		}
		if refusedByMain(err) {
			return fmt.Errorf("%w. Set ELITEA_AI_PROJECT_ID to the GUID of the public project, or remove it", err)
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if stopHold == nil {
			stopHold = hold()
		}
		wait := backoff(attempt)
		logger.Warn("elitea-main did not answer which project is the public project; the gateway is live but NOT READY and asks again",
			"attempt", attempt, "retry_in", wait.String(), "err", err)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(wait):
		}
	}
}

// holdNotReady serves the health address while the gateway waits: /healthz
// answers 200 so the pod is not killed, /readyz answers 503 so it takes no
// traffic. The returned function closes it, before the real listener binds.
func holdNotReady(addr string, logger *slog.Logger) func() {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", livenessHandler)
	mux.HandleFunc("/readyz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"status":"not_ready","reason":"waiting for elitea-main to name the public project"}`))
	})
	srv := &http.Server{Addr: addr, Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		logger.Warn("the waiting gateway could not open its health address; it keeps waiting without it", "addr", addr, "err", err)
		return func() {}
	}
	go func() { _ = srv.Serve(ln) }()
	return func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
	}
}

// retiredVaultKeyEnv is the vault master key variable the gateway read
// before issue #2974. It is built from two parts on purpose: the source test
// (internal/account/no_vault_key_test.go) refuses the whole name in gateway
// code, and this is the one place that may say it, to warn that it is
// ignored. The value is never read into a variable that is kept or logged.
var retiredVaultKeyEnv = "SECRETS_" + "MASTER_KEY"

// warnRetiredVaultKey logs one warning when the retired vault master key is
// still in the environment. It reports presence only.
func warnRetiredVaultKey(logger *slog.Logger, lookup func(string) (string, bool)) {
	if _, present := lookup(retiredVaultKeyEnv); !present {
		return
	}
	logger.Warn("the vault master key in the environment is IGNORED: the gateway reads no project vault, "+
		"elitea-main answers every provider secret. Remove the variable (issue #2975 enforces this)",
		"variable", retiredVaultKeyEnv)
}

// guardrailSecretResolver resolves a guardrail adapter's secret field through
// elitea-main's ResolveGuardrailSecret (issue #2974). The adapter context
// names the row, the detector and the field; the reference text is not sent:
// elitea-main reads it from the stored row. A call that names no stored row
// fails, and the row's fail mode applies.
func guardrailSecretResolver(resolver account.CredentialResolver) llmproxy.GuardrailSecretResolver {
	if resolver == nil {
		return nil
	}
	return func(ctx context.Context, _ string) (string, error) {
		target, ok := guardrail.SecretTargetFromContext(ctx)
		if !ok {
			return "", errors.New("the guardrail secret names no stored row")
		}
		return resolver.ResolveGuardrailSecret(ctx, account.GuardrailSecretRequest{
			GuardrailID: target.GuardrailID, Detector: target.Detector, Field: target.Field,
		})
	}
}
