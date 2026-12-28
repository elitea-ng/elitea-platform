package repos

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth/userref"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
)

// projectOneText is the text of the default test project in the calls whose
// project argument is a string.
const projectOneText = "00000000-0000-0000-0000-000000000001"

// assertApprovalAuditOf is assertApprovalAudit for a project whose audit chain
// is keyed by its GUID: every ledger row has exactly one chained agent.approval
// event with the row's identity, and the chain of the partition holds.
func assertApprovalAuditOf(t *testing.T, pool *pgxpool.Pool, partition string, rows []approvalLedgerRow) {
	t.Helper()
	for _, row := range rows {
		var eventType string
		var raw []byte
		if err := pool.QueryRow(t.Context(), `
SELECT event_type, event FROM elitea_runtime.security_audit_outbox WHERE event_id = $1::uuid`,
			row.AuditEventID).Scan(&eventType, &raw); err != nil {
			t.Fatalf("audit event of %s/%s: %v", row.Phase, row.Outcome, err)
		}
		if eventType != string(securityaudit.TypeAgentApproval) {
			t.Fatalf("event type = %q", eventType)
		}
		if strings.Contains(string(raw), ledgerSecretArgument) {
			t.Fatalf("audit event carries the tool arguments: %s", raw)
		}
		var event struct {
			Data struct {
				Action          string `json:"action"`
				PrincipalRef    string `json:"principal_ref"`
				ToolName        string `json:"tool_name"`
				ToolkitName     string `json:"toolkit_name"`
				ArgumentsDigest string `json:"arguments_digest"`
				InvocationID    string `json:"invocation_id"`
			} `json:"data"`
		}
		if err := json.Unmarshal(raw, &event); err != nil {
			t.Fatal(err)
		}
		if event.Data.Action != "agent.approval."+row.Outcome || event.Data.InvocationID != row.InterruptID ||
			event.Data.ToolName != row.ToolName || event.Data.ToolkitName != row.ToolkitName ||
			event.Data.ArgumentsDigest != row.Digest {
			t.Fatalf("audit event %+v does not mirror ledger row %+v", event.Data, row)
		}
		wantPrincipal := "system:elitea-main"
		if row.ActorUserID != nil {
			wantPrincipal = userref.Ref(*row.ActorUserID)
		}
		if event.Data.PrincipalRef != wantPrincipal {
			t.Fatalf("principal = %q, want %q", event.Data.PrincipalRef, wantPrincipal)
		}
	}
	report, err := securityaudit.VerifyPartitionAcknowledging(t.Context(), pool, securityaudit.SourceOutbox, partition, 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	if report.Break != nil || report.Checked == 0 {
		t.Fatalf("audit chain: %+v", report)
	}
}

// projectOneV4Text is the text of the version 4 test project 1, the project of
// the tests whose writes reach the audit mirror.
const projectOneV4Text = "00000000-0000-4000-8000-000000000001"
