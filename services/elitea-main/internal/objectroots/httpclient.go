package objectroots

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/egresslib"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/egress"
)

// MaxResponseBytes bounds an answer of a root. The largest one is a wrapped key.
const MaxResponseBytes = 1 << 20

// ErrWrongHost: a request names another host than the one the client is for.
var ErrWrongHost = errors.New("object key root: the request names another host")

// Guard builds the egress guard for one root host. The host is the only
// destination that may resolve to a private address (a private endpoint of a
// cloud, or an OpenBao in the cluster); every other private, link-local,
// loopback and metadata address stays refused, whatever the name.
func Guard(endpoint *url.URL) (*egress.Guard, error) {
	if endpoint == nil || endpoint.Hostname() == "" {
		return nil, errors.New("object key root: the endpoint has no host")
	}
	allowlist, err := egresslib.Parse([]string{endpoint.Hostname()})
	if err != nil {
		return nil, fmt.Errorf("object key root: the endpoint host is not a valid egress entry: %w", err)
	}
	return egress.New(allowlist, egress.RequireHTTPS()), nil
}

// NewHTTPClient returns a client that reaches the host of endpoint only, over
// https, through the egress guard, with no proxy and no redirect. extraHosts are
// more hosts that the same client may reach (none by default).
func NewHTTPClient(endpoint *url.URL, extraHosts ...string) (*http.Client, error) {
	guard, err := Guard(endpoint)
	if err != nil {
		return nil, err
	}
	return PinTransport(guard.RoundTripper(), endpoint.Host, extraHosts...), nil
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

// Do sends r and reads at most MaxResponseBytes of the answer. A failure to get
// an answer is an *Error of kind ErrUnreachable, or ErrMisconfigured when the
// cause is on our side (a refusal of the egress guard, a certificate that does
// not verify, an address that the guard refuses, a request that names another
// host). A name that does not resolve is a root that cannot be reached.
func Do(client *http.Client, provider, op string, r *http.Request) (status int, body []byte, err error) {
	response, err := client.Do(r)
	if err != nil {
		return 0, nil, transportError(provider, op, err)
	}
	defer func() { _ = response.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(response.Body, MaxResponseBytes+1))
	if err != nil {
		return 0, nil, transportError(provider, op, err)
	}
	if len(raw) > MaxResponseBytes {
		return 0, nil, NewError(ErrRefused, provider, op, "the answer is too large", response.StatusCode, "")
	}
	return response.StatusCode, raw, nil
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
