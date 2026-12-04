package accesssignal

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

type recorder struct{ got []Refusal }

func (r *recorder) AccessRefused(x Refusal) { r.got = append(r.got, x) }

func serve(sink Sink, key ClientKeyFunc, h http.HandlerFunc) {
	Middleware(sink, key)(h).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/x", nil))
}

func TestEmitFillsTheClientKeyFromTheRequest(t *testing.T) {
	sink := &recorder{}
	calls := 0
	key := func(*http.Request) (string, bool) { calls++; return "203.0.113.7", true }
	serve(sink, key, func(_ http.ResponseWriter, r *http.Request) {
		Emit(r.Context(), Refusal{Kind: KindAuthzDenied})
		Emit(r.Context(), Refusal{Kind: KindAuthzDenied})
	})
	if len(sink.got) != 2 || sink.got[0].ClientKey != "203.0.113.7" || sink.got[0].Time.IsZero() {
		t.Fatalf("refusals = %+v", sink.got)
	}
	if calls != 1 {
		t.Fatalf("the client key was resolved %d times, want once per request", calls)
	}
}

func TestNoAddressWhenTheResolverCannotInterpretTheRequest(t *testing.T) {
	sink := &recorder{}
	serve(sink, func(*http.Request) (string, bool) { return "198.51.100.9", false }, func(_ http.ResponseWriter, r *http.Request) {
		Emit(r.Context(), Refusal{Kind: KindAuthzDenied})
	})
	if len(sink.got) != 1 || sink.got[0].ClientKey != "" {
		t.Fatalf("refusals = %+v, want no address", sink.got)
	}
	sink = &recorder{}
	serve(sink, nil, func(_ http.ResponseWriter, r *http.Request) { Emit(r.Context(), Refusal{Kind: KindAuthzDenied}) })
	if len(sink.got) != 1 || sink.got[0].ClientKey != "" {
		t.Fatalf("no resolver: %+v", sink.got)
	}
}

func TestARequestThatRefusesNothingResolvesNothing(t *testing.T) {
	calls := 0
	serve(&recorder{}, func(*http.Request) (string, bool) { calls++; return "", false }, func(http.ResponseWriter, *http.Request) {})
	if calls != 0 {
		t.Fatalf("resolved %d times for a request with no refusal", calls)
	}
}

func TestNoSinkIsAPassThrough(t *testing.T) {
	serve(nil, nil, func(_ http.ResponseWriter, r *http.Request) {
		if SinkFrom(r.Context()) != nil || ClientKey(r.Context()) != "" {
			t.Fatal("a nil sink put something on the context")
		}
		Emit(r.Context(), Refusal{Kind: KindAuthzDenied})
	})
}
