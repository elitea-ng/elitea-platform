package auditexport

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Webhook headers.
const (
	// HeaderSignature is "t=<unix seconds>,v1=<hex HMAC-SHA256>". The HMAC is
	// over the ASCII timestamp, a dot and the exact request body bytes, under
	// the key named by HeaderKeyID. Verify it before decoding the body, and
	// reject a timestamp more than five minutes from your clock.
	HeaderSignature = "X-Elitea-Signature"
	// HeaderKeyID names the signing key, so a receiver that holds two keys
	// during a rotation picks the right one.
	HeaderKeyID = "X-Elitea-Key-Id"
	// HeaderDelivery is the batch id: stable across retries of one batch.
	HeaderDelivery = "X-Elitea-Delivery"
	// HeaderSchema is the envelope version of the batch.
	HeaderSchema = "X-Elitea-Schema"
)

// SigningKey is one webhook HMAC key.
type SigningKey struct {
	ID      string
	Secret  []byte
	Created time.Time
}

// KeySource returns the current keys. The webhook calls it for every
// delivery, so a rotated key file is picked up without a restart.
type KeySource func() ([]SigningKey, error)

// Sign computes the v1 signature for a body at time t.
func Sign(secret []byte, t time.Time, body []byte) string {
	mac := hmac.New(sha256.New, secret)
	_, _ = mac.Write([]byte(strconv.FormatInt(t.Unix(), 10)))
	_, _ = mac.Write([]byte{'.'})
	_, _ = mac.Write(body)
	return hex.EncodeToString(mac.Sum(nil))
}

// SignatureHeader renders the HeaderSignature value.
func SignatureHeader(secret []byte, t time.Time, body []byte) string {
	return "t=" + strconv.FormatInt(t.Unix(), 10) + ",v1=" + Sign(secret, t, body)
}

// WebhookConfig configures a WebhookSink.
type WebhookConfig struct {
	// URL is the receiver. The caller validates it against the egress guard
	// at boot; Client dials through the guard on every request.
	URL string
	// Keys is the HMAC key source. With no Authenticators it makes the hmac
	// mode, the only authenticator (the environment sink and every sink
	// built before E4.4).
	Keys KeySource
	// Authenticators run on every request, in order, after the body is
	// final (WebhookAuthenticators builds them from a record's auth_mode).
	// Nil means HMAC signing with Keys.
	Authenticators []Authenticator
	Client         *http.Client
	// BatchSize is the most events in one POST. Default 100.
	BatchSize int
	// Format names the body format (FormatElitea, the default,
	// FormatOCSF once RegisterWebhookFormat installed it, or
	// FormatSplunkHEC with HEC set).
	Format string
	// Framing is the body framing (FramingEnvelope, the default).
	Framing string
	// MaxBatchBytes is the most body bytes in one POST: a batch is split
	// before it would pass it. Default DefaultMaxBatchBytes.
	MaxBatchBytes int
	// MaxAttempts is the tries per POST within one Send for a transient
	// failure, before Send returns the error and the relay offers the batch
	// again. Default 3.
	MaxAttempts int
	// BaseBackoff and MaxBackoff bound the wait between tries (full jitter,
	// doubling). Defaults 250ms and 5s. A Retry-After on a 429 or a 503
	// replaces the wait for that try, up to MaxRetryAfter.
	BaseBackoff time.Duration
	MaxBackoff  time.Duration
	// UserAgent defaults to "elitea-audit-export/1".
	UserAgent string
	// HEC holds the options of format splunk_hec (required with it,
	// refused without it). The format writes its own body, so Framing
	// must be empty or envelope.
	HEC *HECOptions
	// Logger defaults to slog.Default().
	Logger *slog.Logger

	Now   func() time.Time
	Sleep func(ctx context.Context, d time.Duration) error
}

// The byte limit of one webhook POST (ADR-0058 "Body framing of the
// webhook", E4.1c #2661). The default keeps every vendor limit of the ADR
// (1 MB for the Logs Ingestion API, 4 MB for a Google SecOps feed) out of
// reach with no setting.
const (
	MinMaxBatchBytes     = 16 << 10
	MaxMaxBatchBytes     = 4 << 20
	DefaultMaxBatchBytes = 512 << 10
)

// MaxRetryAfter caps the wait a receiver's Retry-After asks for.
const MaxRetryAfter = 5 * time.Minute

