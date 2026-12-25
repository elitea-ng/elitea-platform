package llmproxy

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// The first-party list decides which engines are trusted; another engine is
// a plain, untrusted assembler, and a value outside the bound is none.
func TestFirstPartyListControlsEngineTrust(t *testing.T) {
	defaults := engineSet([]string{"deepwiki", "inventory"})
	cases := []struct {
		value   string
		engines map[string]bool
		want    Assembler
	}{
		{"worker", defaults, Assembler{Name: "worker", Trusted: true}},
		{"engine:deepwiki", defaults, Assembler{Name: "engine:deepwiki", Trusted: true}},
		{"engine:inventory", defaults, Assembler{Name: "engine:inventory", Trusted: true}},
		{"engine:custom", defaults, Assembler{Name: "engine:custom"}},
		{"engine:deepwiki", engineSet([]string{"custom"}), Assembler{Name: "engine:deepwiki"}},
		{"engine:custom", engineSet([]string{" custom ", ""}), Assembler{Name: "engine:custom", Trusted: true}},
		{"engine:", defaults, Assembler{Name: "engine:"}},
		{"person", defaults, Assembler{Name: "person"}},
		{"Worker", defaults, Assembler{}},
		{"engine:x\n", defaults, Assembler{}},
		{"engine:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", defaults, Assembler{}},
	}
	for _, tc := range cases {
		if got := classifyAssembler(tc.value, tc.engines); got != tc.want {
			t.Errorf("%q: got %+v, want %+v", tc.value, got, tc.want)
		}
	}
}

// buildContext keeps the verified assembler on the request context, and only
// a v3 tuple sets one.
func TestBuildContextCarriesTheVerifiedAssembler(t *testing.T) {
	secret := []byte("identity-secret")
	cases := []struct {
		name      string
		assembler string
		rider     string
		opts      []HandlerOption
		want      Assembler
	}{
		{"worker", "worker", "", nil, Assembler{Name: "worker", Trusted: true}},
		{"first-party engine", "engine:deepwiki", "", []HandlerOption{WithFirstPartyEngines([]string{"deepwiki", "inventory"})}, Assembler{Name: "engine:deepwiki", Trusted: true}},
		{"no option trusts no engine", "engine:deepwiki", "", nil, Assembler{Name: "engine:deepwiki"}},
		{"engine not on the configured list", "engine:deepwiki", "", []HandlerOption{WithFirstPartyEngines([]string{"inventory"})}, Assembler{Name: "engine:deepwiki"}},
		{"v2 with a rider header", "", "worker", nil, Assembler{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := NewHandler(nil, nil, secret, tc.opts...)
			r := httptest.NewRequest(http.MethodPost, "/llm/v1/chat/completions", nil)
			SignIdentityHeadersWithAssembler(r.Header, secret, "5", "00000000-0000-0000-0000-000000000001", "", "exec-1", tc.assembler)
			if tc.rider != "" {
				r.Header.Set(headerAssembler, tc.rider)
			}
			ctx, sc, ok := h.buildContext(httptest.NewRecorder(), r, false)
			if !ok {
				t.Fatal("the identity did not verify")
			}
			defer sc.cancel()
			if got := AssemblerFromContext(ctx); got != tc.want {
				t.Fatalf("assembler = %+v, want %+v", got, tc.want)
			}
		})
	}
}
