package guardrail

import "context"

// SecretTarget names the guardrail secret an adapter asks Env.ResolveSecret
// for (issue #2974). elitea-main's ResolveGuardrailSecret reads the stored
// reference itself from the row, so the gateway sends the row, the detector
// and the field, and the reference text is only a local check.
type SecretTarget struct {
	// GuardrailID is the gateway.governance_config row id (Row.ID).
	GuardrailID string
	// Detector is the detector name (Detector.Name).
	Detector string
	// Field is the adapter field that names the secret (auth_secret, ...).
	Field string
}

type secretTargetKey struct{}

// withSecretTarget records the row and the detector a scan runs for.
func withSecretTarget(ctx context.Context, guardrailID, detector string) context.Context {
	return context.WithValue(ctx, secretTargetKey{}, SecretTarget{GuardrailID: guardrailID, Detector: detector})
}

// withSecretField adds the field to the target on ctx.
func withSecretField(ctx context.Context, field string) context.Context {
	t, _ := ctx.Value(secretTargetKey{}).(SecretTarget)
	t.Field = field
	return context.WithValue(ctx, secretTargetKey{}, t)
}

// SecretTargetFromContext returns the target of an Env.ResolveSecret call.
// ok is false when the call names no stored row, detector or field.
func SecretTargetFromContext(ctx context.Context) (SecretTarget, bool) {
	t, _ := ctx.Value(secretTargetKey{}).(SecretTarget)
	return t, t.GuardrailID != "" && t.Detector != "" && t.Field != ""
}
