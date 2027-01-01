package objectroots

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/egress"
)

// MaxResponseBytes bounds an answer of a root. The largest one is a wrapped key.
const MaxResponseBytes = 1 << 20

// ErrWrongHost: a request names another host than the one the client is for.
var ErrWrongHost = errors.New("object key root: the request names another host")

// EnvEgressAllowlist names the private destinations that the roots may reach:
// the private endpoint of a cloud (PrivateLink, Azure private link, Private
// Service Connect) or an OpenBao inside the cluster. It uses the grammar of the
// other ELITEA_*_EGRESS_ALLOWLIST settings: CIDR blocks and IP literals (a host
// name or a wildcard permits no private address, because nothing about a name
// says where it resolves). Empty, the default, refuses every private address:
// a root on a public address needs nothing here. Loopback is permitted only by
// naming it. Link-local, multicast, reserved and cloud-metadata addresses stay
// refused whatever it says.
const EnvEgressAllowlist = "ELITEA_OBJECT_ENCRYPTION_EGRESS_ALLOWLIST"

// ErrInvalidAllowlist refuses the start. Its text names the variable, never a value.
var ErrInvalidAllowlist = errors.New("object encryption egress allowlist is invalid")

// AllowlistFromEnv reads EnvEgressAllowlist: entries separated by commas.
func AllowlistFromEnv(lookup func(string) (string, bool)) ([]string, error) {
	raw, _ := lookup(EnvEgressAllowlist)
	var entries []string
	for _, part := range strings.Split(raw, ",") {
		if part = strings.TrimSpace(part); part != "" {
			entries = append(entries, part)
		}
	}
	if _, err := egress.ParseAllowlist(entries); err != nil {
		return nil, fmt.Errorf("%w: %s has an entry that is not a host, an IP or a CIDR block", ErrInvalidAllowlist, EnvEgressAllowlist)
	}
	return entries, nil
}

// Guard builds the egress guard of a root, over the allowlist of the operator
// (EnvEgressAllowlist). The host of the root is NOT put on it: a host name
// permits no private address, so it would only look like a permission. A root
// on a public address needs no entry; a root on a private address needs its
// range or IP named.
func Guard(endpoint *url.URL, allow []string, opts ...egress.Option) (*egress.Guard, error) {
	if endpoint == nil || endpoint.Hostname() == "" {
		return nil, errors.New("object key root: the endpoint has no host")
	}
	allowlist, err := egress.ParseAllowlist(allow)
	if err != nil {
		return nil, fmt.Errorf("%w: the allowlist is not valid", ErrInvalidAllowlist)
	}
	return egress.NewForSurface(egress.SurfaceObjectKeyRoot, allowlist, append([]egress.Option{egress.RequireHTTPS()}, opts...)...), nil
}

// NewHTTPClient returns a client that reaches the host of endpoint only, over
// https, through the egress guard, with no proxy and no redirect.
func NewHTTPClient(endpoint *url.URL, allow []string) (*http.Client, error) {
	guard, err := Guard(endpoint, allow)
	if err != nil {
		return nil, err
	}
	return PinTransport(guard.RoundTripper(), endpoint.Host), nil
}

