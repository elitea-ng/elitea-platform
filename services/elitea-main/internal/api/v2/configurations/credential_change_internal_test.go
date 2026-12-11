package configurations

import (
	"context"
	"testing"
)

type rowChanges struct{ rows []string }

func (r *rowChanges) RowChanged(_ context.Context, _ int64, configurationID string) {
	r.rows = append(r.rows, configurationID)
}

func (*rowChanges) VaultChanged(context.Context, int64) {}

// The compatibility routes announce only ai_credentials rows, by uuid or else
// by numeric id (issue #3515).
func TestAnnounceCredentialRowFiltersBySection(t *testing.T) {
	changes := &rowChanges{}
	h := &Handler{}
	WithCredentialChanges(changes)(h)
	ctx := context.Background()
	h.announceCredentialRow(ctx, 7, "ai_credentials", "00000000-0000-4000-8000-000000000009", 9)
	h.announceCredentialRow(ctx, 7, "ai_credentials", "", 12)
	h.announceCredentialRow(ctx, 7, "llm", "u", 3)
	h.announceCredentialRow(ctx, 0, "ai_credentials", "u", 3)
	if len(changes.rows) != 2 || changes.rows[0] != "00000000-0000-4000-8000-000000000009" || changes.rows[1] != "12" {
		t.Fatalf("announced %v", changes.rows)
	}
	(&Handler{}).announceCredentialRow(ctx, 7, "ai_credentials", "u", 1)
}
