package runtimecomposition

import (
	"context"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"testing"

	indexing "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/indexing"
	toolkitexecution "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/toolkitexecution"
)

type actorReaderStub struct {
	project, actor, toolkit int32
	visible                 bool
}

func (s *actorReaderStub) GetCurrentToolkit(context.Context, int32, int32, int32) (indexing.CurrentToolkitSnapshot, bool, error) {
	panic("project-only read used")
}
func (s *actorReaderStub) GetCurrentMCPToolkit(_ context.Context, project objectids.ProjectID, actor int32, toolkit objectids.ToolkitID) (toolkitexecution.CurrentMCPToolkitSnapshot, bool, error) {
	s.project = int32(project.Int64())
	s.actor = actor
	s.toolkit = int32(toolkit.Int64())
	return toolkitexecution.CurrentMCPToolkitSnapshot{ID: int32(toolkit.Int64()), Type: "github", Name: "saved", Settings: map[string]any{}}, s.visible, nil
}
func TestActorToolkitReaderUsesFolderScopedRead(t *testing.T) {
	for _, visible := range []bool{true, false} {
		stub := &actorReaderStub{visible: visible}
		reader, err := newCurrentActorToolkitReader(stub)
		if err != nil {
			t.Fatal(err)
		}
		result, found, err := reader.GetCurrentToolkit(context.Background(), 7, 42, 19)
		if err != nil || found != visible || stub.project != 7 || stub.actor != 42 || stub.toolkit != 19 {
			t.Fatal("actor scope changed")
		}
		if visible && result.ID != 19 {
			t.Fatal("saved identity changed")
		}
	}
}
