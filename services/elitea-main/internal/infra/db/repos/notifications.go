package repos

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/changesync"
	notificationapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/notifications"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/db/sqlcgen"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
)

const maxCurrentNotificationPage = int32(1000)

var ErrInvalidCurrentNotificationOperation = errors.New("invalid current notification operation")

type currentNotificationQueries interface {
	CountCurrentNotifications(context.Context, sqlcgen.CountCurrentNotificationsParams) (int64, error)
	ListCurrentNotifications(context.Context, sqlcgen.ListCurrentNotificationsParams) ([]sqlcgen.ListCurrentNotificationsRow, error)
	GetCurrentNotification(context.Context, sqlcgen.GetCurrentNotificationParams) (sqlcgen.GetCurrentNotificationRow, error)
	MarkCurrentNotificationSeen(context.Context, sqlcgen.MarkCurrentNotificationSeenParams) (sqlcgen.MarkCurrentNotificationSeenRow, error)
	DeleteCurrentNotification(context.Context, sqlcgen.DeleteCurrentNotificationParams) (int64, error)
	BulkSetCurrentNotificationsSeen(context.Context, sqlcgen.BulkSetCurrentNotificationsSeenParams) (int64, error)
	BulkDeleteCurrentNotifications(context.Context, sqlcgen.BulkDeleteCurrentNotificationsParams) (int64, error)
	CurrentNotificationSyncClock(context.Context) (pgtype.Timestamptz, error)
	ListCurrentNotificationChanges(context.Context, sqlcgen.ListCurrentNotificationChangesParams) ([]sqlcgen.ListCurrentNotificationChangesRow, error)
	ListCurrentNotificationTombstones(context.Context, sqlcgen.ListCurrentNotificationTombstonesParams) ([]sqlcgen.ListCurrentNotificationTombstonesRow, error)
}

type CurrentNotificationRepository struct {
	queries currentNotificationQueries
}

func NewCurrentNotificationRepository(pool *pgxpool.Pool) (*CurrentNotificationRepository, error) {
	if pool == nil {
		return nil, ErrInvalidCurrentNotificationOperation
	}
	return newCurrentNotificationRepository(sqlcgen.New(pool))
}

func newCurrentNotificationRepository(queries currentNotificationQueries) (*CurrentNotificationRepository, error) {
	if queries == nil {
		return nil, ErrInvalidCurrentNotificationOperation
	}
	return &CurrentNotificationRepository{queries: queries}, nil
}

func (repository *CurrentNotificationRepository) Count(
	ctx context.Context,
	userID objectids.UserID,
	filter notificationapp.ListFilter,
) (int64, error) {
	user, params, err := repository.listParams(ctx, userID, filter)
	if err != nil {
		return 0, err
	}
	count, err := repository.queries.CountCurrentNotifications(ctx, sqlcgen.CountCurrentNotificationsParams{
		UserID:      user,
		OnlyNew:     params.OnlyNew,
		EventType:   params.EventType,
		SearchWords: params.SearchWords,
	})
	if err != nil {
		return 0, fmt.Errorf("count current notifications: %w", err)
	}
	return count, nil
}

func (repository *CurrentNotificationRepository) List(
	ctx context.Context,
	userID objectids.UserID,
	filter notificationapp.ListFilter,
) ([]notificationapp.Notification, error) {
	_, params, err := repository.listParams(ctx, userID, filter)
	if err != nil {
		return nil, err
	}
	rows, err := repository.queries.ListCurrentNotifications(ctx, params)
	if err != nil {
		return nil, fmt.Errorf("list current notifications: %w", err)
	}
	notifications := make([]notificationapp.Notification, 0, len(rows))
	for _, row := range rows {
		notification, mapErr := currentNotificationFromRow(
			row.ID, row.IsSeen, row.ProjectID, row.UserID, row.Meta,
			row.EventType, row.CreatedAt, row.UpdatedAt,
		)
		if mapErr != nil {
			return nil, mapErr
		}
		notifications = append(notifications, notification)
	}
	return notifications, nil
}

