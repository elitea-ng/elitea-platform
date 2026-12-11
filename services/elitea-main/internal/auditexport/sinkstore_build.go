package auditexport

// The build of an administrator sink from its record and its sealed secrets
// (ADR-0058 section 6, story E4.3a, issue 2390).
//
// An operator record reads its secrets from mounted files (buildRaw). An
// administrator record reads them from audit_export_sink_secrets through
// the factory's SinkSecretOpener, and:
//
//   - dials through the audit export egress guard, so its target, already
//     checked against the operator allowlist by host, is checked again on
//     every resolved address;
//   - hands its credential values to the factory (builtSink.credentials),
//     so a target that pins credential fingerprints admits its sends
//     (TargetCheckedSink); without them such a target refuses them;
//   - takes its pseudonym keys from its own sealed pseudonym_key, never from
//     the operator key files.
//
// The delivery of the credentials is generic: sinkCredentials answers the
// values of every sealed secret a type authenticates with. A later story
// that adds a secret kind (static_headers, E4.4) adds its values there.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"golang.org/x/net/http/httpguts"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/keys"
)

// maxOTLPHeaders bounds the headers of an administrator OTLP sink.
const maxOTLPHeaders = 32

// parseOTLPHeaders reads the otlp_headers secret: a JSON object of header
// names to values. Errors name the field, never a value.
func parseOTLPHeaders(raw []byte) (map[string]string, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	var headers map[string]string
	if err := dec.Decode(&headers); err != nil || dec.More() {
		return nil, fmt.Errorf("%s must be one JSON object of header names to string values", SecretOTLPHeaders)
	}
	if len(headers) == 0 || len(headers) > maxOTLPHeaders {
		return nil, fmt.Errorf("%s must hold 1 to %d headers", SecretOTLPHeaders, maxOTLPHeaders)
	}
	for name, value := range headers {
		if !httpguts.ValidHeaderFieldName(name) || !httpguts.ValidHeaderFieldValue(value) || value == "" {
			return nil, fmt.Errorf("%s holds a header whose name or value is not valid", SecretOTLPHeaders)
		}
	}
	return headers, nil
}

// parseSealedSecret validates one sealed secret's plaintext for its name.
func parseSealedSecret(name string, plaintext []byte) error {
	switch name {
	case SecretHMACKeys:
		if _, err := ParseKeyFile(plaintext); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
	case SecretOTLPHeaders:
		if _, err := parseOTLPHeaders(plaintext); err != nil {
			return err
		}
	case SecretPseudonymKey:
		if _, err := keys.ParseSymmetric(plaintext); err != nil {
			return fmt.Errorf("%s is not a pseudonym key document", name)
		}
	default:
		return fmt.Errorf("%s is not a secret this release stores", name)
	}
	return nil
}

// sinkCredentials answers the credential values a sink of typ sends with,
// from its sealed secrets: what an allowlist entry's fingerprints pin. The
// pseudonym key is never a credential: it never leaves.
func sinkCredentials(typ string, secrets map[string][]byte) [][]byte {
	var out [][]byte
	switch typ {
	case SinkTypeWebhook:
		if signing, err := ParseKeyFile(secrets[SecretHMACKeys]); err == nil {
			for _, k := range signing {
				out = append(out, k.Secret)
			}
		}
	case SinkTypeOTLP:
		if headers, err := parseOTLPHeaders(secrets[SecretOTLPHeaders]); err == nil {
			names := make([]string, 0, len(headers))
			for name := range headers {
				names = append(names, name)
			}
			slices.Sort(names)
			for _, name := range names {
				out = append(out, []byte(headers[name]))
			}
		}
	}
	return out
}

// buildSealed builds an administrator record from its sealed secrets.
func (f *SinkFactory) buildSealed(ctx context.Context, record StoredSink) (builtSink, error) {
	def := record.Definition()
	if err := checkDefinitionFor(record.Origin, &def); err != nil {
		return builtSink{}, err
	}
	if f.Secrets == nil {
		return builtSink{}, fmt.Errorf("sink %q: %w", def.Name, ErrSinkSecretKeyUnavailable)
	}
	secrets, err := f.Secrets.OpenSinkSecrets(ctx, record.ID)
	if err != nil {
		return builtSink{}, fmt.Errorf("sink %q: %w", def.Name, err)
	}
	defer clearSecrets(secrets)
	for _, name := range requiredSealedSecretNames(def.Type) {
		if len(secrets[name]) == 0 {
			return builtSink{}, fmt.Errorf("sink %q: the secret %s is not set", def.Name, name)
		}
	}
	own, err := sealedPseudonymKeys(def.Name, secrets[SecretPseudonymKey])
	if err != nil {
		return builtSink{}, fmt.Errorf("sink %q: %w", def.Name, err)
	}
	credentials := cloneAll(sinkCredentials(def.Type, secrets))
	var built builtSink
	switch def.Type {
	case SinkTypeOTLP:
		var headers map[string]string
		if raw := secrets[SecretOTLPHeaders]; len(raw) > 0 {
			if headers, err = parseOTLPHeaders(raw); err != nil {
				return builtSink{}, fmt.Errorf("sink %q: %w", def.Name, err)
			}
		}
		built, err = f.newOTLPSink(ctx, def, headers, true)
	case SinkTypeWebhook:
		built, err = f.newSealedWebhook(def, secrets[SecretHMACKeys])
	default:
		err = fmt.Errorf("sink type %q has no builder", def.Type)
	}
	if err != nil {
		return builtSink{}, err
	}
	built.credentials = credentials
	built.pseudonymKeys = own
	return built, nil
}

