package configurations

import (
	"errors"
	"testing"
)

func TestToolsInRequestsAcceptsTheTwoValuesAndAbsence(t *testing.T) {
	for name, data := range map[string]map[string]any{
		"absent":    {},
		"null":      {ToolsInRequestsField: nil},
		"automatic": {ToolsInRequestsField: "automatic"},
		"send all":  {ToolsInRequestsField: "send_all"},
	} {
		if err := ValidateLLMModelToolsInRequests(data); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestToolsInRequestsRefusesAnythingElse(t *testing.T) {
	for _, value := range []any{"", "Automatic", "all", true, 1, []any{"send_all"}} {
		err := ValidateLLMModelToolsInRequests(map[string]any{ToolsInRequestsField: value})
		if !errors.Is(err, ErrInvalidToolsInRequests) {
			t.Errorf("%v: err = %v", value, err)
		}
	}
}
