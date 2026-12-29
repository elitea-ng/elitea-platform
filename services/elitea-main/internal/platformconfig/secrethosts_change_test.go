package platformconfig_test

import (
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

func TestRequireSecretHostsTurnedOff(t *testing.T) {
	t.Parallel()
	key := platformconfig.KeyRequireSecretHosts
	on := platformconfig.Values{key: true}
	off := platformconfig.Values{key: false}
	for name, c := range map[string]struct {
		prior platformconfig.Values
		saved map[string]any
		want  bool
	}{
		"on to off":                   {on, map[string]any{key: false}, true},
		"off to on":                   {off, map[string]any{key: true}, false},
		"on kept":                     {on, map[string]any{key: true}, false},
		"off kept":                    {off, map[string]any{key: false}, false},
		"nothing stored, off":         {nil, map[string]any{key: false}, false},
		"on, other key saved":         {on, map[string]any{"ignore_default_secret_api": true}, false},
		"stored not a boolean to off": {platformconfig.Values{key: "yes"}, map[string]any{key: false}, true},
	} {
		got, err := platformconfig.RequireSecretHostsTurnedOff(c.prior, c.saved)
		if err != nil || got != c.want {
			t.Errorf("%s: %v, %v, want %v", name, got, err, c.want)
		}
	}
	if _, err := platformconfig.RequireSecretHostsTurnedOff(on, map[string]any{key: "no"}); err == nil {
		t.Error("a saved value that is not a boolean was accepted")
	}
}
