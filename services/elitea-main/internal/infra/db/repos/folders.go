package repos

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/folders"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/chatauthority"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

type FoldersRepo struct {
	pool *pgxpool.Pool
}

func NewFoldersRepo(pool *pgxpool.Pool) *FoldersRepo {
	return &FoldersRepo{pool: pool}
}

// listOrder is the sidebar's own order: highest position first, oldest first
// among equal positions. It matches the legacy runtime's
// `order_by(desc(position), created_at)` (elitea_core/api/v2/folder.py:325-328),
// and the `created_at` tiebreaker is what keeps the order stable across the
// rebalance in Rebalance below.
const listOrder = `ORDER BY position DESC, created_at ASC, name ASC`

// folderMeta reads the folder's `meta` as a JSON object. The column is jsonb
// with no shape check, and a row written elsewhere may hold an array, a
// scalar or NULL. Read as `{}`, one such row cannot fail the scan of every
// folder in the project.
const folderMeta = `CASE WHEN jsonb_typeof(meta) = 'object' THEN meta ELSE '{}'::jsonb END`

func (r *FoldersRepo) List(ctx context.Context, projectID string) ([]folders.Folder, error) {
	s, err := tenantSchema(projectID)
	if err != nil {
		return nil, err
	}
	access, err := chatauthority.Load(ctx, r.pool, projectID)
	if err != nil {
		return nil, err
	}
	visible, args := access.Predicate(s, "c", 1, chatauthority.FolderListing)
	q := fmt.Sprintf(`
		SELECT id::text, name, owner_id, position, %s, created_at, COALESCE(updated_at, created_at)
		FROM %s.chat_conversation_folders f WHERE f.owner_id = $1::text::uuid OR EXISTS (SELECT 1 FROM %s.chat_conversations c WHERE c.folder_id=f.id AND %s) %s`, folderMeta, s, s, visible, listOrder)

	rows, err := r.pool.Query(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("folders: list: %w", err)
	}
	defer rows.Close()

	var items []folders.Folder
	for rows.Next() {
		var f folders.Folder
		var ownerID objectids.UserID
		var position int
		if err := rows.Scan(&f.ID, &f.Name, &ownerID, &position, &f.Meta, &f.CreatedAt, &f.UpdatedAt); err != nil {
			return nil, fmt.Errorf("folders: scan: %w", err)
		}
		f.ProjectID = projectID
		f.OwnerID = ownerID.String()
		f.Position = &position
		items = append(items, f)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("folders: list: %w", err)
	}
	if items == nil {
		items = []folders.Folder{}
	}
	return items, nil
}

func (r *FoldersRepo) Create(ctx context.Context, projectID string, folder folders.Folder) (folders.Folder, error) {
	s, err := tenantSchema(projectID)
	if err != nil {
		return folders.Folder{}, err
	}
	actorID, err := chatauthority.Actor(ctx)
	if err != nil {
		return folders.Folder{}, err
	}
	// A new folder goes to the TOP, so its position is one gap above the
	// current maximum — the legacy runtime's own rule (folder.py:583-590).
	// An explicit `position` in the create body still wins.
	q := fmt.Sprintf(`
		INSERT INTO %s.chat_conversation_folders (id, name, owner_id, position, meta, created_at)
		VALUES (gen_random_uuid(), $1, $3,
			COALESCE($2::int, (SELECT COALESCE(MAX(position), 0) + %d FROM %s.chat_conversation_folders WHERE owner_id=$3)),
			'{}'::jsonb, now() AT TIME ZONE 'UTC')
		RETURNING id::text, name, position, %s, created_at, COALESCE(updated_at, created_at)`,
		s, folders.PositionGap, s, folderMeta)

	var f folders.Folder
	var position int
	err = r.pool.QueryRow(ctx, q, folder.Name, folder.Position, actorID).Scan(&f.ID, &f.Name, &position, &f.Meta, &f.CreatedAt, &f.UpdatedAt)
	if err != nil {
		return folders.Folder{}, fmt.Errorf("folders: create: %w", err)
	}
	f.ProjectID = projectID
	f.OwnerID = actorID.String()
	f.Position = &position
	return f, nil
}