func (repository *CurrentNotificationRepository) Get(
	ctx context.Context,
	userID objectids.UserID, notificationID objectids.NotificationID,
) (notificationapp.Notification, error) {
	user, id, err := currentNotificationOperationIDs(repository, ctx, userID, notificationID)
	if err != nil {
		return notificationapp.Notification{}, err
	}
	row, err := repository.queries.GetCurrentNotification(ctx, sqlcgen.GetCurrentNotificationParams{
		NotificationID: id,
		UserID:         user,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return notificationapp.Notification{}, notificationapp.ErrNotificationNotFound
	}
	if err != nil {
		return notificationapp.Notification{}, fmt.Errorf("get current notification: %w", err)
	}
	return currentNotificationFromRow(
		row.ID, row.IsSeen, row.ProjectID, row.UserID, row.Meta,
		row.EventType, row.CreatedAt, row.UpdatedAt,
	)
}

func (repository *CurrentNotificationRepository) MarkSeen(
	ctx context.Context,
	userID objectids.UserID, notificationID objectids.NotificationID,
) (notificationapp.Notification, error) {
	user, id, err := currentNotificationOperationIDs(repository, ctx, userID, notificationID)
	if err != nil {
		return notificationapp.Notification{}, err
	}
	row, err := repository.queries.MarkCurrentNotificationSeen(
		ctx,
		sqlcgen.MarkCurrentNotificationSeenParams{NotificationID: id, UserID: user},
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return notificationapp.Notification{}, notificationapp.ErrNotificationNotFound
	}
	if err != nil {
		return notificationapp.Notification{}, fmt.Errorf("mark current notification seen: %w", err)
	}
	return currentNotificationFromRow(
		notificationOf(row.ID), row.IsSeen, objectids.FromPGOpt[objectids.ProjectID](row.ProjectID), notificationUser(row.UserID), row.Meta,
		row.EventType, row.CreatedAt, row.UpdatedAt,
	)
}

func (repository *CurrentNotificationRepository) Delete(
	ctx context.Context,
	userID objectids.UserID, notificationID objectids.NotificationID,
) error {
	user, id, err := currentNotificationOperationIDs(repository, ctx, userID, notificationID)
	if err != nil {
		return err
	}
	rows, err := repository.queries.DeleteCurrentNotification(
		ctx,
		sqlcgen.DeleteCurrentNotificationParams{NotificationID: id, UserID: user},
	)
	if err != nil {
		return fmt.Errorf("delete current notification: %w", err)
	}
	if rows == 0 {
		return notificationapp.ErrNotificationNotFound
	}
	if rows != 1 {
		return ErrInvalidCurrentNotificationOperation
	}
	return nil
}

func (repository *CurrentNotificationRepository) BulkSetSeen(
	ctx context.Context,
	userID objectids.UserID,
	ids []objectids.NotificationID,
	all,
	isSeen bool,
) (int64, error) {
	user, ok := currentNotificationUserID(userID)
	converted, idsOK := currentNotificationIDs(ids, all)
	if repository == nil || repository.queries == nil || ctx == nil || !ok || !idsOK {
		return 0, ErrInvalidCurrentNotificationOperation
	}
	rows, err := repository.queries.BulkSetCurrentNotificationsSeen(
		ctx,
		sqlcgen.BulkSetCurrentNotificationsSeenParams{
			IsSeen:           isSeen,
			UserID:           user,
			AllNotifications: all,
			NotificationIds:  converted,
		},
	)
	if err != nil {
		return 0, fmt.Errorf("bulk update current notifications: %w", err)
	}
	return rows, nil
}

func (repository *CurrentNotificationRepository) BulkDelete(
	ctx context.Context,
	userID objectids.UserID,
	ids []objectids.NotificationID,
) (int64, error) {
	user, ok := currentNotificationUserID(userID)
	converted, idsOK := currentNotificationIDs(ids, false)
	if repository == nil || repository.queries == nil || ctx == nil || !ok || !idsOK {
		return 0, ErrInvalidCurrentNotificationOperation
	}
	rows, err := repository.queries.BulkDeleteCurrentNotifications(
		ctx,
		sqlcgen.BulkDeleteCurrentNotificationsParams{UserID: user, NotificationIds: converted},
	)
	if err != nil {
		return 0, fmt.Errorf("bulk delete current notifications: %w", err)
	}
	return rows, nil
}

func (repository *CurrentNotificationRepository) listParams(
	ctx context.Context,
	userID objectids.UserID,
	filter notificationapp.ListFilter,
) (objectids.UserID, sqlcgen.ListCurrentNotificationsParams, error) {
	user, ok := currentNotificationUserID(userID)
	if repository == nil || repository.queries == nil || ctx == nil || !ok ||
		filter.Limit <= 0 || filter.Limit > maxCurrentNotificationPage || filter.Offset < 0 ||
		!currentNotificationSortValid(filter.SortBy, filter.SortOrder) || len(filter.EventType) > 255 ||
		len(filter.SearchWords) > 32 {
		return objectids.UserID{}, sqlcgen.ListCurrentNotificationsParams{}, ErrInvalidCurrentNotificationOperation
	}
	words := make([]string, 0, len(filter.SearchWords))
	for _, word := range filter.SearchWords {
		if word == "" || len(word) > 256 {
			return objectids.UserID{}, sqlcgen.ListCurrentNotificationsParams{}, ErrInvalidCurrentNotificationOperation
		}
		words = append(words, escapeLike(word))
	}
	return user, sqlcgen.ListCurrentNotificationsParams{
		UserID:      user,
		OnlyNew:     filter.OnlyNew,
		EventType:   filter.EventType,
		SearchWords: words,
		SortBy:      filter.SortBy,
		SortOrder:   filter.SortOrder,
		PageOffset:  filter.Offset,
		PageLimit:   filter.Limit,
	}, nil
}

func currentNotificationOperationIDs(
	repository *CurrentNotificationRepository,
	ctx context.Context,
	userID objectids.UserID, notificationID objectids.NotificationID,
) (objectids.UserID, objectids.NotificationID, error) {
	user, userOK := currentNotificationUserID(userID)
	if repository == nil || repository.queries == nil || ctx == nil || !userOK || !notificationID.Valid() {
		return objectids.UserID{}, objectids.NotificationID{}, ErrInvalidCurrentNotificationOperation
	}
	return user, notificationID, nil
}

func currentNotificationIDs(ids []objectids.NotificationID, all bool) ([]pgtype.UUID, bool) {
	if all {
		return []pgtype.UUID{}, len(ids) == 0
	}
	for _, id := range ids {
		if !id.Valid() {
			return nil, false
		}
	}
	return objectids.PGs(ids), true
}

func currentNotificationSortValid(field, order string) bool {
	switch field {
	case "id", "uuid", "is_seen", "project_id", "user_id", "meta", "event_type", "created_at", "updated_at":
	default:
		return false
	}
	return order == "asc" || order == "desc"
}

func currentNotificationFromRow(
	id objectids.NotificationID,
	isSeen bool,
	projectKey *objectids.ProjectID,
	userID objectids.UserID,
	meta []byte,
	eventType string,
	createdAt,
	updatedAt pgtype.Timestamptz,
) (notificationapp.Notification, error) {
	if !id.Valid() || !userID.Valid() || eventType == "" ||
		!createdAt.Valid || len(meta) == 0 || !json.Valid(meta) {
		return notificationapp.Notification{}, ErrInvalidCurrentNotificationOperation
	}
	var updated *time.Time
	if updatedAt.Valid {
		value := updatedAt.Time.UTC()
		updated = &value
	}
	return notificationapp.Notification{
		ID:        id,
		IsSeen:    isSeen,
		ProjectID: notificationProject(projectKey),
		UserID:    userID,
		Meta:      append([]byte(nil), meta...),
		EventType: eventType,
		CreatedAt: createdAt.Time.UTC(),
		UpdatedAt: updated,
	}, nil
}

// ListChanges is the caller's notification delta (`changes_since`, ADR-0025
// WP6). The cursor is scoped to the user: notifications are user-scoped across
// projects, so the project in the route does not enter it. Stamps and
// tombstones are written by shared migration 0144's triggers.
func (repository *CurrentNotificationRepository) ListChanges(
	ctx context.Context,
	userID objectids.UserID,
	changesSince string,
	limit int,
) (notificationapp.Changes, error) {
	user, ok := currentNotificationUserID(userID)
	if repository == nil || repository.queries == nil || ctx == nil || !ok {
		return notificationapp.Changes{}, ErrInvalidCurrentNotificationOperation
	}
	if limit < 1 || limit > changesync.MaxLimit {
		limit = changesync.DefaultLimit
	}
	cursor, err := changesync.Decode(changesSince, changesync.StreamNotifications, userID.String())
	if err != nil {
		return notificationapp.Changes{}, err
	}
	clock, err := repository.queries.CurrentNotificationSyncClock(ctx)
	if err != nil || !clock.Valid {
		return notificationapp.Changes{}, fmt.Errorf("current notification sync clock: %w", errors.Join(err, ErrInvalidCurrentNotificationOperation))
	}
	if err := cursor.CheckExpiry(clock.Time); err != nil {
		return notificationapp.Changes{}, err
	}
	bound := changesync.SettleBound(clock.Time)

	rowsStart := cursor.RowsStart()
	rows, err := repository.queries.ListCurrentNotificationChanges(ctx, sqlcgen.ListCurrentNotificationChangesParams{
		UserID:    user,
		AfterAt:   pgtype.Timestamptz{Time: rowsStart.At, Valid: true},
		AfterSeq:  rowsStart.ID,
		PageLimit: int32(limit + 1),
	})
	if err != nil {
		return notificationapp.Changes{}, fmt.Errorf("list current notification changes: %w", err)
	}
	page := notificationapp.Changes{Rows: []notificationapp.Notification{}, Tombstones: []changesync.Tombstone{}}
	positions := []changesync.Position{}
	for _, row := range rows {
		notification, mapErr := currentNotificationFromRow(
			row.ID, row.IsSeen, row.ProjectID, row.UserID, row.Meta,
			row.EventType, row.CreatedAt, row.UpdatedAt,
		)
		if mapErr != nil {
			return notificationapp.Changes{}, mapErr
		}
		page.Rows = append(page.Rows, notification)
		positions = append(positions, changesync.Position{At: row.SyncAt.Time, ID: row.Seq})
	}
	rowsTruncated := len(page.Rows) > limit
	if rowsTruncated {
		page.Rows, positions = page.Rows[:limit], positions[:limit]
	}

	tombsStart := cursor.TombstonesStart(bound)
	tombs, err := repository.queries.ListCurrentNotificationTombstones(ctx, sqlcgen.ListCurrentNotificationTombstonesParams{
		UserID:    user,
		AfterAt:   pgtype.Timestamptz{Time: tombsStart.At, Valid: true},
		AfterID:   tombsStart.ID,
		PageLimit: int32(limit + 1),
	})
	if err != nil {
		return notificationapp.Changes{}, fmt.Errorf("list current notification tombstones: %w", err)
	}
	tombPositions := []changesync.Position{}
	for _, tomb := range tombs {
		page.Tombstones = append(page.Tombstones, changesync.Tombstone{
			Object:    objectids.ObjectID(tomb.NotificationID),
			Reason:    changesync.ReasonDeleted,
			DeletedAt: changesync.FormatTime(tomb.DeletedAt.Time),
		})
		tombPositions = append(tombPositions, changesync.Position{At: tomb.DeletedAt.Time, ID: tomb.ID})
	}
	tombsTruncated := len(page.Tombstones) > limit
	if tombsTruncated {
		page.Tombstones, tombPositions = page.Tombstones[:limit], tombPositions[:limit]
	}

	nextRows, moreRows := changesync.Advance(rowsStart, lastSyncPosition(positions), rowsTruncated, bound)
	nextTombs, moreTombs := changesync.Advance(tombsStart, lastSyncPosition(tombPositions), tombsTruncated, bound)
	page.NextCursor = changesync.Encode(changesync.Cursor{
		Stream: cursor.Stream, Scope: cursor.Scope, Rows: nextRows, Tombs: nextTombs,
	})
	page.HasMore = moreRows || moreTombs
	return page, nil
}

var (
	_ notificationapp.Store        = (*CurrentNotificationRepository)(nil)
	_ notificationapp.ChangesStore = (*CurrentNotificationRepository)(nil)
)

// notificationUser is the stored recipient; a row that names nobody gives the
// zero id, which currentNotificationFromRow refuses.
func notificationUser(value pgtype.UUID) objectids.UserID {
	id, _ := objectids.FromPG[objectids.UserID](value)
	return id
}

// notificationOf is the id of a row that the query reads from a union; NULL gives
// the zero id, which currentNotificationFromRow refuses.
func notificationOf(value pgtype.UUID) objectids.NotificationID {
	id, _ := objectids.FromPG[objectids.NotificationID](value)
	return id
}

// notificationProject maps the stored project to the read model: NULL is a
// platform notification (shared 0316, issue 2485). A row an older release
// wrote with project 0 (the PAT expiry notice's last resort before 0316)
// names no project either, so it reads as a platform notification instead
// of failing the whole page.
func notificationProject(projectKey *objectids.ProjectID) *objectids.ProjectID {
	if projectKey == nil || projectKey.IsZero() {
		return nil
	}
	value := *projectKey
	return &value
}
