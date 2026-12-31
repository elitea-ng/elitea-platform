package objectroots_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/elitea-ng/elitea-platform/libs/go/objcrypt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/objectroots"
)

func noSleep(context.Context, time.Duration) error { return nil }

func TestStatusKind(t *testing.T) {
	for status, want := range map[int]error{
		400: objectroots.ErrRefused, 401: objectroots.ErrRefused, 403: objectroots.ErrRefused, 404: objectroots.ErrRefused,
		408: objectroots.ErrUnreachable, 425: objectroots.ErrUnreachable, 429: objectroots.ErrUnreachable,
		500: objectroots.ErrUnreachable, 503: objectroots.ErrUnreachable, 504: objectroots.ErrUnreachable,
	} {
		require.Equal(t, want, objectroots.StatusKind(status), status)
	}
}

func TestMisconfiguredIsARefusalAndNotUnreachable(t *testing.T) {
	err := objectroots.NewError(objectroots.ErrMisconfigured, "p", "wrap", "x", 0, "")
	require.ErrorIs(t, err, objectroots.ErrRefused)
	require.ErrorIs(t, err, objectroots.ErrMisconfigured)
	require.NotErrorIs(t, err, objectroots.ErrUnreachable)
	require.Equal(t, "refused", objectroots.Outcome(err))
	require.Equal(t, "unreachable", objectroots.Outcome(objectroots.NewError(objectroots.ErrUnreachable, "p", "wrap", "x", 0, "")))
	require.Equal(t, "ok", objectroots.Outcome(nil))
	require.Equal(t, "error", objectroots.Outcome(errors.New("other")))
}

// Only a plain vendor code is kept, so an answer cannot put text into the log.
func TestOnlyAPlainVendorCodeIsKept(t *testing.T) {
	good := objectroots.NewError(objectroots.ErrRefused, "p", "wrap", "x", 400, "InvalidCiphertextException")
	require.Contains(t, good.Error(), "(InvalidCiphertextException)")
	for _, code := range []string{"has space", "arn:aws:kms:eu-west-1:1:key/x", strings.Repeat("a", 65), "a\nb", ""} {
		bad := objectroots.NewError(objectroots.ErrRefused, "p", "wrap", "x", 400, code)
		require.Equal(t, "", bad.Code, code)
		require.NotContains(t, bad.Error(), "arn:")
	}
}

func TestRetryTriesAgainOnlyWhenTheRootIsNotReachable(t *testing.T) {
	policy := objectroots.Policy{Attempts: 4, Sleep: noSleep}
	var calls int
	err := objectroots.Retry(context.Background(), policy, func(context.Context) error {
		calls++
		if calls < 3 {
			return objectroots.NewError(objectroots.ErrUnreachable, "p", "wrap", "down", 503, "")
		}
		return nil
	})
	require.NoError(t, err)
	require.Equal(t, 3, calls)

	calls = 0
	err = objectroots.Retry(context.Background(), policy, func(context.Context) error {
		calls++
		return objectroots.NewError(objectroots.ErrUnreachable, "p", "wrap", "down", 503, "")
	})
	require.ErrorIs(t, err, objectroots.ErrUnreachable)
	require.Equal(t, 4, calls, "the tries are bounded")

	calls = 0
	err = objectroots.Retry(context.Background(), policy, func(context.Context) error {
		calls++
		return objectroots.NewError(objectroots.ErrRefused, "p", "wrap", "no", 403, "")
	})
	require.ErrorIs(t, err, objectroots.ErrRefused)
	require.Equal(t, 1, calls, "a refusal is final")

	calls = 0
	err = objectroots.Retry(context.Background(), policy, func(context.Context) error {
		calls++
		return errors.New("something else")
	})
	require.Error(t, err)
	require.Equal(t, 1, calls)
}

