package api_test

// The mode in the address of the console (the `{mode}` and `{scope}` routes).
//
// A URL names the administration mode `console`. The stored name `administration`
// is not a URL value: a route that takes the parameter must treat it as any
// other word it does not know. This test sends every such route of the composed
// router the old value and a made-up word, with every permission, and holds the
// two answers equal (the status, and the modes the route asked permissions in).
// A route that read the stored name from its address would answer the first as
// the administration mode and the second as nothing.

import (
	"slices"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/adminsurface"
)

const (
	storedModeSpelling = "administration"
	unknownModeWord    = "zz_unknown_mode"
)

func modeParams(value string) map[string]string {
	return map[string]string{"mode": value, "scope": value}
}

func callModes(answer adminsurface.Answer) []string {
	var modes []string
	for _, call := range answer.Calls {
		modes = append(modes, call.Mode)
	}
	slices.Sort(modes)
	return slices.Compact(modes)
}

func TestEveryModeRouteTreatsTheStoredNameAsAnUnknownWord(t *testing.T) {
	driven := drivenComposedSurface(t)
	checked := 0
	for _, route := range consoleRoutes(t) {
		if !strings.Contains(route.Pattern, "{mode}") && !strings.Contains(route.Pattern, "{scope}") {
			continue
		}
		checked++
		send := func(value string) adminsurface.Answer {
			return adminsurface.Send(driven.composed.Handler, route, adminsurface.Variant{Params: modeParams(value)}, driven.opts, adminaccess.Names())
		}
		old, unknown := send(storedModeSpelling), send(unknownModeWord)
		if old.Status != unknown.Status {
			t.Errorf("%s: the stored name answers %d, an unknown word %d", route, old.Status, unknown.Status)
		}
		if !slices.Equal(callModes(old), callModes(unknown)) {
			t.Errorf("%s: the stored name asks permissions in %v, an unknown word in %v", route, callModes(old), callModes(unknown))
		}
	}
	if checked < 60 {
		t.Fatalf("checked %d routes with a mode or scope parameter", checked)
	}
}

// The value that does name the mode is answered as the administration mode: the
// routes that take the parameter ask permissions in it.
func TestTheConsoleValueNamesTheAdministrationMode(t *testing.T) {
	driven := drivenComposedSurface(t)
	asked := 0
	for _, route := range consoleRoutes(t) {
		if !strings.Contains(route.Pattern, "{mode}") && !strings.Contains(route.Pattern, "{scope}") {
			continue
		}
		answer := adminsurface.Send(driven.composed.Handler, route, adminsurface.Variant{Params: modeParams("console")}, driven.opts, adminaccess.Names())
		if slices.Contains(callModes(answer), adminaccess.ModeAdministration) {
			asked++
		}
	}
	if asked < 20 {
		t.Errorf("only %d routes asked permissions in the administration mode for the value console", asked)
	}
}
