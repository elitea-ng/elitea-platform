package configurations

import (
	"context"
	"strconv"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/credentialchange"
)

// credentialSection is the section of the rows whose secrets the LLM gateway
// caches (GlobalProviderSection is the same value).
const credentialSection = "ai_credentials"

// WithCredentialChanges announces every committed update or delete of an
// ai_credentials row on n, so the LLM gateway drops the secret it cached for
// that row (issue #3515). A create is not announced: no cache holds a row
// that did not exist. nil announces nothing.
func WithCredentialChanges(n credentialchange.Notifier) Option {
	return func(h *Handler) { h.credentialChanges = n }
}

// announceCredentialRow announces one committed change of a row of
// ownerProjectID. Only an ai_credentials row is announced. The configuration
// id is the gateway's COALESCE(uuid::text, id::text). It runs after the
// commit and never fails the write.
func announceCredentialRow(
	ctx context.Context, n credentialchange.Notifier, ownerProjectID int64, section, uuid string, id int,
) {
	if section != credentialSection || ownerProjectID <= 0 {
		return
	}
	configurationID := uuid
	if configurationID == "" && id > 0 {
		configurationID = strconv.Itoa(id)
	}
	credentialchange.Notify(n, func(n credentialchange.Notifier) {
		n.RowChanged(ctx, ownerProjectID, configurationID)
	})
}

// announceCredentialRow is the compatibility routes' announcement.
func (h *Handler) announceCredentialRow(ctx context.Context, ownerProjectID int64, section, uuid string, id int) {
	announceCredentialRow(ctx, h.credentialChanges, ownerProjectID, section, uuid, id)
}