// WebhookSink POSTs signed JSON batches.
type WebhookSink struct {
	cfg    WebhookConfig
	format WebhookFormat
	body   WebhookBodyWriter
	// strictLimit: the byte limit was stated, so an event larger than it is
	// refused. With the default limit such an event is sent alone.
	strictLimit bool
	// hec is the splunk_hec options (nil: another format), ackURL the
	// acknowledgement endpoint of ack: required (hec_ack.go).
	hec    *HECOptions
	ackURL string
	// query is added to the URL of every request: the api-version of a
	// Logs Ingestion target (logs_ingestion.go), "" otherwise.
	query string

	// notBefore is when the receiver's last Retry-After ends: no request
	// leaves before it, in this Send or a later one (one sink instance
	// may serve the relays of several streams).
	mu        sync.Mutex
	notBefore time.Time
	// ackDisabledUntil: the token answered without indexer
	// acknowledgement; an ack: required Send sends nothing before it
	// (hec_ack.go).
	ackDisabledUntil time.Time
}

// NewWebhookSink validates the configuration.
func NewWebhookSink(cfg WebhookConfig) (*WebhookSink, error) {
	if cfg.URL == "" {
		return nil, errors.New("webhook sink needs a URL")
	}
	if cfg.Format == FormatSplunkHEC && len(cfg.Authenticators) == 0 {
		return nil, errors.New("webhook sink: format splunk_hec needs the HEC token authenticator")
	}
	if len(cfg.Authenticators) == 0 {
		// No authenticator never means an unauthenticated request: the
		// default is the HMAC signature, which needs Keys.
		if cfg.Keys == nil {
			return nil, errors.New("webhook sink needs a key source")
		}
		cfg.Authenticators = []Authenticator{HMACAuthenticator{Keys: cfg.Keys}}
	} else {
		// The slice is the caller's: patch a copy.
		cfg.Authenticators = slices.Clone(cfg.Authenticators)
	}
	if cfg.Client == nil {
		return nil, errors.New("webhook sink needs an HTTP client (built on the egress guard)")
	}
	if cfg.BatchSize <= 0 {
		cfg.BatchSize = 100
	}
	if cfg.Format == "" {
		cfg.Format = FormatElitea
	}
	hec, ackURL, err := hecSinkConfig(&cfg)
	if err != nil {
		return nil, err
	}
	format, ok := webhookFormat(cfg.Format)
	if hec != nil {
		format, ok = WebhookFormat{Project: hec.project, Body: hecBody{}}, true
	}
	if !ok {
		return nil, fmt.Errorf("webhook sink: format %q has no projection installed", cfg.Format)
	}
	if cfg.Framing == "" {
		cfg.Framing = FramingEnvelope
		if cfg.Format == FormatOCSF {
			cfg.Framing = FramingJSONArray
		}
	}
	if cfg.Format == FormatOCSF && cfg.Framing == FramingEnvelope {
		return nil, errors.New("webhook sink: format ocsf takes framing json_array or ndjson, not envelope")
	}
	body := format.Body
	if body == nil {
		if body, ok = webhookFramings[cfg.Framing]; !ok {
			return nil, fmt.Errorf("webhook sink: unknown framing %q", cfg.Framing)
		}
	}
	// An unstated limit splits batches at the default but never refuses
	// an event (strictLimit): before the limit existed every event was
	// sent, and an upgrade must not dead-letter one.
	strictLimit := cfg.MaxBatchBytes != 0
	if cfg.MaxBatchBytes == 0 {
		cfg.MaxBatchBytes = DefaultMaxBatchBytes
	}
	if cfg.MaxBatchBytes < MinMaxBatchBytes || cfg.MaxBatchBytes > MaxMaxBatchBytes {
		return nil, fmt.Errorf("webhook sink: the byte limit must be %d to %d", MinMaxBatchBytes, MaxMaxBatchBytes)
	}
	if cfg.MaxAttempts <= 0 {
		cfg.MaxAttempts = 3
	}
	if cfg.BaseBackoff <= 0 {
		cfg.BaseBackoff = 250 * time.Millisecond
	}
	if cfg.MaxBackoff <= 0 {
		cfg.MaxBackoff = 5 * time.Second
	}
	if cfg.UserAgent == "" {
		cfg.UserAgent = "elitea-audit-export/1"
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Sleep == nil {
		cfg.Sleep = sleepContext
	}
	// The HMAC authenticator signs at the sink's clock.
	for i, a := range cfg.Authenticators {
		if h, ok := a.(HMACAuthenticator); ok && h.Now == nil {
			h.Now = cfg.Now
			cfg.Authenticators[i] = h
		}
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	return &WebhookSink{cfg: cfg, format: format, body: body, strictLimit: strictLimit, hec: hec, ackURL: ackURL,
		query: logsIngestionQuery(cfg.URL)}, nil
}

// hecSinkConfig checks the HEC options against the format: required with
// splunk_hec, refused with another. It returns them and the
// acknowledgement endpoint ("" with ack: off).
func hecSinkConfig(cfg *WebhookConfig) (*HECOptions, string, error) {
	if cfg.Format != FormatSplunkHEC {
		if cfg.HEC != nil {
			return nil, "", fmt.Errorf("webhook sink: HEC options are for format %s only", FormatSplunkHEC)
		}
		return nil, "", nil
	}
	if cfg.HEC == nil || (cfg.HEC.Ack != AckRequired && cfg.HEC.Ack != AckOff) {
		return nil, "", fmt.Errorf("webhook sink: format %s needs options.%s (%s or %s)", FormatSplunkHEC, OptionAck, AckRequired, AckOff)
	}
	if cfg.Framing != "" && cfg.Framing != FramingEnvelope {
		return nil, "", fmt.Errorf("webhook sink: format %s takes no framing", FormatSplunkHEC)
	}
	hec := *cfg.HEC
	if hec.AckTimeout <= 0 {
		hec.AckTimeout = DefaultAckTimeout
	}
	if hec.Ack == AckOff {
		return &hec, "", nil
	}
	ackURL, err := hecAckURL(cfg.URL)
	if err != nil {
		return nil, "", fmt.Errorf("webhook sink: %w", err)
	}
	return &hec, ackURL, nil
}

func (w *WebhookSink) logger() *slog.Logger { return w.cfg.Logger }

// Name is the sink's configuration name.
func (*WebhookSink) Name() string { return "webhook" }

// webhookBody is the envelope body, for the tests that compare bytes.
type webhookBody struct {
	Schema  string  `json:"schema"`
	BatchID string  `json:"batch_id"`
	Events  []Event `json:"events"`
}

// part is a run of events and their encoded bodies.
type part struct {
	events  []Event
	encoded [][]byte
}

func (p part) slice(from, to int) part {
	return part{events: p.events[from:to], encoded: p.encoded[from:to]}
}

// Send POSTs the events in order, in batches of at most BatchSize events
// and MaxBatchBytes body bytes. A batch the receiver refuses for its content
// (400, 413 or 422) is split in halves and each half sent again, down to
// single events, so one malformed or oversized event does not take its
// neighbours with it. An event whose body alone passes the byte limit, or
// that the format cannot project, is refused without a request. Send stops at
// the first event that is refused on its own, or at a transient failure,
// and reports the events delivered before it as a *PartialError; a refused
// event is named in a *PermanentError.
//
// A splunk_hec sink with ack: required reports events settled only once the
// indexer acknowledged them (sendAcked, hec_ack.go).
func (w *WebhookSink) Send(ctx context.Context, events []Event) error {
	if w.hec != nil && w.hec.Ack == AckRequired {
		return w.sendAcked(ctx, events)
	}
	settled, err := w.sendAll(ctx, events)
	return withSettled(settled, err)
}

// sendAll sends the events in chunks and reports how many leading events
// the receiver accepted, and the failure that stopped it.
func (w *WebhookSink) sendAll(ctx context.Context, events []Event) (int, error) {
	settled := 0
	for start := 0; start < len(events); start += w.cfg.BatchSize {
		end := min(start+w.cfg.BatchSize, len(events))
		n, err := w.sendChunk(ctx, events[start:end])
		settled += n
		if err != nil {
			return settled, err
		}
	}
	return settled, nil
}

// sendChunk encodes a chunk of events and sends it in parts under the byte
// limit, in order.
func (w *WebhookSink) sendChunk(ctx context.Context, events []Event) (int, error) {
	settled := 0
	for _, p := range w.parts(events) {
		if p.err != nil {
			return settled, p.err
		}
		n, err := w.deliver(ctx, p.part)
		settled += n
		if err != nil {
			return settled, err
		}
	}
	return settled, nil
}

// plannedPart is a part to send, or (err set) the refusal of the one event
// that cannot be sent.
type plannedPart struct {
	part part
	err  error
}

// parts encodes the events and closes a part before it would pass the byte
// limit. The plan stops at an event that cannot be sent: the events after
// it wait for the next Send.
func (w *WebhookSink) parts(events []Event) []plannedPart {
	var (
		out   []plannedPart
		cur   part
		total int
	)
	flush := func() {
		if len(cur.events) > 0 {
			out = append(out, plannedPart{part: cur})
		}
		cur, total = part{}, 0
	}
	for i, e := range events {
		encoded, err := w.encode(e)
		if err != nil {
			flush()
			return append(out, plannedPart{err: &PermanentError{Err: err, Events: events[i : i+1]}})
		}
		if w.body.Size(1, len(encoded)) > w.cfg.MaxBatchBytes && !w.strictLimit {
			// The default limit: the event goes in a request of its own.
			flush()
			out = append(out, plannedPart{part: part{events: events[i : i+1], encoded: [][]byte{encoded}}})
			continue
		}
		if w.body.Size(1, len(encoded)) > w.cfg.MaxBatchBytes {
			flush()
			return append(out, plannedPart{err: &PermanentError{
				Err:    fmt.Errorf("the event's body is larger than the sink's byte limit of %d", w.cfg.MaxBatchBytes),
				Events: events[i : i+1],
			}})
		}
		if len(cur.events) > 0 && w.body.Size(len(cur.events)+1, total+len(encoded)) > w.cfg.MaxBatchBytes {
			flush()
		}
		cur.events = append(cur.events, e)
		cur.encoded = append(cur.encoded, encoded)
		total += len(encoded)
	}
	flush()
	return out
}

// encode projects one event with the sink's format and encodes it.
func (w *WebhookSink) encode(e Event) ([]byte, error) {
	projected, err := w.format.Project(e)
	if err != nil {
		return nil, fmt.Errorf("project the event to format %s: %w", w.cfg.Format, err)
	}
	encoded, err := json.Marshal(projected)
	if err != nil {
		return nil, fmt.Errorf("encode the event: %w", err)
	}
	return encoded, nil
}

// deliver sends one part, bisecting on a content rejection. It returns how
// many leading events were delivered before the first failure.
func (w *WebhookSink) deliver(ctx context.Context, p part) (int, error) {
	err := w.sendBatch(ctx, p)
	if err == nil {
		return len(p.events), nil
	}
	var permanent *PermanentError
	if !errors.As(err, &permanent) {
		return 0, err
	}
	if len(p.events) == 1 {
		return 0, &PermanentError{Err: permanent.Err, Events: p.events[:1]}
	}
	mid := len(p.events) / 2
	n, err := w.deliver(ctx, p.slice(0, mid))
	if err != nil {
		return n, err
	}
	m, err := w.deliver(ctx, p.slice(mid, len(p.events)))
	return mid + m, err
}

func (w *WebhookSink) sendBatch(ctx context.Context, p part) error {
	batchID := batchKey(p.events)
	// The body is written once: every try sends, and signs, these bytes.
	body := w.body.Write(batchID, p.encoded)
	var lastErr error
	for attempt := 1; attempt <= w.cfg.MaxAttempts; attempt++ {
		if err := w.waitRetryAfter(ctx); err != nil {
			return errors.Join(lastErr, err)
		}
		lastErr = w.post(ctx, batchID, body)
		if lastErr == nil {
			return nil
		}
		var permanent *PermanentError
		if errors.As(lastErr, &permanent) || ctx.Err() != nil {
			return lastErr
		}
		if errors.Is(lastErr, ErrCredentialRefused) {
			// Another try sends the same refused credential (and asks the
			// identity provider again): the events wait for the next pass.
			return lastErr
		}
		if errors.Is(lastErr, errHECAckDisabled) {
			// A 2xx without an ackId indexed the events: another try
			// would index them again. The configuration must change.
			w.holdAckDisabled()
			return lastErr
		}
		var later *retryAfterError
		if errors.As(lastErr, &later) {
			// The receiver said when: that wait replaces the backoff, and
			// the next try (in this Send or the next) waits for it.
			w.holdUntil(w.cfg.Now().Add(later.wait))
			continue
		}
		if attempt == w.cfg.MaxAttempts {
			break
		}
		if err := w.cfg.Sleep(ctx, w.backoff(attempt)); err != nil {
			return errors.Join(lastErr, err)
		}
	}
	return lastErr
}

// holdUntil keeps every request of the sink until t.
func (w *WebhookSink) holdUntil(t time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if t.After(w.notBefore) {
		w.notBefore = t
	}
}

// errRetryAfterPending: the receiver's Retry-After ends after the Send's
// deadline. The batch stays pending, nothing is sent and nothing is
// dead-lettered; a later pass sends it once the wait is over.
var errRetryAfterPending = errors.New("the receiver asked to wait (Retry-After) past this send's deadline; the batch stays pending")

// waitRetryAfter waits for the receiver's Retry-After, if one is running.
// A wait that would pass the context's deadline is not started: the Send
// fails transiently at once.
func (w *WebhookSink) waitRetryAfter(ctx context.Context) error {
	w.mu.Lock()
	until := w.notBefore
	w.mu.Unlock()
	now := w.cfg.Now()
	wait := until.Sub(now)
	if wait <= 0 {
		return nil
	}
	// wait is a duration (both ends on the sink's clock) and Sleep waits it
	// in real time; the deadline is on the real clock, so the real time
	// left is what it is compared with.
	if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) < wait {
		return errRetryAfterPending
	}
	if err := w.cfg.Sleep(ctx, wait); err != nil {
		return err
	}
	w.mu.Lock()
	if w.notBefore.Equal(until) {
		w.notBefore = time.Time{}
	}
	w.mu.Unlock()
	return nil
}

// backoff is full-jitter exponential: a random wait up to base*2^(attempt-1),
// capped.
func (w *WebhookSink) backoff(attempt int) time.Duration {
	ceiling := w.cfg.BaseBackoff << (attempt - 1)
	if ceiling <= 0 || ceiling > w.cfg.MaxBackoff {
		ceiling = w.cfg.MaxBackoff
	}
	return time.Duration(rand.Int64N(int64(ceiling)) + 1)
}

// HeaderBatchID carries the batch id of a json_array or ndjson body, which
// has no field for it. It equals HeaderDelivery.
const HeaderBatchID = "X-Elitea-Batch-Id"

// post sends one request. With an OAuth2 authenticator a 401 to a token
// the cache believed valid drops it and tries once more with a new token;
// a second 401 is a refused credential (ErrCredentialRefused).
func (w *WebhookSink) post(ctx context.Context, batchID string, body []byte) error {
	sent, err := w.postOnce(ctx, batchID, body)
	oauth := w.oauth2()
	var status *ReceiverStatusError
	if oauth == nil || !errors.As(err, &status) || status.Status != http.StatusUnauthorized {
		return err
	}
	oauth.invalidate(sent)
	_, err = w.postOnce(ctx, batchID, body)
	if errors.As(err, &status) && status.Status == http.StatusUnauthorized {
		return fmt.Errorf("the intake refused a fresh OAuth2 token: %w: %w", ErrCredentialRefused, err)
	}
	return err
}

// oauth2 is the sink's OAuth2 authenticator, nil without one.
func (w *WebhookSink) oauth2() *OAuth2Authenticator {
	for _, a := range w.cfg.Authenticators {
		if o, ok := a.(*OAuth2Authenticator); ok {
			return o
		}
	}
	return nil
}

// postOnce sends the request and answers the Authorization value it
// carried (for the OAuth2 refresh, never logged).
func (w *WebhookSink) postOnce(ctx context.Context, batchID string, body []byte) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, withQuery(w.cfg.URL, w.query), bytes.NewReader(body))
	if err != nil {
		return "", fmt.Errorf("build webhook request: %w", err)
	}
	req.Header.Set("Content-Type", w.body.ContentType())
	req.Header.Set("User-Agent", w.cfg.UserAgent)
	before := req.Header.Clone()
	for _, a := range w.cfg.Authenticators {
		if err := a.Apply(ctx, req); err != nil {
			return "", scrubHeaderValues(err, setValues(before, req.Header))
		}
	}
	credentials := setValues(before, req.Header)
	sent := req.Header.Get("Authorization")
	hs := hecSendOf(ctx)
	if hs != nil {
		req.Header.Set(HeaderSplunkChannel, hs.channel)
	}
	req.Header.Set(HeaderDelivery, batchID)
	req.Header.Set(HeaderSchema, SchemaVersion)
	if w.body.BatchIDInHeader() {
		req.Header.Set(HeaderBatchID, batchID)
	}

	resp, err := w.cfg.Client.Do(req)
	if err != nil {
		// Network failure, DNS, TLS, egress guard refusal: all transient. An
		// egress refusal is an operator error and must block and alert, not
		// dead-letter the evidence. The text is scrubbed of every value an
		// authenticator set.
		return sent, scrubHeaderValues(fmt.Errorf("post webhook: %w", err), credentials)
	}
	defer func() { _ = resp.Body.Close() }()
	answer, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))

	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		if hs != nil {
			id, ok := hecAckID(answer)
			if !ok {
				return sent, errHECAckDisabled
			}
			hs.ackIDs = append(hs.ackIDs, id)
		}
		return sent, nil
	case w.hec != nil && resp.StatusCode == http.StatusBadRequest && !hecContentRefusal(answer):
		// An incorrect index, a channel or acknowledgement problem: the
		// configuration, not the content. The events wait.
		if hecCode(answer) == 14 {
			return sent, errHECAckDisabled
		}
		return sent, fmt.Errorf("HEC code %d: %w", hecCode(answer), &ReceiverStatusError{Status: resp.StatusCode})
	case resp.StatusCode == http.StatusBadRequest,
		resp.StatusCode == http.StatusRequestEntityTooLarge,
		resp.StatusCode == http.StatusUnprocessableEntity:
		// 413 is a content refusal too: the receiver refuses the size, and
		// the split ends at one event.
		return sent, &PermanentError{Err: &ReceiverStatusError{Status: resp.StatusCode}}
	case resp.StatusCode == http.StatusTooManyRequests, resp.StatusCode == http.StatusServiceUnavailable:
		err := &ReceiverStatusError{Status: resp.StatusCode}
		if wait, ok := retryAfter(resp.Header.Get("Retry-After"), w.cfg.Now()); ok {
			return sent, &retryAfterError{err: err, wait: wait}
		}
		return sent, err
	default:
		// 5xx, 408, 401/403/404 (a wrong key or URL), 3xx (redirects are
		// not followed): the same bytes may succeed once the receiver or the
		// configuration is fixed, so they wait. A 401 or a 403 is a refused
		// credential: the pipeline pauses the sink (E4.16, ClassifyFailure).
		return sent, &ReceiverStatusError{Status: resp.StatusCode}
	}
}

