package savedvalue

import (
	"maps"
	"testing"
)

const (
	own   = "{{secret.0123456789abcdef0123456789abcdef}}"
	other = "{{secret.ffffffffffffffffffffffffffffffff}}"
)

func TestJudgeKeepsAValueWithItsAddress(t *testing.T) {
	before := map[string]any{"base_url": "https://one.test", "token": own, "username": "a"}
	properties := map[string]any{"verify_ssl": map[string]any{"default": true}}
	for name, test := range map[string]struct {
		change      map[string]any
		typeChanged bool
		field       string
	}{
		"unchanged":             {},
		"ordinary field":        {change: map[string]any{"username": "b"}},
		"default filled":        {change: map[string]any{"verify_ssl": true}},
		"new address, new text": {change: map[string]any{"base_url": "https://two.test", "token": "typed"}},
		"named secret":          {change: map[string]any{"base_url": "https://two.test", "token": "{{secret.team}}"}},
		"new address":           {change: map[string]any{"base_url": "https://two.test"}, field: "token"},
		"certificate check":     {change: map[string]any{"verify_ssl": false}, field: "token"},
		"proxy":                 {change: map[string]any{"proxy": "two"}, field: "token"},
		"new type":              {typeChanged: true, field: "token"},
		"value of another row":  {change: map[string]any{"token": other}, field: "token"},
		"unclosed reference":    {change: map[string]any{"token": other[:len(other)-2]}, field: "token"},
		"mark":                  {change: map[string]any{"token": Mark}, field: "token"},
	} {
		after := maps.Clone(before)
		maps.Copy(after, test.change)
		refusal := Judge(before, after, properties, test.typeChanged)
		if got := refusal != nil; got != (test.field != "") || got && refusal.Field != test.field {
			t.Errorf("%s: refusal = %+v, want field %q", name, refusal, test.field)
		}
	}
	if Judge(nil, map[string]any{"token": own}, nil, false) == nil {
		t.Error("a new row took a value sealed for another one")
	}
}
