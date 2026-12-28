package agentexecution

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
)

type projectImageModelStub struct {
	byProject map[objectids.ProjectID]string
	err       error
	asked     []objectids.ProjectID
}

func (s *projectImageModelStub) ProjectImageModel(_ context.Context, projectID objectids.ProjectID) (string, error) {
	s.asked = append(s.asked, projectID)
	return s.byProject[projectID], s.err
}

func imageInput(tools string) *runtimev1.AgentExecutionInputV1 {
	return &runtimev1.AgentExecutionInputV1{InternalTools: []byte(tools)}
}

func stampOn(t *testing.T, deployment string, source ProjectImageModelSource, projectID string, input *runtimev1.AgentExecutionInputV1) *runtimev1.AgentExecutionInputV1 {
	t.Helper()
	service := (&AdmissionService{}).WithImageGenerationModel(deployment, source)
	stamped, err := service.stampImageGenerationModel(context.Background(), projectID, input)
	if err != nil {
		t.Fatalf("stamp: %v", err)
	}
	return stamped
}

// Issue 4233: a project that has only its own image model, on a deployment that
// names none, runs the image_generation tool on that model. This is the Main
// leg of the chain Main -> worker -> gateway: the model is on the input the
// worker is claimed with (the worker's profile test reads it from there, and
// the gateway's section test dispatches a project's own image row).
func TestAdmissionStampsTheProjectsImageModelOnARunThatHasTheTool(t *testing.T) {
	t.Parallel()

	source := &projectImageModelStub{byProject: map[objectids.ProjectID]string{objectids.ProjectIDFromTestNumber(7): "team-images"}}
	stamped := stampOn(t, "", source, objectids.ProjectIDFromTestNumber(7).String(), imageInput(`["planner","image_generation"]`))
	if got := stamped.GetImageGenerationModel(); got != "team-images" {
		t.Fatalf("image_generation_model=%q, want team-images", got)
	}
	if len(source.asked) != 1 || source.asked[0] != objectids.ProjectIDFromTestNumber(7) {
		t.Errorf("read the models of projects %v, want only project 7", source.asked)
	}
}

// imageProjectWithLetters has hex letters, so that its upper-case form differs from the canonical text
// (the all-digit test ids do not).
var imageProjectWithLetters, _ = objectids.ParseProjectID("0000000a-0000-4000-8000-00000000000b")

func TestAdmissionStampsNoImageModelWhereItWouldNotBeUsed(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name       string
		deployment string
		project    string
		tools      string
	}{
		{"the tool is off", "", objectids.ProjectIDFromTestNumber(7).String(), `["planner"]`},
		{"no tool list", "", objectids.ProjectIDFromTestNumber(7).String(), ``},
		{"the deployment names a model", "gpt-image-1", objectids.ProjectIDFromTestNumber(7).String(), `["image_generation"]`},
		{"the project has none", "", objectids.ProjectIDFromTestNumber(8).String(), `["image_generation"]`},
		{"an upper-case (non-canonical) project id", "", strings.ToUpper(imageProjectWithLetters.String()), `["image_generation"]`},
		{"a name too long for the worker", "", objectids.ProjectIDFromTestNumber(9).String(), `["image_generation"]`},
		{"an unparsable tool list", "", objectids.ProjectIDFromTestNumber(7).String(), `{"image_generation":true}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			source := &projectImageModelStub{byProject: map[objectids.ProjectID]string{objectids.ProjectIDFromTestNumber(7): "team-images", imageProjectWithLetters: "team-images", objectids.ProjectIDFromTestNumber(9): strings.Repeat("m", 257)}}
			stamped := stampOn(t, tc.deployment, source, tc.project, imageInput(tc.tools))
			if stamped.ImageGenerationModel != nil {
				t.Errorf("image_generation_model=%q, want none", stamped.GetImageGenerationModel())
			}
		})
	}
}

// The model is Main's to name: one an input carried is dropped, and the caller's
// input is not changed in place.
func TestAdmissionDropsAnImageModelTheInputCarried(t *testing.T) {
	t.Parallel()

	carried := "from-elsewhere"
	input := imageInput(`["image_generation"]`)
	input.ImageGenerationModel = &carried
	source := &projectImageModelStub{byProject: map[objectids.ProjectID]string{objectids.ProjectIDFromTestNumber(7): "team-images"}}
	if got := stampOn(t, "", source, objectids.ProjectIDFromTestNumber(7).String(), input).GetImageGenerationModel(); got != "team-images" {
		t.Errorf("a carried model must be replaced by the project's, got %q", got)
	}
	if got := stampOn(t, "gpt-image-1", source, objectids.ProjectIDFromTestNumber(7).String(), input); got.ImageGenerationModel != nil {
		t.Errorf("a carried model must be dropped when the deployment names one, got %q", got.GetImageGenerationModel())
	}
	if input.GetImageGenerationModel() != "from-elsewhere" {
		t.Error("the caller's input was changed in place")
	}
}

// A catalogue that cannot be read must not refuse the turn: the run goes ahead
// as it did before a project could have a model, without the tool.
func TestAdmissionKeepsTheTurnWhenTheProjectCatalogueCannotBeRead(t *testing.T) {
	t.Parallel()

	source := &projectImageModelStub{err: errors.New("catalogue down")}
	stamped := stampOn(t, "", source, objectids.ProjectIDFromTestNumber(7).String(), imageInput(`["image_generation"]`))
	if stamped.ImageGenerationModel != nil {
		t.Errorf("image_generation_model=%q, want none", stamped.GetImageGenerationModel())
	}
}

func TestAdmissionWithoutAnImageModelSourceStampsNothing(t *testing.T) {
	t.Parallel()

	service := (&AdmissionService{}).WithImageGenerationModel("", nil)
	stamped, err := service.stampImageGenerationModel(context.Background(), "7", imageInput(`["image_generation"]`))
	if err != nil || stamped.ImageGenerationModel != nil {
		t.Errorf("stamped=%v err=%v, want an untouched input", stamped.GetImageGenerationModel(), err)
	}
}
