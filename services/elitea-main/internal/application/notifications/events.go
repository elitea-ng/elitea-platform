package notifications

import (
	"context"
	"encoding/json"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"time"
)

// Event is the durable current-platform notification projected to the browser.
// Cursor is the position of the row in the stream (seq): transport metadata, not
// an id. ID is the notification. The remaining fields preserve the current
// notifications_notify Socket.IO payload.
type Event struct {
	Cursor int64
	ID     objectids.NotificationID
	IsSeen bool
	// ProjectID is nil for a platform notification (shared 0316).
	ProjectID *objectids.ProjectID
	UserID    objectids.UserID
	Meta      json.RawMessage
	EventType string
	CreatedAt time.Time
	UpdatedAt *time.Time
}

// EventReader is user-scoped because the current notification stream and list
// are user-global. The project in the HTTP path remains the RBAC context.
type EventReader interface {
	HighWater(context.Context, objectids.UserID) (int64, error)
	ListAfter(context.Context, objectids.UserID, int64, int32) ([]Event, error)
}
