package toolkits

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"reflect"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/savedvalue"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/toolkitexport"
)

const (
	formAddress = "https://mcp.example.test/mcp"
	formSealed  = "{{secret.0123456789abcdef0123456789abcdef}}"
	formOther   = "{{secret.ffffffffffffffffffffffffffffffff}}"
)

func formRow() map[string]any {
	return map[string]any{"type": "mcp", "settings": storedSettings{map[string]any{
		"url": formAddress, "timeout": 30.0,
		"headers": map[string]any{"X-A": "value-a", "X-B": "value-b", "X-C": formSealed, "X-D": "{{secret.team}}"},
	}}}
}

// The read answer, sent back as a client does.
func formBody(t *testing.T, handler *Handler, change func(settings, headers map[string]any)) map[string]any {
	t.Helper()
	row := handler.servedToolkit(t.Context(), formRow())
	settings, _ := row["settings"].(map[string]any)
	headers, _ := settings["headers"].(map[string]any)
	if headers["X-A"] != toolkitexport.Withheld || headers["X-C"] != formSealed || settings["url"] != formAddress {
		t.Fatalf("the read serves %v", settings)
	}
	change(settings, headers)
	return settings
}

func TestSaveKeepsTheStoredValueOfAnUnchangedField(t *testing.T) {
	handler := NewHandlerWithRepo(nil)
	got, failure := handler.keepStoredSettings(t.Context(), formRow(), "mcp", formBody(t, handler, func(settings, headers map[string]any) {
		settings["timeout"] = 60.0
		headers["X-B"] = "typed"
		delete(headers, "X-D")
	}))
	want := map[string]any{"url": formAddress, "timeout": 60.0, "headers": map[string]any{"X-A": "value-a", "X-B": "typed", "X-C": formSealed}}
	if failure != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("settings = %v (%v), want %v", got, failure, want)
	}
}

func TestSaveAsksAgainForAValueItCannotKeep(t *testing.T) {
	handler := NewHandlerWithRepo(nil)
	clear := func(headers map[string]any, except ...string) {
		for name := range maps.Clone(headers) {
			if len(except) == 0 || name != except[0] {
				delete(headers, name)
			}
		}
	}
	for name, test := range map[string]struct {
		bodyType, field, code string
		change                func(settings, headers map[string]any)
	}{
		"new address, unchanged value": {"mcp", "headers.X-A", savedvalue.ReentryCode, func(settings, headers map[string]any) {
			clear(headers, "X-A")
			settings["url"] = "https://other.example.test/mcp"
		}},
		"new address, sealed value": {"mcp", "headers.X-C", savedvalue.ReentryCode, func(settings, headers map[string]any) {
			clear(headers, "X-C")
			settings["url"] = "https://other.example.test/mcp"
		}},
		"sealed value under another name": {"mcp", "headers.X-New", savedvalue.ReentryCode, func(settings, headers map[string]any) {
			clear(headers)
			headers["X-New"] = formSealed
			settings["url"] = "https://other.example.test/mcp"
		}},
		"certificate check off": {"mcp", "headers.X-A", savedvalue.ReentryCode, func(settings, headers map[string]any) {
			clear(headers, "X-A")
			settings["ssl_verify"] = false
		}},
		"other type": {"openapi", "headers.X-A", savedvalue.ReentryCode, func(_, headers map[string]any) { clear(headers, "X-A") }},
		"value of another toolkit": {"mcp", "headers.X-A", savedvalue.ReentryCode, func(_, headers map[string]any) {
			clear(headers)
			headers["X-A"] = formOther
		}},
		"mark in a new field": {"mcp", "headers.X-New", withheldValueCode, func(_, headers map[string]any) {
			headers["X-New"] = toolkitexport.Withheld
		}},
		"mark with typed text": {"mcp", "headers.X-A", withheldValueCode, func(_, headers map[string]any) {
			headers["X-A"] = "Bearer " + toolkitexport.Withheld
		}},
	} {
		t.Run(name, func(t *testing.T) {
			_, failure := handler.keepStoredSettings(t.Context(), formRow(), test.bodyType, formBody(t, handler, test.change))
			if failure == nil || failure.field != test.field || failure.code != test.code || failure.status != 400 {
				t.Fatalf("failure = %+v, want %s on %s", failure, test.code, test.field)
			}
			if strings.Contains(failure.message+failure.fieldMessage, "value-") {
				t.Fatalf("the refusal repeats a value: %+v", failure)
			}
		})
	}
}