// PinTransport wraps next so that it only sends requests to the given hosts.
func PinTransport(next http.RoundTripper, host string, extra ...string) *http.Client {
	allowed := map[string]bool{strings.ToLower(host): true}
	for _, h := range extra {
		allowed[strings.ToLower(h)] = true
	}
	return &http.Client{
		Transport: pinned{next: next, hosts: allowed},
		Timeout:   3 * DefaultAttemptTimeout,
		// A redirect could carry credentials to another host.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

type pinned struct {
	next  http.RoundTripper
	hosts map[string]bool
}

func (p pinned) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL == nil || !p.hosts[strings.ToLower(r.URL.Host)] {
		return nil, ErrWrongHost
	}
	return p.next.RoundTrip(r)
}

// Reply is what a root answered.
type Reply struct {
	Status int
	Body   []byte
	// RetryAfter is the pause the root asked for (Retry-After), 0 if none.
	RetryAfter time.Duration
}

// Do sends r and reads at most MaxResponseBytes of the answer. A failure to get
// an answer is an *Error of kind ErrUnreachable, or ErrMisconfigured when the
// cause is on our side (a refusal of the egress guard, a certificate that does
// not verify, an address that the guard refuses, a request that names another
// host). A name that does not resolve is a root that cannot be reached.
func Do(client *http.Client, provider, op string, r *http.Request) (Reply, error) {
	response, err := client.Do(r)
	if err != nil {
		return Reply{}, transportError(provider, op, err)
	}
	defer func() { _ = response.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(response.Body, MaxResponseBytes+1))
	if err != nil {
		return Reply{}, transportError(provider, op, err)
	}
	if len(raw) > MaxResponseBytes {
		return Reply{}, NewError(ErrRefused, provider, op, "the answer is too large", response.StatusCode, "")
	}
	return Reply{Status: response.StatusCode, Body: raw, RetryAfter: parseRetryAfter(response.Header.Get("Retry-After"))}, nil
}

// parseRetryAfter reads delta-seconds or an HTTP date. Anything else is 0.
func parseRetryAfter(value string) time.Duration {
	value = strings.TrimSpace(value)
	if seconds, err := strconv.Atoi(value); err == nil && seconds >= 0 {
		return time.Duration(seconds) * time.Second
	}
	if at, err := http.ParseTime(value); err == nil {
		return max(0, time.Until(at))
	}
	return 0
}

// StatusError is the failure for a status that is not a success: its kind comes
// from StatusKind and it carries the pause that the root asked for.
func StatusError(reply Reply, provider, op, reason, code string) *Error {
	kind := StatusKind(reply.Status)
	return NewError(kind, provider, op, reason, reply.Status, code).WithRetryAfter(reply.RetryAfter)
}

// Decode reads the JSON of a success answer into v. An answer that is not JSON
// (the page of a proxy or a captive portal) is ErrNotUnderstood: it is tried
// once more, and then reported.
func Decode(provider, op string, reply Reply, v any) error {
	if err := json.Unmarshal(reply.Body, v); err != nil {
		return NewError(ErrNotUnderstood, provider, op, "the answer is not understood", reply.Status, "")
	}
	return nil
}

// Within runs fn and gives up when ctx ends. For calls that take no context
// (an oauth2.TokenSource): the call goes on in the background until it returns,
// and its result is dropped. The failure is "not reachable", like any timeout.
func Within[T any](ctx context.Context, provider, op string, fn func() (T, error)) (T, error) {
	type result struct {
		value T
		err   error
	}
	done := make(chan result, 1)
	go func() {
		value, err := fn()
		done <- result{value, err}
	}()
	select {
	case r := <-done:
		return r.value, r.err
	case <-ctx.Done():
		var zero T
		return zero, NewError(ErrUnreachable, provider, op, "the credentials were not fetched in time", 0, "")
	}
}

// transportError drops the cause on purpose: a *url.Error carries the URL.
func transportError(provider, op string, err error) *Error {
	var certificate *tls.CertificateVerificationError
	var refused *egress.AddressRefusedError
	switch {
	case errors.Is(err, ErrWrongHost):
		return NewError(ErrMisconfigured, provider, op, "the request names another host", 0, "")
	case errors.As(err, &certificate):
		return NewError(ErrMisconfigured, provider, op, "the certificate of the root does not verify", 0, "")
	case errors.As(err, &refused):
		return NewError(ErrMisconfigured, provider, op, "the egress guard refused the address of the root", 0, "")
	case errors.Is(err, context.Canceled):
		return NewError(ErrUnreachable, provider, op, "the request was cancelled", 0, "")
	}
	var timeout interface{ Timeout() bool }
	if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &timeout) && timeout.Timeout()) {
		return NewError(ErrUnreachable, provider, op, "the request timed out", 0, "")
	}
	var network net.Error
	if errors.As(err, &network) {
		return NewError(ErrUnreachable, provider, op, "the connection failed", 0, "")
	}
	return NewError(ErrUnreachable, provider, op, "no answer", 0, "")
}

// NewRequest builds a POST with a JSON body.
func NewRequest(ctx context.Context, rawURL string, contentType string, body []byte) (*http.Request, error) {
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, rawURL, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	r.Header.Set("Content-Type", contentType)
	return r, nil
}

// SleepFor is the default wait of a retry, for providers that build a Policy.
func SleepFor(ctx context.Context, d time.Duration) error { return sleep(ctx, d) }
