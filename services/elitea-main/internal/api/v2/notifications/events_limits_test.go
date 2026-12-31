package notifications

import (
	"strings"
	"testing"
)

func lookupOf(values map[string]string) func(string) (string, bool) {
	return func(name string) (string, bool) { v, ok := values[name]; return v, ok }
}

func TestStreamLimitsFromEnv(t *testing.T) {
	for _, c := range []struct {
		name   string
		env    map[string]string
		want   StreamLimits
		errHas string
	}{
		{"defaults", nil, StreamLimits{64, 4}, ""},
		{"empty values keep defaults", map[string]string{EnvMaxStreams: "", EnvMaxPerUser: ""}, StreamLimits{64, 4}, ""},
		{"both set", map[string]string{EnvMaxStreams: "200", EnvMaxPerUser: "8"}, StreamLimits{200, 8}, ""},
		{"per-user equal to the pod cap", map[string]string{EnvMaxStreams: "4"}, StreamLimits{4, 4}, ""},
		{"per-user above the pod cap", map[string]string{EnvMaxStreams: "3"}, StreamLimits{}, EnvMaxPerUser},
		{"explicit per-user above", map[string]string{EnvMaxStreams: "10", EnvMaxPerUser: "11"}, StreamLimits{}, EnvMaxPerUser},
		{"zero", map[string]string{EnvMaxStreams: "0"}, StreamLimits{}, EnvMaxStreams},
		{"negative", map[string]string{EnvMaxPerUser: "-1"}, StreamLimits{}, EnvMaxPerUser},
		{"not a number", map[string]string{EnvMaxStreams: "many"}, StreamLimits{}, EnvMaxStreams},
		{"not canonical", map[string]string{EnvMaxStreams: "064"}, StreamLimits{}, EnvMaxStreams},
		{"padded", map[string]string{EnvMaxStreams: " 64"}, StreamLimits{}, EnvMaxStreams},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, err := StreamLimitsFromEnv(lookupOf(c.env))
			if c.errHas != "" {
				if err == nil || !strings.Contains(err.Error(), c.errHas) {
					t.Fatalf("error %v, want one naming %s", err, c.errHas)
				}
				return
			}
			if err != nil || got != c.want {
				t.Fatalf("got %+v, %v; want %+v", got, err, c.want)
			}
		})
	}
	if _, err := StreamLimitsFromEnv(nil); err == nil {
		t.Fatal("a nil lookup was accepted")
	}
}

// The configured caps are the ones the route admits with.
func TestRouteAdmitsWithTheConfiguredLimits(t *testing.T) {
	options := routeOptions{limits: DefaultStreamLimits()}
	WithStreamLimits(StreamLimits{MaxStreams: 2, MaxPerUser: 1})(&options)
	gate := newCurrentNotificationAdmission(options.limits.MaxStreams, options.limits.MaxPerUser)
	first, ok := gate.acquire("a")
	if !ok {
		t.Fatal("first stream refused")
	}
	if _, ok := gate.acquire("a"); ok {
		t.Fatal("a second stream of one person was admitted past MaxPerUser=1")
	}
	second, ok := gate.acquire("b")
	if !ok {
		t.Fatal("a second person was refused below MaxStreams=2")
	}
	if _, ok := gate.acquire("c"); ok {
		t.Fatal("a third stream was admitted past MaxStreams=2")
	}
	first()
	second()
}
