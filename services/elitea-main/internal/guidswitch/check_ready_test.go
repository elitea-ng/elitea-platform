package guidswitch

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

type convertingStep struct{ keys []string }

func (convertingStep) Name() string                                { return "fake" }
func (convertingStep) Units(context.Context, *Env) ([]Unit, error) { return nil, nil }
func (s convertingStep) Converts() []string                        { return s.keys }

type plainStep struct{}

func (plainStep) Name() string                                { return "plain" }
func (plainStep) Units(context.Context, *Env) ([]Unit, error) { return nil, nil }

// A deferred column that a step of the run converts is work of the run; one that
// no step converts is for the operator. The check says "not ready" only for the
// second kind. (Before, it said it for both, and exited 3 on every database.)
func TestUncoveredKeepsOnlyTheColumnsNoStepConverts(t *testing.T) {
	deferred := []Finding{{Column: "a", Problem: "x"}, {Column: "b", Problem: "y"}, {Column: "c", Problem: "z"}}
	left := Uncovered(deferred,
		[]Step{convertingStep{keys: []string{"a"}}},
		[]Step{plainStep{}, convertingStep{keys: []string{"c", "unrelated"}}},
	)
	require.Equal(t, []Finding{{Column: "b", Problem: "y"}}, left)
	require.Empty(t, Uncovered(nil))
}
