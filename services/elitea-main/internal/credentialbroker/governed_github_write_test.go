package credentialbroker

import (
	"net/http"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/credentialgovernance/profile"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/credentialgrant"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
)

// ADR-0039 enablement (#3883). The governed catalogue has no native GitHub
// adapter (credentialadapters.Builtin lists Jira, Confluence, Aha, SharePoint,
// qTest and MCP), so the one governed path to GitHub is the GitHub MCP server,
// whose tool calls redeem through the broker like any MCP tool. mockMCP stands
// for that server: it counts every request and records the tool a write called.
//
// These tests run the real broker over the repository's fakes with the
// governed profile pinned (the pin is what the boot flag decides) and prove,
// for a GitHub write by an agent:
//
//   - the decision row and the redemption row both name the agent identity
//     (the binding), the use grant and the credential reference, and the write
//     reaches GitHub once, with the token the broker released;
//   - with no grant, a revoked grant, a suspended grant, an expired grant or a
//     run that is not governed (flag off), the broker releases nothing, the
//     worker has no token to send, GitHub sees no request, and the refusal is
//     audited (not for a run that is not governed: that path reads nothing).
const githubWriteTool = "create_pull_request"

func auditRows(w *world, kind securityaudit.EventType) []securityaudit.SecurityEvent {
	var rows []securityaudit.SecurityEvent
	for _, event := range w.store.events {
		if event.Type == kind {
			rows = append(rows, event)
		}
	}
	return rows
}

func TestAGovernedGitHubWriteIsAuditedWithTheAgentIdentityAndTheGrant(t *testing.T) {
	github, other := newMockMCP(t, "github-token"), newMockMCP(t, "other-token")
	w, tokens := mcpWorld(t, github, other)
	broker := w.broker(t, func(c *Config) { c.ProviderTokens = tokens; c.Catalog = mcpRegistry(t) })
	req := mcpRequest(t, w, githubWriteTool)
	result := redeem(t, broker, req)
	if result.Envelope == nil {
		t.Fatalf("denied: %+v", result.Denial)
	}
	defer result.Envelope.Destroy()
	if status := callTool(t, github, result.Envelope, githubWriteTool); status != http.StatusOK ||
		github.calls.Load() != 1 || len(github.tools) != 1 || github.tools[0] != githubWriteTool {
		t.Fatalf("the write: status %d, calls %d, tools %v", status, github.calls.Load(), github.tools)
	}
	if other.calls.Load() != 0 {
		t.Fatalf("another server was called %d times", other.calls.Load())
	}
	for _, rows := range [][]securityaudit.SecurityEvent{auditRows(w, securityaudit.TypeDecision), auditRows(w, securityaudit.TypeCredentialRedeem)} {
		if len(rows) != 1 {
			t.Fatalf("want exactly one decision row and one redemption row, got %d", len(rows))
		}
		row := rows[0]
		if row.AgentBindingID != tBinding || row.GrantRef != tGrant || row.ResourceID != tReference ||
			row.InvocationID != req.Invocation.InvocationID || row.ExecutionID != tExecution ||
			row.MandateRef != tMandate || row.Effect != securityaudit.EffectAllow {
			t.Fatalf("%s row does not name the agent identity and the grant: %+v", row.Type, row)
		}
	}
	if decision, redeemed := auditRows(w, securityaudit.TypeDecision)[0], auditRows(w, securityaudit.TypeCredentialRedeem)[0]; decision.DecisionID == "" || decision.DecisionID != redeemed.DecisionID {
		t.Fatalf("the redemption row is not tied to the decision: %q and %q", decision.DecisionID, redeemed.DecisionID)
	}
}

func TestNothingIsWrittenToGitHubWithoutAnActiveGrant(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*world)
		reason string
		// namesGrant: the refused decision row still names the grant it judged.
		namesGrant bool
	}{
		{"no grant", func(w *world) { w.grants.grants = nil }, "grant_missing", false},
		{"revoked grant", func(w *world) { w.grants.grants[0].State = credentialgrant.GrantRevoked }, "grant_not_active", true},
		{"suspended grant", func(w *world) { w.grants.grants[0].State = credentialgrant.GrantSuspended }, "grant_not_active", true},
		{"expired grant", func(w *world) {
			expired := tNow.Add(-time.Minute)
			w.grants.grants[0].ExpiresAt = &expired
		}, "grant_not_active", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			github, other := newMockMCP(t, "github-token"), newMockMCP(t, "other-token")
			w, tokens := mcpWorld(t, github, other)
			tc.mutate(w)
			broker := w.broker(t, func(c *Config) { c.ProviderTokens = tokens; c.Catalog = mcpRegistry(t) })
			result := redeem(t, broker, mcpRequest(t, w, githubWriteTool))
			if result.Envelope != nil {
				result.Envelope.Destroy()
				t.Fatal("a token was released without an active grant")
			}
			if result.Denial.Code != CodeDenied || result.Denial.reason != tc.reason {
				t.Fatalf("denial %s (%s), want %s", result.Denial.Code, result.Denial.reason, tc.reason)
			}
			// The worker holds no envelope, so there is nothing to send: GitHub
			// saw no request, the provider token source was never asked, and no
			// redemption was recorded.
			if github.calls.Load() != 0 || len(tokens.keys) != 0 || len(w.store.redemptions) != 0 || len(auditRows(w, securityaudit.TypeCredentialRedeem)) != 0 {
				t.Fatalf("github calls %d, token reads %d, redemptions %d", github.calls.Load(), len(tokens.keys), len(w.store.redemptions))
			}
			rows := auditRows(w, securityaudit.TypeDecision)
			if len(rows) != 1 || rows[0].Effect != securityaudit.EffectDeny || rows[0].AgentBindingID != tBinding {
				t.Fatalf("the refusal is not audited with the agent identity: %+v", rows)
			}
			if got := rows[0].GrantRef; (got == tGrant) != tc.namesGrant || (!tc.namesGrant && got != "") {
				t.Fatalf("refused row grant ref %q, names the grant %v", got, tc.namesGrant)
			}
		})
	}
}

func TestAGitHubWriteOfARunThatIsNotGovernedReleasesNothing(t *testing.T) {
	github, other := newMockMCP(t, "github-token"), newMockMCP(t, "other-token")
	w, tokens := mcpWorld(t, github, other)
	// The boot flag off (or a legacy pin): the run was not pinned governed.
	w.pins.pin.Profile = profile.ProfileLegacy
	broker := w.broker(t, func(c *Config) { c.ProviderTokens = tokens; c.Catalog = mcpRegistry(t) })
	result := redeem(t, broker, mcpRequest(t, w, githubWriteTool))
	if result.Envelope != nil {
		result.Envelope.Destroy()
		t.Fatal("a token was released to a run that is not governed")
	}
	if result.Denial.Code != CodeNotGoverned || github.calls.Load() != 0 || len(tokens.keys) != 0 || len(w.store.events) != 0 {
		t.Fatalf("denial %s, github calls %d, token reads %d, audit rows %d", result.Denial.Code, github.calls.Load(), len(tokens.keys), len(w.store.events))
	}
}
