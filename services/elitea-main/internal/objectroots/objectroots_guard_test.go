package objectroots_test

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/egress"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/objectroots"
)

type fakeResolver map[string]string

func (r fakeResolver) LookupIPAddr(_ context.Context, host string) ([]net.IPAddr, error) {
	if ip, ok := r[host]; ok {
		return []net.IPAddr{{IP: net.ParseIP(ip)}}, nil
	}
	return nil, errors.New("no such host")
}

// A private endpoint of a cloud or an OpenBao in the cluster resolves to a
// private address. Without the setting that is refused; with the range named it
// is allowed. A host name never permits it, and metadata stays refused.
func TestThePrivateEndpointNeedsTheAllowlist(t *testing.T) {
	endpoint, _ := url.Parse("https://kms.example.test")
	resolver := fakeResolver{"kms.example.test": "10.0.0.5", "metadata.example.test": "169.254.169.254"}
	check := func(allow []string, target string) error {
		guard, err := objectroots.Guard(endpoint, allow, egress.WithResolver(resolver))
		if err != nil {
			return err // an entry that the grammar refuses is a refusal too
		}
		return guard.Validate(context.Background(), target)
	}
	require.Error(t, check(nil, "https://kms.example.test/"), "refused without the setting")
	require.NoError(t, check([]string{"10.0.0.0/8"}, "https://kms.example.test/"), "permitted with the range named")
	require.NoError(t, check([]string{"10.0.0.5"}, "https://kms.example.test/"), "permitted with the address named")
	require.Error(t, check([]string{"192.168.0.0/16"}, "https://kms.example.test/"), "another range does not open it")
	require.Error(t, check([]string{"kms.example.test"}, "https://kms.example.test/"), "a host name permits no private address")
	require.Error(t, check([]string{"*.example.test"}, "https://kms.example.test/"), "a wildcard permits none either")
	require.Error(t, check([]string{"169.254.0.0/16", "10.0.0.0/8"}, "https://metadata.example.test/"), "metadata is refused whatever is named")
	require.Error(t, check([]string{"10.0.0.0/8"}, "http://kms.example.test/"), "plain http is refused")
}

func TestTheAllowlistComesFromTheEnvironment(t *testing.T) {
	look := func(v string) func(string) (string, bool) {
		return func(k string) (string, bool) { return v, k == objectroots.EnvEgressAllowlist }
	}
	entries, err := objectroots.AllowlistFromEnv(look(" 10.0.0.0/8, 172.16.0.5 ,, "))
	require.NoError(t, err)
	require.Equal(t, []string{"10.0.0.0/8", "172.16.0.5"}, entries)
	entries, err = objectroots.AllowlistFromEnv(look(""))
	require.NoError(t, err)
	require.Empty(t, entries)
	_, err = objectroots.AllowlistFromEnv(look("10.0.0.0/8,not a thing!"))
	require.ErrorIs(t, err, objectroots.ErrInvalidAllowlist)
	require.NotContains(t, err.Error(), "not a thing")
	require.Contains(t, err.Error(), objectroots.EnvEgressAllowlist)
}

func TestTheBreakerFailsFastAfterRepeatedOutagesAndProbesAgain(t *testing.T) {
	now := time.Now()
	breaker := &objectroots.Breaker{After: 2, For: 10 * time.Second, Now: func() time.Time { return now }}
	policy := objectroots.Policy{Attempts: 1, Sleep: noSleep, Breaker: breaker}
	var calls int
	down := func(context.Context) error {
		calls++
		return objectroots.NewError(objectroots.ErrUnreachable, "p", "wrap", "down", 503, "")
	}
	require.ErrorIs(t, objectroots.Retry(context.Background(), policy, down), objectroots.ErrUnreachable)
	require.ErrorIs(t, objectroots.Retry(context.Background(), policy, down), objectroots.ErrUnreachable)
	require.Equal(t, 2, calls)

	err := objectroots.Retry(context.Background(), policy, down)
	require.ErrorIs(t, err, objectroots.ErrDown)
	require.ErrorIs(t, err, objectroots.ErrUnreachable, "it is a case of not reachable")
	require.Equal(t, 2, calls, "no request was made while it is marked down")

	now = now.Add(11 * time.Second) // the pause is over: one probe
	require.ErrorIs(t, objectroots.Retry(context.Background(), policy, down), objectroots.ErrUnreachable)
	require.Equal(t, 3, calls)
	require.ErrorIs(t, objectroots.Retry(context.Background(), policy, down), objectroots.ErrDown, "the pause starts again")

	now = now.Add(11 * time.Second)
	require.NoError(t, objectroots.Retry(context.Background(), policy, func(context.Context) error { return nil }))
	require.NoError(t, objectroots.Retry(context.Background(), policy, func(context.Context) error { return nil }), "back to normal")
}

