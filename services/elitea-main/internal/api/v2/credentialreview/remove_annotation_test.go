package credentialreview

import (
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
)

// The agent of a trim is the entity GUID of the audit row; the name is the key
// alone, with no GUID in its text.
func TestRemoveAnnotationLinksTheAgentByGUID(t *testing.T) {
	agent := objectids.ApplicationIDFromTestNumber(7)
	project := objectids.ProjectIDFromTestNumber(4)
	annotation := removeAnnotation(repos.RemoveRequest{Kind: "tool", Key: "1/2/x", ApplicationID: agent, ProjectID: project})
	if annotation.EntityGUID == nil || annotation.EntityGUID.String() != agent.String() ||
		annotation.EntityName != "1/2/x" || annotation.ProjectID == nil || *annotation.ProjectID != project {
		t.Fatalf("annotation = %+v", annotation)
	}
	if annotation = removeAnnotation(repos.RemoveRequest{Kind: "tool", Key: "k", ProjectID: project}); annotation.EntityGUID != nil {
		t.Fatalf("a trim without an agent got an entity GUID: %+v", annotation)
	}
}
