package conversations

import (
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// A fork or rewind is audited with the new chat as the entity GUID, and no
// GUID in the entity name.
func TestForkAnnotationLinksTheChatByGUID(t *testing.T) {
	id := objectids.ConversationIDFromTestNumber(9)
	annotation := forkAnnotation("conversation.fork", id)
	if annotation.EntityType != "conversation" || annotation.EntityGUID == nil ||
		annotation.EntityGUID.String() != id.String() || annotation.EntityName != "" {
		t.Fatalf("annotation = %+v", annotation)
	}
}
