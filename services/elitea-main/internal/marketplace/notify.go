package marketplace

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/notifications"
)

// The notification types of the Marketplace. The message in the meta is what
// the notification bell shows.
const (
	NotifyVersionYanked     = notifications.EventTypeMarketplaceVersionYanked
	NotifyUpdateAvailable   = notifications.EventTypeMarketplaceUpdateAvailable
	NotifyUpgradeNeedsHuman = notifications.EventTypeMarketplaceUpgradeNeedsHuman
	NotifyUpgradeApplied    = notifications.EventTypeMarketplaceUpgradeApplied
)

// Notify writes one notification to a person. key names the event and the
// person, so a retried pass or a second click never repeats it: the uuid is
// derived from the key and a conflict is ignored. projectID is the project the
// notification belongs to.
func Notify(ctx context.Context, db DB, key string, projectID objectids.ProjectID, userID objectids.UserID, eventType notifications.EventType, meta map[string]any) error {
	if !userID.Valid() || !projectID.Valid() {
		return nil
	}
	encoded, err := json.Marshal(meta)
	if err != nil {
		return fmt.Errorf("marketplace: encode the notification: %w", err)
	}
	if _, err := db.Exec(ctx, `
INSERT INTO centry.notifications (uuid, is_seen, project_id, user_id, meta, event_type, created_at, updated_at)
VALUES ($1::uuid, FALSE, $2, $3, $4::jsonb, $5, now(), now())
ON CONFLICT (uuid) DO NOTHING`, notificationUUID(key), projectID, userID, encoded, string(eventType)); err != nil {
		return fmt.Errorf("marketplace: write the notification: %w", err)
	}
	return nil
}

// notificationUUID derives a UUIDv4-shaped id from key.
func notificationUUID(key string) string {
	digest := sha256.Sum256([]byte(key))
	value := append([]byte(nil), digest[:16]...)
	value[6] = (value[6] & 0x0f) | 0x40
	value[8] = (value[8] & 0x3f) | 0x80
	encoded := hex.EncodeToString(value)
	return encoded[0:8] + "-" + encoded[8:12] + "-" + encoded[12:16] + "-" + encoded[16:20] + "-" + encoded[20:32]
}

// OwnersOf lists the people to tell about an agent: the person who hired it and
// the business and technical owners of its registry row.
func OwnersOf(ctx context.Context, db DB, projectID objectids.ProjectID, applicationID objectids.ApplicationID, installedBy objectids.UserID) []objectids.UserID {
	seen := map[objectids.UserID]bool{}
	var out []objectids.UserID
	add := func(id *objectids.UserID) {
		if id != nil && id.Valid() && !seen[*id] {
			seen[*id] = true
			out = append(out, *id)
		}
	}
	hirer := installedBy
	add(&hirer)
	var business, technical *objectids.UserID
	if err := db.QueryRow(ctx, `
SELECT business_owner_id, technical_owner_id FROM elitea_lifecycle.agent_registry
WHERE tenant_project_id = $1 AND application_id = $2`, projectID, applicationID).Scan(&business, &technical); err == nil {
		add(business)
		add(technical)
	}
	return out
}
