package runtimecomposition

import (
	"context"

	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	indexing "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/indexing"
	toolkitexecution "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/toolkitexecution"
)

type actorReaderStub struct {
	project objectids.ProjectID
	actor   objectids.UserID
	toolkit objectids.ToolkitID
	visible bool
}

func (s *actorReaderStub) GetCurrentToolkit(context.Context, objectids.ProjectID, objectids.UserID, objectids.ToolkitID) (indexing.CurrentToolkitSnapshot, bool, error) {
	panic("project-only read used")
}
func (s *actorReaderStub) GetCurrentMCPToolkit(_ context.Context, project objectids.ProjectID, actor objectids.UserID, toolkit objectids.ToolkitID) (toolkitexecution.CurrentMCPToolkitSnapshot, bool, error) {
	s.project = project
	s.actor = actor
	s.toolkit = toolkit
	return toolkitexecution.CurrentMCPToolkitSnapshot{ID: toolkit, Type: "github", Name: "saved", Settings: map[string]any{}}, s.visible, nil
}
func TestActorToolkitReaderUsesFolderScopedRead(t *testing.T) {
	for _, visible := range []bool{true, false} {
		stub := &actorReaderStub{visible: visible}
		reader, err := newCurrentActorToolkitReader(stub)
		if err != nil {
			t.Fatal(err)
		}
		result, found, err := reader.GetCurrentToolkit(context.Background(), objectids.ProjectIDFromTestNumber(7), objectids.UserIDFromTestNumber(42), objectids.ToolkitIDFromTestNumber(19))
		if err != nil || found != visible || stub.project != objectids.ProjectIDFromTestNumber(7) || stub.actor != objectids.UserIDFromTestNumber(42) || stub.toolkit != objectids.ToolkitIDFromTestNumber(19) {
			t.Fatal("actor scope changed")
		}
		if visible && result.ID != objectids.ToolkitIDFromTestNumber(19) {
			t.Fatal("saved identity changed")
		}
	}
}
