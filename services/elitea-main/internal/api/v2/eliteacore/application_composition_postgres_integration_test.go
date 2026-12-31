package eliteacore_test

// Real-PostgreSQL coverage for FU-244: an attach (relation PATCH) or a
// pipeline save that would break a composition bound the Worker enforces is
// refused with APPLICATION_COMPOSITION_INVALID naming the path, and nothing is
// written. The schema comes from the real migration corpus (newPublishCopyPool).

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/eliteacore"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/applicationcomposition"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/applications"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

type savedVersion struct {
	appID     objectids.ApplicationID
	versionID objectids.ApplicationVersionID
}

func seedComposed(t *testing.T, pool *pgxpool.Pool, name, agentType, instructions string) savedVersion {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var saved savedVersion
	if err := pool.QueryRow(ctx, `INSERT INTO p_00000000000000000000000000000001.applications (name, description, owner_id, created_at, updated_at) VALUES ($1, 'seeded', '00000000-0000-0000-0000-000000000001', now() AT TIME ZONE 'UTC', now() AT TIME ZONE 'UTC') RETURNING id`, name).
		Scan(&saved.appID); err != nil {
		t.Fatalf("seed application %s: %v", name, err)
	}
	if err := pool.QueryRow(ctx, `
INSERT INTO p_00000000000000000000000000000001.application_versions (application_id, name, status, author_id, instructions, agent_type, created_at)
VALUES ($1, 'latest', 'draft', '00000000-0000-0000-0000-000000000001', $2, $3, now() AT TIME ZONE 'UTC') RETURNING id`, saved.appID, instructions, agentType).
		Scan(&saved.versionID); err != nil {
		t.Fatalf("seed version %s: %v", name, err)
	}
	return saved
}

// attach PATCHes child onto parent as a tool and answers the response.
func attach(t *testing.T, pool *pgxpool.Pool, parent, child savedVersion) (int, map[string]any) {
	t.Helper()
	recorder := relationDo(t, relationRouter(eliteacore.NewHandler(pool)), relationFixture{
		parentAppID: parent.appID, parentVersionID: parent.versionID,
		childAppID: child.appID, childVersionID: child.versionID,
	}, map[string]any{"application_id": parent.appID, "version_id": parent.versionID, "has_relation": true})
	var body map[string]any
	_ = json.Unmarshal(recorder.Body.Bytes(), &body)
	return recorder.Code, body
}

func mustAttach(t *testing.T, pool *pgxpool.Pool, parent, child savedVersion) {
	t.Helper()
	if code, body := attach(t, pool, parent, child); code != http.StatusCreated {
		t.Fatalf("attach status = %d, body = %v", code, body)
	}
}

func expectRefused(t *testing.T, pool *pgxpool.Pool, parent, child savedVersion, wants ...string) {
	t.Helper()
	before, _ := countRelationRows(t, pool, parent.versionID)
	code, body := attach(t, pool, parent, child)
	if code != http.StatusBadRequest || body["code"] != "APPLICATION_COMPOSITION_INVALID" {
		t.Fatalf("attach status = %d, body = %v", code, body)
	}
	message, _ := body["error"].(string)
	for _, want := range wants {
		if !strings.Contains(message, want) {
			t.Fatalf("refusal %q does not name %q", message, want)
		}
	}
	if after, _ := countRelationRows(t, pool, parent.versionID); after != before {
		t.Fatalf("a refused attach wrote a mapping: %d -> %d", before, after)
	}
}

func agentNodePipeline(alias string, pauses bool) string {
	text := fmt.Sprintf("state:\n  answer: str\n  messages: list\nentry_point: delegate\nnodes:\n  - id: delegate\n    type: agent\n    tool: %q\n    input_mapping:\n      task: {type: fixed, value: 'Summarize'}\n    output: [answer, messages]\n    transition: END\n", alias)
	if pauses {
		text += "interrupt_before: [delegate]\n"
	}
	return text
}

func TestAnAttachThatClosesACycleIsRefusedAndWritesNothing(t *testing.T) {
	pool := newPublishCopyPool(t)
	planner := seedComposed(t, pool, "Planner", "agent", "plan")
	flow := seedComposed(t, pool, "Flow", "pipeline", agentNodePipeline("Planner", false))
	mustAttach(t, pool, planner, flow)
	expectRefused(t, pool, flow, planner, "circular", `"Flow" → "Planner" → "Flow"`)
}

