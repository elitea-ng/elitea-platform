package configurations

import "testing"

func TestNormalizeChatDiscoverySetting(t *testing.T) {
	normalized, err := normalizeChatDiscoverySetting(map[string]any{"enabled": false, "other": 1})
	if err != nil {
		t.Fatal(err)
	}
	if len(normalized) != 1 || normalized["enabled"] != false {
		t.Fatalf("normalized = %v, want only enabled=false", normalized)
	}
	normalized, err = normalizeChatDiscoverySetting(map[string]any{})
	if err != nil || normalized["enabled"] != true {
		t.Fatalf("an empty setting = %v, %v; want enabled=true", normalized, err)
	}
	for _, data := range []map[string]any{nil, {"enabled": "no"}, {"enabled": 0}} {
		if _, err := normalizeChatDiscoverySetting(data); err == nil {
			t.Errorf("%v was accepted", data)
		}
	}
}
