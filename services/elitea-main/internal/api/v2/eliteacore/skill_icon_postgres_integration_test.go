package eliteacore_test

// Real-PostgreSQL coverage for the half of the skill icon family that touches
// the database: binding an icon to a skill version, and unlinking it again.
//
// WHY A DATABASE IS REQUIRED HERE. The handler-level file beside this one can
// prove the BYTES round-trip, because the object store is fakeable. It cannot
// prove the icon reaches the SKILL — that is a jsonb write to
// skill_versions.meta and a read back out through repos.SkillsRepo, the query
// the skills page actually serves. Those two are written by different people at
// different times and the write can be perfectly correct while the read never
// projects the column: the row holds the icon, the PUT answers
// `{"updated": true}`, and the form still shows a placeholder. That is the
// invisible-write defect, and only a real read-back of the real query can see
// it. Each case therefore ends at SkillsRepo.Get, not at a status code.
//
// The pool helper is this package's usual shape (see
// import_tool_link_postgres_integration_test.go's header) and SKIPS without
// ELITEA_TEST_DATABASE_URL.

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/eliteacore"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
)

func newSkillIconPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	return newConvertedPool(t, 2)
}

// seedSkillIconSkill inserts one skill and its `base` version, and returns both
// ids. The version name matters: every Go skills read joins skill_versions on
// name = 'base', so a version under any other name is invisible to the read
// this test asserts through.
func seedSkillIconSkill(t *testing.T, pool *pgxpool.Pool, name string) (skillID, versionID string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	var skill objectids.SkillID
	var version objectids.SkillVersionID
	if err := pool.QueryRow(ctx,
		`INSERT INTO p_00000000000000000000000000000001.skills (name, description, owner_id, author_id, created_at) VALUES ($1, 'seed', '00000000-0000-0000-0000-000000000001', '00000000-0000-0000-0000-000000000001', now() AT TIME ZONE 'UTC') RETURNING id`,
		name).Scan(&skill); err != nil {
		t.Fatalf("seed skill: %v", err)
	}
	if err := pool.QueryRow(ctx,
		`INSERT INTO p_00000000000000000000000000000001.skill_versions (skill_id, name, instructions, author_id, status, created_at)
		 VALUES ($1, 'base', 'do the thing', '00000000-0000-0000-0000-000000000001', 'draft', now() AT TIME ZONE 'UTC') RETURNING id`,
		skill).Scan(&version); err != nil {
		t.Fatalf("seed skill version: %v", err)
	}
	return skill.String(), version.String()
}

// readSkillIconMeta reads the icon back through repos.SkillsRepo.Get — the
// query the skills page serves — and returns version_details.meta.icon_meta.
func readSkillIconMeta(t *testing.T, pool *pgxpool.Pool, skillID string) map[string]any {
	t.Helper()
	ctx, cancel := context.WithTimeout(auth.ContextWithUser(context.Background(), auth.User{UserID: objectids.UserIDFromTestNumber(1).String()}), 15*time.Second)
	defer cancel()

	skill, err := repos.NewSkillsRepo(pool).Get(ctx, projectOf(1).String(), skillID)
	if err != nil {
		t.Fatalf("read skill back: %v", err)
	}
	if skill.VersionDetails == nil {
		t.Fatalf("skill %s came back with no version_details", skillID)
	}
	iconMeta, _ := skill.VersionDetails.Meta["icon_meta"].(map[string]any)
	return iconMeta
}

func TestSkillIconUploadWithAVersionIsReadableOnTheSkill(t *testing.T) {
	pool := newSkillIconPool(t)
	store := newListableIconStore()
	h := eliteacore.NewHandler(pool, eliteacore.WithObjectStore(store))
	skillID, versionID := seedSkillIconSkill(t, pool, "iconned")

	rec := httptest.NewRecorder()
	req := skillIconUploadRequest(t, projectOf(1).String(), "logo.png", pngBytes("bytes"), nil)
	setURLParam(req, "versionId", versionID)
	h.UploadSkillIcon(rec, req)
	assertStatus(t, rec, http.StatusOK)
	uploaded := decodeObj(t, rec)

	// The read-back that matters: through the skills query, not the response.
	iconMeta := readSkillIconMeta(t, pool, skillID)
	if iconMeta["name"] != uploaded["name"] || iconMeta["url"] != uploaded["url"] {
		t.Fatalf("skill's icon_meta = %v, want the uploaded %v", iconMeta, uploaded)
	}

	// And the url the skill now carries must serve the bytes.
	name, _ := iconMeta["name"].(string)
	downloadRec := httptest.NewRecorder()
	eliteacore.DownloadIcon(store).ServeHTTP(downloadRec,
		newRequest(http.MethodGet, "/", map[string]string{"projectID": projectOf(1).String(), "filename": name}, nil))
	if downloadRec.Code != http.StatusOK || downloadRec.Body.String() != string(pngBytes("bytes")) {
		t.Fatalf("download of the skill's own icon = %d %q", downloadRec.Code, downloadRec.Body.String())
	}
}

