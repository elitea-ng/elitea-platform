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
// values of every sealed secret the sink's auth mode sends. The webhook's
// static_header modes (E4.4) read the sealed static_headers through the
// StaticHeaderSource seam of auth.go, and are checked at save with
// CheckStaticHeaders, as an operator's headers file is at start. A later
// story that adds a secret kind adds its values there.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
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

// parseStaticHeaders reads the static_headers secret: a JSON object of one
// to four header names to values, checked as the webhook checks them before
// every request (CheckStaticHeaders). Errors name the header by position,
// never a value.
func parseStaticHeaders(raw []byte) ([]StaticHeader, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	var m map[string]string
	if err := dec.Decode(&m); err != nil || dec.More() {
		return nil, fmt.Errorf("%s must be one JSON object of header names to string values", SecretStaticHeaders)
	}
	headers := StaticHeadersFromMap(m)
	if err := CheckStaticHeaders(headers); err != nil {
		return nil, fmt.Errorf("%s: %w", SecretStaticHeaders, err)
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
	case SecretStaticHeaders:
		if _, err := parseStaticHeaders(plaintext); err != nil {
			return err
		}
	case SecretHECToken:
		if _, err := parseHECToken(plaintext); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
	case SecretOAuthClientSecret:
		if _, err := parseOAuthClientSecret(plaintext); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
	case SecretOAuthClientKey:
		if _, err := parseClientKey(plaintext); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
	case SecretClientKey:
		if _, err := parseTLSClientKey(plaintext); err != nil {
			return fmt.Errorf("%s: %w", name, err)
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

// sinkCredentials answers the credential values a sink of typ with
// authMode sends with, from its sealed secrets: what an allowlist entry's
// fingerprints pin. Only the secrets the mode reads count, so a value the
// sink holds but never sends cannot satisfy a pin. The pseudonym key is
// never a credential: it never leaves.
func sinkCredentials(def SinkDefinition, secrets map[string][]byte) [][]byte {
	var out [][]byte
	switch def.Type {
	case SinkTypeWebhook:
		if def.AuthMode == AuthModeOAuth2 {
			return oauth2SinkCredentials(optionString(def.Options, OptionOAuth2ClientAuth), secrets)
		}
		reads := webhookAuthSealedSecrets[def.AuthMode]
		if slices.Contains(reads, SecretStaticHeaders) {
			if headers, err := parseStaticHeaders(secrets[SecretStaticHeaders]); err == nil {
				out = append(out, staticHeaderCredentials(headers)...)
			}
		}
		if slices.Contains(reads, SecretHECToken) {
			if token, err := parseHECToken(secrets[SecretHECToken]); err == nil {
				out = append(out, []byte(token.Reveal()))
			}
		}
		if slices.Contains(reads, SecretHMACKeys) {
			if signing, err := ParseKeyFile(secrets[SecretHMACKeys]); err == nil {
				for _, k := range signing {
					out = append(out, k.Secret)
				}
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
	for _, name := range requiredSealedSecretNames(def) {
		if len(secrets[name]) == 0 {
			return builtSink{}, fmt.Errorf("sink %q: the secret %s is not set", def.Name, name)
		}
	}
	own, err := sealedPseudonymKeys(def.Name, secrets[SecretPseudonymKey])
	if err != nil {
		return builtSink{}, fmt.Errorf("sink %q: %w", def.Name, err)
	}
	credentials := cloneAll(sinkCredentials(def, secrets))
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
		built, err = f.newSealedWebhook(def, secrets)
	case SinkTypeSyslog:
		var cert func(context.Context) (ClientKey, error)
		if cert, err = sealedClientCert(secrets[SecretClientKey]); err == nil {
			built, err = f.newSyslogSink(def, cert)
		}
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

// newSealedWebhook builds an administrator webhook from the sealed secrets
// its auth mode reads, through the authenticators of auth.go. The values
// are copied out of secrets (the caller clears them): a changed secret
// bumps the record's version, so the sink is rebuilt with the new values.
func (f *SinkFactory) newSealedWebhook(def SinkDefinition, secrets map[string][]byte) (builtSink, error) {
	var creds WebhookCredentials
	for _, name := range webhookAuthSealedSecrets[def.AuthMode] {
		switch name {
		case SecretHMACKeys:
			signing, err := ParseKeyFile(secrets[SecretHMACKeys])
			if err != nil {
				return builtSink{}, fmt.Errorf("sink %q: %s: %w", def.Name, SecretHMACKeys, err)
			}
			for i := range signing {
				signing[i].Secret = bytes.Clone(signing[i].Secret)
			}
			creds.Keys = func() ([]SigningKey, error) { return signing, nil }
		case SecretStaticHeaders:
			headers, err := parseStaticHeaders(secrets[SecretStaticHeaders])
			if err != nil {
				return builtSink{}, fmt.Errorf("sink %q: %w", def.Name, err)
			}
			creds.Headers = FixedStaticHeaders(headers)
		case SecretHECToken:
			token, err := parseHECToken(secrets[SecretHECToken])
			if err != nil {
				return builtSink{}, fmt.Errorf("sink %q: %s: %w", def.Name, SecretHECToken, err)
			}
			creds.HECToken = FixedHECToken(token)
		}
	}
	client, err := guardedClient(optionStrings(def.Options, OptionEgressAllowlist))
	if err != nil {
		return builtSink{}, fmt.Errorf("sink %q: options.%s: %w", def.Name, OptionEgressAllowlist, err)
	}
	if def.AuthMode == AuthModeOAuth2 {
		oauth, err := sealedOAuth2Config(def, secrets, client)
		if err != nil {
			return builtSink{}, err
		}
		creds.OAuth2 = oauth
	}
	authenticators, err := WebhookAuthenticators(def.AuthMode, creds)
	if err != nil {
		return builtSink{}, fmt.Errorf("sink %q: %w", def.Name, err)
	}
	cfg, err := webhookConfigOf(def, creds, authenticators, client)
	if err != nil {
		return builtSink{}, err
	}
	sink, err := NewWebhookSink(cfg)
	if err != nil {
		return builtSink{}, err
	}
	return builtSink{sink: named(sink, def.Name)}, nil
}

// sealedOAuth2Config is the OAuth2 configuration of an administrator
// sink: its options and its sealed client secret or key. The values are
// parsed (copied) out of secrets, which the caller clears.
func sealedOAuth2Config(def SinkDefinition, secrets map[string][]byte, client *http.Client) (*OAuth2Config, error) {
	opts, err := oauth2Options(def.Options)
	if err != nil {
		return nil, fmt.Errorf("sink %q: %w", def.Name, err)
	}
	cfg := &OAuth2Config{Options: opts, Client: client}
	switch opts.ClientAuth {
	case OAuth2ClientSecret:
		secret, err := parseOAuthClientSecret(secrets[SecretOAuthClientSecret])
		if err != nil {
			return nil, fmt.Errorf("sink %q: %s: %w", def.Name, SecretOAuthClientSecret, err)
		}
		cfg.Credentials.Secret = func(context.Context) (SecretValue, error) { return secret, nil }
	case OAuth2ClientAssertionCert:
		key, err := parseClientKey(secrets[SecretOAuthClientKey])
		if err != nil {
			return nil, fmt.Errorf("sink %q: %s: %w", def.Name, SecretOAuthClientKey, err)
		}
		cfg.Credentials.Key = func(context.Context) (ClientKey, error) { return key, nil }
	}
	return cfg, nil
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