// The settings are replaced as a whole: a save that does not name a saved
// value is refused, and an empty value removes it.
func TestSaveNamesASavedValueItLeavesOut(t *testing.T) {
	handler := NewHandlerWithRepo(nil)
	_, failure := handler.keepStoredSettings(t.Context(), formRow(), "", map[string]any{"url": formAddress, "timeout": 5.0})
	if failure == nil || failure.code != savedValueMissingCode || failure.field != "headers" {
		t.Fatalf("failure = %+v", failure)
	}
	for name, headers := range map[string]any{"none": map[string]any{}, "null": nil} {
		if _, failure := handler.keepStoredSettings(t.Context(), formRow(), "", map[string]any{"url": formAddress, "headers": headers}); failure != nil {
			t.Fatalf("%s: failure = %+v", name, failure)
		}
	}
}

type unreadableSchemas struct{}

func (unreadableSchemas) ListToolkitTypeSchemas(context.Context) (map[string]map[string]any, error) {
	return nil, errors.New("unavailable")
}

func TestReadServesNoTypedValueWithoutASchema(t *testing.T) {
	handler := NewHandlerWithRepo(nil)
	handler.dynamicTypeSchemas = unreadableSchemas{}
	row := map[string]any{"type": "custom", "settings": storedSettings{map[string]any{"passcode": "value-a", "ref": "{{secret.team}}"}}}
	settings, _ := handler.servedToolkit(t.Context(), row)["settings"].(map[string]any)
	if settings["passcode"] != toolkitexport.Withheld || settings["ref"] != "{{secret.team}}" {
		t.Fatalf("the read serves %v", settings)
	}
	if _, failure := handler.keepStoredSettings(t.Context(), row, "", settings); failure == nil || failure.status != 503 {
		t.Fatalf("failure = %+v, want 503", failure)
	}
}

func TestSaveToANewAddressWithNewValuesIsAccepted(t *testing.T) {
	handler := NewHandlerWithRepo(nil)
	_, failure := handler.keepStoredSettings(t.Context(), formRow(), "mcp", formBody(t, handler, func(settings, headers map[string]any) {
		settings["url"] = "https://other.example.test/mcp"
		headers["X-A"], headers["X-B"], headers["X-C"] = "typed-a", "typed-b", "typed-c"
	}))
	if failure != nil {
		t.Fatalf("failure = %+v", failure)
	}
}

func TestTypeChangeAloneAsksForTheValuesAgain(t *testing.T) {
	_, failure := NewHandlerWithRepo(nil).keepStoredSettings(t.Context(), formRow(), "openapi", nil)
	if failure == nil || failure.code != savedvalue.ReentryCode {
		t.Fatalf("failure = %+v, want %s", failure, savedvalue.ReentryCode)
	}
}

func TestANewToolkitRefusesASealedValue(t *testing.T) {
	failure := refuseSealedReferences(map[string]any{"headers": map[string]any{"X-A": "Bearer " + formSealed}})
	if failure == nil || failure.field != "headers.X-A" {
		t.Fatalf("failure = %+v", failure)
	}
	if failure := refuseSealedReferences(map[string]any{"headers": map[string]any{"X-A": "{{secret.team}}"}}); failure != nil {
		t.Fatalf("a named project secret was refused: %+v", failure)
	}
}

func TestStoredSettingsNeverEncodeRaw(t *testing.T) {
	encoded, err := json.Marshal(map[string]any{"settings": storedSettings{map[string]any{"password": "value-a", "x": "kept"}}})
	if err != nil || string(encoded) != `{"settings":{"x":"kept"}}` {
		t.Fatalf("encoded = %s, %v", encoded, err)
	}
}

func TestLoadToolsMatchesTheAddressWithTheValues(t *testing.T) {
	held := settingsOf(formRow())
	served := toolkitexport.FormSettings(held, nil)
	address, headers, ok := matchConnection(served, held, formAddress, map[string]string{"X-A": toolkitexport.Withheld, "X-New": "typed"})
	if !ok || address != formAddress || headers["X-A"] != "value-a" || headers["X-New"] != "typed" {
		t.Fatalf("match = %s %v %v", address, headers, ok)
	}
	if _, _, ok := matchConnection(served, held, "https://other.example.test/mcp", map[string]string{"X-A": toolkitexport.Withheld}); ok {
		t.Fatal("a stored value was matched to another address")
	}
	if _, _, ok := matchConnection(served, held, formAddress, map[string]string{"X-New": toolkitexport.Withheld}); ok {
		t.Fatal("a mark matched a header the toolkit does not hold")
	}
}
