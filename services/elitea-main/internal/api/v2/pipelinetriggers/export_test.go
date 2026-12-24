package pipelinetriggers

// What the external test package needs of the webhook store, until the routes
// of story 3 (issue 4552) create webhooks through HTTP.

import (
	"context"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/tenantschema"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

// WebhookForTest is a webhook to create.
type WebhookForTest struct {
	ProjectID     int64
	ApplicationID int64
	VersionID     int64
	Name          string
	TargetKind    string
	OwnerID       int64
	// AuthMode is `token` (the default), `hmac_sha256` or
	// `standard_webhooks_hmac`; the two signing modes use the header of their
	// GitHub and Standard Webhooks presets.
	AuthMode           string
	OnApprovalRequired string
}

// CreatedWebhookForTest is what a create answers.
type CreatedWebhookForTest struct {
	ID      string
	Secret  string
	Address string
}

// CreateWebhookForTest writes a webhook and its directory row.
func (h *Handler) CreateWebhookForTest(ctx context.Context, in WebhookForTest) (CreatedWebhookForTest, error) {
	mode := defaultAuthMode()
	switch in.AuthMode {
	case AuthModeHMACSHA256:
		mode = triggerAuthMode{AuthMode: AuthModeHMACSHA256, SignatureHeader: GitHubSignatureHeader, Provider: ProviderGitHub}
	case AuthModeStandardWebhooks:
		mode = triggerAuthMode{
			AuthMode: AuthModeStandardWebhooks, SignatureHeader: StandardWebhooksSignatureHeader, Provider: ProviderGitLab,
		}
	}
	kind := in.TargetKind
	if kind == "" {
		kind = TargetKindPipeline
	}
	created, err := h.createWebhook(ctx, webhookInput{
		ProjectID:          objectids.ProjectIDFromInt64(in.ProjectID),
		ApplicationID:      objectids.ApplicationIDFromInt64(in.ApplicationID),
		VersionID:          objectids.ApplicationVersionIDFromInt64(in.VersionID),
		Name:               in.Name,
		TargetKind:         kind,
		OwnerID:            in.OwnerID,
		CreatedBy:          in.OwnerID,
		Mode:               mode,
		OnApprovalRequired: platformconfig.OnApprovalRequired(in.OnApprovalRequired),
	})
	if err != nil {
		return CreatedWebhookForTest{}, err
	}
	return CreatedWebhookForTest{ID: created.Row.ID.String(), Secret: created.Secret, Address: created.Address}, nil
}

func init() { legacyCreateOpen = true }

// SetLegacyCreateForTest opens or closes the old create route for one test.
// The package's older tests seed their triggers through it, so it is open
// unless a test closes it; the tests of the refusal close it.
func SetLegacyCreateForTest(t testing.TB, open bool) {
	t.Helper()
	previous := legacyCreateOpen
	legacyCreateOpen = open
	t.Cleanup(func() { legacyCreateOpen = previous })
}

// ErrWebhookNameTakenForTest is the refusal of a name a version already has.
var ErrWebhookNameTakenForTest = ErrWebhookNameTaken

// RecordDeliveriesForTest writes n rows of the delivery list of a webhook, as
// the route does for each authenticated call.
func (h *Handler) RecordDeliveriesForTest(ctx context.Context, project int64, webhookID string, n int) error {
	id, ok := parseWebhookID(webhookID)
	if !ok {
		return ErrNotFound
	}
	schema, err := tenantschema.QuoteInt(project)
	if err != nil {
		return err
	}
	for range n {
		h.recordWebhookDelivery(ctx, schema, id, webhookDelivery{
			Outcome: deliveryOutcomeAccepted, HTTPStatus: 202, Signed: true,
		})
	}
	return nil
}

// EndOneOverlapForTest runs the sweep step for one webhook of a tenant schema.
func (h *Handler) EndOneOverlapForTest(ctx context.Context, schema, id string) (bool, error) {
	return h.endOneOverlap(ctx, schema, id)
}