func (r *FoldersRepo) Update(ctx context.Context, projectID, folderID string, folder folders.Folder) (folders.Folder, error) {
	s, err := tenantSchema(projectID)
	if err != nil {
		return folders.Folder{}, err
	}
	id, ok := objectids.Param[objectids.FolderID](folderID)
	if !ok {
		return folders.Folder{}, apierr.NotFound("folder not found")
	}
	actorID, err := chatauthority.Actor(ctx)
	if err != nil {
		return folders.Folder{}, err
	}
	// `position = COALESCE($2, position)` is what lets a rename PUT — the
	// `{"name": …}` body useFolderUpdateMutation sends — leave the sidebar
	// order alone, while a reorder PUT rewrites it. The pin ($5) is the same:
	// only a PATCH that carried `is_pinned` writes `meta.is_pinned`, and the
	// rest of the meta object is kept.
	q := fmt.Sprintf(`
		UPDATE %[1]s.chat_conversation_folders
		SET name = COALESCE(NULLIF($1, ''), name),
		    position = COALESCE($2::int, position),
		    meta = CASE WHEN $5::boolean IS NULL THEN meta
		                ELSE jsonb_set(%[2]s, '{is_pinned}', to_jsonb($5::boolean)) END,
		    updated_at = (now() AT TIME ZONE 'UTC')
		WHERE id = $3 AND owner_id=$4
		RETURNING id::text, name, position, %[2]s, created_at, COALESCE(updated_at, created_at)`, s, folderMeta)

	var f folders.Folder
	var position int
	err = r.pool.QueryRow(ctx, q, folder.Name, folder.Position, id, actorID, folder.IsPinned).Scan(&f.ID, &f.Name, &position, &f.Meta, &f.CreatedAt, &f.UpdatedAt)
	if err != nil {
		if err == pgx.ErrNoRows {
			return folders.Folder{}, apierr.NotFound("folder not found")
		}
		return folders.Folder{}, fmt.Errorf("folders: update: %w", err)
	}
	f.ProjectID = projectID
	f.OwnerID = actorID.String()
	f.Position = &position
	return f, nil
}

// Rebalance respaces every folder by folders.PositionGap while preserving the
// current display order, so a drop between two folders that had run out of
// integers between them has room again.
func (r *FoldersRepo) Rebalance(ctx context.Context, projectID string) ([]folders.Folder, error) {
	s, err := tenantSchema(projectID)
	if err != nil {
		return nil, err
	}
	actorID, err := chatauthority.Actor(ctx)
	if err != nil {
		return nil, err
	}
	q := fmt.Sprintf(`
		WITH ordered AS (
			SELECT id,
			       ROW_NUMBER() OVER (%s) AS rn,
			       COUNT(*) OVER () AS n
			FROM %s.chat_conversation_folders WHERE owner_id=$1
		)
		UPDATE %s.chat_conversation_folders f
		SET position = ((o.n - o.rn) + 1) * %d
		FROM ordered o
		WHERE f.id = o.id`, listOrder, s, s, folders.PositionGap)

	if _, err := r.pool.Exec(ctx, q, actorID); err != nil {
		return nil, fmt.Errorf("folders: rebalance: %w", err)
	}
	return r.List(ctx, projectID)
}

// Delete removes one of the caller's folders. The chats in it stay: each
// goes back to its date group, as in the legacy runtime, which unfiled every
// member conversation before deleting the folder (elitea_core/api/v2/
// folder.py:846-865). `chat_conversations.folder_id` references the folder
// with no ON DELETE rule (tenant/0126), so without the unfiling the delete
// was refused by the foreign key and answered 500 (issue 3702).
//
// One transaction. The folder row is locked first (owner guard included), so
// a conversation moved into the folder meanwhile waits for the commit and
// then fails its own foreign key check rather than this delete. Only the
// rows that name this folder are changed, and only their folder_id. Every
// one of them was filed there by the caller (ConversationsRepo.Update files
// a conversation only into the actor's own folder), though a shared
// conversation filed by its editor may have another author; leaving those
// rows out would keep the foreign key refusing the delete. Their updated_at
// is left alone, so an unfiled chat lands in the date group of its own last
// activity, not in Today. The statement is bounded by the folder's size, one
// person's sidebar folder, and runs under the folder's row lock only.
//
// A foreign key refusal of the DELETE itself (23503) means a row of another
// table still names the folder; it answers 409, not 500.
func (r *FoldersRepo) Delete(ctx context.Context, projectID, folderID string) error {
	s, err := tenantSchema(projectID)
	if err != nil {
		return err
	}
	actorID, err := chatauthority.Actor(ctx)
	if err != nil {
		return err
	}
	id, ok := objectids.Param[objectids.FolderID](folderID)
	if !ok {
		return apierr.NotFound("folder not found")
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("folders: delete: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var locked objectids.FolderID
	lock := fmt.Sprintf(`SELECT id FROM %s.chat_conversation_folders WHERE id = $1 AND owner_id=$2 FOR UPDATE`, s)
	if err := tx.QueryRow(ctx, lock, id, actorID).Scan(&locked); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return apierr.NotFound("folder not found")
		}
		return fmt.Errorf("folders: delete: %w", err)
	}
	unfile := fmt.Sprintf(`UPDATE %s.chat_conversations SET folder_id = NULL WHERE folder_id = $1`, s)
	if _, err := tx.Exec(ctx, unfile, locked); err != nil {
		return fmt.Errorf("folders: delete: unfile conversations: %w", err)
	}
	del := fmt.Sprintf(`DELETE FROM %s.chat_conversation_folders WHERE id = $1`, s)
	if _, err := tx.Exec(ctx, del, locked); err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23503" {
			return apierr.Conflict("the folder is still in use and was not deleted")
		}
		return fmt.Errorf("folders: delete: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("folders: delete: %w", err)
	}
	return nil
}
