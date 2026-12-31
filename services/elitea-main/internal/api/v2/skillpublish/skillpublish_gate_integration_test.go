package skillpublish_test

// The gate covers what a publish makes readable (#4958): the package files, the
// front matter and the run settings, not only the name, the description and the
// instructions. The token pins them too.

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/skillpublish"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/skills"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
)

const (
	// leakedKey is a value shaped like a provider key. No answer may repeat it.
	leakedKey = "sk-abcdefghijklmnopqrstuvwxyz012345"
	// secretFilePath is the file that holds the key in the tests below.
	secretFilePath = "references/notes.md"
	// binaryFilePath is a file that the gate cannot read as text.
	binaryFilePath = "assets/logo.png"
)

func validatePath(skillID objectids.SkillID, versionID objectids.SkillVersionID) string {
	return fmt.Sprintf("/elitea_core/publish_skill_validate/prompt_lib/%s/%s/%s", userProject, skillID, versionID)
}

func publishPath(skillID objectids.SkillID, versionID objectids.SkillVersionID) string {
	return fmt.Sprintf("/elitea_core/publish_skill/prompt_lib/%s/%s/%s", userProject, skillID, versionID)
}

// seedBinaryFile adds a file that is not text, with its blob, to a version.
func seedBinaryFile(t *testing.T, pool *pgxpool.Pool, store *memBlobs, versionID objectids.SkillVersionID, path string, data []byte) {
	t.Helper()
	sha := shaOf(data)
	ref, err := storage.NewObjectRef(userProject, skills.SkillFilesBucket, sha)
	if err != nil {
		t.Fatalf("ref: %v", err)
	}
	if _, err := store.Put(context.Background(), ref, bytes.NewReader(data), storage.PutOptions{}); err != nil {
		t.Fatalf("seed blob: %v", err)
	}
	if _, err := pool.Exec(context.Background(), fmt.Sprintf(`
		INSERT INTO %q.skill_version_files (skill_version_id, path, path_lower, size_bytes, sha256, content_type, is_text)
		VALUES ($1, $2::varchar, lower($2::varchar), $3, $4, 'image/png', false)`, userSchema), versionID, path, int64(len(data)), sha); err != nil {
		t.Fatalf("seed binary row: %v", err)
	}
}

// issueNames is the field of each issue of one list of the validation result.
func issueNames(t *testing.T, result map[string]any, list string) []string {
	t.Helper()
	var names []string
	items, _ := result[list].([]any)
	for _, item := range items {
		entry, _ := item.(map[string]any)
		names = append(names, fmt.Sprint(entry["field"])+": "+fmt.Sprint(entry["issue"]))
	}
	return names
}

// TestGateRefusesAKeyInAPackageFile is the workflow of the person: a key in a
// file of the package. Validate and Publish both refuse, name the path, never
// repeat the key, and write nothing to the Catalog.
func TestGateRefusesAKeyInAPackageFile(t *testing.T) {
	pool := newSkillPublishPool(t)
	store := newMemBlobs()
	router := newRouter(skillpublish.NewHandler(pool).WithObjectStore(store))
	skillID, versionID := seedSkill(t, pool, userProjectID, "pr-reviewer", goodDescription, goodInstructions, []string{"review"})
	seedPackage(t, pool, store, userProjectID, versionID, append([]packageFile{
		{path: secretFilePath, data: []byte("Call the service with api_key: " + leakedKey + "\n")},
	}, packageFor4958...))

	validate := do(t, router, http.MethodPost, validatePath(skillID, versionID), map[string]any{"version_name": "v1.0-initial"})
	if validate.Code != http.StatusUnprocessableEntity {
		t.Fatalf("validate status = %d, want 422 (body %s)", validate.Code, validate.Body.String())
	}
	critical := issueNames(t, decode(t, validate), "critical_issues")
	if len(critical) != 1 || !strings.HasPrefix(critical[0], "file:"+secretFilePath+":") {
		t.Errorf("critical issues = %v, want one that names the path %q", critical, secretFilePath)
	}
	if token, _ := decode(t, validate)["validation_token"].(string); token != "" {
		t.Error("a FAIL validation minted a token")
	}

	publish := do(t, router, http.MethodPost, publishPath(skillID, versionID), map[string]any{"version_name": "v1.0-initial"})
	if publish.Code != http.StatusBadRequest {
		t.Fatalf("publish status = %d, want 400 (body %s)", publish.Code, publish.Body.String())
	}
	for label, body := range map[string]string{"validate": validate.Body.String(), "publish": publish.Body.String()} {
		if strings.Contains(body, leakedKey) {
			t.Errorf("the %s answer repeats the key", label)
		}
	}
	if count := countRows(t, pool, fmt.Sprintf(`SELECT COUNT(*) FROM %s.skill_versions`, publicSchema)); count != 0 {
		t.Errorf("catalog versions after a refused publish = %d, want 0", count)
	}
}