func TestRetryStopsWhenTheContextEndsAndBoundsEachTry(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	var calls int
	err := objectroots.Retry(ctx, objectroots.Policy{Attempts: 5, Sleep: noSleep}, func(context.Context) error {
		calls++
		cancel()
		return objectroots.NewError(objectroots.ErrUnreachable, "p", "wrap", "down", 503, "")
	})
	require.ErrorIs(t, err, objectroots.ErrUnreachable)
	require.Equal(t, 1, calls)

	var remaining time.Duration
	_ = objectroots.Retry(context.Background(), objectroots.Policy{Attempts: 1, AttemptTimeout: 40 * time.Millisecond}, func(c context.Context) error {
		deadline, ok := c.Deadline()
		require.True(t, ok, "each try has its own deadline")
		remaining = time.Until(deadline)
		return nil
	})
	require.LessOrEqual(t, remaining, 40*time.Millisecond)
}

func TestRetryWaitsLessThanTheCapBetweenTries(t *testing.T) {
	var waits []time.Duration
	policy := objectroots.Policy{Attempts: 4, BaseBackoff: 100 * time.Millisecond, MaxBackoff: 250 * time.Millisecond,
		Sleep: func(_ context.Context, d time.Duration) error { waits = append(waits, d); return nil }}
	_ = objectroots.Retry(context.Background(), policy, func(context.Context) error {
		return objectroots.NewError(objectroots.ErrUnreachable, "p", "wrap", "down", 503, "")
	})
	require.Len(t, waits, 3)
	caps := []time.Duration{100 * time.Millisecond, 200 * time.Millisecond, 250 * time.Millisecond}
	for i, wait := range waits {
		require.Positive(t, wait)
		require.LessOrEqual(t, wait, caps[i])
	}
}

func TestThePinnedClientReachesOnlyItsHostAndFollowsNoRedirect(t *testing.T) {
	var elsewhere atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { elsewhere.Add(1) }))
	defer other.Close()
	home := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, other.URL, http.StatusFound)
			return
		}
		_, _ = w.Write([]byte("ok"))
	}))
	defer home.Close()
	homeURL, err := url.Parse(home.URL)
	require.NoError(t, err)
	client := objectroots.PinTransport(http.DefaultTransport, homeURL.Host)

	request, err := objectroots.NewRequest(context.Background(), home.URL+"/x", "application/json", []byte("{}"))
	require.NoError(t, err)
	reply, err := objectroots.Do(client, "p", "wrap", request)
	require.NoError(t, err)
	require.Equal(t, 200, reply.Status)
	require.Equal(t, "ok", string(reply.Body))

	request, _ = objectroots.NewRequest(context.Background(), other.URL, "application/json", nil)
	_, err = objectroots.Do(client, "p", "wrap", request)
	require.ErrorIs(t, err, objectroots.ErrMisconfigured)
	require.Zero(t, elsewhere.Load())

	request, _ = objectroots.NewRequest(context.Background(), home.URL+"/redirect", "application/json", nil)
	reply, err = objectroots.Do(client, "p", "wrap", request)
	require.NoError(t, err)
	require.Equal(t, http.StatusFound, reply.Status, "the redirect is an answer, and it is not followed")
	require.Zero(t, elsewhere.Load())
}

func TestAnAnswerAboveTheLimitIsRefused(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(strings.Repeat("a", objectroots.MaxResponseBytes+10)))
	}))
	defer server.Close()
	serverURL, _ := url.Parse(server.URL)
	client := objectroots.PinTransport(http.DefaultTransport, serverURL.Host)
	request, _ := objectroots.NewRequest(context.Background(), server.URL, "application/json", nil)
	_, err := objectroots.Do(client, "p", "wrap", request)
	require.ErrorIs(t, err, objectroots.ErrRefused)
}

// No connection, no name, a timeout: all are a root that is not there, and the
// text of the cause (it holds the URL) is not in the error.
func TestAConnectionThatFailsIsUnreachableAndCarriesNoAddress(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	serverURL, _ := url.Parse(server.URL)
	address := server.URL
	server.Close()
	client := objectroots.PinTransport(http.DefaultTransport, serverURL.Host)
	request, _ := objectroots.NewRequest(context.Background(), address+"/secret-path", "application/json", nil)
	_, err := objectroots.Do(client, "p", "wrap", request)
	require.ErrorIs(t, err, objectroots.ErrUnreachable)
	require.NotContains(t, err.Error(), "secret-path")
	require.NotContains(t, err.Error(), serverURL.Host)
}

