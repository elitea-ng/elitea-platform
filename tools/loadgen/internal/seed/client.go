package seed

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"regexp"
	"strings"
	"sync/atomic"
	"time"
)

// transport is shared by every client of a run, so the connections are reused
// across thousands of users. A name under `.localhost` is the loopback address
// (RFC 6761): the test identity provider of a local stack is reached as
// `oidc.localhost`, which a browser resolves itself and a Go program may not.
var transport = func() *http.Transport {
	dialer := &net.Dialer{Timeout: 30 * time.Second}
	return &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			if host, port, err := net.SplitHostPort(addr); err == nil && (host == "localhost" || strings.HasSuffix(host, ".localhost")) {
				addr = net.JoinHostPort("127.0.0.1", port)
			}
			return dialer.DialContext(ctx, network, addr)
		},
		MaxIdleConns:        256,
		MaxIdleConnsPerHost: 64,
		IdleConnTimeout:     60 * time.Second,
	}
}()

// client is one principal talking to the installation: its own cookie jar (a
// browser sign-in) or a bearer token. Every error it returns names the method,
// the path and the status, and never a request body, a header or a cookie; a
// response body is cut short and has anything shaped like a token removed.
type client struct {
	base   string
	hc     *http.Client
	bearer string
	sleep  func(time.Duration)
	// reason is sent on writes the platform treats as critical: it is recorded
	// on the audit row and has no other effect.
	reason bool
}

func newClient(base string, sleep func(time.Duration)) (*client, error) {
	jar, err := cookiejar.New(nil)
	if err != nil {
		return nil, err
	}
	return &client{
		base:  base,
		hc:    &http.Client{Jar: jar, Timeout: 60 * time.Second, Transport: transport},
		sleep: sleep,
	}, nil
}

// withBearer returns a client that authenticates with a token and keeps no
// cookies, so a token that stopped working cannot be hidden by a session.
func (c *client) withBearer(token string) *client {
	return &client{
		base:   c.base,
		hc:     &http.Client{Timeout: 60 * time.Second, Transport: transport},
		bearer: token,
		sleep:  c.sleep,
	}
}

// apiError is a refusal of a route. Its text is safe to print.
type apiError struct {
	Method string
	Path   string
	Status int
	Body   string
}

func (e *apiError) Error() string {
	return fmt.Sprintf("%s %s answered %d: %s", e.Method, e.Path, e.Status, e.Body)
}

var tokenShape = regexp.MustCompile(`elitea_pat_[A-Za-z0-9_\-]+`)

// scrub keeps a response body short and free of anything shaped like a token.
func scrub(body []byte) string {
	text := tokenShape.ReplaceAllString(string(body), "[token]")
	text = strings.Join(strings.Fields(text), " ")
	if len(text) > 200 {
		text = text[:200] + "..."
	}
	return text
}

// traffic counts what a run sent and what the installation answered with a
// refusal it asks to be retried (or a broken connection), so a run reports what
// it met and the retry cannot hide a limit of the installation.
var traffic struct {
	requests, tooMany, unavailable, transport atomic.Int64
}

func resetTraffic() {
	traffic.requests.Store(0)
	traffic.tooMany.Store(0)
	traffic.unavailable.Store(0)
	traffic.transport.Store(0)
}

// trafficSummary is the line a run prints about what it met.
func trafficSummary() string {
	return fmt.Sprintf("requests: %d; retried after 429: %d, after 502/503/504: %d, after a broken connection: %d",
		traffic.requests.Load(), traffic.tooMany.Load(), traffic.unavailable.Load(), traffic.transport.Load())
}

// retryable statuses are the ones a busy installation answers while it catches
// up; the seed waits and asks again instead of failing a 40-minute run.
func retryable(status int) bool {
	return status == http.StatusTooManyRequests || status == http.StatusBadGateway ||
		status == http.StatusServiceUnavailable || status == http.StatusGatewayTimeout
}

// do sends one JSON request and decodes a JSON answer into out (nil to ignore
// it). A status outside 200..299 is an *apiError.
func (c *client) do(ctx context.Context, method, path string, body, out any) error {
	var payload []byte
	if body != nil {
		var err error
		if payload, err = json.Marshal(body); err != nil {
			return fmt.Errorf("%s %s: %w", method, path, err)
		}
	}
	const attempts = 6
	var last error
	for attempt := 0; attempt < attempts; attempt++ {
		if attempt > 0 {
			c.sleep(time.Duration(attempt) * 500 * time.Millisecond)
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		request, err := http.NewRequestWithContext(ctx, method, c.base+path, bytes.NewReader(payload))
		if err != nil {
			return fmt.Errorf("%s %s: %w", method, path, err)
		}
		request.Header.Set("Accept", "application/json")
		if payload != nil {
			request.Header.Set("Content-Type", "application/json")
		}
		if c.bearer != "" {
			request.Header.Set("Authorization", "Bearer "+c.bearer)
		}
		if c.reason && method != http.MethodGet {
			request.Header.Set("Elitea-Reason-Code", "maintenance")
			request.Header.Set("Elitea-Reason", url.PathEscape("load test data"))
		}
		traffic.requests.Add(1)
		response, err := c.hc.Do(request)
		if err != nil {
			traffic.transport.Add(1)
			// A transport error names the host the caller typed, never a secret.
			last = fmt.Errorf("%s %s: %s", method, path, redactURLError(err))
			continue
		}
		raw, readErr := io.ReadAll(io.LimitReader(response.Body, 32<<20))
		_ = response.Body.Close()
		if readErr != nil {
			last = fmt.Errorf("%s %s: reading the answer: %w", method, path, readErr)
			continue
		}
		if retryable(response.StatusCode) {
			if response.StatusCode == http.StatusTooManyRequests {
				traffic.tooMany.Add(1)
			} else {
				traffic.unavailable.Add(1)
			}
			last = &apiError{method, path, response.StatusCode, scrub(raw)}
			continue
		}
		if response.StatusCode < 200 || response.StatusCode > 299 {
			return &apiError{method, path, response.StatusCode, scrub(raw)}
		}
		if out == nil || len(bytes.TrimSpace(raw)) == 0 {
			return nil
		}
		if err := json.Unmarshal(raw, out); err != nil {
			return fmt.Errorf("%s %s: the answer is not the JSON expected: %w", method, path, err)
		}
		return nil
	}
	return last
}

func redactURLError(err error) string {
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		return urlErr.Err.Error()
	}
	return err.Error()
}

// isStatus reports whether err is a refusal with this status.
func isStatus(err error, status int) bool {
	var api *apiError
	return errors.As(err, &api) && api.Status == status
}