func TestSkillIconUpdateBindsAnAlreadyUploadedIcon(t *testing.T) {
	pool := newSkillIconPool(t)
	store := newListableIconStore()
	h := eliteacore.NewHandler(pool, eliteacore.WithObjectStore(store))
	skillID, versionID := seedSkillIconSkill(t, pool, "picked")

	// The picker's two-step flow: upload with no version, then PUT the meta.
	uploaded := uploadOneSkillIcon(t, h, projectOf(1).String(), "picked.png", pngBytes("bytes"))
	if got := readSkillIconMeta(t, pool, skillID); got != nil {
		t.Fatalf("upload without a version bound an icon anyway: %v", got)
	}

	body := fmt.Sprintf(`{"name":%q,"url":%q}`, uploaded["name"], uploaded["url"])
	rec := httptest.NewRecorder()
	h.UpdateSkillIcon(rec, newRequest(http.MethodPut, "/",
		map[string]string{"projectID": projectOf(1).String(), "versionId": versionID}, strings.NewReader(body)))
	assertStatus(t, rec, http.StatusOK)
	if updated := decodeObj(t, rec)["updated"]; updated != true {
		t.Fatalf("response = %v, want {\"updated\": true}", updated)
	}

	iconMeta := readSkillIconMeta(t, pool, skillID)
	if iconMeta["name"] != uploaded["name"] || iconMeta["url"] != uploaded["url"] {
		t.Fatalf("skill's icon_meta = %v, want the PUT payload", iconMeta)
	}
}

// TestSkillIconUpdateRefusesAVersionThatDoesNotExist is the case a blind UPDATE
// passes: it matches no row, changes nothing, and — without RowsAffected — still
// answers "saved".
func TestSkillIconUpdateRefusesAVersionThatDoesNotExist(t *testing.T) {
	pool := newSkillIconPool(t)
	h := eliteacore.NewHandler(pool, eliteacore.WithObjectStore(newListableIconStore()))

	rec := httptest.NewRecorder()
	h.UpdateSkillIcon(rec, newRequest(http.MethodPut, "/",
		map[string]string{"projectID": projectOf(1).String(), "versionId": objectids.SkillVersionIDFromTestNumber(999999).String()},
		strings.NewReader(`{"name":"skill_x.png","url":"/icons/`+projectOf(1).String()+`/skill_x.png"}`)))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404 for an absent version", rec.Code)
	}
}

func TestSkillIconDeleteUnlinksEverySkillWearingIt(t *testing.T) {
	pool := newSkillIconPool(t)
	store := newListableIconStore()
	h := eliteacore.NewHandler(pool, eliteacore.WithObjectStore(store))

	firstSkill, firstVersion := seedSkillIconSkill(t, pool, "first")
	secondSkill, secondVersion := seedSkillIconSkill(t, pool, "second")
	keptSkill, keptVersion := seedSkillIconSkill(t, pool, "kept")

	shared := uploadOneSkillIcon(t, h, projectOf(1).String(), "shared.png", pngBytes("bytes"))
	other := uploadOneSkillIcon(t, h, projectOf(1).String(), "other.png", pngBytes("bytes"))
	for _, binding := range []struct {
		versionID string
		meta      map[string]any
	}{
		{firstVersion, shared}, {secondVersion, shared}, {keptVersion, other},
	} {
		rec := httptest.NewRecorder()
		h.UpdateSkillIcon(rec, newRequest(http.MethodPut, "/",
			map[string]string{"projectID": projectOf(1).String(), "versionId": binding.versionID},
			strings.NewReader(fmt.Sprintf(`{"name":%q,"url":%q}`, binding.meta["name"], binding.meta["url"]))))
		assertStatus(t, rec, http.StatusOK)
	}

	rec := httptest.NewRecorder()
	h.DeleteSkillIcon(rec, newRequest(http.MethodDelete, "/",
		map[string]string{"projectID": projectOf(1).String(), "name": shared["name"].(string)}, nil))
	assertStatus(t, rec, http.StatusOK)

	// Both wearers revert to the default icon...
	for _, skillID := range []string{firstSkill, secondSkill} {
		if got := readSkillIconMeta(t, pool, skillID); len(got) != 0 {
			t.Errorf("skill %s still wears the deleted icon: %v", skillID, got)
		}
	}
	// ...and the skill wearing a DIFFERENT icon is untouched. Without this the
	// unlink could be a blanket wipe and every assertion above would still pass.
	if got := readSkillIconMeta(t, pool, keptSkill); got["name"] != other["name"] {
		t.Errorf("unrelated skill lost its icon: %v", got)
	}
}
