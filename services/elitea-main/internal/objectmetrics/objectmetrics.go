// Package objectmetrics holds the metrics of the encryption of private files
// (ADR-0063 decision 13). The instruments follow the house pattern of
// internal/infra/storage/observability.go: package-level instruments created
// in init() against the global meter provider.
//
// Labels are small closed sets: the data class, the operation, the outcome, the
// reason of a failure and the root provider. A project, an object name, a key
// and a key version are never a label, and no value here is key material.
package objectmetrics

import (
	"context"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

// The reasons of a failed decryption (the label "reason" of decrypt_failures).
const (
	ReasonTag               = "tag"
	ReasonUnknownKeyVersion = "unknown_key_version"
	ReasonProjectMismatch   = "project_mismatch"
	ReasonClassMismatch     = "class_mismatch"
	ReasonNotEncrypted      = "not_encrypted"
	ReasonProvider          = "provider"
	ReasonKeyUnavailable    = "key_unavailable"
	ReasonHeader            = "malformed_header"
)

// The outcomes of an operation.
const (
	OutcomeSuccess = "success"
	OutcomeFailure = "failure"
	// OutcomeRefused is a rule that said no before any byte moved: a presigned
	// address for a private class, a client multipart upload, a write with no key.
	OutcomeRefused = "refused"
)

var (
	operations       metric.Int64Counter
	decryptFailures  metric.Int64Counter
	kekUnwrapSeconds metric.Float64Histogram
	kekCache         metric.Int64Counter
	providerErrors   metric.Int64Counter
	plaintextReads   metric.Int64Counter
)

func init() {
	meter := otel.Meter("elitea-main")
	operations, _ = meter.Int64Counter("elitea.objcrypt.operations",
		metric.WithDescription("Operations of the encrypting object store, by data class, operation and outcome"))
	decryptFailures, _ = meter.Int64Counter("elitea.objcrypt.decrypt_failures",
		metric.WithDescription("Reads of an encrypted object that failed, by data class and reason"))
	kekUnwrapSeconds, _ = meter.Float64Histogram("elitea.objcrypt.kek_unwrap.duration",
		metric.WithUnit("s"),
		metric.WithDescription("Time the root provider took to open one project key, by provider"))
	kekCache, _ = meter.Int64Counter("elitea.objcrypt.kek_cache",
		metric.WithDescription("Lookups of the cache of unwrapped project keys, by result (hit or miss)"))
	providerErrors, _ = meter.Int64Counter("elitea.objcrypt.provider_errors",
		metric.WithDescription("Failed calls to the root provider, by provider and code"))
	plaintextReads, _ = meter.Int64Counter("elitea.objcrypt.plaintext_reads",
		metric.WithDescription("Reads of a file that is not encrypted in a class that is encrypted, by data class"))
}

func add(ctx context.Context, counter metric.Int64Counter, attrs ...attribute.KeyValue) {
	if counter != nil {
		counter.Add(ctx, 1, metric.WithAttributes(attrs...))
	}
}

// Operation counts one operation of the encrypting store.
func Operation(ctx context.Context, class, op, outcome string) {
	add(ctx, operations, attribute.String("class", class), attribute.String("op", op), attribute.String("outcome", outcome))
}

// DecryptFailure counts one failed read of an encrypted object.
func DecryptFailure(ctx context.Context, class, reason string) {
	add(ctx, decryptFailures, attribute.String("class", class), attribute.String("reason", reason))
}

// KEKUnwrap records the time of one call that opened a project key.
func KEKUnwrap(ctx context.Context, provider string, took time.Duration) {
	if kekUnwrapSeconds != nil {
		kekUnwrapSeconds.Record(ctx, took.Seconds(), metric.WithAttributes(attribute.String("provider", provider)))
	}
}

// KEKCache counts one lookup of the cache of unwrapped keys: "hit" or "miss".
func KEKCache(ctx context.Context, result string) {
	add(ctx, kekCache, attribute.String("result", result))
}

// ProviderError counts one failed call to the root provider.
func ProviderError(ctx context.Context, provider, code string) {
	add(ctx, providerErrors, attribute.String("provider", provider), attribute.String("code", code))
}

// PlaintextRead counts the read of a file that is not encrypted, in a class that
// is encrypted. It falls to nothing as the migration of old files goes on.
func PlaintextRead(ctx context.Context, class string) {
	add(ctx, plaintextReads, attribute.String("class", class))
}
