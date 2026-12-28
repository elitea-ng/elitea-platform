package configurations

import (
	"context"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

type rowChanges struct {
	rows   []string
	models []objectids.ProjectID
}

func (r *rowChanges) RowChanged(_ context.Context, _ objectids.ProjectID, configurationID string) {
	r.rows = append(r.rows, configurationID)
}

func (*rowChanges) VaultChanged(context.Context, objectids.ProjectID) {}

func (r *rowChanges) ModelsChanged(_ context.Context, owner objectids.ProjectID) {
	r.models = append(r.models, owner)
}

// The compatibility routes announce ai_credentials rows by their id
// (issue #3515), and model rows as a models change (issue #3501).
func TestAnnounceCredentialRowFiltersBySection(t *testing.T) {
	changes := &rowChanges{}
	h := &Handler{}
	WithCredentialChanges(changes)(h)
	ctx := context.Background()
	h.announceCredentialRow(ctx, objectids.ProjectIDFromTestNumber(7), "ai_credentials", objectids.ConfigurationIDFromTestNumber(9))
	h.announceCredentialRow(ctx, objectids.ProjectIDFromTestNumber(7), "ai_credentials", objectids.ConfigurationIDFromTestNumber(12))
	h.announceCredentialRow(ctx, objectids.ProjectIDFromTestNumber(7), "llm", objectids.ConfigurationIDFromTestNumber(3))
	h.announceCredentialRow(ctx, objectids.ProjectID{}, "ai_credentials", objectids.ConfigurationIDFromTestNumber(3))
	h.announceCredentialRow(ctx, objectids.ProjectIDFromTestNumber(7), "credentials", objectids.ConfigurationIDFromTestNumber(4))
	if len(changes.rows) != 2 || changes.rows[0] != "00000000-0000-0000-0000-000000000009" || changes.rows[1] != "00000000-0000-0000-0000-000000000012" {
		t.Fatalf("announced %v", changes.rows)
	}
	// The llm model row is a models change (issue #3501).
	if len(changes.models) != 1 || changes.models[0] != objectids.ProjectIDFromTestNumber(7) {
		t.Fatalf("models changes %v, want project 7", changes.models)
	}
	(&Handler{}).announceCredentialRow(ctx, objectids.ProjectIDFromTestNumber(7), "ai_credentials", objectids.ConfigurationIDFromTestNumber(1))
}