func TestAgentTiersAreRefusedOnlyPastTheLimit(t *testing.T) {
	pool := newPublishCopyPool(t)
	// The limit: MaxAgentTiers (6) agent tiers, the root included.
	chain := make([]savedVersion, applicationcomposition.MaxAgentTiers)
	names := make([]string, applicationcomposition.MaxAgentTiers+1)
	names[0] = `"Root"`
	for i := range chain {
		label := fmt.Sprintf("Tier %d", i+1)
		chain[i] = seedComposed(t, pool, label, "agent", "work")
		names[i+1] = fmt.Sprintf("%q", label)
	}
	for i := len(chain) - 2; i >= 0; i-- {
		mustAttach(t, pool, chain[i], chain[i+1])
	}
	// One more: a chain of six under a new root is seven tiers.
	root := seedComposed(t, pool, "Root", "agent", "root")
	expectRefused(t, pool, root, chain[0], strings.Join(names, " → "))
}

func TestAPausingPipelineUnderAPipelineAgentNodeIsRefusedAtAttachAndAtSave(t *testing.T) {
	pool := newPublishCopyPool(t)
	approval := seedComposed(t, pool, "Approval", "pipeline", "state:\n  messages: list\nentry_point: a\ninterrupt_before: [a]\nnodes:\n  - id: a\n    type: llm\n    transition: END\n")
	reviewer := seedComposed(t, pool, "Reviewer", "agent", "review")
	root := seedComposed(t, pool, "Release flow", "pipeline", agentNodePipeline("Reviewer", false))
	// An agent may carry a pausing pipeline: its own chat continues the pause.
	mustAttach(t, pool, reviewer, approval)
	expectRefused(t, pool, root, reviewer, `Pipeline "Approval"`, `agent "Reviewer"`)

	// The save path: the pipeline attaches the agent first, without an Agent
	// node, and the save that adds the node is refused.
	other := seedComposed(t, pool, "Other flow", "pipeline", "state:\n  messages: list\nentry_point: a\nnodes:\n  - id: a\n    type: llm\n    transition: END\n")
	mustAttach(t, pool, other, reviewer)
	repo := repos.NewApplicationsRepo(pool)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	_, err := repo.UpdateVersion(ctx, projectOf(1).String(), fmt.Sprint(other.appID), fmt.Sprint(other.versionID),
		applications.Version{AgentType: "pipeline", Instructions: agentNodePipeline("Reviewer", false)})
	apiErr, ok := err.(*apierr.APIError)
	if !ok || apiErr.Status != http.StatusBadRequest || apiErr.Code != "APPLICATION_COMPOSITION_INVALID" || !strings.Contains(apiErr.Message, `Pipeline "Approval"`) {
		t.Fatalf("save err = %v", err)
	}
	var stored string
	if err := pool.QueryRow(ctx, `SELECT instructions FROM p_00000000000000000000000000000001.application_versions WHERE id = $1`, other.versionID).Scan(&stored); err != nil {
		t.Fatalf("read back: %v", err)
	}
	if strings.Contains(stored, "type: agent") {
		t.Fatal("a refused save stored the new definition")
	}
	// The same save without the pause below is stored.
	if _, err := repo.UpdateVersion(ctx, projectOf(1).String(), fmt.Sprint(other.appID), fmt.Sprint(other.versionID),
		applications.Version{AgentType: "pipeline", Instructions: agentNodePipeline("Missing alias", false)}); err != nil {
		t.Fatalf("an Agent node on no attachment is the Worker's to refuse, not the composition check's: %v", err)
	}
}

// parallelPipeline is a pipeline whose root is a Parallel of two Agent nodes running alias.
func parallelPipeline(alias string) string {
	return fmt.Sprintf("state:\n  messages: list\n  b1: str\n  b2: str\n  joined: list\nentry_point: gather\nnodes:\n  - id: gather\n    type: parallel\n    branches: [{id: one, node: ask_one}, {id: two, node: ask_two}]\n    max_concurrency: 2\n    wait: all\n    output: [joined]\n    transition: END\n  - id: ask_one\n    type: agent\n    tool: %[1]q\n    input_mapping:\n      task: {type: fixed, value: 'one'}\n    output: [b1]\n  - id: ask_two\n    type: agent\n    tool: %[1]q\n    input_mapping:\n      task: {type: fixed, value: 'two'}\n    output: [b2]\n", alias)
}

