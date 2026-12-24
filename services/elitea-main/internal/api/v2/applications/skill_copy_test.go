package applications

import (
	"encoding/json"
	"math"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

func TestOptionalSkillSourceVersionID(t *testing.T) {
	version, err := objectids.ParseSkillVersionID("0000000a-0000-4000-8000-00000000000b")
	if err != nil {
		t.Fatal(err)
	}
	var none objectids.SkillVersionID
	for _, test := range []struct {
		name string
		raw  any
		want objectids.SkillVersionID
	}{
		{"guid", version.String(), version},
		{"whitespace", " " + version.String() + " ", version},
		{"missing", nil, none}, {"nil guid", "00000000-0000-0000-0000-000000000000", none},
		{"upper case", strings.ToUpper(version.String()), none},
		{"number", float64(42), none}, {"number text", "42", none},
		{"zero", float64(0), none}, {"negative", float64(-1), none},
		{"boolean", true, none}, {"fraction", 1.5, none}, {"decimal string", "1.5", none},
		{"object", map[string]any{"id": 1}, none}, {"array", []any{1}, none},
		{"empty", "", none}, {"malformed", "1; DELETE FROM applications", none},
		{"nan", math.NaN(), none}, {"infinity", math.Inf(1), none},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := optionalSkillSourceVersionID[objectids.SkillVersionID](test.raw); got != test.want {
				t.Fatalf("source ID = %s, want %s", got, test.want)
			}
		})
	}
}

func FuzzOptionalSkillSourceVersionID(f *testing.F) {
	for _, seed := range []string{`"00000000-0000-0000-0000-000000000042"`, `"42"`, `null`, `true`, `1.5`, `2147483648`, `{}`, `[]`} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, raw string) {
		var value any
		if json.Unmarshal([]byte(raw), &value) != nil {
			return
		}
		id := optionalSkillSourceVersionID[objectids.SkillVersionID](value)
		if id.IsZero() {
			return
		}
		if !id.Valid() || optionalSkillSourceVersionID[objectids.SkillVersionID](id.String()) != id {
			t.Fatal("canonical GUID text must read back to the same id")
		}
	})
}
