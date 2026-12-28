package eliteacore_test

// Real-PostgreSQL coverage for the approval token the publish route accepts in
// place of running the pre-publish quality gate again.
//
// The route used to check the token's SHAPE and nothing else — sixteen or more
// lowercase hexadecimal characters — so the gate that decides what may reach the
// catalogue could be skipped on any version by anyone who typed one (issue 855).
// The unit tests beside this file pin the token itself; these pin what the
// ROUTE does with it, which is the surface a client meets: a token nobody
// issued, a token issued for another version and a token whose agent changed
// afterwards are each refused with a message that says which, and nothing is
// published by any of them.
//
// The fixtures, pool and router come from
// catalog_mirror_postgres_integration_test.go. p_00000000000000000000000000000001 is the public project, so a
// publish here writes no catalogue twin and the case stays about the token.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/eliteacore"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestPublishRefusesATokenNobodyIssued(t *testing.T) {
	pool := newCatalogMirrorPool(t)
	router := catalogMirrorRouter(eliteacore.NewHandler(pool))
	fixture := seedCatalogMirrorFixture(t, pool, 1, "agent behind a forged token")

	// WELL FORMED and unsigned: the exact length the platform mints, all
	// lowercase hexadecimal. The old check accepted this, which is why the
	// case is written this way rather than with an obviously foreign string.
	forged := strings.Repeat("ab", 72)
	refused := catalogMirrorPublish(t, router, fixture, map[string]any{
		"version_name":     "v-forged",
		"validation_token": forged,
	})
	if refused.Code != http.StatusBadRequest {
		t.Fatalf("publish status = %d, want 400; body = %s", refused.Code, refused.Body.String())
	}
	assertTokenRefusal(t, refused.Body.Bytes(), "not issued for this version")
	assertNothingPublished(t, pool, fixture)
}

func TestPublishRefusesATokenIssuedForAnotherVersion(t *testing.T) {
	pool := newCatalogMirrorPool(t)
	handler := eliteacore.NewHandler(pool)
	router := catalogMirrorRouter(handler)
	fixture := seedCatalogMirrorFixture(t, pool, 1, "agent behind a borrowed token")
	other := seedCatalogMirrorFixture(t, pool, 1, "agent that was actually checked")

	// A token the platform really issued — for a DIFFERENT version. It carries
	// a valid signature, so only the binding to the version can refuse it.
	borrowed := catalogMirrorToken(t, pool, other)
	refused := catalogMirrorPublish(t, router, fixture, map[string]any{
		"version_name":     "v-borrowed",
		"validation_token": borrowed,
	})
	if refused.Code != http.StatusBadRequest {
		t.Fatalf("publish status = %d, want 400; body = %s", refused.Code, refused.Body.String())
	}
	assertTokenRefusal(t, refused.Body.Bytes(), "not issued for this version")
	assertNothingPublished(t, pool, fixture)

	// …and the same token publishes the version it WAS issued for, which is
	// what tells this apart from a route that refuses every token.
	published := catalogMirrorPublish(t, router, other, map[string]any{
		"version_name":     "v-borrowed",
		"validation_token": borrowed,
	})
	if published.Code != http.StatusOK {
		t.Fatalf("publish of the checked version = %d, want 200; body = %s",
			published.Code, published.Body.String())
	}
}

// TestPublishRefusesATokenWhoseAgentChanged pins why the token carries a
// fingerprint of the version: the check that passed describes the agent as it
// was, and an agent edited afterwards has not been checked at all.
func TestPublishRefusesATokenWhoseAgentChanged(t *testing.T) {
	pool := newCatalogMirrorPool(t)
	router := catalogMirrorRouter(eliteacore.NewHandler(pool))
	fixture := seedCatalogMirrorFixture(t, pool, 1, "agent edited after the check")

	token := catalogMirrorToken(t, pool, fixture)

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if _, err := pool.Exec(ctx, `
UPDATE p_00000000000000000000000000000001.application_versions SET instructions = $2 WHERE id = $1`,
		fixture.versionID, "a different agent altogether"); err != nil {
		t.Fatalf("edit the version: %v", err)
	}

	refused := catalogMirrorPublish(t, router, fixture, map[string]any{
		"version_name":     "v-edited",
		"validation_token": token,
	})
	if refused.Code != http.StatusBadRequest {
		t.Fatalf("publish status = %d, want 400; body = %s", refused.Code, refused.Body.String())
	}
	assertTokenRefusal(t, refused.Body.Bytes(), "changed after")
	assertNothingPublished(t, pool, fixture)
}

