package platformconfig

import "testing"

func TestRequireSecretHostsFromValues(t *testing.T) {
	if on, err := RequireSecretHostsFromValues(Values{}); on || err != nil {
		t.Fatalf("an absent key is off: %v, %v", on, err)
	}
	if on, err := RequireSecretHostsFromValues(Values{KeyRequireSecretHosts: true}); !on || err != nil {
		t.Fatalf("true is on: %v, %v", on, err)
	}
	if on, err := RequireSecretHostsFromValues(Values{KeyRequireSecretHosts: false}); on || err != nil {
		t.Fatalf("false is off: %v, %v", on, err)
	}
	// A value that is not a boolean is an error, never "off".
	for _, bad := range []any{"true", 1, nil} {
		if _, err := RequireSecretHostsFromValues(Values{KeyRequireSecretHosts: bad}); err == nil {
			t.Errorf("%#v was accepted", bad)
		}
	}
}
