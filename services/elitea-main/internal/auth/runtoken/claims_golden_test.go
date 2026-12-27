package runtoken

import (
	"reflect"
	"slices"
	"strings"
	"testing"
)

// The run token gains no claim (ADR-0064 section 4). The admin assistant's
// grant is a second credential that travels beside the token, and the token
// names nothing about it: a claim added here would put the assistant's
// authority into every run's bearer. A change of this list is a decision, so it
// is pinned by name.
func TestTheRunTokenClaimsAreUnchanged(t *testing.T) {
	var names []string
	claimsType := reflect.TypeOf(claims{})
	for i := range claimsType.NumField() {
		names = append(names, strings.Split(claimsType.Field(i).Tag.Get("json"), ",")[0])
	}
	want := []string{"v", "aud", "exe", "gen", "cid", "fen", "prj", "uid", "tid", "iat", "exp", "kid"}
	if !slices.Equal(names, want) {
		t.Fatalf("the claims of a run token are %v, want %v", names, want)
	}
}
