package tenantschema

import (
	"errors"
	"testing"
)

func TestNameAndQuoteOfAProject(t *testing.T) {
	t.Parallel()
	for id, want := range map[string]string{
		"00000000-0000-0000-0000-000000000001": "p_00000000000000000000000000000001",
		"0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d": "p_0a1b2c3d4e5f4a6b8c7d9e0f1a2b3c4d",
		"ffffffff-ffff-ffff-ffff-ffffffffffff": "p_ffffffffffffffffffffffffffffffff",
	} {
		name, err := Name(id)
		if err != nil || name != want {
			t.Errorf("Name(%s) = %q, %v, want %q", id, name, err, want)
		}
		quoted, err := Quote(id)
		if err != nil || quoted != `"`+want+`"` {
			t.Errorf("Quote(%s) = %q, %v", id, quoted, err)
		}
		if got := QuoteOrInvalid(id); got != quoted {
			t.Errorf("QuoteOrInvalid(%s) = %q, want %q", id, got, quoted)
		}
		for _, schema := range []string{name, quoted} {
			if got, ok := ProjectID(schema); !ok || got != id {
				t.Errorf("ProjectID(%q) = %q, %v, want %s", schema, got, ok, id)
			}
		}
	}
}

func TestAnIDThatNamesNoProjectIsRefused(t *testing.T) {
	t.Parallel()
	for _, id := range []string{
		"", "0", "7", "-1", "007", " 1", "abc", `1"`,
		"00000000-0000-0000-0000-000000000000",
		"0A1B2C3D-4E5F-4A6B-8C7D-9E0F1A2B3C4D",
		"0a1b2c3d4e5f4a6b8c7d9e0f1a2b3c4d",
		"0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d ",
		"0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4g",
		`0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4"`,
		"0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d\x00",
	} {
		if Valid(id) {
			t.Errorf("Valid(%q) = true", id)
		}
		if name, err := Name(id); name != "" || !errors.Is(err, ErrInvalidProjectID) {
			t.Errorf("Name(%q) = %q, %v", id, name, err)
		}
		if quoted, err := Quote(id); quoted != "" || !errors.Is(err, ErrInvalidProjectID) {
			t.Errorf("Quote(%q) = %q, %v", id, quoted, err)
		}
		if got := QuoteOrInvalid(id); got != InvalidQuoted {
			t.Errorf("QuoteOrInvalid(%q) = %q", id, got)
		}
	}
}

func TestProjectIDReadsOnlyTheCanonicalName(t *testing.T) {
	t.Parallel()
	for _, schema := range []string{
		"", "p_", "1", "p_1", "p_0", "p_007", "p_-1", "P_0a1b2c3d4e5f4a6b8c7d9e0f1a2b3c4d", "public", "pg_catalog",
		"p_00000000000000000000000000000000", "p_0A1B2C3D4E5F4A6B8C7D9E0F1A2B3C4D",
		"p_0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d", "p_0a1b2c3d4e5f4a6b8c7d9e0f1a2b3c4dx",
		`"p_0a1b2c3d4e5f4a6b8c7d9e0f1a2b3c4d`, `""p_0a1b2c3d4e5f4a6b8c7d9e0f1a2b3c4d""`,
		`"p_0a1b2c3d4e5f4a6b8c7d9e0f1a2b3c4d".configuration`, InvalidQuoted,
	} {
		if id, ok := ProjectID(schema); ok || id != "" {
			t.Errorf("ProjectID(%q) = %q, %v, want a refusal", schema, id, ok)
		}
	}
}

func TestSQLExpressions(t *testing.T) {
	t.Parallel()
	for got, want := range map[string]string{
		SQLIsSchema("n.nspname"):  `n.nspname ~ '^p_[0-9a-f]{32}$'`,
		SQLProjectID("n.nspname"): `(substring(n.nspname FROM 3 FOR 32))::uuid`,
		SQLName("p.id"):           `('p_' || replace(p.id::text, '-', ''))`,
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
