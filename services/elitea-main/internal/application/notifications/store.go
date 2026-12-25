package notifications

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/changesync"
)

var ErrNotificationNotFound = errors.New("notification not found")

// Notification preserves the current centry.notifications data contract. It is
// intentionally generic: producers may use any event type and metadata shape.
type Notification struct {
	ID     objectids.NotificationID
	IsSeen bool
	// ProjectID is nil for a platform notification that no project owns
	// (shared 0316, issue 2485).
	ProjectID *objectids.ProjectID
	UserID    objectids.UserID
	Meta      json.RawMessage
	EventType string
	CreatedAt time.Time
	UpdatedAt *time.Time
}

type ListFilter struct {
	OnlyNew     bool
	SearchWords []string
	EventType   string
	SortBy      string
	SortOrder   string
	Limit       int32
	Offset      int32
}

// Store is user-scoped for every operation. The project in the HTTP route is
// authorization context; current notification ownership is global per user.
type Store interface {
	Count(context.Context, objectids.UserID, ListFilter) (int64, error)
	List(context.Context, objectids.UserID, ListFilter) ([]Notification, error)
	Get(context.Context, objectids.UserID, objectids.NotificationID) (Notification, error)
	MarkSeen(context.Context, objectids.UserID, objectids.NotificationID) (Notification, error)
	Delete(context.Context, objectids.UserID, objectids.NotificationID) error
	BulkSetSeen(context.Context, objectids.UserID, []objectids.NotificationID, bool, bool) (int64, error)
	BulkDelete(context.Context, objectids.UserID, []objectids.NotificationID) (int64, error)
}

// Changes is one page of the caller's notification delta (`changes_since`,
// ADR-0025 WP6): notifications whose stamp moved after the cursor, oldest
// first, and the ones deleted since.
type Changes struct {
	Rows       []Notification
	Tombstones []changesync.Tombstone
	NextCursor string
	HasMore    bool
}

// ChangesStore is the optional delta half of a Store. Optional so test
// doubles of Store keep compiling; the production repository implements it.
type ChangesStore interface {
	ListChanges(ctx context.Context, userID objectids.UserID, changesSince string, limit int) (Changes, error)
}
