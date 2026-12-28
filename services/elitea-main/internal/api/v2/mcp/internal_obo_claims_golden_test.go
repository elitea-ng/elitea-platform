package mcp

import (
	"reflect"
	"slices"
	"strings"
	"testing"
)

// The internal OBO token that names a run to InternalToolService gains no claim
// either (ADR-0064 section 4): the admin assistant's grant travels in its own
// metadata key beside it.
func TestTheInternalOBOClaimsAreUnchanged(t *testing.T) {
	var names []string
	claimsType := reflect.TypeOf(InternalOBOClaims{})
	for i := range claimsType.NumField() {
		names = append(names, strings.Split(claimsType.Field(i).Tag.Get("json"), ",")[0])
	}
	want := []string{"v", "ctx", "uid", "prj", "tgt", "ops", "ep", "iat", "exp"}
	if !slices.Equal(names, want) {
		t.Fatalf("the claims of an internal OBO token are %v, want %v", names, want)
	}
}
