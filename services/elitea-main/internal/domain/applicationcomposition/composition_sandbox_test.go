package applicationcomposition_test

import (
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/applicationcomposition"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/internaltools"
)

// A stored pipeline with a Code node keeps its Agent nodes on a deployment
// that has no code sandbox.
func TestReadPipelineKeepsEdgesWithoutASandbox(t *testing.T) {
	internaltools.SetSandboxAvailable(false)
	t.Cleanup(func() { internaltools.SetSandboxAvailable(true) })
	yaml := "entry_point: a\nnodes:\n  - id: a\n    type: agent\n    tool: worker\n    transition: c\n  - id: c\n    type: code\n    transition: END\n"
	nodes, _, _, _ := applicationcomposition.ReadPipeline(yaml)
	if len(nodes) != 1 {
		t.Fatalf("got %d agent nodes, want 1", len(nodes))
	}
}
