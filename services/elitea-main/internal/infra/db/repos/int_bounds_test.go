package repos

import (
	"encoding/json"
	"math"
	"testing"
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

func TestFrozenProjectIDBounds(t *testing.T) {
	for _, test := range []struct {
		value any
		want  int32
		ok    bool
	}{
		{json.Number("7"), 7, true}, {int64(math.MaxInt32), math.MaxInt32, true},
		{int64(math.MaxInt32) + 1, 0, false}, {int64(1)<<32 + 7, 0, false}, {json.Number("0"), 0, false}, {-1, 0, false},
	} {
		if got, ok := frozenProjectID(test.value); int32(got.Int64()) != test.want || ok != test.ok {
			t.Errorf("frozenProjectID(%v) = %d, %t, want %d, %t", test.value, got, ok, test.want, test.ok)
		}
	}
}
