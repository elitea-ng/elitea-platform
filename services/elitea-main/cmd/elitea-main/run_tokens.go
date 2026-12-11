package main

import (
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"

	apimw "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth/runtoken"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/authcomposition"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/credentialgovernance/profile"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/keys"
)

// runTokenComposition is the issuer GetEliteaClientToken mints a
// governed run's client token with, and the validator /llm and the
// worker's artifact routes read it back with (#1461). Both are nil, never
// typed nils, when not composed.
type runTokenComposition struct {
	Issuer    storage.RunTokenIssuer
	Validator apimw.RunTokenValidator
}

// runTokensAtBoot composes the run tokens wherever a governed pin
// can be read: credential governance on, or its continuation guard. That is
// the condition under which the content server reads pins, so it is the only
// condition under which a run can be served one; a flag-off deployment
// composes nothing and every run keeps its PAT.
//
// The issuer needs the runtime's actor tokens, which only the Form graph
// provides: without one no run is served a client token at all, so there is
// nothing to scope. The key is the run_token purpose of the key registry
// (internal/keys, issue 2972): the keys file's, or derived from the graph's
// PAT signing key as before. Each token names its kid, and a token of a kid
// inside its overlap window still verifies. The lease is read from the
// platform database, the pool the /llm execution-id verifier reads
// execution_jobs from.
func runTokensAtBoot(admission profile.Admission, formGraph *authcomposition.FormGraph, pool *pgxpool.Pool,
	registry *keys.Registry) (runTokenComposition, error) {
	if !admission.Governed() && !admission.ContinuationGuard() {
		return runTokenComposition{}, nil
	}
	if formGraph == nil || pool == nil {
		return runTokenComposition{}, nil
	}
	runTokenKeys, err := runTokenRegistry(registry, formGraph.RunTokenRoot())
	if err != nil {
		return runTokenComposition{}, fmt.Errorf("compose run tokens: %w", err)
	}
	signer, err := runTokenSigner(runTokenKeys)
	if err != nil {
		return runTokenComposition{}, fmt.Errorf("compose run tokens: %w", err)
	}
	leases, err := runtoken.NewPostgresLeases(pool)
	if err != nil {
		return runTokenComposition{}, fmt.Errorf("compose run tokens: %w", err)
	}
	validator, err := runtoken.NewValidator(signer, runtoken.NewCachedLeases(leases))
	if err != nil {
		return runTokenComposition{}, fmt.Errorf("compose run tokens: %w", err)
	}
	return runTokenComposition{Issuer: signer, Validator: validator}, nil
}

// runTokenRegistry answers the registry the run_token purpose is read
// from: the keys file's purpose when it configures one, else a purpose rooted
// at the Form graph's PAT signing key (formRoot), the key every run token was
// signed with before the registry. Without either it refuses to compose
// rather than fall back to APPLICATION_SECRET_KEY, a root no earlier run
// token was signed under, which would leave the run_token key silently
// different from the one the deployment's replicas and its documentation
// describe.
func runTokenRegistry(registry *keys.Registry, formRoot []byte) (*keys.Registry, error) {
	if registry.Purpose(keys.RunToken).Source() == keys.SourceFile {
		return registry.WithFallbackRoot(keys.RunToken, formRoot), nil
	}
	if len(formRoot) == 0 {
		return nil, fmt.Errorf("the %s purpose has no key: the Form graph has no PAT signing key "+
			"and %s does not configure %s", keys.RunToken, keys.FileEnv, keys.RunToken)
	}
	return registry.WithFallbackRoot(keys.RunToken, formRoot), nil
}

// runTokenSigner is the signer over the registry's run_token purpose.
func runTokenSigner(registry *keys.Registry) (*runtoken.Signer, error) {
	purpose := registry.Purpose(keys.RunToken)
	return runtoken.NewRotatingSigner(purpose.ActiveKeyID(), purpose.Key(runtoken.KeyDerivationLabel),
		func(kid string) ([]byte, bool) { return purpose.VerificationKey(kid, runtoken.KeyDerivationLabel) })
}

// previousSecrets are a purpose's keys that still verify, other than the
// one it signs with, as the strings the cookie verifiers take
// (sso_session; internal/keys, issue 2972).
func previousSecrets(purpose *keys.Purpose) []string {
	var out []string
	for i, key := range purpose.VerificationKeys(keys.RawKey) {
		if i > 0 {
			out = append(out, string(key.Secret))
		}
	}
	return out
}