func assertTokenRefusal(t *testing.T, body []byte, wantMessagePart string) {
	t.Helper()
	var refusal struct {
		Error   string `json:"error"`
		Message string `json:"msg"`
	}
	if err := json.Unmarshal(body, &refusal); err != nil {
		t.Fatalf("decode refusal %q: %v", body, err)
	}
	if refusal.Error != "validation_token_invalid" {
		t.Errorf("error = %q, want validation_token_invalid", refusal.Error)
	}
	if !strings.Contains(refusal.Message, wantMessagePart) {
		t.Errorf("msg = %q, want it to say %q", refusal.Message, wantMessagePart)
	}
}

func assertNothingPublished(t *testing.T, pool *pgxpool.Pool, fixture catalogMirrorFixture) {
	t.Helper()
	if names := publishedVersionNames(t, pool, fixture); len(names) != 0 {
		t.Errorf("the refusal published %v anyway", names)
	}
}

// TestPublishRefusesATokenWhoseAttachmentsChanged pins issue 3753: the check
// judged the agent WITH its attachments, so a skill, toolkit or sub-agent
// attached (or a run-affecting meta key changed) after the check makes the
// token stale. Each case checks first that an unchanged agent still publishes
// with its token, so the refusal is the change and not the route.
func TestPublishRefusesATokenWhoseAttachmentsChanged(t *testing.T) {
	changes := map[string]func(ctx context.Context, t *testing.T, pool *pgxpool.Pool, f catalogMirrorFixture){
		"another skill attached": func(ctx context.Context, t *testing.T, pool *pgxpool.Pool, f catalogMirrorFixture) {
			attachTestSkill(ctx, t, pool, f.versionID, "late-skill")
		},
		"a toolkit attached": func(ctx context.Context, t *testing.T, pool *pgxpool.Pool, f catalogMirrorFixture) {
			attachTestTool(ctx, t, pool, f, "github", `{}`)
		},
		"another sub-agent attached": func(ctx context.Context, t *testing.T, pool *pgxpool.Pool, f catalogMirrorFixture) {
			child := seedCatalogMirrorFixture(t, pool, 1, "late sub-agent")
			attachTestTool(ctx, t, pool, f, "application",
				fmt.Sprintf(`{"application_id": %q, "application_version_id": %q}`, child.appID, child.versionID))
		},
		"the application renamed": func(ctx context.Context, t *testing.T, pool *pgxpool.Pool, f catalogMirrorFixture) {
			if _, err := pool.Exec(ctx, `UPDATE p_00000000000000000000000000000001.applications SET name = 'TODO agent' WHERE id = $1`, f.appID); err != nil {
				t.Fatalf("rename: %v", err)
			}
		},
		"a variable added": func(ctx context.Context, t *testing.T, pool *pgxpool.Pool, f catalogMirrorFixture) {
			if _, err := pool.Exec(ctx, `INSERT INTO p_00000000000000000000000000000001.application_variables (application_version_id, name, value, created_at) VALUES ($1, 'late', 'v', now() AT TIME ZONE 'UTC')`, f.versionID); err != nil {
				t.Fatalf("add variable: %v", err)
			}
		},
		"a tag removed": func(ctx context.Context, t *testing.T, pool *pgxpool.Pool, f catalogMirrorFixture) {
			if _, err := pool.Exec(ctx, `DELETE FROM p_00000000000000000000000000000001.application_version_tag_association WHERE version_id = $1`, f.versionID); err != nil {
				t.Fatalf("remove tags: %v", err)
			}
		},
		"a pinned skill text edited": func(ctx context.Context, t *testing.T, pool *pgxpool.Pool, f catalogMirrorFixture) {
			if _, err := pool.Exec(ctx, `UPDATE p_00000000000000000000000000000001.skill_versions SET instructions = 'Answer in a different short line.' WHERE id = (SELECT skill_version_id FROM p_00000000000000000000000000000001.entity_skill_mapping WHERE entity_version_id = $1)`, f.versionID); err != nil {
				t.Fatalf("edit skill text: %v", err)
			}
		},
		"a skill attached to a sub-agent": func(ctx context.Context, t *testing.T, pool *pgxpool.Pool, f catalogMirrorFixture) {
			var childVersion objectids.ApplicationVersionID
			if err := pool.QueryRow(ctx, `SELECT (tool.settings->>'application_version_id')::uuid FROM p_00000000000000000000000000000001.entity_tool_mapping m JOIN p_00000000000000000000000000000001.elitea_tools tool ON tool.id = m.tool_id WHERE m.entity_version_id = $1`, f.versionID).Scan(&childVersion); err != nil {
				t.Fatalf("find the sub-agent: %v", err)
			}
			attachTestSkill(ctx, t, pool, childVersion, "sub-agent skill")
		},
		"a run-affecting meta key changed": func(ctx context.Context, t *testing.T, pool *pgxpool.Pool, f catalogMirrorFixture) {
			if _, err := pool.Exec(ctx, `UPDATE p_00000000000000000000000000000001.application_versions SET meta = '{"step_limit": 99}'::jsonb WHERE id = $1`, f.versionID); err != nil {
				t.Fatalf("change meta: %v", err)
			}
		},
	}
	for name, change := range changes {
		t.Run(name, func(t *testing.T) {
			pool := newCatalogMirrorPool(t)
			router := catalogMirrorRouter(eliteacore.NewHandler(pool))
			fixture := seedCatalogMirrorFixture(t, pool, 1, "agent changed after the check")
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			// A tagged agent with a skill and a sub-agent, checked while clean.
			if _, err := pool.Exec(ctx, `INSERT INTO p_00000000000000000000000000000001.tags (name) VALUES ('release-notes') ON CONFLICT DO NOTHING`); err != nil {
				t.Fatalf("seed tag: %v", err)
			}
			if _, err := pool.Exec(ctx, `INSERT INTO p_00000000000000000000000000000001.application_version_tag_association (version_id, tag_id) SELECT $1, id FROM p_00000000000000000000000000000001.tags WHERE name = 'release-notes'`, fixture.versionID); err != nil {
				t.Fatalf("tag the version: %v", err)
			}
			attachTestSkill(ctx, t, pool, fixture.versionID, "clean skill")
			child := seedCatalogMirrorFixture(t, pool, 1, "clean sub-agent")
			attachTestTool(ctx, t, pool, fixture, "application",
				fmt.Sprintf(`{"application_id": %q, "application_version_id": %q}`, child.appID, child.versionID))
			token := catalogMirrorToken(t, pool, fixture)

			change(ctx, t, pool, fixture)

			refused := catalogMirrorPublish(t, router, fixture, map[string]any{
				"version_name": "v-late", "validation_token": token,
			})
			if refused.Code != http.StatusBadRequest {
				t.Fatalf("publish status = %d, want 400; body = %s", refused.Code, refused.Body.String())
			}
			assertTokenRefusal(t, refused.Body.Bytes(), "changed after")
			assertNothingPublished(t, pool, fixture)

			// A fresh check describes the changed agent and publishes it.
			fresh := catalogMirrorPublish(t, router, fixture, map[string]any{
				"version_name": "v-late", "validation_token": catalogMirrorToken(t, pool, fixture),
			})
			if fresh.Code != http.StatusOK {
				t.Fatalf("publish after a fresh check = %d, want 200; body = %s", fresh.Code, fresh.Body.String())
			}
		})
	}
}