// ReceiverStatusError is a webhook answer outside 2xx: the status code and
// nothing of the body or the headers ("Send test event" shows the code).
type ReceiverStatusError struct{ Status int }

func (e *ReceiverStatusError) Error() string { return fmt.Sprintf("receiver answered %d", e.Status) }

// setValues are the values of the headers that are new or changed in after:
// what an authenticator set. The signature and its key id are not secret
// and are left out (a short key id would scrub unrelated text).
func setValues(before, after http.Header) []string {
	var out []string
	for name, values := range after {
		if slices.Equal(before[name], values) || name == HeaderSignature || name == HeaderKeyID {
			continue
		}
		out = append(out, values...)
	}
	return out
}

// retryAfterError is a transient failure whose receiver said when to try
// again.
type retryAfterError struct {
	err  error
	wait time.Duration
}

func (e *retryAfterError) Error() string { return e.err.Error() }
func (e *retryAfterError) Unwrap() error { return e.err }

// retryAfter parses a Retry-After value (delay seconds or an HTTP date) into
// a wait from now, capped at MaxRetryAfter. A value that is not one, zero,
// or a date in the past gives no wait (the backoff applies).
func retryAfter(value string, now time.Time) (time.Duration, bool) {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0, false
	}
	var wait time.Duration
	if isDigits(value) {
		secs, err := strconv.ParseInt(value, 10, 64)
		if err != nil || secs > int64(MaxRetryAfter/time.Second) {
			// Too large for an int64, or past the cap.
			return MaxRetryAfter, true
		}
		wait = time.Duration(secs) * time.Second
	} else if at, err := http.ParseTime(value); err == nil {
		wait = at.Sub(now)
	} else {
		return 0, false
	}
	if wait <= 0 {
		return 0, false
	}
	return min(wait, MaxRetryAfter), true
}

// NewestKey picks the signing key: the one with the latest Created.
func NewestKey(keys []SigningKey) (SigningKey, error) {
	if len(keys) == 0 {
		return SigningKey{}, errors.New("no webhook signing key is configured")
	}
	newest := keys[0]
	for _, k := range keys[1:] {
		if k.Created.After(newest.Created) {
			newest = k
		}
	}
	return newest, nil
}

func sleepContext(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// isDigits reports whether s is one or more ASCII digits.
func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}
