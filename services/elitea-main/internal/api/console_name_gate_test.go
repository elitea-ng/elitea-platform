package api_test

// Gate 1 of the rename (epic 4671): the old name of the console is in no
// address. Every route of the composed router and every path of the API
// description is read; none has a segment that is the old group `admin` or the
// old mode value `administration`, and none starts with the old group. Parts of
// a longer word are not segments: `admin_scopes` and `administration_roles`
// name things that are stored and stay.
//
// The cases that are about text a person reads are gate 2
// (scripts/ci/check-console-words.mjs).

import (
	"sort"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/generated"
)

// oldAddressSegments are the whole segments an address must not hold.
var oldAddressSegments = map[string]bool{"admin": true, "administration": true}

func holdsOldSegment(pattern string) bool {
	for _, segment := range strings.Split(pattern, "/") {
		if oldAddressSegments[segment] {
			return true
		}
	}
	return false
}

func TestNoRouteOfTheRouterHoldsTheOldName(t *testing.T) {
	var offenders []string
	for _, route := range drivenComposedSurface(t).composed.Routes {
		if holdsOldSegment(route.Pattern) {
			offenders = append(offenders, route.String())
		}
	}
	sort.Strings(offenders)
	if len(offenders) > 0 {
		t.Fatalf("%d routes still hold the old name:\n%s", len(offenders), strings.Join(offenders, "\n"))
	}
}

func TestNoPathOfTheAPIDescriptionHoldsTheOldName(t *testing.T) {
	spec, err := generated.GetSpec()
	if err != nil {
		t.Fatal(err)
	}
	var offenders []string
	for path := range spec.Paths.Map() {
		if holdsOldSegment(path) {
			offenders = append(offenders, path)
		}
	}
	sort.Strings(offenders)
	if len(offenders) > 0 {
		t.Fatalf("%d paths of v2.yaml still hold the old name:\n%s", len(offenders), strings.Join(offenders, "\n"))
	}
	if spec.Paths.Len() < 500 {
		t.Fatalf("read %d paths; the description holds far more", spec.Paths.Len())
	}
}
