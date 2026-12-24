package pipelinetriggers

// The identity of an inbound webhook (ADR-0069 decisions 1 and 2): its id, its
// address and the names it has in the vault.
//
// The id is a random version 4 uuid. It is the primary key of the row, the
// whole address, and the subject of the vault names below. It has no project
// number in it, so nothing in it goes stale at the switch to GUIDs.

import (
	"strings"

	"github.com/google/uuid"

	v2secrets "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/secrets"
)

// WebhookPath is the route pattern of an inbound webhook. It is exported so
// the router registers the same string the audit row records.
const WebhookPath = "/api/v2/hooks/{webhookID}"

// WebhookProviderPath is the same route with the provider suffix a preset
// mints. Registered as a second pattern for the reason InboundProviderPath
// gives: a suffix this service never hands out must not resolve.
const WebhookProviderPath = WebhookPath + "/{provider}"

// webhookRefusal is the ONE answer to every webhook call that cannot be used:
// a malformed id, an unknown id, a directory row with no webhook, a webhook
// that is revoked, paused, suspended or waiting for its owner to accept, a
// wrong secret, a wrong provider suffix and an owner who has lost access. The
// cause is written to the audit row and to the security signal, never to the
// sender.
const webhookRefusal = "this webhook cannot be used"

// The two vault fields of a webhook.
const (
	webhookVaultFeature       = "inbound_webhook"
	webhookVaultField         = "secret"
	webhookVaultPreviousField = "secret_previous"
)

// parseWebhookID reads the id of an address. It accepts the canonical text of
// a version 4 uuid, in either case, and nothing else: not the other spellings
// that uuid.Parse takes (braces, urn prefix, no hyphens), because one address
// has one form.
func parseWebhookID(text string) (uuid.UUID, bool) {
	if len(text) != 36 {
		return uuid.Nil, false
	}
	id, err := uuid.Parse(text)
	if err != nil || id.Version() != 4 || id.String() != strings.ToLower(text) {
		return uuid.Nil, false
	}
	return id, true
}

// webhookSecretName is the vault name of the current secret of a webhook.
func webhookSecretName(id uuid.UUID) string {
	return v2secrets.AdminHiddenSecretName(webhookVaultFeature, id.String(), webhookVaultField)
}

// webhookPreviousSecretName is the vault name of the secret a rotation keeps
// for its overlap window.
func webhookPreviousSecretName(id uuid.UUID) string {
	return v2secrets.AdminHiddenSecretName(webhookVaultFeature, id.String(), webhookVaultPreviousField)
}

// webhookAddress is the path a sender is given.
func webhookAddress(id uuid.UUID) string { return "/api/v2/hooks/" + id.String() }
