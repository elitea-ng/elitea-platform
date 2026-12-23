package configurations

import (
	"context"
	"strconv"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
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
// ownerProjectID. An ai_credentials row is announced by its configuration
// id, the gateway's COALESCE(uuid::text, id::text). A model row (a section
// the gateway dispatches) is announced as a models change: which credential
// rows a model may use is decided from it (issue #3501). Every other row is
// not announced. It runs after the commit and never fails the write.
func announceCredentialRow(
	ctx context.Context, n credentialchange.Notifier, ownerProjectID objectids.ProjectID, section, uuid string, id int,
) {
	if ownerProjectID <= 0 {
		return
	}
	if isModelSection(section) {
		credentialchange.Notify(n, func(n credentialchange.Notifier) {
			n.ModelsChanged(ctx, ownerProjectID.Int64())
		})
		return
	}
	if section != credentialSection {
		return
	}
	configurationID := uuid
	if configurationID == "" && id > 0 {
		configurationID = strconv.Itoa(id)
	}
	credentialchange.Notify(n, func(n credentialchange.Notifier) {
		n.RowChanged(ctx, ownerProjectID.Int64(), configurationID)
	})
}

// announceCredentialRow is the compatibility routes' announcement.
func (h *Handler) announceCredentialRow(ctx context.Context, ownerProjectID objectids.ProjectID, section, uuid string, id int) {
	announceCredentialRow(ctx, h.credentialChanges, ownerProjectID, section, uuid, id)
}

// isModelSection reports a section of a model row the gateway dispatches
// (globalModelSections).
func isModelSection(section string) bool {
	for _, modelSection := range globalModelSections {
		if section == modelSection {
			return true
		}
	}
	return false
}
