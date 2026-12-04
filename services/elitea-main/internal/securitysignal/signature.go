package securitysignal

// Verification of the gateway's signed security signal messages (ADR-0058
// section 4 "Signing", story E1.3, issue #2344).
//
// The LLM gateway publishes its signals on NATS JetStream
// (gateway.security.signal.v1.*). It signs each message with its Ed25519
// key, and Main checks the signature on the exact received bytes before it
// decodes anything. The signed bytes are
//
//	key_id 0x0a subject 0x0a event_id 0x0a body
//
// where the event id is the Nats-Msg-Id header and the body is the message
// data as published. So a body cannot be moved to another subject or
// another event id, and the key id cannot be swapped. The framing is
// duplicated in the gateway module (internal/signalpub); the shared case
// file testdata/signed-frames.json pins it in both.
//
// What the signature is for: a party that can publish on the NATS subject
// but is not the gateway, for example another workload with a stolen NATS
// credential. What it is not for: a writer of the database. Reconcile
// builds signals from table rows, and by default Main, the scheduler and
// the gateway share one DSN.
//
// A message that is not signed, names a key id Main does not hold, or does
// not verify is refused: it must not be decoded or ingested. Each refusal
// is counted by reason, and a log line is written at most once per
// interval with the counts. No key byte, signature byte or body byte ever
// appears in a log line, an error or a metric label.
//
// The consumer that calls Verify is E1.8 (#2349).

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"log/slog"
	"regexp"
	"strings"
	"sync"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

// Message headers of a signed gateway signal.
const (
	// HeaderEventID is the JetStream message id, the signal's event id.
	HeaderEventID = "Nats-Msg-Id"
	// HeaderSignatureKeyID names the gateway key that signed.
	HeaderSignatureKeyID = "Elitea-Signature-Key-Id"
	// HeaderSignature is SignatureScheme, ":" and the standard padded
	// base64 of the 64-byte Ed25519 signature.
	HeaderSignature = "Elitea-Signature"
	// SignatureScheme is the only accepted scheme.
	SignatureScheme = "ed25519"
)

// Refusal reasons of a signed message: a closed set, the label of the
// refusal counter.
const (
	// SignatureUnsigned: the message has no signature or no key id.
	SignatureUnsigned = "unsigned"
	// SignatureMalformed: a header is repeated, the scheme is not
	// SignatureScheme, the signature is not base64 of 64 bytes, the key id
	// is not in the key id grammar, or the event id is missing or holds a
	// line break, so the signed bytes are not well defined.
	SignatureMalformed = "malformed"
	// SignatureUnknownKey: Main holds no gateway public key with that id.
	SignatureUnknownKey = "unknown_key"
	// SignatureBad: the signature does not verify (a changed byte in the
	// body, the subject, the event id or the key id, or another key).
	SignatureBad = "bad_signature"
	// SignatureKeyMissing: Main holds no gateway public key at all (the
	// file is missing or invalid), so no signed message can be accepted.
	SignatureKeyMissing = "key_missing"
)

// SignatureReasons is every refusal reason, in a fixed order.
var SignatureReasons = []string{SignatureUnsigned, SignatureMalformed, SignatureUnknownKey, SignatureBad, SignatureKeyMissing}

// GatewayPublicKey is one of the gateway's signing public keys.
type GatewayPublicKey struct {
	ID  string
	Key ed25519.PublicKey
}

// GatewayKeySource gives the gateway's signing public keys: both keys of a
// rotation. An error means none is held (keys.Set implements it).
type GatewayKeySource interface {
	GatewayVerifyKeys() ([]GatewayPublicKey, error)
}

// signatureKeyIDPattern is the key id grammar of the key files
// (keys.keyIDPattern): no line break, so the framing is unambiguous.
var signatureKeyIDPattern = regexp.MustCompile(`^[A-Za-z0-9._-]{1,32}$`)

// FrameSignedBytes is the byte string the gateway signs and Main verifies.
func FrameSignedBytes(keyID, subject, eventID string, body []byte) []byte {
	out := make([]byte, 0, len(keyID)+len(subject)+len(eventID)+3+len(body))
	out = append(out, keyID...)
	out = append(out, '\n')
	out = append(out, subject...)
	out = append(out, '\n')
	out = append(out, eventID...)
	out = append(out, '\n')
	return append(out, body...)
}