// FU-249 + Wave C2: a pipeline with a Parallel runs beneath a pipeline Agent
// node, inside a Parallel branch, and as an ordinary agent's tool, so those
// attaches and saves are stored. Only a pipeline reached through a non-fanout
// Agent node beneath a pipeline root is refused by name, at attach and at the
// save that adds the Parallel.
func TestAParallelInASavedChildPipelineIsCheckedAtAttachAndAtSave(t *testing.T) {
	pool := newPublishCopyPool(t)
	helper := seedComposed(t, pool, "Helper", "agent", "help")
	fan := seedComposed(t, pool, "Fan", "pipeline", parallelPipeline("Helper"))
	mustAttach(t, pool, fan, helper)
	outer := seedComposed(t, pool, "Outer", "pipeline", agentNodePipeline("Fan", false))
	mustAttach(t, pool, outer, fan)
	// Wave C2: an ordinary agent's tool can now run a Parallel pipeline.
	chat := seedComposed(t, pool, "Chat", "agent", "chat")
	mustAttach(t, pool, chat, fan)
	// A Parallel branch inside a pipeline root can run a nested Parallel pipeline.
	branch := seedComposed(t, pool, "Branching", "pipeline", parallelPipeline("Fan"))
	mustAttach(t, pool, branch, fan)

	// A non-fanout Agent node beneath a pipeline root still refuses a child
	// pipeline that gains a Parallel.
	worker := seedComposed(t, pool, "Worker", "agent", "work")
	pipeRoot := seedComposed(t, pool, "PipeRoot", "pipeline", agentNodePipeline("Worker", false))
	mustAttach(t, pool, pipeRoot, worker)
	expectRefused(t, pool, worker, fan, `Pipeline "Fan" has Parallel node "gather"`)

	repo := repos.NewApplicationsRepo(pool)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	// The save path beneath a pipeline Agent node: the Parallel is stored.
	inner := seedComposed(t, pool, "Inner", "pipeline", agentNodePipeline("Helper", false))
	mustAttach(t, pool, inner, helper)
	runner := seedComposed(t, pool, "Runner", "pipeline", agentNodePipeline("Inner", false))
	mustAttach(t, pool, runner, inner)
	if _, err := repo.UpdateVersion(ctx, projectOf(1).String(), fmt.Sprint(inner.appID), fmt.Sprint(inner.versionID),
		applications.Version{AgentType: "pipeline", Instructions: parallelPipeline("Helper")}); err != nil {
		t.Fatalf("a Parallel beneath a pipeline Agent node is stored: %v", err)
	}
	// The save path as an ordinary agent's tool: stored in Wave C2.
	tool := seedComposed(t, pool, "Tool", "pipeline", agentNodePipeline("Helper", false))
	mustAttach(t, pool, tool, helper)
	agentParent := seedComposed(t, pool, "Assistant", "agent", "assist")
	mustAttach(t, pool, agentParent, tool)
	if _, err := repo.UpdateVersion(ctx, projectOf(1).String(), fmt.Sprint(tool.appID), fmt.Sprint(tool.versionID),
		applications.Version{AgentType: "pipeline", Instructions: parallelPipeline("Helper")}); err != nil {
		t.Fatalf("a Parallel in an ordinary agent's pipeline tool is stored: %v", err)
	}
	// The save path beneath a non-fanout Agent node under a pipeline root: refused, nothing stored.
	nestedTool := seedComposed(t, pool, "NestedTool", "pipeline", agentNodePipeline("Helper", false))
	mustAttach(t, pool, nestedTool, helper)
	mustAttach(t, pool, worker, nestedTool)
	_, err := repo.UpdateVersion(ctx, projectOf(1).String(), fmt.Sprint(nestedTool.appID), fmt.Sprint(nestedTool.versionID),
		applications.Version{AgentType: "pipeline", Instructions: parallelPipeline("Helper")})
	apiErr, ok := err.(*apierr.APIError)
	if !ok || apiErr.Status != http.StatusBadRequest || apiErr.Code != "APPLICATION_COMPOSITION_INVALID" || !strings.Contains(apiErr.Message, `Pipeline "NestedTool" has Parallel node "gather"`) {
		t.Fatalf("save err = %v", err)
	}
	var stored string
	if err := pool.QueryRow(ctx, `SELECT instructions FROM p_00000000000000000000000000000001.application_versions WHERE id = $1`, nestedTool.versionID).Scan(&stored); err != nil {
		t.Fatalf("read back: %v", err)
	}
	if strings.Contains(stored, "type: parallel") {
		t.Fatal("a refused save stored the Parallel")
	}
}

