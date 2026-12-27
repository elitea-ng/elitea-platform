package assistantguard_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/assistantgrant"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/transport/assistantguard"
)

const credential = assistantgrant.CredentialPrefix + "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"

func TestTheTwoMethodsThatAcceptTheGrantAreTheAdminToolCalls(t *testing.T) {
	want := []string{
		"/elitea.runtime.v1.InternalToolService/ListAdminTools",
		"/elitea.runtime.v1.InternalToolService/CallAdminTool",
	}
	got := assistantguard.AdminToolMethods()
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("the methods that accept the grant are %v, want %v", got, want)
	}
}

func TestAnHTTPRequestThatCarriesTheGrantIsRefusedWhereverItIs(t *testing.T) {
	reached := false
	handler := assistantguard.Middleware(nil)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		reached = true
		w.WriteHeader(http.StatusNoContent)
	}))
	for name, shape := range map[string]func(*http.Request){
		"bearer":              func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+credential) },
		"any other scheme":    func(r *http.Request) { r.Header.Set("Authorization", "Basic "+credential) },
		"another header":      func(r *http.Request) { r.Header.Set("X-Api-Key", credential) },
		"the grant's own key": func(r *http.Request) { r.Header.Set(assistantguard.MetadataKey, "x") },
		"a cookie":            func(r *http.Request) { r.Header.Set("Cookie", "session="+credential) },
		"a query value":       func(r *http.Request) { r.URL.RawQuery = "token=" + credential },
		"an escaped query":    func(r *http.Request) { r.URL.RawQuery = "token=eag1%2EAAAA" },
	} {
		t.Run(name, func(t *testing.T) {
			reached = false
			request := httptest.NewRequest(http.MethodGet, "/api/v2/anything", nil)
			shape(request)
			recorder := httptest.NewRecorder()
			handler.ServeHTTP(recorder, request)
			if reached || recorder.Code != http.StatusForbidden {
				t.Fatalf("reached=%v status=%d, want a refusal before the route", reached, recorder.Code)
			}
			var body struct {
				Code string `json:"code"`
			}
			if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil || body.Code != "admin_assistant.grant_not_accepted" {
				t.Fatalf("body %q: code %q (%v)", recorder.Body.String(), body.Code, err)
			}
		})
	}
	t.Run("a request without it passes", func(t *testing.T) {
		reached = false
		request := httptest.NewRequest(http.MethodGet, "/api/v2/anything?a=b", nil)
		request.Header.Set("Authorization", "Bearer eio1.something")
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, request)
		if !reached || recorder.Code != http.StatusNoContent {
			t.Fatalf("reached=%v status=%d", reached, recorder.Code)
		}
	})
}

func call(t *testing.T, method string, md metadata.MD, allowed ...string) (reached bool, err error) {
	t.Helper()
	ctx := metadata.NewIncomingContext(context.Background(), md)
	_, err = assistantguard.UnaryInterceptor(allowed...)(ctx, nil, &grpc.UnaryServerInfo{FullMethod: method},
		func(context.Context, any) (any, error) { reached = true; return nil, nil })
	return reached, err
}

func TestAGRPCCallThatCarriesTheGrantIsRefusedExceptOnTheTwoMethods(t *testing.T) {
	allowed := assistantguard.AdminToolMethods()
	own := metadata.Pairs(assistantguard.MetadataKey, credential, "authorization", "Bearer eio1.run")
	for _, method := range []string{
		"/elitea.runtime.v1.InternalToolService/CallTool",
		"/elitea.runtime.v1.InternalToolService/ListProviderTools",
		"/elitea.llm.v1.ModelService/ChatCompletions",
		"/grpc.health.v1.Health/Check",
	} {
		reached, err := call(t, method, own, allowed...)
		if reached || status.Code(err) != codes.PermissionDenied {
			t.Errorf("%s: reached=%v err=%v, want PermissionDenied before the handler", method, reached, err)
		}
	}
	for _, method := range allowed {
		if reached, err := call(t, method, own, allowed...); !reached || err != nil {
			t.Errorf("%s: reached=%v err=%v, want it served", method, reached, err)
		}
		// Even there, the credential is accepted in the grant's own key only.
		for name, md := range map[string]metadata.MD{
			"in the bearer":      metadata.Pairs("authorization", "Bearer "+credential),
			"in another key":     metadata.Pairs("x-elitea-internal-obo", credential),
			"beside its own key": metadata.Pairs(assistantguard.MetadataKey, credential, "x-other", credential),
		} {
			if reached, err := call(t, method, md, allowed...); reached || status.Code(err) != codes.PermissionDenied {
				t.Errorf("%s %s: reached=%v err=%v, want PermissionDenied", method, name, reached, err)
			}
		}
	}
	// A listener that serves no method for the grant refuses it on all.
	if reached, err := call(t, allowed[0], own); reached || status.Code(err) != codes.PermissionDenied {
		t.Errorf("no allowed methods: reached=%v err=%v", reached, err)
	}
	// A call without the credential is not this guard's business.
	if reached, err := call(t, "/elitea.llm.v1.ModelService/ChatCompletions", metadata.Pairs("authorization", "Bearer eio1.run"), allowed...); !reached || err != nil {
		t.Errorf("a call without the grant: reached=%v err=%v", reached, err)
	}
}

type stream struct {
	grpc.ServerStream
	ctx context.Context
}

func (s stream) Context() context.Context { return s.ctx }

func TestAStreamThatCarriesTheGrantIsRefused(t *testing.T) {
	ctx := metadata.NewIncomingContext(context.Background(), metadata.Pairs(assistantguard.MetadataKey, credential))
	reached := false
	err := assistantguard.StreamInterceptor(assistantguard.AdminToolMethods()...)(nil, stream{ctx: ctx},
		&grpc.StreamServerInfo{FullMethod: "/elitea.runtime.v1.InternalToolService/CallTool"},
		func(any, grpc.ServerStream) error { reached = true; return nil })
	if reached || status.Code(err) != codes.PermissionDenied {
		t.Fatalf("reached=%v err=%v", reached, err)
	}
}

// The prefix is a credential where a token starts, and not inside a longer word
// or number: an ordinary value that holds the same letters is not refused.
func TestOnlyAValueThatStartsATokenWithThePrefixCarriesTheGrant(t *testing.T) {
	for value, want := range map[string]bool{
		"eag1.abc":                    true,
		"Bearer eag1.abc":             true,
		"session=x; grant=eag1.abc":   true,
		`{"grant":"eag1.abc"}`:        true,
		"a=1&grant=eag1.abc&b=2":      true,
		"x eag1.abc eag1.def":         true,
		"release-eag1.5":              false,
		"beag1.5":                     false,
		"name_eag1.txt":               false,
		"1.eag1.2":                    false,
		"video/mp4; codecs=avc1.eag1": false,
		"":                            false,
		"eag1":                        false,
		"my.eag1.x then eag1.abc":     true,
	} {
		if got := assistantguard.Carries(value); got != want {
			t.Errorf("Carries(%q) = %v, want %v", value, got, want)
		}
	}
}
