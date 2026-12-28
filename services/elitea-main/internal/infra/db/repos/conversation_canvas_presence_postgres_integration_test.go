package repos

// #622 — the cross-project negative, asked of PostgreSQL rather than of a
// double.
//
// A canvas id is a GUID, but it names a canvas only inside the schema of its
// own project. A double cannot show that, so this test builds two real tenants
// and seeds one canvas in each.
//
// RED WITHOUT THE FIX: interpolating a fixed schema, or dropping the
// tenantSchema call and querying the search path, makes
// TestResolveCanvasIsScopedToTheProjectSchema fail to resolve the canvas of
// project 2, or resolve it inside project 1.

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

// seedCanvasItem writes one canvas message item into the named tenant schema
// and returns its id, typed and as text. Raw SQL rather than CreateCanvas: the
// point here is the SHAPE of the id, and CreateCanvas would drag its text-split
// behaviour into a test about scoping.
func seedCanvasItem(t *testing.T, pool *pgxpool.Pool, schemaName, canvasName string) (objectids.ObjectID, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	var participantID objectids.ParticipantID
	var groupID objectids.MessageID
	var itemID objectids.ObjectID
	var conversationID objectids.ConversationID
	var itemUUID string
	if err := pool.QueryRow(ctx, `
INSERT INTO `+schemaName+`.chat_conversations (id, name, is_private, author_id, created_at)
VALUES (gen_random_uuid(), $1, TRUE, '00000000-0000-0000-0000-000000000001', now() AT TIME ZONE 'UTC') RETURNING id`, canvasName).Scan(&conversationID); err != nil {
		t.Fatalf("insert conversation into %s: %v", schemaName, err)
	}
	if err := pool.QueryRow(ctx, `
INSERT INTO `+schemaName+`.chat_participants (id, entity_name, entity_meta)
VALUES (gen_random_uuid(), 'user', '{"id": "00000000-0000-0000-0000-000000000001"}'::jsonb) RETURNING id`).Scan(&participantID); err != nil {
		t.Fatalf("insert participant into %s: %v", schemaName, err)
	}
	if err := pool.QueryRow(ctx, `
INSERT INTO `+schemaName+`.chat_message_group
    (id, author_participant_id, conversation_id, meta, is_streaming, created_at)
VALUES (gen_random_uuid(), $1, $2, '{}'::jsonb, false, now() AT TIME ZONE 'UTC') RETURNING id`,
		participantID, conversationID).Scan(&groupID); err != nil {
		t.Fatalf("insert message group into %s: %v", schemaName, err)
	}
	if err := pool.QueryRow(ctx, `
INSERT INTO `+schemaName+`.chat_message_items (id, item_type, order_index, meta, message_group_id, created_at)
VALUES (gen_random_uuid(), 'canvas_message', 0, '{}'::jsonb, $1, now() AT TIME ZONE 'UTC')
RETURNING id, id::text`, groupID).Scan(&itemID, &itemUUID); err != nil {
		t.Fatalf("insert canvas item into %s: %v", schemaName, err)
	}
	if _, err := pool.Exec(ctx, `
INSERT INTO `+schemaName+`.chat_messages_canvas (id, name, canvas_type)
VALUES ($1, $2, 'code')`, itemID, canvasName); err != nil {
		t.Fatalf("insert canvas payload into %s: %v", schemaName, err)
	}
	return itemID, itemUUID
}

// seedTextItem writes a NON-canvas item, so the item_type filter has something
// to refuse.
func seedTextItem(t *testing.T, pool *pgxpool.Pool, schemaName string) objectids.ObjectID {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	var participantID objectids.ParticipantID
	var groupID objectids.MessageID
	var itemID objectids.ObjectID
	var conversationID objectids.ConversationID
	if err := pool.QueryRow(ctx, `
INSERT INTO `+schemaName+`.chat_conversations (id, name, is_private, author_id, created_at)
VALUES (gen_random_uuid(), 'text only', TRUE, '00000000-0000-0000-0000-000000000001', now() AT TIME ZONE 'UTC') RETURNING id`).Scan(&conversationID); err != nil {
		t.Fatalf("insert conversation: %v", err)
	}
	if err := pool.QueryRow(ctx, `
INSERT INTO `+schemaName+`.chat_participants (id, entity_name, entity_meta)
VALUES (gen_random_uuid(), 'user', '{"id": "00000000-0000-0000-0000-000000000001"}'::jsonb) RETURNING id`).Scan(&participantID); err != nil {
		t.Fatalf("insert participant: %v", err)
	}
	if err := pool.QueryRow(ctx, `
INSERT INTO `+schemaName+`.chat_message_group
    (id, author_participant_id, conversation_id, meta, is_streaming, created_at)
VALUES (gen_random_uuid(), $1, $2, '{}'::jsonb, false, now() AT TIME ZONE 'UTC') RETURNING id`,
		participantID, conversationID).Scan(&groupID); err != nil {
		t.Fatalf("insert message group: %v", err)
	}
	if err := pool.QueryRow(ctx, `
INSERT INTO `+schemaName+`.chat_message_items (id, item_type, order_index, meta, message_group_id, created_at)
VALUES (gen_random_uuid(), 'text_message', 0, '{}'::jsonb, $1, now() AT TIME ZONE 'UTC') RETURNING id`, groupID).Scan(&itemID); err != nil {
		t.Fatalf("insert text item: %v", err)
	}
	return itemID
}

func newTwoTenantPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool := newFreshInstallPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if _, err := pool.Exec(ctx, `SELECT create_tenant_schema('p_00000000000000000000000000000002')`); err != nil {
		t.Fatalf("create the second tenant schema: %v", err)
	}
	return pool
}

func TestResolveCanvasIsScopedToTheProjectSchema(t *testing.T) {
	pool := newTwoTenantPool(t)
	repo := NewConversationsRepo(pool)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	_, firstUUID := seedCanvasItem(t, pool, "p_00000000000000000000000000000001", "project one canvas")
	_, secondUUID := seedCanvasItem(t, pool, "p_00000000000000000000000000000002", "project two canvas")

	gotFirst, groupFirst, err := repo.ResolveCanvas(ctx, "00000000-0000-0000-0000-000000000001", firstUUID)
	if err != nil {
		t.Fatalf("resolve project 1's canvas: %v", err)
	}
	if gotFirst != firstUUID {
		t.Fatalf("project 1 resolved %q, want %q", gotFirst, firstUUID)
	}
	if groupFirst == "" {
		t.Fatal("no message group uuid came back; the reference event carries one and the SPA matches on it")
	}

	gotSecond, _, err := repo.ResolveCanvas(ctx, "00000000-0000-0000-0000-000000000002", secondUUID)
	if err != nil {
		t.Fatalf("resolve project 2's canvas: %v", err)
	}
	if gotSecond != secondUUID {
		t.Fatalf("project 2 resolved %q, want %q", gotSecond, secondUUID)
	}

	// THE ONE THAT MATTERS. The id of the other tenant's canvas does not
	// resolve here at all.
	if _, _, err := repo.ResolveCanvas(ctx, "00000000-0000-0000-0000-000000000001", secondUUID); !isNotFound(err) {
		t.Fatalf("resolving project 2's canvas uuid inside project 1 returned %v, want 404", err)
	}
}

func TestResolveCanvasRefusesNonCanvasAndUnknownIDs(t *testing.T) {
	pool := newFreshInstallPool(t)
	repo := NewConversationsRepo(pool)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	textID := seedTextItem(t, pool, "p_00000000000000000000000000000001")

	// chat_message_items holds text, tool-call and canvas items in one
	// table, so without the item_type filter a text item's id would resolve
	// and presence would be announced for something that is not a canvas.
	if _, _, err := repo.ResolveCanvas(ctx, "00000000-0000-0000-0000-000000000001", textID.String()); !isNotFound(err) {
		t.Fatalf("resolving a TEXT item as a canvas returned %v, want 404", err)
	}
	if _, _, err := repo.ResolveCanvas(ctx, "00000000-0000-0000-0000-000000000001", "00000000-0000-0000-0000-000000999999"); !isNotFound(err) {
		t.Fatalf("resolving an unknown id returned %v, want 404", err)
	}
	// The old number of a canvas is not an id. It must be a 404 too.
	if _, _, err := repo.ResolveCanvas(ctx, "00000000-0000-0000-0000-000000000001", "1"); !isNotFound(err) {
		t.Fatalf("resolving a number returned %v, want 404", err)
	}
	// Not a uuid. This must be a 404, not the 500 that
	// PostgreSQL's "invalid input syntax for type uuid" would produce.
	if _, _, err := repo.ResolveCanvas(ctx, "00000000-0000-0000-0000-000000000001", "not-an-id"); !isNotFound(err) {
		t.Fatalf("resolving a malformed id returned %v, want 404", err)
	}
	// A project id that is not a plain decimal never reaches SQL at all.
	if _, _, err := repo.ResolveCanvas(ctx, "p_00000000000000000000000000000001; DROP SCHEMA public", "1"); err == nil {
		t.Fatal("a non-decimal project id resolved; tenantSchema must refuse it")
	}
}

func isNotFound(err error) bool {
	var apiError *apierr.APIError
	return errors.As(err, &apiError) && apiError.Status == 404
}
