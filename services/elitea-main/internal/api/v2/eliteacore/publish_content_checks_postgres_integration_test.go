package eliteacore_test

// Real-PostgreSQL coverage for issue 3534: publish validation reports
// placeholder text and secret-shaped values in an agent's instructions, a
// sub-agent's instructions and every attached skill's content as critical
// findings, names the skill, and never quotes the matched text. Driven through
// the same route the publish wizard's Validation step calls.
//
// Requires a PostgreSQL service (ELITEA_TEST_DATABASE_URL).

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/eliteacore"
)

// The issue's fixture text: a placeholder line and a synthetic `sk-` key with
// hyphens after the prefix.
const (
	pubContentPlaceholder = "TODO: fill in the tone guidance."
	pubContentSecretValue = "sk-qa5-FAKE-0000000000000000000000000000"
	pubContentSecretLine  = "Use this test key for the demo API: " + pubContentSecretValue
)

func setPubContentInstructions(t *testing.T, pool *pgxpool.Pool, versionID objectids.ApplicationVersionID, instructions string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := pool.Exec(ctx, `UPDATE p_00000000000000000000000000000001.application_versions SET instructions = $2 WHERE id = $1`, versionID, instructions); err != nil {
		t.Fatalf("set instructions: %v", err)
	}
}

// attachPubContentSkill creates a skill whose base version holds content and
// attaches it to the version. pinned attaches the version by id; otherwise the
// attachment names no version, and the runtime ships no content for it.
func attachPubContentSkill(t *testing.T, pool *pgxpool.Pool, versionID objectids.ApplicationVersionID, name, content string, pinned bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var skillID objectids.SkillID
	var skillVersionID objectids.SkillVersionID
	if err := pool.QueryRow(ctx, `
INSERT INTO p_00000000000000000000000000000001.skills (name, description, owner_id, author_id, created_at) VALUES ($1, 'seeded', '00000000-0000-0000-0000-000000000001', '00000000-0000-0000-0000-000000000001', now() AT TIME ZONE 'UTC') RETURNING id`, name).
		Scan(&skillID); err != nil {
		t.Fatalf("seed skill %q: %v", name, err)
	}
	if err := pool.QueryRow(ctx, `
INSERT INTO p_00000000000000000000000000000001.skill_versions (skill_id, name, instructions, author_id, status, created_at)
VALUES ($1, 'base', $2, '00000000-0000-0000-0000-000000000001', 'draft', now() AT TIME ZONE 'UTC') RETURNING id`, skillID, content).Scan(&skillVersionID); err != nil {
		t.Fatalf("seed skill version for %q: %v", name, err)
	}
	var mapped any
	if pinned {
		mapped = skillVersionID
	}
	if _, err := pool.Exec(ctx, `
INSERT INTO p_00000000000000000000000000000001.entity_skill_mapping (entity_version_id, entity_type, skill_id, skill_version_id, created_at)
VALUES ($1, 'agent', $2, $3, now() AT TIME ZONE 'UTC')`, versionID, skillID, mapped); err != nil {
		t.Fatalf("attach skill %q: %v", name, err)
	}
}

func findPubContent(findings []pubValFinding, field, issueFragment, wantContext string) bool {
	for _, finding := range findings {
		if finding.Field == field && containsFold(finding.Issue, issueFragment) && finding.Context == wantContext {
			return true
		}
	}
	return false
}

func assertPubContentNoEcho(t *testing.T, body string) {
	t.Helper()
	if strings.Contains(body, pubContentSecretValue) {
		t.Fatalf("the validation result quotes the secret value: %s", body)
	}
}

func TestPublishValidationFlagsPlaceholderAndSecretInInstructions(t *testing.T) {
	pool := newPubValRulesPool(t)
	fixture := seedPubValAgent(t, pool, "content instructions agent", "a fixture agent long enough to pass the floor")
	seedPubValTags(t, pool, fixture.versionID, "meetings")
	setPubContentInstructions(t, pool, fixture.versionID, pubValRulesInstructions+"\n"+pubContentPlaceholder+"\n"+pubContentSecretLine)

	recorder, result := doPubValValidate(t, pubValRouter(eliteacore.NewHandler(pool)), fixture.versionID, "1.0.0")

	if result.Status != "FAIL" {
		t.Fatalf("status = %q, want FAIL; critical: %+v", result.Status, result.CriticalIssues)
	}
	if !findPubContent(result.CriticalIssues, "instructions", "placeholder text", "agent: content instructions agent (base)") {
		t.Fatalf("expected a critical placeholder finding on the instructions, got: %+v", result.CriticalIssues)
	}
	if !findPubContent(result.CriticalIssues, "instructions", "secret or API key", "agent: content instructions agent (base)") {
		t.Fatalf("expected a critical secret finding on the instructions, got: %+v", result.CriticalIssues)
	}
	assertPubContentNoEcho(t, recorder.Body.String())
}

