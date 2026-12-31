package metrics

import "time"

// The provider credential resolution (issue #2974): the gateway asks
// elitea-main's ProviderCredentialService for the secret of the rows it
// selected, through a per-replica cache. No family names a project, a row, a
// field or a value.

// CredentialRPCs are the two calls of ProviderCredentialService.
var CredentialRPCs = []string{"provider_credentials", "guardrail_secret"}

// CredentialRefusalCodes are the reasons a resolution gave no secret:
// grant_refused (elitea-main refused the grant, or the call had none),
// not_found, not_permitted, secret_missing and literal_refused (a per-row
// answer), row_changed (a save changed the row while its secret was fetched),
// and unavailable (the call failed: elitea-main unreachable, an
// Unimplemented answer from an older elitea-main, a refused client identity).
var CredentialRefusalCodes = []string{
	"grant_refused", "not_found", "not_permitted", "secret_missing", "literal_refused", "row_changed", "unavailable",
}

// CredentialChangeOutcomes are the outcomes of one credential change event
// from elitea-main (issue #3515): applied (the named entries were dropped),
// malformed (the payload was refused and nothing was dropped), and flushed
// (the connection came back, so the whole cache was dropped, because events
// can be lost while it is down).
var CredentialChangeOutcomes = []string{"applied", "malformed", "flushed"}

// LiteralCredentialOutcomes are the outcomes of the literal check of one
// selected credential row that holds a secret in plain text (issue #3719):
// accepted (ELITEA_GATEWAY_LITERAL_CREDENTIALS=accept used it) and rejected
// (=reject refused the row).
var LiteralCredentialOutcomes = []string{"accepted", "rejected"}

// CredentialResolveBuckets are the upper bounds (seconds) of
// gateway_credential_resolve_duration_seconds: one in-cluster round trip.
var CredentialResolveBuckets = []float64{0.001, 0.0025, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5}

var (
	CredentialResolveDuration = newFamily(&Family{
		Name: "gateway_credential_resolve_duration_seconds", Kind: "histogram",
		Help:    "Time of one call to elitea-main's ProviderCredentialService, by RPC (provider_credentials, guardrail_secret), failed calls included.",
		Labels:  []Label{{Name: "rpc", Values: CredentialRPCs, Exhaustive: true}},
		Buckets: CredentialResolveBuckets,
	})
	CredentialCacheHits = newFamily(&Family{
		Name: "gateway_credential_cache_hits_total", Kind: "counter",
		Help: "Provider credential rows and guardrail secrets the per-replica credential cache served: elitea-main was not called for them.",
	})
	CredentialCacheMisses = newFamily(&Family{
		Name: "gateway_credential_cache_misses_total", Kind: "counter",
		Help: "Provider credential rows and guardrail secrets the per-replica credential cache did not hold: elitea-main was called for them.",
	})
	CredentialRefusals = newFamily(&Family{
		Name: "gateway_credential_refusals_total", Kind: "counter",
		Help:   "Provider credential rows and guardrail secrets that did not resolve, by code: grant_refused, not_found, not_permitted, secret_missing, literal_refused, row_changed, unavailable.",
		Labels: []Label{{Name: "code", Values: CredentialRefusalCodes, Exhaustive: true}},
	})
	LiteralCredentials = newFamily(&Family{
		Name: "elitea_gateway_literal_credentials_total", Kind: "counter",
		Help:   "Selected provider credential rows that hold a secret in plain text instead of a {{secret.NAME}} reference, by outcome: accepted (used as it is) and rejected (refused by ELITEA_GATEWAY_LITERAL_CREDENTIALS=reject). Never labelled by project, row or value.",
		Labels: []Label{{Name: "outcome", Values: LiteralCredentialOutcomes, Exhaustive: true}},
	})
	ModelDuplicateNames = newFamily(&Family{
		Name: "gateway_model_duplicate_names_total", Kind: "counter",
		Help: "Model rows that were hidden by an older row of the same scope with the same model name, counted at each model list refresh of a project. A non-zero rate means a project has a model that cannot be reached; the gateway log names the rows. Never labelled by project, name or row.",
	})
	CredentialChangeEvents = newFamily(&Family{
		Name: "gateway_credential_change_events_total", Kind: "counter",
		Help:   "Credential change events from elitea-main and cache flushes on a NATS reconnect, by outcome: applied, malformed, flushed.",
		Labels: []Label{{Name: "outcome", Values: CredentialChangeOutcomes, Exhaustive: true}},
	})
)

// ObserveCredentialResolve records the time of one ProviderCredentialService
// call.
func ObserveCredentialResolve(rpc string, d time.Duration) {
	CredentialResolveDuration.Observe(d.Seconds(), rpc)
}
