package configurations

import (
	"context"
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

// The shallow update stores `data` as sent, so it refuses a value the create
// refuses (ADR-0073), beside the reasoning and DIAL checks.
func TestShallowUpdateRefusesAnInvalidToolsInRequests(t *testing.T) {
	normalizer := CurrentPoVDataNormalizer{}
	_, err := normalizer.Normalize(context.Background(), CurrentConfigurationNormalizationRequest{
		Operation: CurrentConfigurationNormalizationUpdate,
		Type:      "llm_model",
		Data:      map[string]any{ToolsInRequestsField: "everything"},
	})
	var mutationError *CurrentConfigurationMutationError
	if !errors.As(err, &mutationError) || mutationError.Field != "data."+ToolsInRequestsField {
		t.Fatalf("Normalize(update) error = %v, want an invalid data.%s", err, ToolsInRequestsField)
	}
	ok, err := normalizer.Normalize(context.Background(), CurrentConfigurationNormalizationRequest{
		Operation: CurrentConfigurationNormalizationUpdate,
		Type:      "llm_model",
		Data:      map[string]any{ToolsInRequestsField: "send_all"},
	})
	if err != nil || !ok.Complete || ok.Data[ToolsInRequestsField] != "send_all" {
		t.Fatalf("Normalize(update) = (%#v, %v), want send_all kept", ok, err)
	}
}
