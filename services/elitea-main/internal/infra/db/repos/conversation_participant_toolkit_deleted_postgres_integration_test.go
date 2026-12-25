package repos

import "testing"

// #4081: the conversation read says which of its toolkits were deleted, so the
// chat can name them. It judges only toolkits of the conversation's project.
func TestPostgresListParticipantsMarksADeletedToolkit(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	seedCurrentAgentContinuationSchema(t, pool)
	repo := NewConversationsRepo(pool)

	marked := func() bool {
		t.Helper()
		items, err := repo.ListParticipants(t.Context(), "00000000-0000-0000-0000-000000000001", toolkitTurnConversation)
		if err != nil {
			t.Fatal(err)
		}
		for _, item := range items {
			if item.EntityName == participantEntityToolkit {
				_, present := item.Meta["toolkit_deleted"]
				return present
			}
		}
		t.Fatalf("the conversation has no toolkit participant: %+v", items)
		return false
	}
	exec := func(statement string) {
		t.Helper()
		if _, err := pool.Exec(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}

	if marked() {
		t.Fatal("a toolkit that exists is marked as deleted")
	}
	exec(`DELETE FROM p_00000000000000000000000000000001.elitea_tools WHERE id = '00000000-0000-0000-0000-000000000051'`)
	if !marked() {
		t.Fatal("a deleted toolkit is not marked")
	}
	exec(`UPDATE p_00000000000000000000000000000001.chat_participants SET entity_meta = '{"id":"00000000-0000-0000-0000-000000000051","project_id":"00000000-0000-0000-0000-000000000007"}'::jsonb WHERE id = '00000000-0000-0000-0000-000000000024'`)
	if marked() {
		t.Fatal("a toolkit of another project is reported as deleted")
	}
}