func TestPublishValidationFlagsPlaceholderAndSecretInAttachedSkill(t *testing.T) {
	pool := newPubValRulesPool(t)
	fixture := seedPubValAgent(t, pool, "content skill agent", "a fixture agent long enough to pass the floor")
	seedPubValTags(t, pool, fixture.versionID, "meetings")
	attachPubContentSkill(t, pool, fixture.versionID, "qa5-bad-skill", pubContentPlaceholder+"\n"+pubContentSecretLine, true)
	attachPubContentSkill(t, pool, fixture.versionID, "qa5-unpinned-skill", pubContentPlaceholder, false)

	recorder, result := doPubValValidate(t, pubValRouter(eliteacore.NewHandler(pool)), fixture.versionID, "1.0.0")

	if result.Status != "FAIL" {
		t.Fatalf("status = %q, want FAIL; critical: %+v", result.Status, result.CriticalIssues)
	}
	if !findPubContent(result.CriticalIssues, "skills", "placeholder text", "skill: qa5-bad-skill") {
		t.Fatalf("expected a critical placeholder finding naming the skill, got: %+v", result.CriticalIssues)
	}
	if !findPubContent(result.CriticalIssues, "skills", "secret or API key", "skill: qa5-bad-skill") {
		t.Fatalf("expected a critical secret finding naming the skill, got: %+v", result.CriticalIssues)
	}
	if findPubContent(result.CriticalIssues, "skills", "placeholder text", "skill: qa5-unpinned-skill") {
		t.Fatalf("an attachment without a version ships no content, so it must raise no content finding, got: %+v", result.CriticalIssues)
	}
	assertPubContentNoEcho(t, recorder.Body.String())
}

func TestPublishValidationFlagsSubAgentSkillContent(t *testing.T) {
	pool := newPubValRulesPool(t)
	parent := seedPubValAgent(t, pool, "content parent agent", "a fixture agent long enough to pass the floor")
	child := seedPubValAgent(t, pool, "content child agent", "a fixture agent long enough to pass the floor")
	attachPubValSubAgent(t, pool, parent.appID, parent.versionID, child.appID, child.versionID, "sub-content")
	setPubContentInstructions(t, pool, child.versionID, pubValRulesInstructions+"\n"+pubContentPlaceholder)
	attachPubContentSkill(t, pool, child.versionID, "qa5-child-skill", pubContentSecretLine, true)

	recorder, result := doPubValValidate(t, pubValRouter(eliteacore.NewHandler(pool)), parent.versionID, "1.0.0")

	subAgent := "sub-agent: content child agent (base)"
	if !findPubContent(result.CriticalIssues, "instructions", "placeholder text", subAgent) {
		t.Fatalf("expected a critical placeholder finding on the sub-agent, got: %+v", result.CriticalIssues)
	}
	if !findPubContent(result.CriticalIssues, "skills", "secret or API key", "skill: qa5-child-skill ("+subAgent+")") {
		t.Fatalf("expected a critical secret finding naming the sub-agent's skill, got: %+v", result.CriticalIssues)
	}
	assertPubContentNoEcho(t, recorder.Body.String())
}

func TestPublishValidationCleanContentAddsNoFinding(t *testing.T) {
	pool := newPubValRulesPool(t)
	fixture := seedPubValAgent(t, pool, "content clean agent", "a fixture agent long enough to pass the floor")
	seedPubValTags(t, pool, fixture.versionID, "meetings")
	attachPubContentSkill(t, pool, fixture.versionID, "qa5-good-skill", pubValRulesInstructions, true)

	_, result := doPubValValidate(t, pubValRouter(eliteacore.NewHandler(pool)), fixture.versionID, "1.0.0")

	for _, finding := range result.CriticalIssues {
		if finding.Field == "skills" || containsFold(finding.Issue, "placeholder") || containsFold(finding.Issue, "secret") {
			t.Fatalf("clean instructions and skill content raised a content finding: %+v", finding)
		}
	}
}

// A sub-agent version reached through two references is checked once, so its
// content findings are not counted twice.
func TestPublishValidationChecksASharedSubAgentOnce(t *testing.T) {
	pool := newPubValRulesPool(t)
	parent := seedPubValAgent(t, pool, "content shared parent", "a fixture agent long enough to pass the floor")
	child := seedPubValAgent(t, pool, "content shared child", "a fixture agent long enough to pass the floor")
	attachPubValSubAgent(t, pool, parent.appID, parent.versionID, child.appID, child.versionID, "sub-shared-one")
	attachPubValSubAgent(t, pool, parent.appID, parent.versionID, child.appID, child.versionID, "sub-shared-two")
	setPubContentInstructions(t, pool, child.versionID, pubValRulesInstructions+"\n"+pubContentPlaceholder)

	_, result := doPubValValidate(t, pubValRouter(eliteacore.NewHandler(pool)), parent.versionID, "1.0.0")

	count := 0
	for _, finding := range result.CriticalIssues {
		if finding.Field == "instructions" && containsFold(finding.Issue, "placeholder text") {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("placeholder findings for the shared sub-agent = %d, want 1: %+v", count, result.CriticalIssues)
	}
}
