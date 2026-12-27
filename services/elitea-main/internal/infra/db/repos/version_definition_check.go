package repos

import (
	"context"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/applications"
)

// DefinitionReader is what CheckVersionDefinition reads with: a pool or a
// transaction.
type DefinitionReader interface {
	RevisionReader
}

// CheckVersionDefinition runs the checks the version save of the editor makes
// on the definition it writes: the bounds of a pipeline, the http and db
// action references of its nodes, and the composition (an agent that would
// attach itself through one of its ancestors). versionID is "" for a version
// that does not exist yet, which has no attachments to compose. The error is
// the one the editor's save answers.
func CheckVersionDefinition(ctx context.Context, q DefinitionReader, schema, applicationID, versionID, agentType, instructions string) error {
	version := applications.Version{AgentType: agentType, Instructions: instructions}
	version.Present.Instructions = true
	if err := checkPipelineInstructions(ctx, q, schema, applicationID, versionID, version); err != nil {
		return err
	}
	if versionID == "" {
		return nil
	}
	return checkVersionComposition(ctx, q, schema, applicationID, versionID, agentType, instructions, true)
}
