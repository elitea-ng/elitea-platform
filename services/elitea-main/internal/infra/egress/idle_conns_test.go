package egress

import (
	"testing"
)

func TestGuardTransportKeepsIdleConnectionsPerHost(t *testing.T) {
	g := guardWithHosts(t, true, map[string]string{"receiver.example": "203.0.113.5"})
	if got := g.Transport().MaxIdleConnsPerHost; got != 32 {
		t.Fatalf("MaxIdleConnsPerHost = %d, want 32 (net/http's own default is 2)", got)
	}
}

func TestSetIdlePerHostReachesTheNextTransport(t *testing.T) {
	t.Cleanup(func() { SetIdlePerHost(DefaultIdlePerHost) })
	g := guardWithHosts(t, true, map[string]string{"receiver.example": "203.0.113.5"})
	SetIdlePerHost(7)
	if got := g.Transport().MaxIdleConnsPerHost; got != 7 {
		t.Fatalf("MaxIdleConnsPerHost = %d, want 7", got)
	}
	SetIdlePerHost(0) // not a value: the setting stays
	if got := g.Transport().MaxIdleConnsPerHost; got != 7 {
		t.Fatalf("MaxIdleConnsPerHost = %d after SetIdlePerHost(0), want 7", got)
	}
}

func TestIdlePerHostFromEnv(t *testing.T) {
	lookup := func(value string, set bool) func(string) (string, bool) {
		return func(key string) (string, bool) {
			if key == IdlePerHostEnv {
				return value, set
			}
			return "", false
		}
	}
	for name, tc := range map[string]struct {
		value string
		set   bool
		want  int
	}{
		"unset":  {set: false, want: 32},
		"empty":  {value: "", set: true, want: 32},
		"valid":  {value: "64", set: true, want: 64},
		"one":    {value: "1", set: true, want: 1},
		"bounds": {value: "4096", set: true, want: 4096},
	} {
		if got, err := IdlePerHostFromEnv(lookup(tc.value, tc.set)); err != nil || got != tc.want {
			t.Errorf("%s: got %d, %v; want %d", name, got, err, tc.want)
		}
	}
	for _, bad := range []string{"0", "-1", "4097", "abc", "08", "3.5", " 4"} {
		if _, err := IdlePerHostFromEnv(lookup(bad, true)); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
}
