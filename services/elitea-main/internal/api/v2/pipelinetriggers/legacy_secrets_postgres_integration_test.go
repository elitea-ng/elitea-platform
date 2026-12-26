package pipelinetriggers_test

import (
	"context"
	"strings"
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

	retired, err := h.handler.RetireLegacyTriggerSecrets(ctx)
	if err != nil || retired.Deleted < 1 || retired.Failed != 0 {
		t.Fatalf("retired = %+v, err = %v", retired, err)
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

// A failure does not stop the pass: the other entries are deleted, the
// failures are counted, and the next pass tries the failed ones again. A clean
// pass is remembered, so the sweep does not delete the names again.
func TestRetiringTheLegacyTriggerSecretsGoesOnAfterAFailureAndStopsAfterACleanPass(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	_, firstToken, _ := h.mintTrigger(t, homeProject, homeSchema, "Nightly report", ownerUserID)
	h.mintTrigger(t, homeProject, homeSchema, "Weekly report", ownerUserID)
	legacy := func() int {
		n := 0
		for name := range h.vault.entries {
			if strings.HasPrefix(name, "pipeline_trigger__") {
				n++
			}
		}
		return n
	}
	if legacy() != 2 {
		t.Fatalf("legacy entries = %d, want 2", legacy())
	}
	h.vault.failDeleteOf = func(name string) bool { return strings.Contains(name, firstToken) }
	retired, err := h.handler.RetireLegacyTriggerSecrets(ctx)
	if err == nil || retired.Failed != 1 || retired.Deleted != 1 {
		t.Fatalf("retired = %+v, err = %v; want one deleted and one failed", retired, err)
	}
	if legacy() != 1 {
		t.Fatalf("legacy entries = %d after a pass with one failure, want 1", legacy())
	}
	h.vault.failDeleteOf = nil
	if retired, err = h.handler.RetireLegacyTriggerSecrets(ctx); err != nil || retired.Failed != 0 || legacy() != 0 {
		t.Fatalf("the second pass: %+v, %v, legacy = %d", retired, err, legacy())
	}
	// A clean pass is remembered: nothing is deleted again.
	deletes := h.vault.deletes
	if _, err = h.handler.RetireLegacyTriggerSecrets(ctx); err != nil || h.vault.deletes != deletes {
		t.Fatalf("a pass after a clean one asked the vault again: %d -> %d, %v", deletes, h.vault.deletes, err)
	}
}