// The save check at its hop budget on real PostgreSQL: 25 attachments under
// one root, walked through the same source the routes use. The bound is
// generous (the measurement is recorded in the source mapping); the shape
// under test is that the walk is bounded, not the machine's speed.
func TestTheCompositionCheckAtItsHopBudgetIsFast(t *testing.T) {
	pool := newPublishCopyPool(t)
	root := seedComposed(t, pool, "Wide root", "agent", "root")
	for n := 0; n < applicationcomposition.MaxApplicationHops; n++ {
		mustAttach(t, pool, root, seedComposed(t, pool, fmt.Sprintf("Leaf %02d", n), "agent", "leaf"))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	id := applicationcomposition.Identity{ApplicationID: root.appID, VersionID: root.versionID}
	var slowest time.Duration
	for range 20 {
		started := time.Now()
		if err := applicationcomposition.Check(ctx, repos.NewCompositionSource(pool, `"p_00000000000000000000000000000001"`), id, nil); err != nil {
			t.Fatalf("the hop budget itself must pass: %v", err)
		}
		slowest = max(slowest, time.Since(started))
	}
	t.Logf("composition check, %d attachments, slowest of 20: %s", applicationcomposition.MaxApplicationHops, slowest)
	if slowest > 2*time.Second {
		t.Fatalf("a bounded walk took %s", slowest)
	}
	expectRefused(t, pool, root, seedComposed(t, pool, "One too many", "agent", "leaf"), fmt.Sprintf("more than %d", applicationcomposition.MaxApplicationHops))
}

// Review item 7: turning an agent into a pipeline walks its stored
// instructions as the pipeline it becomes, even when the write sends none.
func TestTurningAnAgentIntoAPipelineWalksItsStoredInstructions(t *testing.T) {
	pool := newPublishCopyPool(t)
	approval := seedComposed(t, pool, "Approval", "pipeline", "state:\n  messages: list\nentry_point: a\ninterrupt_before: [a]\nnodes:\n  - id: a\n    type: llm\n    transition: END\n")
	reviewer := seedComposed(t, pool, "Reviewer", "agent", "review")
	mustAttach(t, pool, reviewer, approval)
	// As an agent its instructions are a prompt; as a pipeline they run Reviewer
	// from an Agent node, whose pausing pipeline tool a pipeline root cannot continue.
	switcher := seedComposed(t, pool, "Switcher", "agent", agentNodePipeline("Reviewer", false))
	mustAttach(t, pool, switcher, reviewer)
	repo := repos.NewApplicationsRepo(pool)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	_, err := repo.UpdateVersion(ctx, projectOf(1).String(), fmt.Sprint(switcher.appID), fmt.Sprint(switcher.versionID),
		applications.Version{AgentType: "pipeline"})
	apiErr, ok := err.(*apierr.APIError)
	if !ok || apiErr.Status != http.StatusBadRequest || apiErr.Code != applicationcomposition.Code || !strings.Contains(apiErr.Message, `Pipeline "Approval"`) {
		t.Fatalf("switch err = %v", err)
	}
	var agentType string
	if err := pool.QueryRow(ctx, `SELECT agent_type FROM p_00000000000000000000000000000001.application_versions WHERE id = $1`, switcher.versionID).Scan(&agentType); err != nil {
		t.Fatal(err)
	}
	if agentType != "agent" {
		t.Fatalf("a refused switch stored %q", agentType)
	}
}

// countingReader counts the statements a composition read sends.
type countingReader struct {
	pool       *pgxpool.Pool
	statements int
}

func (c *countingReader) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.statements++
	return c.pool.Query(ctx, sql, args...)
}

