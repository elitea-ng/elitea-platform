package pipelinetriggers_test

import (
	"context"
	"testing"

	"github.com/google/uuid"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/pipelinetriggers"
)

// ADR-0069 decision 15, issue 4561: the vault entries of the legacy triggers
// are deleted, the rows stay as evidence, and no other secret is touched. In
// particular every secret of a webhook still opens afterwards.
func TestRetiringTheLegacyTriggerSecretsLeavesTheSecretsOfWebhooksOpen(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	_, tokenID, secret := h.mintTrigger(t, homeProject, homeSchema, "Nightly report", ownerUserID)
	hook := h.seedWebhook(t, webhookSeed{})
	hookID := uuid.MustParse(hook.id)
	const other = "inbound_webhook_not_ours__deadbeef__secret"
	if err := h.vault.StoreAdminHiddenSecret(ctx, other, "kept"); err != nil {
		t.Fatal(err)
	}
	// A previous secret of a webhook in its overlap, stored as a rotation does.
	previous := pipelinetriggers.WebhookPreviousSecretNameForTest(hookID)
	if err := h.vault.StoreAdminHiddenSecret(ctx, previous, "previous"); err != nil {
		t.Fatal(err)
	}

	legacyName := ""
	for name := range h.vault.entries {
		if len(name) > len("pipeline_trigger__") && name[:len("pipeline_trigger__")] == "pipeline_trigger__" {
			legacyName = name
		}
	}
	if legacyName == "" {
		t.Fatalf("the legacy trigger %s left no vault entry; entries = %v", tokenID, h.vault.entries)
	}
	var rowsBefore int
	rowsBefore = h.count(t, `SELECT count(*) FROM `+homeSchema+`.pipeline_triggers WHERE token_id = $1`, tokenID)

	deleted, err := h.handler.RetireLegacyTriggerSecrets(ctx)
	if err != nil || deleted < 1 {
		t.Fatalf("deleted = %d, err = %v", deleted, err)
	}
	if _, ok := h.vault.entries[legacyName]; ok {
		t.Fatal("the legacy secret is still in the vault")
	}
	// The secrets of the webhook, the previous one and an unrelated one open.
	for _, name := range []string{pipelinetriggers.WebhookSecretNameForTest(hookID), previous, other} {
		if _, err := h.vault.LookupAdminHiddenSecret(ctx, name); err != nil {
			t.Fatalf("the secret %q no longer opens: %v", name, err)
		}
	}
	// The row stays as evidence, and the pass does it again without harm.
	if rows := h.count(t, `SELECT count(*) FROM `+homeSchema+`.pipeline_triggers WHERE token_id = $1`, tokenID); rows != rowsBefore {
		t.Fatalf("rows = %d, want %d", rows, rowsBefore)
	}
	if _, err := h.handler.RetireLegacyTriggerSecrets(ctx); err != nil {
		t.Fatalf("a second pass: %v", err)
	}
	_ = secret
}

// A vault that is down fails the pass, so the next pass tries again.
func TestRetiringTheLegacyTriggerSecretsFailsWhenTheVaultDoes(t *testing.T) {
	h := newHarness(t)
	h.mintTrigger(t, homeProject, homeSchema, "Nightly report", ownerUserID)
	h.vault.failDelete = true
	if _, err := h.handler.RetireLegacyTriggerSecrets(context.Background()); err == nil {
		t.Fatal("a failed delete was reported as done")
	}
}
