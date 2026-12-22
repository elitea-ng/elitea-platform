package llmproxy

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/llmproxy/llmproxytest"
)

// TestTheClientSessionReachesTheGatewayOnlyWellFormed: a good label crosses the
// hop, and a bad one is dropped while the model call is still served (#4298).
func TestTheClientSessionReachesTheGatewayOnlyWellFormed(t *testing.T) {
	var got []string
	backend := llmproxytest.Start(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Values(HeaderClientSession)
		w.WriteHeader(http.StatusOK)
	}))
	client := gatewayTo(t, backend, "")

	for name, row := range map[string]struct {
		sent []string
		want []string
	}{
		"a Pi session and directory hash": {[]string{"0193f0aa-1111-7222-8333-444455556666:9f86d081"}, []string{"0193f0aa-1111-7222-8333-444455556666:9f86d081"}},
		"the longest":                     {[]string{strings.Repeat("a", 128)}, []string{strings.Repeat("a", 128)}},
		"too long":                        {[]string{strings.Repeat("a", 129)}, nil},
		"empty":                           {[]string{""}, nil},
		"a line break":                    {[]string{"a\r\nlevel=ERROR forged"}, nil},
		"a NUL":                           {[]string{"a\x00b"}, nil},
		"a space":                         {[]string{"a b"}, nil},
		"a formula":                       {[]string{"-1+2"}, nil},
		"not ASCII":                       {[]string{"séance"}, nil},
		"two values":                      {[]string{"one", "two"}, nil},
	} {
		got = nil
		header := http.Header{HeaderClientSession: slices.Clone(row.sent)}
		response, err := client.ChatCompletions(t.Context(), &Request{Header: header, Body: strings.NewReader(`{}`)})
		if err != nil {
			t.Fatalf("%s: the label failed the model call: %v", name, err)
		}
		_ = response.Body.Close()
		if response.StatusCode != http.StatusOK {
			t.Errorf("%s: status %d, want 200", name, response.StatusCode)
		}
		if !slices.Equal(got, row.want) {
			t.Errorf("%s: the gateway got %q, want %q", name, got, row.want)
		}
	}
}
