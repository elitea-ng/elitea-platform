package main

import "testing"

// Without a connection there is no notifier, and no typed nil.
func TestCredentialChangeNotifierWithoutNATS(t *testing.T) {
	if n := newCredentialChangeNotifier(nil, nil); n != nil {
		t.Fatalf("notifier = %#v, want a nil interface", n)
	}
}