// TestGateRefusesAKeyInTheSettings: the front matter and the run settings are
// readable in the Catalog, so a key in either stops the publish.
func TestGateRefusesAKeyInTheSettings(t *testing.T) {
	for column, field := range map[string]string{"frontmatter_json": "frontmatter", "run_settings": "run_settings"} {
		t.Run(column, func(t *testing.T) {
			pool := newSkillPublishPool(t)
			router := newRouter(skillpublish.NewHandler(pool).WithObjectStore(newMemBlobs()))
			skillID, versionID := seedSkill(t, pool, userProjectID, "pr-reviewer", goodDescription, goodInstructions, []string{"review"})
			if _, err := pool.Exec(context.Background(), fmt.Sprintf(
				`UPDATE %s.skill_versions SET %s = $2::jsonb WHERE id = $1`, userSchema, column), versionID,
				fmt.Sprintf(`{"license": "password: %s"}`, leakedKey)); err != nil {
				t.Fatalf("seed: %v", err)
			}
			validate := do(t, router, http.MethodPost, validatePath(skillID, versionID), map[string]any{"version_name": "v1.0-initial"})
			if validate.Code != http.StatusUnprocessableEntity {
				t.Fatalf("validate status = %d, want 422 (body %s)", validate.Code, validate.Body.String())
			}
			if critical := issueNames(t, decode(t, validate), "critical_issues"); len(critical) != 1 || !strings.HasPrefix(critical[0], field+":") {
				t.Errorf("critical issues = %v, want one for %s", critical, field)
			}
			if strings.Contains(validate.Body.String(), leakedKey) {
				t.Error("the answer repeats the key")
			}
		})
	}
}

// TestGateWarnsAboutFilesItCannotRead: a binary file is not scanned. It is a
// warning that names the file, and a second warning says that the files go to
// the Catalog, with their number.
func TestGateWarnsAboutFilesItCannotRead(t *testing.T) {
	pool := newSkillPublishPool(t)
	store := newMemBlobs()
	router := newRouter(skillpublish.NewHandler(pool).WithObjectStore(store))
	skillID, versionID := seedSkill(t, pool, userProjectID, "pr-reviewer", goodDescription, goodInstructions, []string{"review"})
	seedPackage(t, pool, store, userProjectID, versionID, packageFor4958)
	seedBinaryFile(t, pool, store, versionID, binaryFilePath, []byte{0x89, 'P', 'N', 'G', 0x00, 0x01})

	validate := do(t, router, http.MethodPost, validatePath(skillID, versionID), map[string]any{"version_name": "v1.0-initial"})
	if validate.Code != http.StatusOK {
		t.Fatalf("validate status = %d, want 200 (body %s)", validate.Code, validate.Body.String())
	}
	warnings := strings.Join(issueNames(t, decode(t, validate), "warnings"), "\n")
	if !strings.Contains(warnings, binaryFilePath) {
		t.Errorf("warnings do not name the binary file %q:\n%s", binaryFilePath, warnings)
	}
	if want := fmt.Sprintf("%d package file(s) go to the Catalog", len(packageFor4958)+1); !strings.Contains(warnings, want) {
		t.Errorf("warnings do not say %q:\n%s", want, warnings)
	}
}

// TestGateStopsOnAFileItCannotRead: a text file whose blob is gone cannot be
// checked, so the publish stops.
func TestGateStopsOnAFileItCannotRead(t *testing.T) {
	pool := newSkillPublishPool(t)
	store := newMemBlobs()
	router := newRouter(skillpublish.NewHandler(pool).WithObjectStore(store))
	skillID, versionID := seedSkill(t, pool, userProjectID, "pr-reviewer", goodDescription, goodInstructions, []string{"review"})
	seedPackage(t, pool, store, userProjectID, versionID, packageFor4958)
	store.mu.Lock()
	store.items = map[string][]byte{}
	store.mu.Unlock()

	validate := do(t, router, http.MethodPost, validatePath(skillID, versionID), map[string]any{"version_name": "v1.0-initial"})
	if validate.Code != http.StatusUnprocessableEntity {
		t.Fatalf("validate status = %d, want 422 (body %s)", validate.Code, validate.Body.String())
	}
	if critical := issueNames(t, decode(t, validate), "critical_issues"); len(critical) != len(packageFor4958) {
		t.Errorf("critical issues = %v, want one per unreadable file", critical)
	}
}

