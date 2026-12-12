package auditexport

// The Splunk HTTP Event Collector format of the webhook (ADR-0058 section 6
// "Sink types, formats and authentication" and "Delivery, per sink type",
// story E4.7, issue 2394).
//
// A webhook sink of format splunk_hec sends each event as one HEC event
// object, {time, host, source, sourcetype, index?, event}, where event is
// the elitea.audit.v1 envelope event. A body is those objects concatenated,
// one per line, to the HEC event endpoint (…/services/collector/event). The
// format brings its own body writer: it takes no framing.
//
// It authenticates with "Authorization: Splunk <token>" (auth mode
// hec_token, the only mode of the format and its default). The token is the
// sealed secret hec_token of an administrator sink, or the mounted file
// options.hecTokenFile of an operator sink. It is held in a SecretValue and
// scrubbed from every error; only its keyed fingerprint (targetpolicy.go)
// ever leaves the process.
//
// The required option ack says when the cursor moves: required (Splunk
// Enterprise) on the indexer acknowledgement, off (Splunk Cloud Platform)
// on HTTP 200. It has no default: the two products need different values,
// and the platform does not try to detect the product. See hec_ack.go.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// FormatSplunkHEC is the HEC event format (E4.7), webhook only.
const FormatSplunkHEC = "splunk_hec"

// AuthModeHECToken sends the HEC token as "Authorization: Splunk <token>".
// It is the only auth mode of format splunk_hec, and only that format takes
// it.
const AuthModeHECToken = "hec_token"

// SecretHECToken is the sealed HEC token of an administrator splunk_hec
// sink: the token as text (Splunk shows it as a GUID).
const SecretHECToken = "hec_token"

// The option keys of a splunk_hec sink. Snake case, as ADR-0058 names them;
// OptionHECTokenFile names a mounted file, like keysFile.
const (
	OptionAck           = "ack"
	OptionAckTimeout    = "ack_timeout"
	OptionHECSource     = "source"
	OptionHECSourcetype = "sourcetype"
	OptionHECIndex      = "index"
	OptionHECHost       = "host"
	OptionHECTokenFile  = "hecTokenFile"
)

// The values of options.ack.
const (
	// AckRequired moves the cursor on the indexer acknowledgement (Splunk
	// Enterprise).
	AckRequired = "required"
	// AckOff moves the cursor on HTTP 200 (Splunk Cloud Platform, which
	// does not offer the acknowledgement to this kind of sender).
	AckOff = "off"
)

// The defaults and bounds of the HEC options.
const (
	DefaultHECSource     = "elitea"
	DefaultHECSourcetype = "elitea:audit:v1"
	DefaultHECHost       = "elitea"
	// DefaultAckTimeout is how long a sent batch waits for its
	// acknowledgement before it is sent again on a new channel.
	DefaultAckTimeout = 5 * time.Minute
	MinAckTimeout     = 30 * time.Second
	MaxAckTimeout     = time.Hour
)

// hecOptionKeys are the options only format splunk_hec reads.
var hecOptionKeys = []string{OptionAck, OptionAckTimeout, OptionHECSource, OptionHECSourcetype, OptionHECIndex, OptionHECHost}

