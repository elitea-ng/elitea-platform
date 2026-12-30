package pipelinetriggers

// What the external test package needs of the webhook store, until the routes
// of story 3 (issue 4552) create webhooks through HTTP.

import (
	"context"
	"fmt"
	"os"
	"testing"

	"github.com/google/uuid"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/tenantschema"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

// WebhookForTest is a webhook to create.
type WebhookForTest struct {
	ProjectID     objectids.ProjectID
	ApplicationID objectids.ApplicationID
	VersionID     objectids.ApplicationVersionID
	Name          string
	TargetKind    string
	OwnerID       objectids.UserID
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
		ProjectID:          in.ProjectID,
		ApplicationID:      in.ApplicationID,
		VersionID:          in.VersionID,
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

// ErrWebhookNameTakenForTest is the refusal of a name a version already has.
var ErrWebhookNameTakenForTest = ErrWebhookNameTaken

// RecordDeliveriesForTest writes n rows of the delivery list of a webhook, as
// the route does for each authenticated call.
func (h *Handler) RecordDeliveriesForTest(ctx context.Context, project objectids.ProjectID, webhookID string, n int) error {
	id, ok := parseWebhookID(webhookID)
	if !ok {
		return ErrNotFound
	}
	schema, err := tenantschema.Quote(project.String())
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

// GrantHoldsForTest reads the active grant of a webhook and says why it no
// longer holds: the lapse reason and true, ("", false) when it holds, or
// ("check_failed", false) when the check could not be made.
func (h *Handler) GrantHoldsForTest(ctx context.Context, projectID objectids.ProjectID, webhookID string) (string, bool) {
	schema, err := tenantschema.Quote(projectID.String())
	if err != nil {
		return "check_failed", false
	}
	id, ok := parseWebhookID(webhookID)
	if !ok {
		return "check_failed", false
	}
	stored, err := h.grantStore.Active(ctx, projectID, id)
	if err != nil {
		return "check_failed", false
	}
	return h.grantLapseReason(ctx, schema, projectID, id, stored)
}

// GrantDigestForTest is the digest of the tool set of a version, as the grant
// stores it.
func (h *Handler) GrantDigestForTest(
	ctx context.Context, projectID objectids.ProjectID, applicationID objectids.ApplicationID,
	versionID objectids.ApplicationVersionID,
) (string, error) {
	return h.versionToolDigest(ctx, projectID, applicationID, versionID)
}

// WebhookSecretNameForTest is the vault name of the secret of a webhook.
func WebhookSecretNameForTest(id uuid.UUID) string { return webhookSecretName(id) }

// WebhookPreviousSecretNameForTest is the vault name of its previous secret.
func WebhookPreviousSecretNameForTest(id uuid.UUID) string { return webhookPreviousSecretName(id) }

// LegacyVaultSecretNameForTest is the vault name an old trigger's secret had.
func LegacyVaultSecretNameForTest(tokenID string) string { return vaultSecretName(tokenID) }

// SetMaxSchedulesPerTickForTest changes the budget of one schedule pass and
// returns a function that restores it (the real budget is 256 due schedules).
func SetMaxSchedulesPerTickForTest(limit int) (restore func()) {
	previous := maxSchedulesPerTick
	maxSchedulesPerTick = limit
	return func() { maxSchedulesPerTick = previous }
}

// The three checks that read chat_conversations by the schedule or the trigger
// that made a run, as SQL for one schema (issue 4877).
func PreviousRunActiveSQLForTest(schema string) string {
	return fmt.Sprintf(previousRunActiveSQL, schema)
}

func AgentTriggerAdmissibleSQLForTest(schema string) string {
	return fmt.Sprintf(agentTriggerAdmissibleSQL, schema)
}

func WebhookRunCountsSQLForTest(schema string) string {
	return fmt.Sprintf(webhookRunCountsSQL, schema)
}

// TenantMigration0286ForTest reads the SQL of tenant 0286.
func TenantMigration0286ForTest(t testing.TB) string {
	t.Helper()
	body, err := os.ReadFile("../../../../migrations/tenant/0286_pipeline_trigger_conversation_indexes.sql")
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}