// TestPublishAcceptsATokenWhenTheAttachmentsAreUnchanged is the other half: an
// agent with a skill, a toolkit and a display-only meta change still publishes.
func TestPublishAcceptsATokenWhenTheAttachmentsAreUnchanged(t *testing.T) {
	pool := newCatalogMirrorPool(t)
	router := catalogMirrorRouter(eliteacore.NewHandler(pool))
	fixture := seedCatalogMirrorFixture(t, pool, 1, "agent with attachments")
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	attachTestTool(ctx, t, pool, fixture, "github", `{}`)
	token := catalogMirrorToken(t, pool, fixture)
	// icon_meta is display only and not part of the fingerprint.
	if _, err := pool.Exec(ctx, `UPDATE p_00000000000000000000000000000001.application_versions SET meta = '{"icon_meta": {"name": "x"}}'::jsonb WHERE id = $1`, fixture.versionID); err != nil {
		t.Fatalf("change meta: %v", err)
	}
	published := catalogMirrorPublish(t, router, fixture, map[string]any{
		"version_name": "v-same", "validation_token": token,
	})
	if published.Code != http.StatusOK {
		t.Fatalf("publish = %d, want 200; body = %s", published.Code, published.Body.String())
	}
}

func attachTestTool(ctx context.Context, t *testing.T, pool *pgxpool.Pool, f catalogMirrorFixture, toolType, settings string) {
	t.Helper()
	var toolID objectids.ToolkitID
	if err := pool.QueryRow(ctx, `
INSERT INTO p_00000000000000000000000000000001.elitea_tools (name, type, description, settings, owner_id, author_id, created_at)
VALUES ('late tool', $1, '', $2::jsonb, '00000000-0000-0000-0000-000000000001', '00000000-0000-0000-0000-000000000001', now() AT TIME ZONE 'UTC') RETURNING id`, toolType, settings).Scan(&toolID); err != nil {
		t.Fatalf("seed tool: %v", err)
	}
	if _, err := pool.Exec(ctx, `
INSERT INTO p_00000000000000000000000000000001.entity_tool_mapping (entity_version_id, entity_id, entity_type, tool_id, selected_tools, created_at)
VALUES ($1, $2, 'agent', $3, '[]'::jsonb, now() AT TIME ZONE 'UTC')`, f.versionID, f.appID, toolID); err != nil {
		t.Fatalf("attach tool: %v", err)
	}
}

