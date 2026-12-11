package authcomposition

import (
	"reflect"
	"testing"
)

// The graph signs no personal access token (issue 2961). It used to sign a
// stored row's uuid again for the token route (SignPAT) and for the runtime
// (IssueToken, IssueProjectToken): a read of auth_core__token together with
// the signing key then gave a working credential. A new token is v2 and
// needs no signing key; the runtime's tokens come from
// authsvc.PurposeTokenMinter. A method that brings a re-signing path back
// fails here.
func TestFormGraphSignsNoPersonalAccessToken(t *testing.T) {
	graph := reflect.TypeOf(&FormGraph{})
	for _, name := range []string{"SignPAT", "IssueToken", "IssueProjectToken"} {
		if _, found := graph.MethodByName(name); found {
			t.Errorf("FormGraph has method %s: the graph must not sign a stored token row", name)
		}
	}
}
