package repos

import (
	"encoding/json"
	"math"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

func TestIntFromAnyBounds(t *testing.T) {
	for _, test := range []struct {
		value any
		want  int
	}{
		{float64(7), 7}, {float64(math.MaxInt32), math.MaxInt32}, {float64(math.MaxInt32) + 1, 0}, {-1e300, 0}, {7, 7}, {int64(7), 7}, {json.Number("7"), 7},
		{int64(math.MaxInt32), math.MaxInt32}, {int64(math.MaxInt32) + 1, 0}, {int64(math.MinInt32) - 1, 0},
		{json.Number("99999999999999999999"), 0}, {json.Number("x"), 0}, {"7", 0}, {nil, 0},
	} {
		if got := intFromAny(test.value); got != test.want {
			t.Errorf("intFromAny(%v) = %d, want %d", test.value, got, test.want)
		}
	}
}

func TestFrozenProjectIDReadsOnlyCanonicalGUIDText(t *testing.T) {
	project := objectids.ProjectIDFromTestNumber(7)
	for _, test := range []struct {
		value any
		want  objectids.ProjectID
		ok    bool
	}{
		{project.String(), project, true}, {project, project, true},
		{strings.ToUpper(project.String()), objectids.ProjectID{}, false}, {json.Number("7"), objectids.ProjectID{}, false},
		{"7", objectids.ProjectID{}, false}, {"", objectids.ProjectID{}, false}, {objectids.ProjectID{}.String(), objectids.ProjectID{}, false},
		{objectids.ProjectID{}, objectids.ProjectID{}, false}, {nil, objectids.ProjectID{}, false},
	} {
		if got, ok := frozenProjectID(test.value); got != test.want || ok != test.ok {
			t.Errorf("frozenProjectID(%v) = %v, %t, want %v, %t", test.value, got, ok, test.want, test.ok)
		}
	}
}
