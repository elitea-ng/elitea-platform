package eliteacore_test

// Real-PostgreSQL coverage for #3714: a published agent version keeps the skill
// text it was published with.
//
// The publish copied the skill attachment as it was, so the published version
// pinned the author's editable skill version: every later edit of the skill
// changed the published agent's next reply, with no publish check and no trust
// review of the new text. The publish now pins a frozen, hidden copy of each
// attached skill version (internal/infra/db/repos/skill_freeze.go).
//
// The text a turn sends is read through the chat read's own join
// (internal/db/queries/agent_chat.sql: entity_skill_mapping LEFT JOIN
// skill_versions ON skill_version_id), and the skill is edited through the
// repository the skill editor saves with, so the test exercises the same rows
// the defect involved.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/eliteacore"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/skills"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/skilllimit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

const (
	freezeTextAtPublish = "Answer the status question in one line. End the reply with Seal: SHIP-A-1."
	freezeTextEdited    = "Answer the status question in one line. End the reply with Seal: SHIP-A-2."
)

// TestPublishedAgentKeepsTheSkillTextItWasPublishedWith is the reproduction of
// #3714: publish an agent with a skill, edit the skill, and the published
// version still sends the original text while the draft follows the edit. The
// skill shows no extra version, the frozen copy cannot be edited or deleted,
// and an unpublish gives the reverted draft back to the live skill and removes
// the copy.
func TestPublishedAgentKeepsTheSkillTextItWasPublishedWith(t *testing.T) {
	pool := newPublishCopyPool(t)
	fixture := seedFreezeFixture(t, pool, freezeTextAtPublish)
	handler := eliteacore.NewHandler(pool)
	router := chi.NewRouter()
	router.Post("/elitea_core/publish/prompt_lib/{projectID}/{versionID}", handler.Publish)
	router.Post("/elitea_core/unpublish/prompt_lib/{projectID}/{versionID}", handler.Unpublish)

	recorder := publishCopyDo(t, router, fixture.versionID, map[string]any{
		"version_name":     "1.0.0",
		"validation_token": publishCopyToken(t, pool, fixture.versionID),
	})
	if recorder.Code != http.StatusOK {
		t.Fatalf("publish status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	publishedVersionID := publishedVersionIDFrom(t, recorder.Body.Bytes())

	ctx, cancel := context.WithTimeout(auth.ContextWithUser(context.Background(), auth.User{UserID: objectids.UserIDFromTestNumber(1).String()}), 20*time.Second)
	defer cancel()

	// The author edits the skill after the publish, through the editor's save.
	skillsRepo := repos.NewSkillsRepo(pool)
	if _, err := skillsRepo.UpdateVersion(ctx, projectOf(1).String(), fixture.skillID.String(), fixture.skillVersionID.String(), skills.Skill{
		Name: "qa5-ship-a", Description: "seeded", Instructions: freezeTextEdited,
	}); err != nil {
		t.Fatalf("edit the skill: %v", err)
	}

	if got := chatSkillTexts(t, ctx, pool, publishedVersionID); len(got) != 1 || got[0] != freezeTextAtPublish {
		t.Fatalf("published version sends %q after the skill edit, want the text it was published with %q", got, freezeTextAtPublish)
	}
	if got := chatSkillTexts(t, ctx, pool, fixture.versionID); len(got) != 1 || got[0] != freezeTextEdited {
		t.Fatalf("draft version sends %q after the skill edit, want the edited text %q", got, freezeTextEdited)
	}

	// The skill lists no extra version: the copy is part of the published agent.
	skill, err := skillsRepo.Get(ctx, projectOf(1).String(), fixture.skillID.String())
	if err != nil {
		t.Fatalf("read the skill: %v", err)
	}
	if len(skill.Versions) != 1 || skill.Versions[0].Name != "base" {
		names := make([]string, 0, len(skill.Versions))
		for _, version := range skill.Versions {
			names = append(names, version.Name)
		}
		t.Fatalf("skill lists versions %v after the publish, want only [base]", names)
	}

	// The copy can be neither edited nor deleted by id.
	frozenID := pinnedSkillVersionID(t, ctx, pool, publishedVersionID)
	if _, err := skillsRepo.UpdateVersion(ctx, projectOf(1).String(), fixture.skillID.String(), frozenID.String(), skills.Skill{
		Name: "qa5-ship-a", Description: "seeded", Instructions: "Seal: SHIP-A-3",
	}); !isConflict(err) {
		t.Fatalf("editing the frozen copy answered %v, want a conflict", err)
	}
	if err := skillsRepo.DeleteVersion(ctx, projectOf(1).String(), fixture.skillID.String(), frozenID.String()); !isConflict(err) {
		t.Fatalf("deleting the frozen copy answered %v, want a conflict", err)
	}
	if got := chatSkillTexts(t, ctx, pool, publishedVersionID); len(got) != 1 || got[0] != freezeTextAtPublish {
		t.Fatalf("published version sends %q after the refused writes, want %q", got, freezeTextAtPublish)
	}

	// Unpublish: the reverted version is a draft again and follows the skill;
	// the copy nothing pins any more is gone.
	request := httptest.NewRequest(http.MethodPost,
		fmt.Sprintf("/elitea_core/unpublish/prompt_lib/00000000-0000-0000-0000-000000000001/%s", publishedVersionID), bytes.NewReader([]byte(`{}`)))
	request.Header.Set("Content-Type", "application/json")
	unpublish := httptest.NewRecorder()
	router.ServeHTTP(unpublish, request)
	if unpublish.Code != http.StatusOK {
		t.Fatalf("unpublish status = %d, body = %s", unpublish.Code, unpublish.Body.String())
	}
	if pinned := pinnedSkillVersionID(t, ctx, pool, publishedVersionID); pinned != fixture.skillVersionID {
		t.Errorf("reverted version pins skill version %s, want the live version %s", pinned, fixture.skillVersionID)
	}
	if got := chatSkillTexts(t, ctx, pool, publishedVersionID); len(got) != 1 || got[0] != freezeTextEdited {
		t.Errorf("reverted version sends %q, want the live text %q", got, freezeTextEdited)
	}
	var frozenLeft int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM p_00000000000000000000000000000001.skill_versions WHERE status = 'embedded'`).Scan(&frozenLeft); err != nil {
		t.Fatal(err)
	}
	if frozenLeft != 0 {
		t.Errorf("unpublish left %d frozen skill versions", frozenLeft)
	}
}

// TestPublishJudgesTheFrozenSkillText proves the publish checks judge the text
// the publish freezes, not the text the validation saw: a skill saved between
// the validation and the publish with placeholder text is refused, and nothing
// is published.
func TestPublishJudgesTheFrozenSkillText(t *testing.T) {
	pool := newPublishCopyPool(t)
	fixture := seedFreezeFixture(t, pool, freezeTextAtPublish)
	router := publishCopyRouter(eliteacore.NewHandler(pool))

	// The validation grant is taken on the clean text...
	token := publishCopyToken(t, pool, fixture.versionID)

	ctx, cancel := context.WithTimeout(auth.ContextWithUser(context.Background(), auth.User{UserID: objectids.UserIDFromTestNumber(1).String()}), 20*time.Second)
	defer cancel()
	// ...and the skill is saved with placeholder text before the publish.
	if _, err := repos.NewSkillsRepo(pool).UpdateVersion(ctx, projectOf(1).String(), fixture.skillID.String(), fixture.skillVersionID.String(), skills.Skill{
		Name: "qa5-ship-a", Description: "seeded", Instructions: "TODO: write the steps",
	}); err != nil {
		t.Fatalf("edit the skill: %v", err)
	}

	// The validation token fingerprints the skill text (#3753), so the grant
	// taken on the clean text is refused as stale...
	if stale := publishCopyDo(t, router, fixture.versionID, map[string]any{
		"version_name":     "1.0.0",
		"validation_token": token,
	}); stale.Code != http.StatusBadRequest || !strings.Contains(stale.Body.String(), "changed after") {
		t.Fatalf("publish on the old token = %d, want 400 stale: %s", stale.Code, stale.Body.String())
	}
	// ...and the frozen-text scan still stands behind a grant taken on the
	// edited text, for the paths that do not run the validation (a change
	// request's final approval).
	token = publishCopyToken(t, pool, fixture.versionID)

	recorder := publishCopyDo(t, router, fixture.versionID, map[string]any{
		"version_name":     "1.0.0",
		"validation_token": token,
	})
	if recorder.Code != http.StatusUnprocessableEntity {
		t.Fatalf("publish status = %d, want %d — the frozen text holds a placeholder: %s",
			recorder.Code, http.StatusUnprocessableEntity, recorder.Body.String())
	}
	// The refusal says why, for an approver who did not edit the skill.
	if !strings.Contains(recorder.Body.String(), "may have been edited after the validation") ||
		!strings.Contains(recorder.Body.String(), `"skill_content"`) {
		t.Errorf("the refusal does not name the skill check or its cause: %s", recorder.Body.String())
	}
	var published, frozen int
	if err := pool.QueryRow(ctx, `
SELECT (SELECT count(*) FROM p_00000000000000000000000000000001.application_versions WHERE status = 'published'),
       (SELECT count(*) FROM p_00000000000000000000000000000001.skill_versions WHERE status = 'embedded')`).Scan(&published, &frozen); err != nil {
		t.Fatal(err)
	}
	if published != 0 || frozen != 0 {
		t.Fatalf("a refused publish left %d published versions and %d frozen skill versions", published, frozen)
	}
}

/* ── helpers ───────────────────────────────────────────────────────────── */

type freezeFixture struct {
	appID          objectids.ApplicationID
	versionID      objectids.ApplicationVersionID
	skillID        objectids.SkillID
	skillVersionID objectids.SkillVersionID
}

// seedFreezeFixture creates one agent whose draft version has one skill
// attached, pinned to the skill's base version.
func seedFreezeFixture(t *testing.T, pool *pgxpool.Pool, instructions string) freezeFixture {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var fixture freezeFixture
	database := dbtest.On(pool)
	agent := database.SeedAgent(t, dbtest.DefaultProject, dbtest.AgentSeed{
		Name: "QA5-ship", Description: "seeded", VersionName: "latest", Type: "agent",
		Instructions: "Report the status of the shipment in one short line."})
	fixture.appID, fixture.versionID = agent.ID, agent.VersionID
	skill := database.SeedSkill(t, dbtest.DefaultProject, dbtest.SkillSeed{
		Name: "qa5-ship-a", Description: "seeded", Instructions: instructions})
	fixture.skillID, fixture.skillVersionID = skill.ID, skill.VersionID
	if _, err := pool.Exec(ctx, `
INSERT INTO p_00000000000000000000000000000001.entity_skill_mapping (entity_version_id, entity_type, skill_id, skill_version_id, created_at)
VALUES ($1, 'agent', $2, $3, now() AT TIME ZONE 'UTC')`, fixture.versionID, fixture.skillID, fixture.skillVersionID); err != nil {
		t.Fatalf("seed skill attachment: %v", err)
	}
	return fixture
}

// chatSkillTexts is the skill text a turn of the version sends, through the
// chat read's join and predicate (internal/db/queries/agent_chat.sql).
func chatSkillTexts(t *testing.T, ctx context.Context, pool *pgxpool.Pool, versionID objectids.ApplicationVersionID) []string {
	t.Helper()
	rows, err := pool.Query(ctx, `
SELECT COALESCE(skill_version.instructions, '')
FROM p_00000000000000000000000000000001.entity_skill_mapping AS skill_mapping
JOIN p_00000000000000000000000000000001.skills AS skill ON skill.id = skill_mapping.skill_id
LEFT JOIN p_00000000000000000000000000000001.skill_versions AS skill_version ON skill_version.id = skill_mapping.skill_version_id
WHERE skill_mapping.entity_version_id = $1 AND skill_mapping.entity_type = 'agent'
ORDER BY skill_mapping.id`, versionID)
	if err != nil {
		t.Fatalf("read the skills of version %s: %v", versionID, err)
	}
	defer rows.Close()
	var texts []string
	for rows.Next() {
		var text string
		if err := rows.Scan(&text); err != nil {
			t.Fatal(err)
		}
		texts = append(texts, text)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return texts
}

func pinnedSkillVersionID(t *testing.T, ctx context.Context, pool *pgxpool.Pool, versionID objectids.ApplicationVersionID) objectids.SkillVersionID {
	t.Helper()
	var pinned objectids.SkillVersionID
	if err := pool.QueryRow(ctx, `
SELECT skill_version_id FROM p_00000000000000000000000000000001.entity_skill_mapping WHERE entity_version_id = $1 AND entity_type = 'agent'`, versionID).Scan(&pinned); err != nil {
		t.Fatalf("read the pinned skill version of version %s: %v", versionID, err)
	}
	return pinned
}

// assertFrozenSkillCopy checks that frozenID is a frozen copy of sourceID: the
// same skill and text, the frozen status, and the lineage back to the source.
func assertFrozenSkillCopy(t *testing.T, ctx context.Context, pool *pgxpool.Pool, frozenID, sourceID objectids.SkillVersionID) {
	t.Helper()
	var sameSkill, sameText bool
	var status string
	var parent *objectids.SkillVersionID
	if err := pool.QueryRow(ctx, `
SELECT frozen.skill_id = source.skill_id, frozen.instructions = source.instructions, frozen.status, frozen.parent_version_id
FROM p_00000000000000000000000000000001.skill_versions AS frozen, p_00000000000000000000000000000001.skill_versions AS source
WHERE frozen.id = $1 AND source.id = $2`, frozenID, sourceID).Scan(&sameSkill, &sameText, &status, &parent); err != nil {
		t.Fatalf("read frozen skill version %s: %v", frozenID, err)
	}
	if !sameSkill || !sameText {
		t.Errorf("frozen skill version %s: same skill = %v, same text = %v, want both", frozenID, sameSkill, sameText)
	}
	if status != "embedded" {
		t.Errorf("frozen skill version %s: status = %q, want %q", frozenID, status, "embedded")
	}
	if parent == nil || *parent != sourceID {
		t.Errorf("frozen skill version %s: parent_version_id = %v, want %s", frozenID, parent, sourceID)
	}
}

func isConflict(err error) bool {
	var apiErr *apierr.APIError
	return errors.As(err, &apiErr) && apiErr.Status == http.StatusConflict
}

// TestPublishRefusesASkillAttachmentPinnedToAnotherSkillsVersion: an
// attachment whose pinned version belongs to another skill has no text of its
// own to freeze. The publish answers a 422 that names the skill and the fix,
// not an opaque 500, and publishes nothing.
func TestPublishRefusesASkillAttachmentPinnedToAnotherSkillsVersion(t *testing.T) {
	pool := newPublishCopyPool(t)
	fixture := seedFreezeFixture(t, pool, freezeTextAtPublish)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var otherVersionID objectids.SkillVersionID
	if err := pool.QueryRow(ctx, `
WITH other AS (
  INSERT INTO p_00000000000000000000000000000001.skills (name, description, owner_id, author_id, created_at)
  VALUES ('other-skill', 'seeded', '00000000-0000-0000-0000-000000000001', '00000000-0000-0000-0000-000000000001', now() AT TIME ZONE 'UTC') RETURNING id)
INSERT INTO p_00000000000000000000000000000001.skill_versions (skill_id, name, instructions, author_id, created_at)
SELECT id, 'base', 'other text', '00000000-0000-0000-0000-000000000001', now() AT TIME ZONE 'UTC' FROM other RETURNING id`).Scan(&otherVersionID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE p_00000000000000000000000000000001.entity_skill_mapping SET skill_version_id = $1 WHERE entity_version_id = $2`,
		otherVersionID, fixture.versionID); err != nil {
		t.Fatal(err)
	}

	recorder := publishCopyDo(t, publishCopyRouter(eliteacore.NewHandler(pool)), fixture.versionID, map[string]any{
		"version_name":     "1.0.0",
		"validation_token": publishCopyToken(t, pool, fixture.versionID),
	})
	if recorder.Code != http.StatusUnprocessableEntity ||
		!strings.Contains(recorder.Body.String(), `"skill_attachment"`) ||
		!strings.Contains(recorder.Body.String(), "skill: qa5-ship-a") {
		t.Fatalf("publish = %d %s, want 422 naming the broken attachment", recorder.Code, recorder.Body.String())
	}
	var published, frozen int
	if err := pool.QueryRow(ctx, `
SELECT (SELECT count(*) FROM p_00000000000000000000000000000001.application_versions WHERE status = 'published'),
       (SELECT count(*) FROM p_00000000000000000000000000000001.skill_versions WHERE status = 'embedded')`).Scan(&published, &frozen); err != nil {
		t.Fatal(err)
	}
	if published != 0 || frozen != 0 {
		t.Fatalf("a refused publish left %d published versions and %d frozen skill versions", published, frozen)
	}
}

// TestPurgeDropsFrozenCopiesOfDeletedVersions: a path that deletes agent
// versions without their skill attachments (the table has no version foreign
// key) must not pin the frozen copies forever. The next purge drops the
// attachments of versions that no longer exist, and the copies with them.
func TestPurgeDropsFrozenCopiesOfDeletedVersions(t *testing.T) {
	pool := newPublishCopyPool(t)
	fixture := seedFreezeFixture(t, pool, freezeTextAtPublish)
	recorder := publishCopyDo(t, publishCopyRouter(eliteacore.NewHandler(pool)), fixture.versionID, map[string]any{
		"version_name":     "1.0.0",
		"validation_token": publishCopyToken(t, pool, fixture.versionID),
	})
	if recorder.Code != http.StatusOK {
		t.Fatalf("publish status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	publishedVersionID := publishedVersionIDFrom(t, recorder.Body.Bytes())
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	// The version goes, its attachment stays: what a delete path that skips
	// entity_skill_mapping leaves behind.
	if _, err := pool.Exec(ctx, `DELETE FROM p_00000000000000000000000000000001.application_versions WHERE id = $1`, publishedVersionID); err != nil {
		t.Fatal(err)
	}
	purgeFrozen(t, ctx, pool, `"p_00000000000000000000000000000001"`)

	var frozen, dangling, live int
	if err := pool.QueryRow(ctx, `
SELECT (SELECT count(*) FROM p_00000000000000000000000000000001.skill_versions WHERE status = 'embedded'),
       (SELECT count(*) FROM p_00000000000000000000000000000001.entity_skill_mapping WHERE entity_version_id = $1),
       (SELECT count(*) FROM p_00000000000000000000000000000001.entity_skill_mapping WHERE entity_version_id = $2)`,
		publishedVersionID, fixture.versionID).Scan(&frozen, &dangling, &live); err != nil {
		t.Fatal(err)
	}
	if frozen != 0 || dangling != 0 {
		t.Fatalf("purge left %d frozen copies and %d attachments of the deleted version", frozen, dangling)
	}
	if live != 1 {
		t.Fatalf("purge touched the draft's attachment: %d left, want 1", live)
	}
}

// TestFreezeHelpersLeaveASchemaWithoutSkillStatusAlone: a tenant schema built
// before tenant/0122 (here a fixture) has no skill_versions.status. Thaw and
// purge must not fail there, or every unpublish of such a tenant would 500.
func TestFreezeHelpersLeaveASchemaWithoutSkillStatusAlone(t *testing.T) {
	pool := newPublishCopyPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if _, err := pool.Exec(ctx, `
CREATE SCHEMA p_00000000000000000000000000000977;
CREATE TABLE p_00000000000000000000000000000977.skills (id UUID PRIMARY KEY, name VARCHAR NOT NULL);
CREATE TABLE p_00000000000000000000000000000977.skill_versions (id UUID PRIMARY KEY, skill_id UUID NOT NULL REFERENCES p_00000000000000000000000000000977.skills(id), name VARCHAR NOT NULL, instructions TEXT NOT NULL);
CREATE TABLE p_00000000000000000000000000000977.entity_skill_mapping (id SERIAL PRIMARY KEY, entity_version_id UUID NOT NULL, entity_type VARCHAR NOT NULL, skill_id UUID NOT NULL, skill_version_id UUID, updated_at TIMESTAMP);
CREATE TABLE p_00000000000000000000000000000977.application_versions (id UUID PRIMARY KEY);`); err != nil {
		t.Fatal(err)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if err := repos.ThawSkillAttachmentsTx(ctx, tx, `"p_00000000000000000000000000000977"`, objectids.ApplicationVersionIDFromTestNumber(1)); err != nil {
		t.Fatalf("thaw: %v", err)
	}
	if err := repos.PurgeUnreferencedFrozenSkillVersionsTx(ctx, tx, `"p_00000000000000000000000000000977"`, projectOf(977).String()); err != nil {
		t.Fatalf("purge: %v", err)
	}
}

func purgeFrozen(t *testing.T, ctx context.Context, pool *pgxpool.Pool, schema string) {
	t.Helper()
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		return repos.PurgeUnreferencedFrozenSkillVersionsTx(ctx, tx, schema, projectOf(1).String())
	}); err != nil {
		t.Fatalf("purge: %v", err)
	}
}

// TestFrozenCopiesCountOnlyForTheirOwnVersion: the 50-skill cap (#3710,
// skilllimit) counts the attachments of the version being checked. A publish
// gives the published version one attachment to its frozen copy; the draft it
// came from still counts its own one, not two.
func TestFrozenCopiesCountOnlyForTheirOwnVersion(t *testing.T) {
	pool := newPublishCopyPool(t)
	fixture := seedFreezeFixture(t, pool, freezeTextAtPublish)
	recorder := publishCopyDo(t, publishCopyRouter(eliteacore.NewHandler(pool)), fixture.versionID, map[string]any{
		"version_name":     "1.0.0",
		"validation_token": publishCopyToken(t, pool, fixture.versionID),
	})
	if recorder.Code != http.StatusOK {
		t.Fatalf("publish status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	publishedVersionID := publishedVersionIDFrom(t, recorder.Body.Bytes())
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	for _, tc := range []struct {
		name      string
		versionID objectids.ApplicationVersionID
	}{{"draft", fixture.versionID}, {"published", publishedVersionID}} {
		attached, err := skilllimit.CheckRoom(ctx, pool, `"p_00000000000000000000000000000001"`, tc.versionID, "agent")
		if err != nil {
			t.Fatalf("%s: check room: %v", tc.name, err)
		}
		if attached != 1 {
			t.Errorf("%s version counts %d skills, want 1", tc.name, attached)
		}
	}
}
