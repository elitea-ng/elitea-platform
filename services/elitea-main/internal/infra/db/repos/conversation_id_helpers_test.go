package repos

import (
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// pgConversationID turns a UUID the tests parsed into the typed chat id.
func pgConversationID(value pgtype.UUID) objectids.ConversationID {
	return objectids.ConversationID(value.Bytes)
}