// TestTokenPinsThePackage: a token approves the files, the front matter and the
// run settings it saw. A change after the validation, or a token of the form
// before the pin, is refused with a request to validate again.
func TestTokenPinsThePackage(t *testing.T) {
	changes := map[string]func(t *testing.T, pool *pgxpool.Pool, store *memBlobs, versionID objectids.SkillVersionID){
		"a file is added": func(t *testing.T, pool *pgxpool.Pool, store *memBlobs, versionID objectids.SkillVersionID) {
			other := []byte("# Guide\nChanged after the validation.\n")
			seedBinaryFile(t, pool, store, versionID, "extra/new.md", other)
		},
		"the run settings change": func(t *testing.T, pool *pgxpool.Pool, _ *memBlobs, versionID objectids.SkillVersionID) {
			if _, err := pool.Exec(context.Background(), fmt.Sprintf(
				`UPDATE %s.skill_versions SET run_settings = '{"ignore_project_context": false}' WHERE id = $1`, userSchema), versionID); err != nil {
				t.Fatalf("change: %v", err)
			}
		},
		"the front matter changes": func(t *testing.T, pool *pgxpool.Pool, _ *memBlobs, versionID objectids.SkillVersionID) {
			if _, err := pool.Exec(context.Background(), fmt.Sprintf(
				`UPDATE %s.skill_versions SET frontmatter_json = '{"license": "GPL"}' WHERE id = $1`, userSchema), versionID); err != nil {
				t.Fatalf("change: %v", err)
			}
		},
		"a file changes under the same path": func(t *testing.T, pool *pgxpool.Pool, _ *memBlobs, versionID objectids.SkillVersionID) {
			if _, err := pool.Exec(context.Background(), fmt.Sprintf(
				`UPDATE %s.skill_version_files SET sha256 = repeat('a', 64) WHERE skill_version_id = $1 AND path = 'scripts/run.py'`, userSchema), versionID); err != nil {
				t.Fatalf("change: %v", err)
			}
		},
	}
	for name, change := range changes {
		t.Run(name, func(t *testing.T) {
			pool := newSkillPublishPool(t)
			store := newMemBlobs()
			router := newRouter(skillpublish.NewHandler(pool).WithObjectStore(store))
			skillID, versionID := seedSkill(t, pool, userProjectID, "pr-reviewer", goodDescription, goodInstructions, []string{"review"})
			seedPackage(t, pool, store, userProjectID, versionID, packageFor4958)

			validate := do(t, router, http.MethodPost, validatePath(skillID, versionID), map[string]any{"version_name": "v1.0-initial"})
			token, _ := decode(t, validate)["validation_token"].(string)
			if token == "" {
				t.Fatalf("validate issued no token (status %d, body %s)", validate.Code, validate.Body.String())
			}
			change(t, pool, store, versionID)

			publish := do(t, router, http.MethodPost, publishPath(skillID, versionID), map[string]any{"version_name": "v1.0-initial", "validation_token": token})
			if publish.Code != http.StatusBadRequest || !strings.Contains(publish.Body.String(), "validation_token_invalid") {
				t.Fatalf("publish with a stale token: status %d, body %s, want validation_token_invalid", publish.Code, publish.Body.String())
			}
			if !strings.Contains(publish.Body.String(), "Validate again") {
				t.Errorf("the refusal does not ask to validate again: %s", publish.Body.String())
			}
			if count := countRows(t, pool, fmt.Sprintf(`SELECT COUNT(*) FROM %s.skill_versions`, publicSchema)); count != 0 {
				t.Errorf("catalog versions after a refused publish = %d, want 0", count)
			}
		})
	}

	t.Run("a token of the old form", func(t *testing.T) {
		pool := newSkillPublishPool(t)
		store := newMemBlobs()
		handler := skillpublish.NewHandler(pool).WithObjectStore(store)
		router := newRouter(handler)
		skillID, versionID := seedSkill(t, pool, userProjectID, "pr-reviewer", goodDescription, goodInstructions, []string{"review"})
		seedPackage(t, pool, store, userProjectID, versionID, packageFor4958)
		old := handler.IssueOldFormTokenForTest(fmt.Sprint(versionID), "pr-reviewer", goodDescription, goodInstructions)
		publish := do(t, router, http.MethodPost, publishPath(skillID, versionID), map[string]any{"version_name": "v1.0-initial", "validation_token": old})
		if publish.Code != http.StatusBadRequest || !strings.Contains(publish.Body.String(), "Validate again") {
			t.Fatalf("publish with an old token: status %d, body %s, want a request to validate again", publish.Code, publish.Body.String())
		}
	})

	t.Run("an unchanged package publishes with its token", func(t *testing.T) {
		pool := newSkillPublishPool(t)
		store := newMemBlobs()
		router := newRouter(skillpublish.NewHandler(pool).WithObjectStore(store))
		skillID, versionID := seedSkill(t, pool, userProjectID, "pr-reviewer", goodDescription, goodInstructions, []string{"review"})
		seedPackage(t, pool, store, userProjectID, versionID, packageFor4958)
		validate := do(t, router, http.MethodPost, validatePath(skillID, versionID), map[string]any{"version_name": "v1.0-initial"})
		token, _ := decode(t, validate)["validation_token"].(string)
		publish := do(t, router, http.MethodPost, publishPath(skillID, versionID), map[string]any{"version_name": "v1.0-initial", "validation_token": token})
		if publish.Code != http.StatusOK {
			t.Fatalf("publish status = %d, want 200 (body %s)", publish.Code, publish.Body.String())
		}
	})
}
