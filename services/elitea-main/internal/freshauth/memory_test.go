package freshauth_test

import (
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/freshauth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/freshauth/freshauthtest"
)

func TestTheRulesOfThePrimitiveInMemory(t *testing.T) {
	freshauthtest.Run(t, func(*testing.T) freshauth.Store { return freshauthtest.NewMemory() })
}

func TestReturnURLAddsTheFlowToAnyPath(t *testing.T) {
	id := freshauthtest.Flow(t)
	if got, want := freshauth.ReturnURL("/a", id), "/a?fresh_flow="+id.String(); got != want {
		t.Fatalf("got %q want %q", got, want)
	}
	if got, want := freshauth.ReturnURL("/a?x=1", id), "/a?x=1&fresh_flow="+id.String(); got != want {
		t.Fatalf("got %q want %q", got, want)
	}
}