func (f *SinkFactory) newSealedWebhook(def SinkDefinition, keyDocument []byte) (builtSink, error) {
	signing, err := ParseKeyFile(keyDocument)
	if err != nil {
		return builtSink{}, fmt.Errorf("sink %q: %s: %w", def.Name, SecretHMACKeys, err)
	}
	client, err := guardedClient(optionStrings(def.Options, OptionEgressAllowlist))
	if err != nil {
		return builtSink{}, fmt.Errorf("sink %q: options.%s: %w", def.Name, OptionEgressAllowlist, err)
	}
	sink, err := NewWebhookSink(WebhookConfig{URL: def.Target, Keys: func() ([]SigningKey, error) { return signing, nil }, Client: client, BatchSize: 100})
	if err != nil {
		return builtSink{}, err
	}
	return builtSink{sink: named(sink, def.Name)}, nil
}

func cloneAll(in [][]byte) [][]byte {
	out := make([][]byte, len(in))
	for i, b := range in {
		out[i] = bytes.Clone(b)
	}
	return out
}

// sealedKeySource is an administrator sink's own pseudonym keys. With no
// sealed key a pseudonymous sink sends nothing (ErrPseudonymKeyUnavailable).
type sealedKeySource struct {
	sink string
	keys []keys.SymmetricKey
}

// PseudonymKeys implements PseudonymKeySource.
func (s sealedKeySource) PseudonymKeys(sink string) ([]keys.SymmetricKey, error) {
	if sink != s.sink || len(s.keys) == 0 {
		return nil, ErrPseudonymKeyUnavailable
	}
	return s.keys, nil
}

func sealedPseudonymKeys(sink string, document []byte) (PseudonymKeySource, error) {
	if len(document) == 0 {
		return sealedKeySource{sink: sink}, nil
	}
	parsed, err := keys.ParseSymmetric(document)
	if err != nil {
		return nil, fmt.Errorf("the sealed %s is not a pseudonym key document", SecretPseudonymKey)
	}
	for i := range parsed {
		parsed[i].Secret = bytes.Clone(parsed[i].Secret)
	}
	return sealedKeySource{sink: sink, keys: parsed}, nil
}

// SealedPseudonymKeyStore is the PseudonymKeyStore of the identity
// service. An administrator sink's keys are sealed in its record: a
// rotation generates a new key, stores it beside the key in effect (a key
// document holds two) and answers its id, which RotatePseudonymKey pins. An
// operator sink is left to Operator (its mounted key file, E0.14a).
type SealedPseudonymKeyStore struct {
	Sealer   *SinkSecretSealer
	Operator PseudonymKeyStore
	// Now is the clock of the new key (tests).
	Now func() time.Time
}

// NextKey implements PseudonymKeyStore.
func (s SealedPseudonymKeyStore) NextKey(ctx context.Context, tx pgx.Tx, sink SinkRecord) (string, error) {
	if sink.Origin == SinkOriginOperator {
		if s.Operator == nil {
			return "", fmt.Errorf("sink %s: %w", sink.Name, ErrPseudonymKeyUnavailable)
		}
		return s.Operator.NextKey(ctx, tx, sink)
	}
	secrets, err := s.Sealer.openSinkSecrets(ctx, tx, sink.ID)
	if err != nil {
		if errors.Is(err, ErrSinkSecretKeyUnavailable) {
			return "", fmt.Errorf("sink %s: %w", sink.Name, ErrPseudonymKeyUnavailable)
		}
		return "", err
	}
	defer clearSecrets(secrets)
	var held []keys.SymmetricKey
	if document := secrets[SecretPseudonymKey]; len(document) > 0 {
		if held, err = keys.ParseSymmetric(document); err != nil {
			return "", fmt.Errorf("sink %s: %w", sink.Name, ErrPseudonymKeyUnavailable)
		}
	}
	now := time.Now()
	if s.Now != nil {
		now = s.Now()
	}
	return rotateSealedPseudonymKey(ctx, tx, s.Sealer, sink, held, now)
}

// isReservedSinkName reports whether an administrator may not take name:
// the two environment sinks, the decode label, and the operator's own.
func isReservedSinkName(name string, operator []string) bool {
	if slices.Contains(EnvironmentSinkNames, name) || name == DecodeSinkName {
		return true
	}
	return slices.ContainsFunc(operator, func(o string) bool { return strings.EqualFold(o, name) })
}