// hecIndexRe is a Splunk index name.
var hecIndexRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,79}$`)

// HECOptions are the parsed options of a splunk_hec sink.
type HECOptions struct {
	Ack        string
	AckTimeout time.Duration
	Source     string
	Sourcetype string
	Index      string
	Host       string
}

// hecOptions parses and checks the options of a splunk_hec sink. The ack
// value is required: a sink without one is refused at save and at boot.
func hecOptions(options map[string]any) (HECOptions, error) {
	out := HECOptions{AckTimeout: DefaultAckTimeout, Source: DefaultHECSource, Sourcetype: DefaultHECSourcetype, Host: DefaultHECHost}
	raw, present := options[OptionAck]
	if !present {
		return HECOptions{}, definitionError("options.%s is required for format %s: %s (Splunk Enterprise, the cursor moves on the indexer acknowledgement) or %s (Splunk Cloud Platform, the cursor moves on HTTP 200); it has no default", OptionAck, FormatSplunkHEC, AckRequired, AckOff)
	}
	switch v, _ := raw.(string); v {
	case AckRequired, AckOff:
		out.Ack = v
	default:
		return HECOptions{}, definitionError("options.%s must be %s or %s", OptionAck, AckRequired, AckOff)
	}
	if raw, present := options[OptionAckTimeout]; present {
		s, _ := raw.(string)
		d, err := time.ParseDuration(s)
		if err != nil || d < MinAckTimeout || d > MaxAckTimeout {
			return HECOptions{}, definitionError("options.%s must be a duration from %s to %s (for example \"5m\")", OptionAckTimeout, MinAckTimeout, MaxAckTimeout)
		}
		if out.Ack == AckOff {
			return HECOptions{}, definitionError("options.%s applies only with options.%s %s", OptionAckTimeout, OptionAck, AckRequired)
		}
		out.AckTimeout = d
	}
	for key, dst := range map[string]*string{OptionHECSource: &out.Source, OptionHECSourcetype: &out.Sourcetype, OptionHECHost: &out.Host} {
		raw, present := options[key]
		if !present {
			continue
		}
		s, ok := raw.(string)
		if !ok || s == "" || len(s) > 256 || !validFieldValue(s) {
			return HECOptions{}, definitionError("options.%s must be 1 to 256 printable characters", key)
		}
		*dst = s
	}
	if raw, present := options[OptionHECIndex]; present {
		s, _ := raw.(string)
		if !hecIndexRe.MatchString(s) {
			return HECOptions{}, definitionError("options.%s must be a Splunk index name (lower-case letters, digits, '_' and '-')", OptionHECIndex)
		}
		out.Index = s
	}
	return out, nil
}

// checkFormatDefinition applies what a format adds to its type: the HEC
// options, target and auth mode, and the refusal of the HEC keys on any
// other format. It runs after the defaults are filled.
func checkFormatDefinition(def *SinkDefinition) error {
	if def.Format != FormatSplunkHEC {
		for _, key := range hecOptionKeys {
			if _, present := def.Options[key]; present {
				return definitionError("options.%s is an option of format %s only", key, FormatSplunkHEC)
			}
		}
		if def.AuthMode == AuthModeHECToken {
			return definitionError("authMode %s is the auth mode of format %s only", AuthModeHECToken, FormatSplunkHEC)
		}
		return nil
	}
	if def.Framing != FramingEnvelope {
		return definitionError("format %s writes its own body (concatenated HEC event objects) and takes no framing", FormatSplunkHEC)
	}
	if def.AuthMode != AuthModeHECToken {
		return definitionError("format %s takes authMode %s (Authorization: Splunk <token>)", FormatSplunkHEC, AuthModeHECToken)
	}
	if _, err := hecOptions(def.Options); err != nil {
		return err
	}
	if _, err := hecAckURL(def.Target); err != nil {
		return err
	}
	return nil
}

// hecAckURL derives the acknowledgement endpoint from the event endpoint:
// the target's path must end in /services/collector/event (or its
// versioned form /services/collector/event/1.0) or /services/collector
// (the raw endpoint is not used).
func hecAckURL(target string) (string, error) {
	u, err := url.Parse(target)
	if err != nil {
		return "", definitionError("url must be an http(s) URL without credentials")
	}
	path := strings.TrimSuffix(strings.TrimSuffix(u.Path, "/"), "/event/1.0")
	if path != strings.TrimSuffix(u.Path, "/") {
		path += "/event"
	}
	switch {
	case strings.HasSuffix(path, "/services/collector/event"):
		path = strings.TrimSuffix(path, "/event")
	case strings.HasSuffix(path, "/services/collector"):
	default:
		return "", definitionError("url of format %s must be the HEC event endpoint (…/services/collector/event)", FormatSplunkHEC)
	}
	u.Path = path + "/ack"
	u.RawPath = ""
	return u.String(), nil
}

// hecEvent is one HEC event object. Time is epoch seconds with milliseconds.
type hecEvent struct {
	Time       json.Number `json:"time"`
	Host       string      `json:"host"`
	Source     string      `json:"source"`
	Sourcetype string      `json:"sourcetype"`
	Index      string      `json:"index,omitempty"`
	Event      Event       `json:"event"`
}

// project maps an envelope event to its HEC object.
func (o HECOptions) project(e Event) (any, error) {
	at, err := time.Parse(time.RFC3339Nano, e.Time)
	if err != nil {
		return nil, fmt.Errorf("the event time is not an RFC 3339 time")
	}
	ms := at.UnixMilli()
	sec, frac := ms/1000, ms%1000
	if frac < 0 {
		sec, frac = sec-1, frac+1000
	}
	return hecEvent{
		Time: json.Number(strconv.FormatInt(sec, 10) + "." + fmt.Sprintf("%03d", frac)),
		Host: o.Host, Source: o.Source, Sourcetype: o.Sourcetype, Index: o.Index, Event: e,
	}, nil
}

// hecBody writes the HEC objects one after the other, each ended by a line
// feed: HEC reads a stream of JSON objects.
type hecBody struct{}

func (hecBody) ContentType() string        { return "application/json" }
func (hecBody) BatchIDInHeader() bool      { return true }
func (hecBody) Size(n, eventBytes int) int { return eventBytes + n }
func (hecBody) Write(_ string, encoded [][]byte) []byte {
	var b bytes.Buffer
	b.Grow(hecBody{}.Size(len(encoded), totalLen(encoded)))
	for _, e := range encoded {
		b.Write(e)
		b.WriteByte('\n')
	}
	return b.Bytes()
}

func totalLen(encoded [][]byte) int {
	n := 0
	for _, e := range encoded {
		n += len(e)
	}
	return n
}

// hecContentRefusal reports whether a 400 from HEC refuses the content
// (codes 5, 6, 12, 13: no data, invalid data format, event field missing
// or blank), so the batch is split and a lone refused event dead-lettered.
// Every other 400 (an incorrect index, a missing or invalid channel, the
// acknowledgement disabled on the token) is a configuration error: the
// events wait, nothing is dead-lettered.
func hecContentRefusal(body []byte) bool {
	var answer struct {
		Code *int `json:"code"`
	}
	if json.Unmarshal(body, &answer) != nil || answer.Code == nil {
		return true
	}
	switch *answer.Code {
	case 5, 6, 12, 13:
		return true
	default:
		return false
	}
}

// HECTokenSource returns the HEC token.
type HECTokenSource func(ctx context.Context) (SecretValue, error)

// FixedHECToken is a token source over a token held in memory (a sealed
// secret, opened when the sink is built).
func FixedHECToken(token SecretValue) HECTokenSource {
	return func(context.Context) (SecretValue, error) { return token, nil }
}

// maxHECTokenBytes bounds a token and its file.
const maxHECTokenBytes = 4 << 10

// ErrInvalidHECToken is the base of every token refusal. Its texts never
// hold the token.
var ErrInvalidHECToken = errors.New("invalid HEC token")

// parseHECToken checks a token: 8 to 4096 bytes, no white space or control
// character (it travels in a header). Surrounding white space (a file's
// trailing line feed) is trimmed.
func parseHECToken(raw []byte) (SecretValue, error) {
	token := strings.TrimSpace(string(raw))
	if len(token) < minStaticHeaderValue || len(token) > maxHECTokenBytes {
		return SecretValue{}, fmt.Errorf("%w: it must be %d to %d bytes", ErrInvalidHECToken, minStaticHeaderValue, maxHECTokenBytes)
	}
	for i := 0; i < len(token); i++ {
		if c := token[i]; c <= ' ' || c == 0x7f {
			return SecretValue{}, fmt.Errorf("%w: it holds white space or a control character", ErrInvalidHECToken)
		}
	}
	return NewSecretValue(token), nil
}

// FileHECTokenSource reads the token file now, to fail fast, and then at
// most every keyReloadInterval; a later read error keeps the last good
// token. label names the file in errors.
func FileHECTokenSource(path, label string, now func() time.Time) (HECTokenSource, error) {
	if now == nil {
		now = time.Now
	}
	load := func() (SecretValue, error) {
		info, err := os.Stat(path)
		if err != nil {
			return SecretValue{}, fmt.Errorf("%w: %s: %w", ErrInvalidConfig, label, err)
		}
		if info.Size() > maxHECTokenBytes+64 {
			return SecretValue{}, fmt.Errorf("%w: %s is too large", ErrInvalidConfig, label)
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return SecretValue{}, fmt.Errorf("%w: %s: %w", ErrInvalidConfig, label, err)
		}
		token, err := parseHECToken(raw)
		if err != nil {
			return SecretValue{}, fmt.Errorf("%w: %s: %w", ErrInvalidConfig, label, err)
		}
		return token, nil
	}
	token, err := load()
	if err != nil {
		return nil, err
	}
	var (
		mu     sync.Mutex
		cached = token
		loaded = now()
	)
	return func(context.Context) (SecretValue, error) {
		mu.Lock()
		defer mu.Unlock()
		if now().Sub(loaded) < keyReloadInterval {
			return cached, nil
		}
		loaded = now()
		fresh, err := load()
		if err != nil {
			slog.Warn("auditexport: the HEC token file cannot be used; the last valid token stays in effect", "file", label, "err", err)
			return cached, nil
		}
		cached = fresh
		return cached, nil
	}, nil
}

// HECTokenAuthenticator sets "Authorization: Splunk <token>".
type HECTokenAuthenticator struct {
	Token HECTokenSource
}

// Apply implements Authenticator.
func (h HECTokenAuthenticator) Apply(ctx context.Context, req *http.Request) error {
	token, err := h.Token(ctx)
	if err != nil {
		return fmt.Errorf("load the HEC token: %w", err)
	}
	req.Header.Set("Authorization", "Splunk "+token.Reveal())
	return nil
}