// SignatureError is a refusal. Reason is one of SignatureReasons; the
// message never quotes a header value, a key or the body.
type SignatureError struct{ Reason string }

func (e *SignatureError) Error() string {
	return "security signal message refused: " + e.Reason
}

// ErrSignatureRefused matches every SignatureError with errors.Is.
var ErrSignatureRefused = errors.New("security signal message refused")

// Is makes errors.Is(err, ErrSignatureRefused) true for every refusal.
func (e *SignatureError) Is(target error) bool { return target == ErrSignatureRefused }

// SignatureReason is the refusal reason of err, or "" when err is not a
// refusal.
func SignatureReason(err error) string {
	var se *SignatureError
	if errors.As(err, &se) {
		return se.Reason
	}
	return ""
}

// metricSignatureRefused counts refused gateway signal messages. The
// Prometheus exporter writes it as
// elitea_security_signal_signature_refused_total. The label reason is one
// of SignatureReasons. E0.11a (#2338) exports it with the other signal
// metrics.
const metricSignatureRefused = "elitea.security_signal.signature_refused"

// metricSignatureVerified counts gateway signal messages that verified,
// written as elitea_security_signal_signature_verified_total.
const metricSignatureVerified = "elitea.security_signal.signature_verified"

// defaultRefusalLogInterval is the least time between two refusal log
// lines.
const defaultRefusalLogInterval = time.Minute

// VerifierConfig builds a SignatureVerifier.
type VerifierConfig struct {
	// Keys is the gateway's public keys; nil refuses every message with
	// SignatureKeyMissing.
	Keys GatewayKeySource
	// Meter may be nil for the global meter.
	Meter metric.Meter
	// Logger may be nil for slog.Default.
	Logger *slog.Logger
	// LogInterval is the least time between two refusal log lines; zero
	// means one minute.
	LogInterval time.Duration
	// Now may be nil for time.Now.
	Now func() time.Time
}

// SignatureVerifier verifies signed gateway signal messages. It is safe
// for concurrent use and never panics on a message.
type SignatureVerifier struct {
	keys     GatewayKeySource
	refused  metric.Int64Counter
	verified metric.Int64Counter
	logger   *slog.Logger
	interval time.Duration
	now      func() time.Time

	mu      sync.Mutex
	counts  map[string]uint64 // since the start, by reason
	pending map[string]uint64 // since the last log line
	logged  time.Time
}

// NewSignatureVerifier builds a verifier.
func NewSignatureVerifier(cfg VerifierConfig) *SignatureVerifier {
	meter := cfg.Meter
	if meter == nil {
		meter = otel.Meter("elitea-main")
	}
	v := &SignatureVerifier{
		keys:     cfg.Keys,
		logger:   cfg.Logger,
		interval: cfg.LogInterval,
		now:      cfg.Now,
		counts:   map[string]uint64{},
		pending:  map[string]uint64{},
	}
	if v.logger == nil {
		v.logger = slog.Default()
	}
	if v.interval <= 0 {
		v.interval = defaultRefusalLogInterval
	}
	if v.now == nil {
		v.now = time.Now
	}
	// Counting is evidence, never a reason to accept or refuse a message.
	if c, err := meter.Int64Counter(metricSignatureRefused,
		metric.WithDescription("Gateway security signal messages refused before decode, by reason (unsigned, malformed, unknown_key, bad_signature, key_missing).")); err == nil {
		v.refused = c
	}
	if c, err := meter.Int64Counter(metricSignatureVerified,
		metric.WithDescription("Gateway security signal messages whose signature verified.")); err == nil {
		v.verified = c
	}
	return v
}

// Verify checks a received message: its subject, its headers (a
// nats.Header converts to this type) and its data exactly as received. It
// returns the id of the key that signed, or a *SignatureError; the caller
// must then not decode the body. Verify reads only the headers and the
// signed bytes: the body is never parsed.
func (v *SignatureVerifier) Verify(ctx context.Context, subject string, header map[string][]string, body []byte) (string, error) {
	keyID, err := v.verify(subject, header, body)
	if err != nil {
		v.refuse(ctx, SignatureReason(err))
		return "", err
	}
	if v.verified != nil {
		v.verified.Add(context.WithoutCancel(ctx), 1)
	}
	// A burst that ended inside the interval is written by the next message
	// after it, even a good one.
	v.FlushRefusalLog()
	return keyID, nil
}