func TestTheGuardWantsAHostAndHttps(t *testing.T) {
	_, err := objectroots.NewHTTPClient(&url.URL{Scheme: "https"}, nil)
	require.Error(t, err)
	endpoint, _ := url.Parse("https://kms.example.test")
	client, err := objectroots.NewHTTPClient(endpoint, nil)
	require.NoError(t, err)
	request, _ := objectroots.NewRequest(context.Background(), "http://kms.example.test/", "application/json", nil)
	_, err = objectroots.Do(client, "p", "wrap", request)
	require.Error(t, err, "plain http is not sent")
	request, _ = objectroots.NewRequest(context.Background(), "https://other.example.test/", "application/json", nil)
	_, err = objectroots.Do(client, "p", "wrap", request)
	require.ErrorIs(t, err, objectroots.ErrMisconfigured)
}

func TestTheBindingNamesThePurposeTheProjectAndTheVersion(t *testing.T) {
	project, err := objectids.ParseProjectID("0f0e0d0c-0b0a-4908-8706-050403020100")
	require.NoError(t, err)
	require.Equal(t, "elitea/object-store/project-kek/v1|0f0e0d0c-0b0a-4908-8706-050403020100|7",
		objectroots.Binding(objcrypt.KeyRef{Project: project, Version: 7}))
	require.NotEqual(t, objectroots.Binding(objcrypt.KeyRef{Project: project, Version: 7}),
		objectroots.Binding(objcrypt.KeyRef{Project: project, Version: 8}))
}

type stubRoot struct{ err error }

func (s stubRoot) KeyID() string { return "stub" }
func (s stubRoot) Wrap(context.Context, objcrypt.KeyRef, []byte) (objcrypt.WrappedKey, error) {
	return objcrypt.WrappedKey{}, s.err
}
func (s stubRoot) Unwrap(context.Context, objcrypt.KeyRef, objcrypt.WrappedKey) ([]byte, error) {
	return nil, s.err
}

func TestTheMetricCountsEveryCallByProviderOperationAndOutcome(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	meter := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)).Meter("test")
	metrics := objectroots.NewMetrics(meter)
	ok := objectroots.Instrument("transit", stubRoot{}, metrics)
	down := objectroots.Instrument("awskms", stubRoot{objectroots.NewError(objectroots.ErrUnreachable, "awskms", "wrap", "x", 503, "")}, metrics)
	refused := objectroots.Instrument("gcpkms", stubRoot{objectroots.NewError(objectroots.ErrRefused, "gcpkms", "unwrap", "x", 403, "")}, metrics)
	ctx := context.Background()
	_, _ = ok.Wrap(ctx, objcrypt.KeyRef{}, nil)
	_, _ = down.Wrap(ctx, objcrypt.KeyRef{}, nil)
	_, _ = refused.Unwrap(ctx, objcrypt.KeyRef{}, objcrypt.WrappedKey{})

	var collected metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(ctx, &collected))
	seen := map[string]int64{}
	var histogram bool
	for _, scope := range collected.ScopeMetrics {
		for _, m := range scope.Metrics {
			switch data := m.Data.(type) {
			case metricdata.Sum[int64]:
				require.Equal(t, "elitea.object_key_root.requests", m.Name)
				for _, point := range data.DataPoints {
					p, _ := point.Attributes.Value("provider")
					o, _ := point.Attributes.Value("op")
					r, _ := point.Attributes.Value("outcome")
					seen[p.AsString()+"/"+o.AsString()+"/"+r.AsString()] = point.Value
				}
			case metricdata.Histogram[float64]:
				histogram = m.Name == "elitea.object_key_root.request.duration" && m.Unit == "s"
			}
		}
	}
	require.Equal(t, map[string]int64{"transit/wrap/ok": 1, "awskms/wrap/unreachable": 1, "gcpkms/unwrap/refused": 1}, seen)
	require.True(t, histogram)
	require.Equal(t, stubRoot{}, objectroots.Instrument("x", stubRoot{}, nil), "no metrics: the root as it is")
}
