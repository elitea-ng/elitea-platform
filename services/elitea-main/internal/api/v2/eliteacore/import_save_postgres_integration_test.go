package eliteacore_test

// An imported version must SAVE (issue 4110). The import tests used to stop
// at the import and the export, so an imported agent that no Save could
// write went unnoticed: the editor forwards the stored avatar pack on every
// save, and the save path refused what the import had stored, or what the
// editor made of it (a drawn default still forwarded as a pack with no
// slot). saveImportedVersion saves a version the way the editor does, plus
// once with the pack the editor builds before that fix sent, and requires
// both to succeed and to leave the stored pack as it was.
//
// Requires a PostgreSQL service (ELITEA_TEST_DATABASE_URL).

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/agentmediaapi"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/applications"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/eliteacore"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/agentmedia"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
)

const versionSavePath = "/elitea_core/version/prompt_lib/{projectID}/{applicationID}/{versionID}"

// mountVersionSave adds the version save route (PUT) to router.
func mountVersionSave(router chi.Router, pool *pgxpool.Pool) {
	router.Put(versionSavePath, applications.NewHandler(repos.NewApplicationsRepo(pool), pool).UpdateVersion)
}

// storedVersion is what a save is checked against.
type storedVersion struct {
	id           objectids.ApplicationVersionID
	instructions string
	pack         *string
}

func readImportedVersion(t *testing.T, pool *pgxpool.Pool, appID string) storedVersion {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var version storedVersion
	if err := pool.QueryRow(ctx, `
		SELECT id, instructions, avatar_pack::text FROM p_00000000000000000000000000000001.application_versions
		WHERE application_id = $1 ORDER BY id LIMIT 1`, importLinkAtoi(t, appID)).
		Scan(&version.id, &version.instructions, &version.pack); err != nil {
		t.Fatalf("read the imported version of %s: %v", appID, err)
	}
	return version
}

func putVersion(t *testing.T, router chi.Router, appID string, versionID objectids.ApplicationVersionID, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	path := "/elitea_core/version/prompt_lib/00000000-0000-0000-0000-000000000001/" + appID + "/" + versionID.String()
	return sendJSON(t, router, http.MethodPut, path, body)
}

// sendJSON sends body as JSON with method.
func sendJSON(t *testing.T, router chi.Router, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal body: %v", err)
	}
	request := httptest.NewRequest(method, path, bytes.NewReader(encoded))
	request.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, request)
	return recorder
}

// saveImportedVersion saves the imported version of appID twice: as the
// editor does (the stored pack forwarded), and with a pack that has no slot
// (what editor builds before issue 4110 sent for a drawn default still).
// Both must succeed and leave the stored pack unchanged.
func saveImportedVersion(t *testing.T, router chi.Router, pool *pgxpool.Pool, appID, label string) {
	t.Helper()
	before := readImportedVersion(t, pool, appID)
	body := map[string]any{"instructions": before.instructions}
	if before.pack != nil {
		var pack map[string]any
		if err := json.Unmarshal([]byte(*before.pack), &pack); err != nil {
			t.Fatalf("%s: decode the stored pack: %v", label, err)
		}
		body["avatar_pack"] = pack
	}
	if recorder := putVersion(t, router, appID, before.id, body); recorder.Code != http.StatusCreated {
		t.Fatalf("%s: save the imported version as the editor does: %d %s", label, recorder.Code, recorder.Body)
	}
	body["avatar_pack"] = map[string]any{"schema": agentmedia.PackSchema, "slots": map[string]any{}}
	if recorder := putVersion(t, router, appID, before.id, body); recorder.Code != http.StatusCreated {
		t.Fatalf("%s: save with a pack that has no slot: %d %s", label, recorder.Code, recorder.Body)
	}
	after := readImportedVersion(t, pool, appID)
	if (before.pack == nil) != (after.pack == nil) || (before.pack != nil && !jsonEqual(t, *before.pack, *after.pack)) {
		t.Fatalf("%s: the saves changed the stored pack from %v to %v", label, deref(before.pack), deref(after.pack))
	}
}

func jsonEqual(t *testing.T, a, b string) bool {
	t.Helper()
	var left, right any
	if json.Unmarshal([]byte(a), &left) != nil || json.Unmarshal([]byte(b), &right) != nil {
		return false
	}
	encodedLeft, _ := json.Marshal(left)
	encodedRight, _ := json.Marshal(right)
	return string(encodedLeft) == string(encodedRight)
}

func deref(value *string) string {
	if value == nil {
		return "<none>"
	}
	return *value
}

// An agent file with no avatar imports and then saves (issue 4110). A pack
// with no slot is refused by the import, as the save path's create refuses
// it, so an import never stores a pack the editor cannot save.
func TestImportedAgentWithoutAvatarSaves(t *testing.T) {
	pool := newImportLinkPool(t)
	store := newMediaStore()
	router := blueprintRouter(eliteacore.NewHandler(pool, eliteacore.WithObjectStore(store)), agentmediaapi.NewHandler(store, nil))
	mountVersionSave(router, pool)

	recorder := teamImportPost(t, router, "/elitea_core/import_wizard/prompt_lib/00000000-0000-0000-0000-000000000001",
		map[string]any{"applications": []any{teamAgent("plain", "Plain")}})
	if recorder.Code != http.StatusCreated {
		t.Fatalf("import: %d %s", recorder.Code, recorder.Body)
	}
	var answer blueprintImportAnswer
	if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil || len(answer.Result.Agents) != 1 {
		t.Fatalf("import answer %s: %v", recorder.Body, err)
	}
	appID := answer.Result.Agents[0].ID
	if stored := readImportedVersion(t, pool, appID).pack; stored != nil {
		t.Fatalf("the import stored the pack %s, want none", *stored)
	}
	saveImportedVersion(t, router, pool, appID, "no avatar")

	entry := teamAgent("empty-pack", "Empty pack")
	versions, _ := entry["versions"].([]map[string]any)
	versions[0]["avatar_pack"] = map[string]any{"schema": agentmedia.PackSchema, "slots": map[string]any{}}
	refused := teamImportPost(t, router, "/elitea_core/import_wizard/prompt_lib/00000000-0000-0000-0000-000000000001", map[string]any{"applications": []any{entry}})
	if refused.Code != http.StatusUnprocessableEntity || !strings.Contains(refused.Body.String(), agentmedia.PackCode) {
		t.Fatalf("an empty pack on import: %d %s; want 422 %s", refused.Code, refused.Body, agentmedia.PackCode)
	}
}