func (v *SignatureVerifier) verify(subject string, header map[string][]string, body []byte) (string, error) {
	keyIDs, sigs, eventIDs := header[HeaderSignatureKeyID], header[HeaderSignature], header[HeaderEventID]
	if len(keyIDs) == 0 || len(sigs) == 0 || keyIDs[0] == "" || sigs[0] == "" {
		return "", &SignatureError{Reason: SignatureUnsigned}
	}
	if len(keyIDs) > 1 || len(sigs) > 1 || len(eventIDs) != 1 {
		return "", &SignatureError{Reason: SignatureMalformed}
	}
	keyID, eventID := keyIDs[0], eventIDs[0]
	if !signatureKeyIDPattern.MatchString(keyID) || eventID == "" || strings.ContainsAny(eventID, "\r\n") || strings.ContainsAny(subject, "\r\n") {
		return "", &SignatureError{Reason: SignatureMalformed}
	}
	scheme, encoded, ok := strings.Cut(sigs[0], ":")
	if !ok || scheme != SignatureScheme {
		return "", &SignatureError{Reason: SignatureMalformed}
	}
	sig, err := base64.StdEncoding.Strict().DecodeString(encoded)
	if err != nil || len(sig) != ed25519.SignatureSize {
		return "", &SignatureError{Reason: SignatureMalformed}
	}
	if v.keys == nil {
		return "", &SignatureError{Reason: SignatureKeyMissing}
	}
	held, err := v.keys.GatewayVerifyKeys()
	if err != nil || len(held) == 0 {
		return "", &SignatureError{Reason: SignatureKeyMissing}
	}
	// The key id selects the key; an unknown id is refused, never tried
	// against every key held.
	for _, k := range held {
		if k.ID != keyID {
			continue
		}
		if len(k.Key) != ed25519.PublicKeySize || !ed25519.Verify(k.Key, FrameSignedBytes(keyID, subject, eventID, body), sig) {
			return "", &SignatureError{Reason: SignatureBad}
		}
		return keyID, nil
	}
	return "", &SignatureError{Reason: SignatureUnknownKey}
}

// KeysHeld reports whether Main holds at least one gateway public key: when
// it holds none every message is refused with SignatureKeyMissing, so the
// drain pauses instead of terminating them (E1.8, #2349).
func (v *SignatureVerifier) KeysHeld() bool {
	if v == nil || v.keys == nil {
		return false
	}
	held, err := v.keys.GatewayVerifyKeys()
	return err == nil && len(held) > 0
}

// refuse counts a refusal and writes the log line when one is due.
func (v *SignatureVerifier) refuse(ctx context.Context, reason string) {
	if v.refused != nil {
		v.refused.Add(context.WithoutCancel(ctx), 1, metric.WithAttributes(attribute.String("reason", reason)))
	}
	v.mu.Lock()
	v.counts[reason]++
	v.pending[reason]++
	v.mu.Unlock()
	v.FlushRefusalLog()
}

// FlushRefusalLog writes the refusal log line when refusals are pending and
// the last line is at least the interval old: the counts by reason since
// the last line, never a header value or the body. Verify calls it on every
// message; a consumer may also call it on its idle tick (E1.8, #2349), so
// the counts of a burst that ended inside the interval are not held back.
// The refusal counter is the complete record either way.
func (v *SignatureVerifier) FlushRefusalLog() {
	v.mu.Lock()
	now := v.now()
	if len(v.pending) == 0 || (!v.logged.IsZero() && now.Sub(v.logged) < v.interval) {
		v.mu.Unlock()
		return
	}
	attrs := make([]any, 0, 2*len(SignatureReasons))
	for _, r := range SignatureReasons {
		if n := v.pending[r]; n > 0 {
			attrs = append(attrs, r, n)
		}
	}
	clear(v.pending)
	v.logged = now
	v.mu.Unlock()
	v.logger.Warn("gateway security signal messages refused before decode (counts by reason since the last line)", attrs...)
}

// RefusedCounts is the number of refusals by reason since the verifier was
// built.
func (v *SignatureVerifier) RefusedCounts() map[string]uint64 {
	v.mu.Lock()
	defer v.mu.Unlock()
	out := make(map[string]uint64, len(v.counts))
	for r, n := range v.counts {
		out[r] = n
	}
	return out
}
