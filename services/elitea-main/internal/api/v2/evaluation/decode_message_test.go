package evaluation

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// A wrong type in an id field answers with the text callers have always had,
// "of type int", not the name of the Go id type behind the field.
func TestDecodeMessageNamesIntForIDFields(t *testing.T) {
	var body struct {
		ApplicationID        *objectids.ApplicationID        `json:"application_id"`
		ApplicationVersionID *objectids.ApplicationVersionID `json:"application_version_id"`
	}
	for _, raw := range []string{`{"application_id":"x"}`, `{"application_version_id":"x"}`} {
		err := json.Unmarshal([]byte(raw), &body)
		if err == nil {
			t.Fatalf("%s: want a decode error", raw)
		}
		got := decodeMessage(err)
		if !strings.HasSuffix(got, "of type int") || strings.Contains(got, "objectids") {
			t.Errorf("%s: message %q", raw, got)
		}
	}
	var plain struct {
		Name string `json:"name"`
	}
	err := json.Unmarshal([]byte(`{"name":1}`), &plain)
	if got := decodeMessage(err); got != err.Error() {
		t.Errorf("other types keep their text: %q", got)
	}
}
