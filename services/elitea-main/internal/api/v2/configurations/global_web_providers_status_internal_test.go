package configurations

import "testing"

// A web provider row is not an AI provider row: the admission that writes the
// `status_ok` column manages none of them, so the column stays false for a key
// that works. The listing says "in order" from the row itself: a key is set
// and sealed in the vault.
func TestAWebProviderKeyReadsInOrderWhenItIsSealed(t *testing.T) {
	surface := webProviderSurfaces[0]
	for _, test := range []struct {
		name string
		data string
		want bool
	}{
		{"a sealed key", `{"api_key":"{{secret.platform_tavily_key}}"}`, true},
		{"a sealed key with blanks around it", `{"api_key":"  {{secret.platform_tavily_key}} "}`, true},
		{"a key in the row, not in the vault", `{"api_key":"tvly-literal"}`, false},
		{"no key", `{"api_key":""}`, false},
		{"no api_key field", `{}`, false},
		{"unreadable data", `not json`, false},
	} {
		item := webProviderReport(surface, []byte(test.data))
		if item.StatusOK != test.want {
			t.Errorf("%s: status_ok = %v, want %v", test.name, item.StatusOK, test.want)
		}
	}
}
