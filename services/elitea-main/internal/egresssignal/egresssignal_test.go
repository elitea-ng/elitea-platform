package egresssignal

import "testing"

func TestClientKeyForms(t *testing.T) {
	for text, ok := range map[string]bool{
		"203.0.113.9":       true,
		"2001:db8:1:2::/64": true,
		"2001:db8::1":       false,
		"2001:db8::1/64":    false,
		"203.0.113.0/24":    false,
		"":                  false,
		"unknown":           false,
	} {
		if _, got := ClientKey(text); got != ok {
			t.Errorf("%q: %v", text, got)
		}
	}
}
