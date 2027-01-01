package agentexecution

import (
	"context"
	"fmt"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
)

// DiscoveryAttachments lists the toolkits of a conversation that Auto-discovery
// attached (ADR-0080). Their calls keep the questions of a found toolkit, also in
// a turn without Auto-discovery.
type DiscoveryAttachments interface {
	ToolkitsAttachedByDiscovery(
		ctx context.Context, projectID objectids.ProjectID, conversation objectids.ConversationID,
	) ([]objectids.ToolkitID, error)
}

// WithDiscoveryAttachments attaches the list, in the idiom of WithDiscovery.
// Without it no attachment has the mark.
func (service *CurrentApplicationStartService) WithDiscoveryAttachments(attachments DiscoveryAttachments) *CurrentApplicationStartService {
	if service != nil {
		service.discoveryAttachments = attachments
	}
	return service
}

// floorAttachedToolkits names the marked toolkits in the input of a turn. The
// field is absent when there is none, so the input of any other turn does not
// change. A list that cannot be read stops the start: without it the toolkits
// would run without their questions.
func (service *CurrentApplicationStartService) floorAttachedToolkits(
	ctx context.Context, projectID objectids.ProjectID, conversationUUID string, input *runtimev1.AgentExecutionInputV1,
) error {
	if service.discoveryAttachments == nil || input == nil {
		return nil
	}
	conversation, ok := objectids.Param[objectids.ConversationID](conversationUUID)
	if !ok {
		return nil
	}
	toolkits, err := service.discoveryAttachments.ToolkitsAttachedByDiscovery(ctx, projectID, conversation)
	if err != nil {
		return fmt.Errorf("read the toolkits that Auto-discovery attached: %w", err)
	}
	if len(toolkits) == 0 {
		return nil
	}
	if input.OrchestratorConfig == nil {
		input.OrchestratorConfig = &runtimev1.OrchestratorConfigV1{}
	}
	for _, toolkit := range toolkits {
		input.OrchestratorConfig.FlooredToolkitIds = append(input.OrchestratorConfig.FlooredToolkitIds, toolkit.String())
	}
	return nil
}
