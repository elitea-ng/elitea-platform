package configurations

import (
	"reflect"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

func TestConfigurationIDsBoundsAndEmptySemantics(t *testing.T) {
	for _, raw := range []string{"", "  "} {
		ids, err := ParseCurrentConfigurationIDs(raw)
		if err != nil || len(ids) != 0 {
			t.Fatalf("empty %q: %v %v", raw, ids, err)
		}
	}
	one, two, three := objectids.ConfigurationIDFromTestNumber(1), objectids.ConfigurationIDFromTestNumber(2), objectids.ConfigurationIDFromTestNumber(3)
	ids, err := ParseCurrentConfigurationIDs(two.String() + ", " + one.String() + "," + two.String() + "," + three.String())
	if err != nil || !reflect.DeepEqual(ids, []objectids.ConfigurationID{two, one, three}) {
		t.Fatalf("IDs: %v %v", ids, err)
	}
	for _, raw := range []string{"0", "1", "-1", one.String() + ",", one.String() + ",7", strings.ToUpper(objectids.V4FromTestNumber[objectids.ConfigurationID](10).String()),
		objectids.ConfigurationID{}.String(), strings.Repeat(one.String()+",", 100) + one.String()} {
		if _, err := ParseCurrentConfigurationIDs(raw); err == nil {
			t.Fatalf("accepted %q", raw)
		}
	}
	if _, err := ParseCurrentConfigurationIDs(strings.Repeat(one.String()+",", 99) + one.String()); err != nil {
		t.Fatal(err)
	}
	for _, ids := range [][]objectids.ConfigurationID{{{}}, {one, {}}, make([]objectids.ConfigurationID, 101)} {
		if _, err := NormalizeCurrentConfigurationIDs(ids); err == nil {
			t.Fatalf("accepted %v", ids)
		}
	}
}
