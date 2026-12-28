package agentexecution

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"

	scope "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/executionchildscope"
)

type RootSourceCaptureRequest struct {
	ProjectID      objectids.ProjectID
	ActorID        objectids.UserID
	ApplicationID  objectids.ApplicationID
	VersionID      objectids.ApplicationVersionID
	VersionDetails json.RawMessage
}
type RootSourceRestoreRequest struct {
	ProjectID                                              objectids.ProjectID
	ActorID                                                objectids.UserID
	ConversationID, ResponseMessageID, ExecutionGeneration string
}

// The producer invokes this Main-only port after its existing authenticated
// resolver, before provider/credential freeze. No Worker body can call capture.
type OriginalRootSourceOwner interface {
	CaptureOriginalRootSource(context.Context, RootSourceCaptureRequest) (scope.SourceReference, error)
	RestoreOriginalRootSource(context.Context, RootSourceRestoreRequest) (scope.SourceDefinition, error)
}

func (service *CurrentApplicationStartService) WithOriginalSourceDefinitions(owner OriginalRootSourceOwner) *CurrentApplicationStartService {
	if service != nil {
		service.originalSources = owner
	}
	return service
}

// originalSourceCaptureError keeps a refusal and a failure of the source store
// apart. Only a denial (the stored bytes or the receipt are not this turn's)
// says that the turn cannot run. Everything else is a dependency failure, and
// it was answered as "not supported" with its cause dropped (#4491).
func originalSourceCaptureError(err error) error {
	if errors.Is(err, scope.ErrDenied) {
		return unsupportedStartRefusedBecause(RefusalSourceRefused, err)
	}
	return fmt.Errorf("capture the original source: %w", err)
}

func (service *CurrentApplicationStartService) captureApplicationSource(ctx context.Context, project objectids.ProjectID, actor objectids.UserID, target *CurrentApplicationTarget) error {
	// Always overwrite a resolver/editable marker. Nil preserves the old input.
	target.OriginalSource = nil
	if service.originalSources == nil {
		return nil
	}
	// Production resolvers retain the exact admitted version before nested skills.
	// An enabled producer refuses a resolver that discarded that source.
	raw := target.SourceVersionDetails
	if len(raw) == 0 {
		return UnsupportedStartRefused(RefusalSourceRefused)
	}
	ref, err := service.originalSources.CaptureOriginalRootSource(ctx, RootSourceCaptureRequest{project, actor, target.ApplicationID, target.ApplicationVersionID, raw})
	if err != nil {
		return originalSourceCaptureError(err)
	}
	if ref.Validate() != nil || ref.Kind != "saved_application" || ref.ApplicationID != target.ApplicationID || ref.VersionID != target.ApplicationVersionID {
		return UnsupportedStartRefused(RefusalSourceRefused)
	}
	target.OriginalSource = &ref
	return nil
}
func (service *CurrentApplicationStartService) captureAdhocSource(ctx context.Context, project objectids.ProjectID, actor objectids.UserID, target *CurrentAdhocTarget, snapshot json.RawMessage) error {
	target.OriginalSource = nil
	if service.originalSources == nil {
		return nil
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(snapshot, &fields) != nil || fields == nil {
		return UnsupportedStartRefused(RefusalSnapshotInvalid)
	}
	// The source snapshot precedes runtime memory/project additions, exactly as
	// the existing Main-resolved ephemeral instructions and static tools stand.
	fields["instructions"], _ = json.Marshal(target.Instructions)
	fields["agent_type"] = json.RawMessage(`"agent"`)
	raw, err := json.Marshal(fields)
	if err != nil {
		return UnsupportedStartRefused(RefusalSnapshotInvalid)
	}
	ref, err := service.originalSources.CaptureOriginalRootSource(ctx, RootSourceCaptureRequest{ProjectID: project, ActorID: actor, VersionDetails: raw})
	if err != nil {
		return originalSourceCaptureError(err)
	}
	if ref.Validate() != nil || ref.Kind != "ephemeral_definition" {
		return UnsupportedStartRefused(RefusalSourceRefused)
	}
	target.OriginalSource = &ref
	return nil
}