// An answer of any kind shows that the root is there: a refusal resets the count.
func TestARefusalDoesNotCountAsAnOutage(t *testing.T) {
	breaker := &objectroots.Breaker{After: 2, For: time.Hour}
	policy := objectroots.Policy{Attempts: 1, Sleep: noSleep, Breaker: breaker}
	unreachable := func(context.Context) error {
		return objectroots.NewError(objectroots.ErrUnreachable, "p", "w", "x", 503, "")
	}
	refused := func(context.Context) error {
		return objectroots.NewError(objectroots.ErrRefused, "p", "w", "x", 403, "")
	}
	for range 5 {
		_ = objectroots.Retry(context.Background(), policy, unreachable)
		_ = objectroots.Retry(context.Background(), policy, refused)
	}
	require.NotErrorIs(t, objectroots.Retry(context.Background(), policy, refused), objectroots.ErrDown)
}

func TestARetryAfterWithinTheBoundIsHonouredAndOneBeyondItEndsTheCall(t *testing.T) {
	var waits []time.Duration
	policy := objectroots.Policy{Attempts: 3, BaseBackoff: time.Millisecond, MaxBackoff: 2 * time.Millisecond,
		Sleep: func(_ context.Context, d time.Duration) error { waits = append(waits, d); return nil }}
	var calls int
	_ = objectroots.Retry(context.Background(), policy, func(context.Context) error {
		calls++
		return objectroots.NewError(objectroots.ErrUnreachable, "p", "w", "x", 429, "").WithRetryAfter(2 * time.Second)
	})
	require.Equal(t, 3, calls)
	require.Equal(t, []time.Duration{2 * time.Second, 2 * time.Second}, waits)

	waits, calls = nil, 0
	err := objectroots.Retry(context.Background(), policy, func(context.Context) error {
		calls++
		return objectroots.NewError(objectroots.ErrUnreachable, "p", "w", "x", 429, "").WithRetryAfter(time.Minute)
	})
	require.ErrorIs(t, err, objectroots.ErrUnreachable)
	require.Equal(t, 1, calls, "a pause beyond the bound ends the call, it is not waited for")
	require.Empty(t, waits)
}

func TestRetryAfterIsReadFromTheAnswer(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/seconds":
			w.Header().Set("Retry-After", "2")
		case "/date":
			w.Header().Set("Retry-After", time.Now().Add(2500*time.Millisecond).UTC().Format(http.TimeFormat))
		case "/junk":
			w.Header().Set("Retry-After", "soon")
		}
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer server.Close()
	serverURL, _ := url.Parse(server.URL)
	client := objectroots.PinTransport(http.DefaultTransport, serverURL.Host)
	get := func(path string) objectroots.Reply {
		request, _ := objectroots.NewRequest(context.Background(), server.URL+path, "application/json", nil)
		reply, err := objectroots.Do(client, "p", "w", request)
		require.NoError(t, err)
		return reply
	}
	require.Equal(t, 2*time.Second, get("/seconds").RetryAfter)
	require.InDelta(t, 2.0, get("/date").RetryAfter.Seconds(), 1.0)
	require.Zero(t, get("/junk").RetryAfter)
	failure := objectroots.StatusError(get("/seconds"), "p", "w", "busy", "")
	require.ErrorIs(t, failure, objectroots.ErrUnreachable)
	require.Equal(t, 2*time.Second, failure.RetryAfter)
}

// A 200 answer that is a page of a proxy is tried once more, and then reported.
func TestAnAnswerThatIsNotJSONIsTriedOnceMoreAndThenReported(t *testing.T) {
	policy := objectroots.Policy{Attempts: 3, Sleep: noSleep}
	var calls int
	err := objectroots.Retry(context.Background(), policy, func(context.Context) error {
		calls++
		var into map[string]any
		return objectroots.Decode("p", "wrap", objectroots.Reply{Status: 200, Body: []byte("<html><body>Sign in to the network</body></html>")}, &into)
	})
	require.ErrorIs(t, err, objectroots.ErrNotUnderstood)
	require.ErrorIs(t, err, objectroots.ErrUnreachable)
	require.NotErrorIs(t, err, objectroots.ErrRefused)
	require.Equal(t, 2, calls, "once more, and no more")
	require.Contains(t, err.Error(), "not understood")
	require.NotContains(t, err.Error(), "Sign in")

	var into map[string]any
	require.NoError(t, objectroots.Decode("p", "wrap", objectroots.Reply{Body: []byte(`{"a":1}`)}, &into))
}

func TestARowRefusalIsARefusal(t *testing.T) {
	err := objectroots.NewError(objectroots.ErrRowRefused, "p", "unwrap", "x", 400, "")
	require.ErrorIs(t, err, objectroots.ErrRowRefused)
	require.ErrorIs(t, err, objectroots.ErrRefused)
	require.NotErrorIs(t, err, objectroots.ErrUnreachable)
	require.Equal(t, "refused", objectroots.Outcome(err))
}

func TestWithinGivesUpWhenTheContextEnds(t *testing.T) {
	value, err := objectroots.Within(context.Background(), "p", "w", func() (int, error) { return 7, nil })
	require.NoError(t, err)
	require.Equal(t, 7, value)

	release := make(chan struct{})
	defer close(release)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err = objectroots.Within(ctx, "p", "w", func() (int, error) { <-release; return 1, nil })
	require.ErrorIs(t, err, objectroots.ErrUnreachable)
	require.Less(t, time.Since(start), 2*time.Second)
}
