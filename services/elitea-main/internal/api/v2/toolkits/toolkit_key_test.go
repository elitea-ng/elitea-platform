package toolkits

import "testing"

func TestToolkitKeyIsTheCanonicalGUIDOrTheNilGUID(t *testing.T) {
	const canonical = "6f1d4a52-2c3b-4e8a-9d57-0a1b2c3d4e5f"
	const nilGUID = "00000000-0000-0000-0000-000000000000"
	cases := map[string]string{
		canonical:                              canonical,
		"42":                                   nilGUID,
		"":                                     nilGUID,
		"6F1D4A52-2C3B-4E8A-9D57-0A1B2C3D4E5F": nilGUID,
		nilGUID:                                nilGUID,
	}
	for raw, want := range cases {
		if got := toolkitKey(raw); got != want {
			t.Errorf("toolkitKey(%q) = %q, want %q", raw, got, want)
		}
	}
	if got := guidText(float64(42)); got != nilGUID {
		t.Errorf("guidText(number) = %q, want the nil GUID", got)
	}
	if got := guidText(canonical); got != canonical {
		t.Errorf("guidText(%q) = %q", canonical, got)
	}
}