func (c *countingReader) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	c.statements++
	return c.pool.QueryRow(ctx, sql, args...)
}

// Review item 9: a participant read judges every participant through one
// source that reads a level of the composition per batch, so its statement
// count does not grow with the number of participants.
func TestJudgingParticipantsCostsAFixedNumberOfStatements(t *testing.T) {
	pool := newPublishCopyPool(t)
	var participants []applicationcomposition.Identity
	for n := range 8 {
		orchestrator := seedComposed(t, pool, fmt.Sprintf("Orchestrator %d", n), "agent", "o")
		mustAttach(t, pool, orchestrator, seedComposed(t, pool, fmt.Sprintf("Worker %d", n), "agent", "w"))
		participants = append(participants, applicationcomposition.Identity{ApplicationID: orchestrator.appID, VersionID: orchestrator.versionID})
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cost := func(ids []applicationcomposition.Identity) int {
		reader := &countingReader{pool: pool}
		fits, err := applicationcomposition.ChatToolFits(ctx, repos.NewCompositionSource(reader, `"p_00000000000000000000000000000001"`), ids)
		if err != nil {
			t.Fatal(err)
		}
		for _, fit := range fits {
			if !fit.Fits || fit.Tiers != 2 {
				t.Fatalf("fits = %+v", fits)
			}
		}
		return reader.statements
	}
	n, twice := cost(participants[:4]), cost(participants)
	// One legacy-table probe, and per level of the composition one batched read
	// of the versions and one of their attachments (two levels here).
	if n != twice || twice > 5 {
		t.Fatalf("statements: %d for 4 participants, %d for 8; want the same, at most 5", n, twice)
	}
	t.Logf("statements for 4 and 8 participants: %d, %d", n, twice)
}

// Review round 2 (C, PLAN §8.8): a chain linked top-down is refused at the link
// that would make a seventh agent level, from the top of the chain, although the
// parent being linked holds only two levels itself.
func TestAnAttachIsRefusedWhenAnAncestorWouldPassTheLimit(t *testing.T) {
	pool := newPublishCopyPool(t)
	chain := make([]savedVersion, applicationcomposition.MaxAgentTiers+1)
	trail := make([]string, len(chain))
	for n := range chain {
		label := fmt.Sprintf("Tier %d", n)
		chain[n] = seedComposed(t, pool, label, "agent", "work")
		trail[n] = fmt.Sprintf("%q", label)
	}
	for n := 0; n < applicationcomposition.MaxAgentTiers-1; n++ {
		mustAttach(t, pool, chain[n], chain[n+1])
	}
	expectRefused(t, pool, chain[applicationcomposition.MaxAgentTiers-1], chain[applicationcomposition.MaxAgentTiers],
		fmt.Sprintf("Agents are nested more than %d levels deep", applicationcomposition.MaxAgentTiers),
		strings.Join(trail, " → "))
}

// The upward walk costs a few batched statements per level, not per ancestor:
// ten agents attaching one version and ten more above them.
func TestTheAncestorWalkCostsAFixedNumberOfStatementsPerLevel(t *testing.T) {
	pool := newPublishCopyPool(t)
	leaf := seedComposed(t, pool, "Shared leaf", "agent", "work")
	for n := range 10 {
		middle := seedComposed(t, pool, fmt.Sprintf("Middle %d", n), "agent", "work")
		mustAttach(t, pool, middle, leaf)
		mustAttach(t, pool, seedComposed(t, pool, fmt.Sprintf("Top %d", n), "agent", "work"), middle)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	reader := &countingReader{pool: pool}
	id := applicationcomposition.Identity{ApplicationID: leaf.appID, VersionID: leaf.versionID}
	if err := applicationcomposition.CheckWithAncestors(ctx, repos.NewCompositionSource(reader, `"p_00000000000000000000000000000001"`), id, nil); err != nil {
		t.Fatal(err)
	}
	// The leaf and its attachments (2), the legacy probe (1), three parent
	// levels (3), and the twenty ancestors read in one batch (2); their walks
	// then read from the cache.
	t.Logf("statements for 20 ancestors: %d", reader.statements)
	if reader.statements > 8 {
		t.Fatalf("the ancestor walk sent %d statements for 20 ancestors", reader.statements)
	}
}
