package keys

import (
	"context"
	"crypto/ed25519"
	"log/slog"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

// sinkNamePattern is an operator sink name: a DNS label, as the Secret of
// the sink's key is named after it (E0.14b), so it is also a safe file name.
var sinkNamePattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// Config builds a Set.
type Config struct {
	// Lookup reads the environment; nil means no variable is set.
	Lookup func(string) (string, bool)
	// Now is the reload clock; nil means time.Now.
	Now func() time.Time
	// Logger may be nil for slog.Default.
	Logger *slog.Logger
	// Meter may be nil for the global meter.
	Meter metric.Meter
	// QuietMissing logs a missing or invalid key at debug instead of warn:
	// a one-shot operator command on an install without keys is then not
	// read as a failure. The server leaves it false.
	QuietMissing bool
}

// Set is Main's security signal keys. It implements securitysignal.KeySource
// (the deployment HMAC key) and PseudonymKeySource, and gives the signing
// key's Signer and the gateway's public keys. Every method is safe for
// concurrent use. The accessors return the keys as last read and never
// touch the file system; Refresh and KeyPosture read the files again.
type Set struct {
	hmac     *fileSource[SymmetricKey]
	signing  *fileSource[PrivateKey]
	gateway  *fileSource[PublicKey]
	sinks    map[string]*fileSource[SymmetricKey]
	sinkList []string
	// badSinkNames are listed names that are not sink names; together they
	// have one posture entry.
	badSinkNames []string
}

// Load reads Main's key files named by the environment. It never fails and
// never panics: a missing or invalid key is a posture entry, its feature is
// off, and Main keeps serving (ADR-0058 "Key bootstrap").
func Load(cfg Config) *Set {
	lookup := cfg.Lookup
	if lookup == nil {
		lookup = func(string) (string, bool) { return "", false }
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	meter := cfg.Meter
	if meter == nil {
		meter = otel.Meter("elitea-main")
	}
	env := func(name string) string {
		v, _ := lookup(name)
		return strings.TrimSpace(v)
	}
	r := newReporter(cfg.Logger, meter)
	if cfg.QuietMissing {
		r.missingLevel = slog.LevelDebug
	}
	s := &Set{sinks: map[string]*fileSource[SymmetricKey]{}}
	s.hmac = newFileSource(KindDeploymentHMAC, "", env(HMACKeyFileEnv), ParseSymmetric, symmetricIDs, cfg.Now, r.changed)
	s.signing = newFileSource(KindSigning, "", env(SigningKeyFileEnv), ParsePrivate, privateIDs, cfg.Now, r.changed)
	s.gateway = newFileSource(KindGatewaySigning, "", env(GatewayPublicKeysFileEnv), ParsePublic, publicIDs, cfg.Now, r.changed)
	dir := env(SinkKeysDirEnv)
	for _, name := range strings.Split(env(SinkNamesEnv), ",") {
		name = strings.TrimSpace(name)
		if name == "" || s.sinks[name] != nil || slices.Contains(s.badSinkNames, name) {
			continue
		}
		if !sinkNamePattern.MatchString(name) {
			if len(s.badSinkNames) == 0 {
				r.changed(Entry{}, badSinkEntry())
			}
			s.badSinkNames = append(s.badSinkNames, name)
			continue
		}
		path := ""
		if dir != "" {
			path = filepath.Join(dir, name+".json")
		}
		s.sinks[name] = newFileSource(KindSinkPseudonym, name, path, ParseSymmetric, symmetricIDs, cfg.Now, r.changed)
		s.sinkList = append(s.sinkList, name)
	}
	slices.Sort(s.sinkList)
	r.observe(s)
	return s
}

// badSinkEntry is the posture of a listed sink name that is not a sink
// name: the name itself is not echoed (it is operator input of any shape).
func badSinkEntry() Entry {
	return Entry{Kind: KindSinkPseudonym, Sink: InvalidSinkName, State: StateInvalid, Reason: ReasonBadSinkName}
}

// InvalidSinkName is the sink of the one posture entry (and metric label)
// of the listed names that are not sink names. It is not a DNS label, so
// no real sink can have it.
const InvalidSinkName = "invalid_name"

// ReasonBadSinkName: a name in SinkNamesEnv is not a DNS label.
const ReasonBadSinkName = "bad_sink_name"

// DigestKeys implements securitysignal.KeySource: the deployment HMAC key.
//
// Losing this key loses the joins, not the data: signals already stored
// keep their digests and their chain; new signals cannot be grouped with
// them, and while it is missing no signal is stored (the ingester raises
// platform.signal_dropped for the loss).
func (s *Set) DigestKeys() ([]securitysignal.DigestKey, error) {
	keys, err := s.hmac.get()
	if err != nil {
		return nil, err
	}
	out := make([]securitysignal.DigestKey, len(keys))
	for n, k := range keys {
		out[n] = securitysignal.DigestKey{ID: k.ID, Secret: k.Secret, Created: k.Created}
	}
	return out, nil
}

// PseudonymKeySource gives the pseudonym keys of an operator sink (E0.9a).
type PseudonymKeySource interface {
	PseudonymKeys(sink string) ([]SymmetricKey, error)
}

// PseudonymKeys returns the pseudonym keys of an operator sink. A sink that
// is not listed in SinkNamesEnv, or whose key is missing or invalid, gets
// ErrKeyMissing: a pseudonymous sink then sends nothing (E0.9a).
//
// Losing a sink's key loses the joins, not the data: the sink's receiver
// cannot join pseudonyms made before and after.
func (s *Set) PseudonymKeys(sink string) ([]SymmetricKey, error) {
	src := s.sinks[sink]
	if src == nil {
		return nil, &missingError{kind: KindSinkPseudonym, sink: "unlisted"}
	}
	return src.get()
}

// GatewayPublicKeys returns the gateway's signing public keys; both keys of
// a rotation verify. ErrKeyMissing: signals signed by the gateway cannot be
// verified, so they are not accepted.
func (s *Set) GatewayPublicKeys() ([]PublicKey, error) {
	return s.gateway.get()
}

// GatewayVerifyKeys implements securitysignal.GatewayKeySource: the
// gateway's signing public keys for the signal message verifier (E1.3,
// #2344). The key id of a message selects one of them.
func (s *Set) GatewayVerifyKeys() ([]securitysignal.GatewayPublicKey, error) {
	keys, err := s.gateway.get()
	if err != nil {
		return nil, err
	}
	out := make([]securitysignal.GatewayPublicKey, len(keys))
	for n, k := range keys {
		out[n] = securitysignal.GatewayPublicKey{ID: k.ID, Key: k.Key}
	}
	return out, nil
}

var _ securitysignal.GatewayKeySource = (*Set)(nil)

// Signer is the checkpoint, epoch link and reference signer.
func (s *Set) Signer() Signer { return &fileSigner{src: s.signing} }

// SignEpochLink implements securitysignal.LinkSigner: the newest signing
// key signs the bytes message builds for its key id (the key id is part of
// the signed bytes). ErrKeyMissing: the link is written unsigned.
func (s *Set) SignEpochLink(message func(keyID string) []byte) (securitysignal.LinkSignature, error) {
	if s == nil || s.signing == nil {
		return securitysignal.LinkSignature{}, ErrKeyMissing
	}
	keys, err := s.signing.get()
	if err != nil {
		return securitysignal.LinkSignature{}, err
	}
	if len(keys) == 0 {
		return securitysignal.LinkSignature{}, ErrKeyMissing
	}
	k := keys[newest(keys, func(k PrivateKey) time.Time { return k.Created })]
	if len(k.Key) != ed25519.PrivateKeySize {
		return securitysignal.LinkSignature{}, ErrKeyMissing
	}
	return securitysignal.LinkSignature{KeyID: k.ID, Bytes: ed25519.Sign(k.Key, message(k.ID))}, nil
}

// EpochLinkPublicKeys implements securitysignal.LinkKeySource: the public
// keys of every signing key held (both during a rotation).
func (s *Set) EpochLinkPublicKeys() ([]securitysignal.LinkPublicKey, error) {
	if s == nil || s.signing == nil {
		return nil, ErrKeyMissing
	}
	keys, err := s.Signer().PublicKeys()
	if err != nil {
		return nil, err
	}
	out := make([]securitysignal.LinkPublicKey, len(keys))
	for n, k := range keys {
		out[n] = securitysignal.LinkPublicKey{ID: k.ID, Key: k.Key}
	}
	return out, nil
}

// SignReference implements securitysignal.ReferenceSigner (ADR-0058
// E7.1a): the newest signing key signs the reference payload built for its
// key id. ErrKeyMissing: no reference is minted.
func (s *Set) SignReference(message func(keyID string) []byte) (securitysignal.LinkSignature, error) {
	return s.SignEpochLink(message)
}

// ReferencePublicKeys implements securitysignal.ReferenceKeySource: the
// public keys of every signing key held, so a reference minted before a
// rotation still verifies.
func (s *Set) ReferencePublicKeys() ([]securitysignal.LinkPublicKey, error) {
	return s.EpochLinkPublicKeys()
}

var (
	_ securitysignal.LinkSigner         = (*Set)(nil)
	_ securitysignal.LinkKeySource      = (*Set)(nil)
	_ securitysignal.ReferenceSigner    = (*Set)(nil)
	_ securitysignal.ReferenceKeySource = (*Set)(nil)
	// The router signs the signal detail's evidence reference with the
	// same set it verifies with (ADR-0058 E5.4b).
	_ securitysignal.ReferenceSigner = (*Set)(nil)
)

// Refresh reads every key file that is due again (ReloadInterval). The
// accessors never read a file; the server calls Refresh on a timer.
func (s *Set) Refresh() { _ = s.KeyPosture() }

// KeyPosture returns one entry for each of Main's keys, in a fixed order:
// the deployment HMAC key, the signing key, the gateway public keys, then
// each listed sink by name. A file due for a read is read again first. The
// console card (E5.3) and the posture route consume it.
func (s *Set) KeyPosture() []Entry {
	out := []Entry{s.hmac.posture(), s.signing.posture(), s.gateway.posture()}
	for _, name := range s.sinkList {
		out = append(out, s.sinks[name].posture())
	}
	if len(s.badSinkNames) > 0 {
		out = append(out, badSinkEntry())
	}
	return out
}

func (s *Set) snapshot() []Entry {
	out := []Entry{s.hmac.snapshot(), s.signing.snapshot(), s.gateway.snapshot()}
	for _, name := range s.sinkList {
		out = append(out, s.sinks[name].snapshot())
	}
	if len(s.badSinkNames) > 0 {
		out = append(out, badSinkEntry())
	}
	return out
}

func symmetricIDs(keys []SymmetricKey) []string {
	return idsOf(keys, func(k SymmetricKey) (string, time.Time) { return k.ID, k.Created })
}

func privateIDs(keys []PrivateKey) []string {
	return idsOf(keys, func(k PrivateKey) (string, time.Time) { return k.ID, k.Created })
}

func publicIDs(keys []PublicKey) []string {
	return idsOf(keys, func(k PublicKey) (string, time.Time) { return k.ID, k.Created })
}

// idsOf lists the key ids, newest (the one that signs) first.
func idsOf[T any](keys []T, of func(T) (string, time.Time)) []string {
	sorted := slices.Clone(keys)
	slices.SortFunc(sorted, func(a, b T) int {
		_, ca := of(a)
		_, cb := of(b)
		return cb.Compare(ca)
	})
	out := make([]string, len(sorted))
	for n, k := range sorted {
		out[n], _ = of(k)
	}
	return out
}

// Metric names. The Prometheus exporter writes them as
// elitea_security_signal_key_state_changes_total,
// elitea_security_signal_key_state and
// elitea_security_signal_key_reload_failed. Labels are bounded: key is a Kind, sink
// an operator sink name from SinkNamesEnv (empty for the other kinds), state
// a State.
const (
	metricKeyStateChanges = "elitea.security_signal.key_state_changes"
	metricKeyState        = "elitea.security_signal.key_state"
	// metricKeyReloadFailed is 1 while a key is served from its last good
	// read because the file could not be read or parsed again (a bad
	// rotation edit, a vanished mount), else 0. key_state stays 1 then: the
	// key works, but the next start would come up without it.
	metricKeyReloadFailed = "elitea.security_signal.key_reload_failed"
)

// reporter writes the log line and the counter of each change of a key's
// state.
type reporter struct {
	logger       *slog.Logger
	meter        metric.Meter
	changes      metric.Int64Counter
	missingLevel slog.Level
}

func newReporter(logger *slog.Logger, meter metric.Meter) *reporter {
	r := &reporter{logger: logger, meter: meter, missingLevel: slog.LevelWarn}
	if c, err := meter.Int64Counter(metricKeyStateChanges,
		metric.WithDescription("Changes of a security signal key's state (present, missing, invalid), by key kind and sink.")); err == nil {
		r.changes = c
	}
	return r
}

// changed logs a state change once, with the kind, sink, state, reason and
// key ids: never a path or a key byte.
func (r *reporter) changed(_, next Entry) {
	ctx := context.Background()
	if r.changes != nil {
		r.changes.Add(ctx, 1, metric.WithAttributes(
			attribute.String("key", string(next.Kind)), attribute.String("sink", next.Sink), attribute.String("state", string(next.State))))
	}
	attrs := []any{"key", string(next.Kind), "state", string(next.State)}
	if next.Sink != "" {
		attrs = append(attrs, "sink", next.Sink)
	}
	if next.Reason != "" {
		attrs = append(attrs, "reason", next.Reason)
	}
	if len(next.KeyIDs) > 0 {
		attrs = append(attrs, "key_ids", next.KeyIDs)
	}
	if next.detail != "" {
		attrs = append(attrs, "detail", next.detail)
	}
	switch {
	case next.State != StatePresent:
		r.logger.Log(ctx, r.missingLevel, "security signal key is not available; the feature that needs it is off", attrs...)
	case next.Reason != "":
		r.logger.Warn("security signal key file could not be read again; the last good keys are kept", attrs...)
	default:
		r.logger.Info("security signal key loaded", attrs...)
	}
}

// observe registers the state gauge: 1 present, 0 missing, -1 invalid (the
// encoding the gateway's gateway_signal_key_state uses, E0.14d).
func (r *reporter) observe(s *Set) {
	_, _ = r.meter.Int64ObservableGauge(metricKeyState,
		metric.WithDescription("State of each security signal key: 1 present, 0 missing, -1 invalid; by key kind and sink."),
		metric.WithInt64Callback(func(_ context.Context, o metric.Int64Observer) error {
			for _, e := range s.snapshot() {
				v := int64(0)
				switch e.State {
				case StatePresent:
					v = 1
				case StateInvalid:
					v = -1
				}
				o.Observe(v, metric.WithAttributes(attribute.String("key", string(e.Kind)), attribute.String("sink", e.Sink)))
			}
			return nil
		}))
	_, _ = r.meter.Int64ObservableGauge(metricKeyReloadFailed,
		metric.WithDescription("1 while a security signal key is served from its last good read because its file could not be read again, else 0; by key kind and sink."),
		metric.WithInt64Callback(func(_ context.Context, o metric.Int64Observer) error {
			for _, e := range s.snapshot() {
				v := int64(0)
				if e.Reason == ReasonReloadFailed {
					v = 1
				}
				o.Observe(v, metric.WithAttributes(attribute.String("key", string(e.Kind)), attribute.String("sink", e.Sink)))
			}
			return nil
		}))
}
