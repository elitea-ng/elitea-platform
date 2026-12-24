package tenantschema

import (
	"errors"
	"math"
	"testing"
)

func TestNameAndQuoteOfAProject(t *testing.T) {
	t.Parallel()
	for id, want := range map[int64]string{1: "p_1", 42: "p_42", math.MaxInt64: "p_9223372036854775807"} {
		name, err := NameInt(id)
		if err != nil || name != want {
			t.Errorf("NameInt(%d) = %q, %v, want %q", id, name, err, want)
		}
		quoted, err := QuoteInt(id)
		if err != nil || quoted != `"`+want+`"` {
			t.Errorf("QuoteInt(%d) = %q, %v", id, quoted, err)
		}
		if got := QuoteIntOrInvalid(id); got != quoted {
			t.Errorf("QuoteIntOrInvalid(%d) = %q, want %q", id, got, quoted)
		}
		for _, schema := range []string{name, quoted} {
			if got, ok := ProjectID(schema); !ok || got != id {
				t.Errorf("ProjectID(%q) = %d, %v, want %d", schema, got, ok, id)
			}
		}
	}
}

func TestAnIDThatNamesNoProjectIsRefused(t *testing.T) {
	t.Parallel()
	for _, id := range []string{"", "0", "-1", "007", " 1", "1 ", "abc", `1"`, `1".configuration --`, "1\x00", "12345678901234567890"} {
		if Valid(id) {
			t.Errorf("Valid(%q) = true", id)
		}
		if name, err := Name(id); name != "" || !errors.Is(err, ErrInvalidProjectID) {
			t.Errorf("Name(%q) = %q, %v", id, name, err)
		}
		if quoted, err := Quote(id); quoted != "" || !errors.Is(err, ErrInvalidProjectID) {
			t.Errorf("Quote(%q) = %q, %v", id, quoted, err)
		}
	}
	for _, id := range []int64{0, -1, math.MinInt64} {
		if _, err := QuoteInt(id); err == nil {
			t.Errorf("QuoteInt(%d) accepted", id)
		}
		if got := QuoteIntOrInvalid(id); got != InvalidQuoted {
			t.Errorf("QuoteIntOrInvalid(%d) = %q", id, got)
		}
	}
}

func TestProjectIDReadsOnlyTheCanonicalName(t *testing.T) {
	t.Parallel()
	for _, schema := range []string{
		"", "p_", "1", "p_0", "p_007", "p_-1", "P_1", "public", "pg_catalog", "p_1x", `"p_1`, `p_1"`, `""p_1""`,
		`"p_1".configuration`, InvalidQuoted, "p_9999999999999999999",
	} {
		if id, ok := ProjectID(schema); ok || id != 0 {
			t.Errorf("ProjectID(%q) = %d, %v, want a refusal", schema, id, ok)
		}
	}
}

func TestSQLExpressions(t *testing.T) {
	t.Parallel()
	for got, want := range map[string]string{
		SQLIsSchema("n.nspname"):  `n.nspname ~ '^p_[0-9]+$'`,
		SQLProjectID("n.nspname"): `substring(n.nspname FROM 3)::bigint`,
		SQLName("p.id"):           `('p_' || p.id::text)`,
	} {
		if got != want {
			t.Errorf("got %s, want %s", got, want)
		}
	}
}

func TestGUIDNameIsPrefixAndThirtyTwoLowerDigits(t *testing.T) {
	got, err := GUIDName("0A1B2C3D-4e5f-4a6b-8c7d-9e0f1a2b3c4d")
	if err != nil {
		t.Fatal(err)
	}
	if want := "p_0a1b2c3d4e5f4a6b8c7d9e0f1a2b3c4d"; got != want {
		t.Fatalf("GUIDName = %q, want %q", got, want)
	}
	if len(got) != 34 {
		t.Fatalf("len = %d, want 34", len(got))
	}
	for _, bad := range []string{"", "7", "0a1b2c3d4e5f4a6b8c7d9e0f1a2b3c4d", "0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4g", "0a1b2c3d_4e5f-4a6b-8c7d-9e0f1a2b3c4d"} {
		if _, err := GUIDName(bad); err == nil {
			t.Errorf("GUIDName(%q) accepted", bad)
		}
	}
}

func TestSQLIsAnySchemaNamesBothForms(t *testing.T) {
	want := `n.nspname ~ '^p_([0-9]+|[0-9a-f]{32})$'`
	if got := SQLIsAnySchema("n.nspname"); got != want {
		t.Fatalf("SQLIsAnySchema = %q, want %q", got, want)
	}
}

func TestNameOfKeyServesANumberAndAGUID(t *testing.T) {
	for key, want := range map[string]string{
		"42":                                   "p_42",
		"0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d": "p_0a1b2c3d4e5f4a6b8c7d9e0f1a2b3c4d",
	} {
		got, err := NameOfKey(key)
		if err != nil || got != want {
			t.Errorf("NameOfKey(%q) = %q, %v; want %q", key, got, err, want)
		}
	}
	for _, bad := range []string{"", "0", "007", "p_1", "1\"; DROP", "0a1b2c3d4e5f4a6b8c7d9e0f1a2b3c4d"} {
		if _, err := NameOfKey(bad); err == nil {
			t.Errorf("NameOfKey(%q) accepted", bad)
		}
	}
}
