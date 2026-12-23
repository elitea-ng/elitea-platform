package objectids_test

import (
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// kind is one id type seen through plain functions, so that one table checks
// all eight.
type kind struct {
	name    string
	parse   func(string) (int64, error)
	parse32 func(string) (int64, error)
	json    func(string) (string, error) // unmarshal text, marshal again
	text    func(int64) string
	flags   func(int64) (zero, valid bool)
	compare func(a, b int64) int
}

var inputs = []string{
	"0", "1", "7", "007", "+7", "-7", "-0", "+0", "9223372036854775807", "9223372036854775808",
	"-9223372036854775808", "-9223372036854775809", "2147483647", "2147483648", "-2147483648",
	"-2147483649", "", " 7", "7 ", "0x7", "1_000", "7.0", "1e3", "abc", "7a", "٣", "\x00", "--7",
}

func TestParsingIsStrconvParseInt(t *testing.T) {
	for _, k := range kinds() {
		for _, in := range inputs {
			for _, bits := range []int{32, 64} {
				want, wantErr := strconv.ParseInt(in, 10, bits)
				parse := k.parse
				if bits == 32 {
					parse = k.parse32
				}
				got, err := parse(in)
				if got != want || (err == nil) != (wantErr == nil) || (err != nil && err.Error() != wantErr.Error()) {
					t.Errorf("%s bits %d %q: got %d, %v; want %d, %v", k.name, bits, in, got, err, want, wantErr)
				}
			}
		}
	}
}

func TestTextIsTheNumber(t *testing.T) {
	for _, k := range kinds() {
		for _, n := range []int64{0, 5, -5, 9223372036854775807} {
			if got, want := k.text(n), strconv.FormatInt(n, 10); got != want {
				t.Errorf("%s %d: %q, want %q", k.name, n, got, want)
			}
		}
	}
}

// JSON and the database need no code, and these tests keep it so: a change to a
// struct or a method set that alters either fails here.
func TestJSONIsThatOfAnInt64(t *testing.T) {
	for _, k := range kinds() {
		for _, in := range []string{"7", "-3", "0", "null", `"7"`, "7.5", "1e2", "true", `{}`, "9223372036854775808"} {
			var plain int64
			wantErr := json.Unmarshal([]byte(in), &plain)
			got, err := k.json(in)
			// The one difference: the decoder names the type in its message.
			if err != nil && wantErr != nil {
				err = fmt.Errorf("%s", strings.ReplaceAll(err.Error(), "objectids."+k.name, "int64"))
			}
			if (err == nil) != (wantErr == nil) || (err != nil && err.Error() != wantErr.Error()) {
				t.Errorf("%s %s: error %v, an int64 gives %v", k.name, in, err, wantErr)
			}
			if wantOut, _ := json.Marshal(plain); err == nil && got != string(wantOut) {
				t.Errorf("%s %s: wrote %s, an int64 writes %s", k.name, in, got, wantOut)
			}
		}
	}
}

func TestDatabaseAndLogSeeAnInteger(t *testing.T) {
	converted, err := driver.DefaultParameterConverter.ConvertValue(objectids.ToolkitIDFromInt64(42))
	if err != nil || converted != int64(42) {
		t.Fatalf("database/sql sends %#v, %v", converted, err)
	}
	if got := slog.AnyValue(objectids.SkillIDFromInt64(3)).Kind(); got == slog.KindString {
		t.Fatalf("log/slog writes a SkillID as text (%v)", got)
	}
	if got := fmt.Sprintf("%d %v", objectids.ProjectIDFromInt64(9), objectids.ProjectIDFromInt64(9)); got != "9 9" {
		t.Fatalf("got %q", got)
	}
}

func TestZeroValidAndOrder(t *testing.T) {
	for _, k := range kinds() {
		for n, want := range map[int64][2]bool{0: {true, false}, 1: {false, true}, -1: {false, false}} {
			if zero, valid := k.flags(n); zero != want[0] || valid != want[1] {
				t.Errorf("%s %d: zero %v valid %v", k.name, n, zero, valid)
			}
		}
		if k.compare(1, 2) >= 0 || k.compare(2, 1) <= 0 || k.compare(3, 3) != 0 {
			t.Errorf("%s: Compare is not an order", k.name)
		}
	}
}

func TestMapKeyAndEquality(t *testing.T) {
	seen := map[objectids.ProjectID]string{objectids.ProjectIDFromInt64(3): "three"}
	parsed, err := objectids.ParseProjectID("003")
	if err != nil || seen[parsed] != "three" {
		t.Fatalf("003 is not the key 3: %v", err)
	}
	var zero objectids.ProjectID
	if zero != objectids.ProjectIDFromInt64(0) || !zero.IsZero() {
		t.Fatal("the zero value is not 0")
	}
}

func kinds() []kind {
	return []kind{
		kindOf("ProjectID", objectids.ParseProjectID, objectids.ParseProjectID32, objectids.ProjectIDFromInt64),
		kindOf("ConversationID", objectids.ParseConversationID, objectids.ParseConversationID32, objectids.ConversationIDFromInt64),
		kindOf("ApplicationID", objectids.ParseApplicationID, objectids.ParseApplicationID32, objectids.ApplicationIDFromInt64),
		kindOf("ApplicationVersionID", objectids.ParseApplicationVersionID, objectids.ParseApplicationVersionID32, objectids.ApplicationVersionIDFromInt64),
		kindOf("ToolkitID", objectids.ParseToolkitID, objectids.ParseToolkitID32, objectids.ToolkitIDFromInt64),
		kindOf("SkillID", objectids.ParseSkillID, objectids.ParseSkillID32, objectids.SkillIDFromInt64),
		kindOf("SkillVersionID", objectids.ParseSkillVersionID, objectids.ParseSkillVersionID32, objectids.SkillVersionIDFromInt64),
		kindOf("AgentTeamID", objectids.ParseAgentTeamID, objectids.ParseAgentTeamID32, objectids.AgentTeamIDFromInt64),
	}
}

// id is what every id type offers; the tests need no more than this.
type id[T any] interface {
	~int64
	IsZero() bool
	Valid() bool
	Compare(T) int
	String() string
}

func kindOf[T id[T]](name string, parse, parse32 func(string) (T, error), from func(int64) T) kind {
	number := func(f func(string) (T, error)) func(string) (int64, error) {
		return func(s string) (int64, error) {
			v, err := f(s)
			return int64(v), err
		}
	}
	return kind{
		name: name, parse: number(parse), parse32: number(parse32),
		json: func(s string) (string, error) {
			var v T
			if err := json.Unmarshal([]byte(s), &v); err != nil {
				return "", err
			}
			out, err := json.Marshal(v)
			return string(out), err
		},
		text: func(n int64) string {
			v := from(n)
			shown := any(v)
			a, b := fmt.Sprintf("%d", shown), fmt.Sprintf("%v", shown)
			if a != b || b != v.String() {
				return "inconsistent " + a + " " + b + " " + v.String()
			}
			return a
		},
		flags:   func(n int64) (bool, bool) { return from(n).IsZero(), from(n).Valid() },
		compare: func(a, b int64) int { return from(a).Compare(from(b)) },
	}
}
