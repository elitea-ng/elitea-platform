package repos

import (
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

func TestCurrentAgentDatabaseIDAcceptsOnlyAGUID(t *testing.T) {
	for _, test := range []struct {
		name  string
		value objectids.ProjectID
		ok    bool
	}{
		{name: "a GUID", value: objectids.ProjectIDFromTestNumber(1), ok: true},
		{name: "another GUID", value: objectids.ProjectIDFromTestNumber(2147483648), ok: true},
		{name: "the zero id", value: objectids.ProjectID{}},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, ok := currentAgentDatabaseID(test.value)
			if got != test.value || ok != test.ok {
				t.Fatalf("current agent database ID = (%s, %t), want (%s, %t)", got, ok, test.value, test.ok)
			}
		})
	}
}