func attachTestSkill(ctx context.Context, t *testing.T, pool *pgxpool.Pool, versionID objectids.ApplicationVersionID, name string) {
	t.Helper()
	var skillID objectids.SkillID
	var skillVersionID objectids.SkillVersionID
	if err := pool.QueryRow(ctx, `
INSERT INTO p_00000000000000000000000000000001.skills (name, description, owner_id, author_id, created_at) VALUES ($1, 'seeded', '00000000-0000-0000-0000-000000000001', '00000000-0000-0000-0000-000000000001', now() AT TIME ZONE 'UTC') RETURNING id`, name).Scan(&skillID); err != nil {
		t.Fatalf("seed skill: %v", err)
	}
	if err := pool.QueryRow(ctx, `
INSERT INTO p_00000000000000000000000000000001.skill_versions (skill_id, name, instructions, author_id, created_at)
VALUES ($1, 'base', 'Answer in one short line.', '00000000-0000-0000-0000-000000000001', now() AT TIME ZONE 'UTC') RETURNING id`, skillID).Scan(&skillVersionID); err != nil {
		t.Fatalf("seed skill version: %v", err)
	}
	if _, err := pool.Exec(ctx, `
INSERT INTO p_00000000000000000000000000000001.entity_skill_mapping (entity_version_id, entity_type, skill_id, skill_version_id, created_at)
VALUES ($1, 'agent', $2, $3, now() AT TIME ZONE 'UTC')`, versionID, skillID, skillVersionID); err != nil {
		t.Fatalf("attach skill: %v", err)
	}
}
