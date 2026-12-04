package config

import (
	"reflect"
	"testing"
)

// GATEWAY_FIRST_PARTY_ENGINES (ADR-0058 E1.19): unset is the shipped
// engines, set and empty trusts none, and a malformed entry is refused.
func TestFirstPartyEnginesFromEnv(t *testing.T) {
	cases := []struct {
		name    string
		raw     string
		set     bool
		want    []string
		wantErr bool
	}{
		{"unset", "", false, []string{"deepwiki", "inventory"}, false},
		{"set and empty trusts none", "", true, []string{}, false},
		{"spaces only trusts none", "  ", true, []string{}, false},
		{"one engine", "inventory", true, []string{"inventory"}, false},
		{"spaces and empty entries", " deepwiki , ,my_engine-2", true, []string{"deepwiki", "my_engine-2"}, false},
		{"upper case refused", "Deepwiki", true, nil, true},
		{"prefix refused", "engine:deepwiki", true, nil, true},
		{"inner space refused", "deep wiki", true, nil, true},
		{"too long refused", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", true, nil, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := FirstPartyEnginesFromEnv(func(string) (string, bool) { return tc.raw, tc.set })
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tc.wantErr)
			}
			if !tc.wantErr && !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("engines = %q, want %q", got, tc.want)
			}
		})
	}
}
