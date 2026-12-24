package agentexecution

import (
	"context"
	"encoding/json"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"log/slog"
	"strconv"
	"strings"
	"unicode"

	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	"google.golang.org/protobuf/proto"
)

// The image model of a run (issue 4233).
//
// The `image_generation` internal tool asks the gateway for one image model.
// A deployment can name that model for every project (the worker's
// `image_generation_model` setting, ELITEA_IMAGE_GENERATION_MODEL on Main).
// A project that has an image model of its own, added to the project or
// shared by the platform and granted to it, had no way to use it: with no
// deployment-wide model the worker withheld the tool, so the Modules switch,
// which now reads that project's model (GET /elitea_core/runtime_capabilities
// with project_id), would have turned on something the run did not serve.
//
// Admission closes that: for a run that has the tool on, and only when the
// deployment names no model of its own, it stamps the project's image model
// into the input (AgentExecutionInputV1.image_generation_model, field 82), and
// the worker builds the tool on it. It is stamped after the request digest and
// before the bundle, like the platform preamble, so a retry of one request
// stays that request when the project's default changed in between.

// imageGenerationTool is the internal tool name the Modules switch stores.
const imageGenerationTool = "image_generation"

// ProjectImageModelSource names the image model a project runs the tool on,
// "" when it has none. In production it is
// configurations.ProjectImageModels over the catalogue the settings page reads,
// so a model the project cannot address is never named.
type ProjectImageModelSource interface {
	ProjectImageModel(ctx context.Context, projectID objectids.ProjectID) (string, error)
}

// WithImageGenerationModel makes admission stamp a project's image model into
// a run that has the image_generation tool on. deploymentModel is the model
// the deployment names for every project: when it is not empty, the worker
// already has a model and nothing is stamped (a deployment-wide model is not
// replaced by a project's).
func (s *AdmissionService) WithImageGenerationModel(deploymentModel string, source ProjectImageModelSource) *AdmissionService {
	if s != nil && source != nil {
		s.imageModels = source
		s.deploymentImageModel = deploymentModel
	}
	return s
}

// stampImageGenerationModel returns the input with the run's project image
// model, or without any. Whatever the input carried is dropped first: the
// model is Main's to name. A source that cannot answer leaves the run as it
// was before projects could have a model (the tool is then offered only where
// the deployment names one); it never refuses the turn, because a transient
// catalogue read must not stop a chat that did not need an image.
func (s *AdmissionService) stampImageGenerationModel(
	ctx context.Context, projectID string, input *runtimev1.AgentExecutionInputV1,
) (*runtimev1.AgentExecutionInputV1, error) {
	model := ""
	if s.imageModels != nil && s.deploymentImageModel == "" && hasInternalTool(input.GetInternalTools(), imageGenerationTool) {
		if id, err := strconv.ParseInt(projectID, 10, 32); err == nil && id > 0 {
			var readErr error
			model, readErr = s.imageModels.ProjectImageModel(ctx, objectids.ProjectIDFromInt64(int64(int32(id))))
			if readErr != nil {
				slog.WarnContext(ctx, "agent admission: project image model unavailable",
					slog.String("project_id", projectID), slog.Any("err", readErr))
				model = ""
			}
		}
	}
	// The worker refuses a name it cannot use; a name that fails its rules is left out here, so the turn goes on.
	if len(model) > 256 || strings.ContainsFunc(model, unicode.IsControl) {
		model = ""
	}
	if model == "" {
		if input.ImageGenerationModel == nil {
			return input, nil
		}
		stamped, ok := proto.Clone(input).(*runtimev1.AgentExecutionInputV1)
		if !ok {
			return nil, ErrInvalidAuthoritativeAgentInput
		}
		stamped.ImageGenerationModel = nil
		return stamped, nil
	}
	stamped, ok := proto.Clone(input).(*runtimev1.AgentExecutionInputV1)
	if !ok {
		return nil, ErrInvalidAuthoritativeAgentInput
	}
	stamped.ImageGenerationModel = &model
	return stamped, nil
}

// hasInternalTool reports whether the input's internal tool list (a JSON array
// of names) holds name. A list that does not parse holds nothing.
func hasInternalTool(raw []byte, name string) bool {
	var names []string
	if json.Unmarshal(raw, &names) != nil {
		return false
	}
	for _, candidate := range names {
		if candidate == name {
			return true
		}
	}
	return false
}
