package skills_test

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	handler "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/skills"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

// conflictRepo is a skills repository with the import conflict methods. It
// records what the handler asked and answers what the test set.
type conflictRepo struct {
	*mockSkillRepo
	checkNames   []string
	checkUpdate  bool
	checkResult  handler.NameCheckResult
	imports      []handler.ImportChoice
	importResult handler.ImportChoiceResult
	importErr    error
}

func (c *conflictRepo) CheckNames(_ context.Context, _ string, names []string, canUpdate bool) (handler.NameCheckResult, error) {
	c.checkNames, c.checkUpdate = names, canUpdate
	return c.checkResult, nil
}

func (c *conflictRepo) ImportWithChoice(_ context.Context, _ string, _ objectids.UserID, in handler.ImportChoice) (handler.ImportChoiceResult, error) {
	c.imports = append(c.imports, in)
	return c.importResult, c.importErr
}

type conflictHarness struct {
	repo   *conflictRepo
	router *chi.Mux
	slot   *audit.AnnotationSlot
}

func newConflictHarness(t *testing.T, canUpdate bool) *conflictHarness {
	t.Helper()
	return newConflictHarnessListing(t, canUpdate, true)
}

func newConflictHarnessListing(t *testing.T, canUpdate, canList bool) *conflictHarness {
	t.Helper()
	repo := &conflictRepo{mockSkillRepo: &mockSkillRepo{}}
	h := &conflictHarness{repo: repo}
	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			ctx, slot := audit.ContextWithAnnotationSlot(auth.ContextWithUser(req.Context(), auth.User{ID: "00000000-0000-0000-0000-000000000041", UserID: "00000000-0000-0000-0000-000000000041"}))
			h.slot = slot
			next.ServeHTTP(w, req.WithContext(ctx))
		})
	})
	skills := handler.NewHandler(repo,
		handler.WithUpdatePermission(func(*http.Request, string) (bool, error) { return canUpdate, nil }),
		handler.WithListPermission(func(*http.Request, string) (bool, error) { return canList, nil }))
	r.Post("/import/{projectID}", skills.Import)
	r.Post("/check/{projectID}", skills.CheckNames)
	h.router = r
	return h
}

func (h *conflictHarness) importFile(t *testing.T, filename, content string, fields map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	buf := &bytes.Buffer{}
	w := multipart.NewWriter(buf)
	fw, err := w.CreateFormFile("file", filename)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = fw.Write([]byte(content))
	for k, v := range fields {
		if err := w.WriteField(k, v); err != nil {
			t.Fatal(err)
		}
	}
	_ = w.Close()
	req := httptest.NewRequest(http.MethodPost, "/import/7", buf)
	req.Header.Set("Content-Type", w.FormDataContentType())
	rec := httptest.NewRecorder()
	h.router.ServeHTTP(rec, req)
	return rec
}

func (h *conflictHarness) check(body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/check/7", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.router.ServeHTTP(rec, req)
	return rec
}

func oneSkillResult(outcome, savedVersion string) handler.ImportChoiceResult {
	return handler.ImportChoiceResult{
		Skills:   []handler.Skill{{ID: "00000000-0000-0000-0000-000000000042", Name: "Code Review", Type: "skill"}},
		Outcomes: []handler.ImportOutcome{{SkillID: "00000000-0000-0000-0000-000000000042", Name: "Code Review", Outcome: outcome, SavedVersionName: savedVersion}},
	}
}

func TestSkillNameCheck_AnswersWhatTheRepositoryFoundAndNeverNull(t *testing.T) {
	h := newConflictHarness(t, true)
	rec := h.check(`{"names":["Code Review","Other"]}`)
	if rec.Code != http.StatusOK || !h.repo.checkUpdate || len(h.repo.checkNames) != 2 {
		t.Fatalf("%d %s update=%v names=%v", rec.Code, rec.Body.String(), h.repo.checkUpdate, h.repo.checkNames)
	}
	if body := rec.Body.String(); !strings.Contains(body, `"matches":[]`) || !strings.Contains(body, `"suggested_names":[]`) {
		t.Fatalf("an empty answer must carry empty lists, got %s", body)
	}
	if rec := newConflictHarness(t, false).check(`{"names":["a"]}`); rec.Code != http.StatusOK {
		t.Fatalf("without the update permission the check still answers: %d", rec.Code)
	}
}

func TestSkillNameCheck_NamesNoSkillToACallerWhoMayNotListSkills(t *testing.T) {
	h := newConflictHarnessListing(t, true, false)
	rec := h.check(`{"names":["Code Review"]}`)
	if rec.Code != http.StatusOK || len(h.repo.checkNames) != 0 {
		t.Fatalf("%d %s: the repository was asked %v", rec.Code, rec.Body.String(), h.repo.checkNames)
	}
	if body := rec.Body.String(); !strings.Contains(body, `"matches":[]`) {
		t.Fatalf("a caller who may not list skills must get no match, got %s", body)
	}
}

func TestSkillNameCheck_RefusesBadBodies(t *testing.T) {
	h := newConflictHarness(t, true)
	tooMany, _ := json.Marshal(map[string]any{"names": make([]string, handler.MaxNameChecks+1)})
	for name, body := range map[string]string{
		"not json": `names`, "missing names": `{}`, "null names": `{"names":null}`, "too many": string(tooMany),
	} {
		if rec := h.check(body); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body.String())
		}
	}
	if len(h.repo.checkNames) != 0 {
		t.Error("a refused body reached the repository")
	}
	// A repository without the check answers 501, never an empty list.
	plain := handler.NewHandler(&mockSkillRepo{})
	rec := httptest.NewRecorder()
	plain.CheckNames(rec, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"names":["a"]}`)))
	if rec.Code != http.StatusNotImplemented {
		t.Fatalf("no repository: %d", rec.Code)
	}
}

func TestSkillImport_WithoutOnConflictNeverAsks(t *testing.T) {
	h := newConflictHarness(t, true)
	rec := h.importFile(t, "reviewer.md", validSkillMD, nil)
	if rec.Code != http.StatusCreated || len(h.repo.imports) != 0 {
		t.Fatalf("today's path: %d %s, conflict repository called %d times", rec.Code, rec.Body.String(), len(h.repo.imports))
	}
	if rec := h.importFile(t, "reviewer.md", validSkillMD, map[string]string{"on_conflict": "overwrite"}); rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown on_conflict: %d", rec.Code)
	}
}

func TestSkillImport_AskAnswers409WithTheMatchesAndWritesNothing(t *testing.T) {
	h := newConflictHarness(t, true)
	h.repo.importErr = &handler.ImportConflictError{
		Code: handler.CodeSkillNameExists, Message: `A skill named "code-reviewer" already exists`,
		Matches:        []handler.NameMatch{{Name: "code-reviewer", ID: "00000000-0000-0000-0000-000000000042", ExistingName: "code-reviewer", Exact: true, CanReplace: true}},
		SuggestedNames: []handler.SuggestedName{{Name: "code-reviewer", SuggestedName: "code-reviewer-2"}},
	}
	rec := h.importFile(t, "reviewer.md", validSkillMD, map[string]string{"on_conflict": "ask"})
	if rec.Code != http.StatusConflict {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	var body handler.ImportConflictError
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body.Code != "skill_name_exists" ||
		len(body.Matches) != 1 || body.Matches[0].ID != "00000000-0000-0000-0000-000000000042" || body.SuggestedNames[0].SuggestedName != "code-reviewer-2" {
		t.Fatalf("body = %s (%v)", rec.Body.String(), err)
	}
	if got := h.repo.imports[0]; got.Mode != handler.OnConflictAsk || len(got.Packages) != 1 || got.Packages[0].Name != "code-reviewer" {
		t.Fatalf("choice = %+v", got)
	}
	if _, present := h.slot.Read(); present {
		t.Error("a refused import must not annotate the audit row as a write")
	}
}

func TestSkillImport_ReplaceNeedsATargetAndTheUpdatePermission(t *testing.T) {
	h := newConflictHarness(t, true)
	if rec := h.importFile(t, "reviewer.md", validSkillMD, map[string]string{"on_conflict": "replace"}); rec.Code != http.StatusBadRequest {
		t.Fatalf("no target_id: %d", rec.Code)
	}
	if rec := h.importFile(t, "reviewer.md", validSkillMD, map[string]string{"on_conflict": "replace", "target_id": "abc"}); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad target_id: %d", rec.Code)
	}
	denied := newConflictHarness(t, false)
	rec := denied.importFile(t, "reviewer.md", validSkillMD, map[string]string{"on_conflict": "replace", "target_id": "00000000-0000-0000-0000-000000000042", "expected_base": "abc"})
	if rec.Code != http.StatusForbidden || len(denied.repo.imports) != 0 {
		t.Fatalf("no update permission: %d, repository called %d times", rec.Code, len(denied.repo.imports))
	}
	// Asking and duplicating need no update permission.
	denied.repo.importResult = oneSkillResult("duplicated", "")
	if rec := denied.importFile(t, "reviewer.md", validSkillMD, map[string]string{"on_conflict": "duplicate"}); rec.Code != http.StatusCreated {
		t.Fatalf("duplicate without update permission: %d %s", rec.Code, rec.Body.String())
	}
	// A permission check that fails is an error, not a yes.
	broken := handler.NewHandler(&conflictRepo{mockSkillRepo: &mockSkillRepo{}},
		handler.WithUpdatePermission(func(*http.Request, string) (bool, error) { return true, errors.New("resolver down") }),
		handler.WithListPermission(func(*http.Request, string) (bool, error) { return true, nil }))
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"names":["a"]}`))
	rec = httptest.NewRecorder()
	broken.CheckNames(rec, req)
	if rec.Code < 500 {
		t.Fatalf("failed permission check answered %d", rec.Code)
	}
}

func TestSkillImport_ReplaceAnswers200WithTheSavedVersionAndAnnotatesTheAuditRow(t *testing.T) {
	h := newConflictHarness(t, true)
	h.repo.importResult = oneSkillResult("replaced", "before-import-20261223-093000")
	rec := h.importFile(t, "reviewer.md", validSkillMD, map[string]string{"on_conflict": "replace", "target_id": "00000000-0000-0000-0000-000000000042", "expected_base": "abc"})
	if rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	var body map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	if body["id"] != "00000000-0000-0000-0000-000000000042" || body["outcome"] != "replaced" || body["saved_version_name"] != "before-import-20261223-093000" {
		t.Fatalf("body = %v", body)
	}
	got := h.repo.imports[0]
	if got.Mode != handler.OnConflictReplace || got.TargetID != "00000000-0000-0000-0000-000000000042" || got.ExpectedBase != "abc" || !got.CanUpdate {
		t.Fatalf("choice = %+v", got)
	}
	annotation, present := h.slot.Read()
	if !present || annotation.EntityType != "skill" || annotation.EntityGUID == nil || *annotation.EntityGUID != objectids.ObjectID(objectids.SkillIDFromTestNumber(42)) ||
		!strings.Contains(annotation.Action, "Replaced skill") || !strings.Contains(annotation.Action, "before-import-20261223-093000") {
		t.Fatalf("audit annotation = %+v present=%v", annotation, present)
	}
}

func TestSkillImport_DuplicateAnswers201WithTheFinalName(t *testing.T) {
	h := newConflictHarness(t, true)
	res := oneSkillResult("duplicated", "")
	res.Skills[0].Name = "code-reviewer-2"
	h.repo.importResult = res
	rec := h.importFile(t, "reviewer.md", validSkillMD, map[string]string{"on_conflict": "duplicate"})
	if rec.Code != http.StatusCreated || !strings.Contains(rec.Body.String(), `"name":"code-reviewer-2"`) ||
		!strings.Contains(rec.Body.String(), `"outcome":"duplicated"`) {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	if annotation, _ := h.slot.Read(); !strings.Contains(annotation.Action, "Imported skill") {
		t.Errorf("annotation = %+v", annotation)
	}
}

func TestSkillImport_ChoiceFieldsAlsoComeInAJSONBody(t *testing.T) {
	h := newConflictHarness(t, true)
	h.repo.importResult = oneSkillResult("created", "")
	payload, _ := json.Marshal(map[string]string{"content": validSkillMD, "filename": "reviewer.md", "on_conflict": "ask"})
	req := httptest.NewRequest(http.MethodPost, "/import/7", bytes.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.router.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated || len(h.repo.imports) != 1 || h.repo.imports[0].Mode != handler.OnConflictAsk {
		t.Fatalf("%d %s %+v", rec.Code, rec.Body.String(), h.repo.imports)
	}
}

func TestSkillImport_ArchiveCarriesResultsForEachSkill(t *testing.T) {
	h := newConflictHarness(t, true)
	h.repo.importResult = oneSkillResult("created", "")
	buf := &bytes.Buffer{}
	zw := zip.NewWriter(buf)
	fw, _ := zw.Create("code-reviewer/SKILL.md")
	_, _ = fw.Write([]byte(validSkillMD))
	_ = zw.Close()
	rec := h.importFile(t, "reviewer.zip", buf.String(), map[string]string{"on_conflict": "ask"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	var body struct {
		Results []handler.ImportOutcome `json:"results"`
		Outcome string                  `json:"outcome"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || len(body.Results) != 1 || body.Outcome != "created" {
		t.Fatalf("body = %s (%v)", rec.Body.String(), err)
	}
}

// Replace overwrites text people read, so it only runs against the state the
// person saw: without expected_base the answer is 400 with a message that names
// the field, and the repository is never called.
func TestSkillImport_ReplaceWithoutExpectedBaseIs400AndWritesNothing(t *testing.T) {
	h := newConflictHarness(t, true)
	for name, fields := range map[string]map[string]string{
		"absent": {"on_conflict": "replace", "target_id": "00000000-0000-0000-0000-000000000042"},
		"blank":  {"on_conflict": "replace", "target_id": "00000000-0000-0000-0000-000000000042", "expected_base": "  "},
	} {
		rec := h.importFile(t, "reviewer.md", validSkillMD, fields)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "expected_base is required") {
			t.Fatalf("%s: %d %s", name, rec.Code, rec.Body.String())
		}
	}
	if len(h.repo.imports) != 0 {
		t.Fatalf("the repository was called %d times", len(h.repo.imports))
	}
}

// A plugin archive that replaces several skills carries one base_state for
// each of the others in expected_bases, as a form field or a JSON object.
func TestSkillImport_ExpectedBasesReachTheRepositoryFromFormAndJSON(t *testing.T) {
	h := newConflictHarness(t, true)
	h.repo.importResult = oneSkillResult("replaced", "before-import-20261223-093000")
	rec := h.importFile(t, "reviewer.md", validSkillMD, map[string]string{
		"on_conflict": "replace", "target_id": "00000000-0000-0000-0000-000000000042", "expected_base": "a", "expected_bases": `{"00000000-0000-0000-0000-000000000043":"b"}`,
	})
	if rec.Code != http.StatusOK || h.repo.imports[0].ExpectedBases["00000000-0000-0000-0000-000000000043"] != "b" {
		t.Fatalf("form: %d %s %+v", rec.Code, rec.Body.String(), h.repo.imports)
	}
	payload, _ := json.Marshal(map[string]any{
		"content": validSkillMD, "filename": "reviewer.md", "on_conflict": "replace", "target_id": "00000000-0000-0000-0000-000000000042",
		"expected_base": "a", "expected_bases": map[string]string{"44": "c"},
	})
	req := httptest.NewRequest(http.MethodPost, "/import/7", bytes.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	h.router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || h.repo.imports[1].ExpectedBases["44"] != "c" {
		t.Fatalf("json: %d %s %+v", rec.Code, rec.Body.String(), h.repo.imports)
	}
	bad := h.importFile(t, "reviewer.md", validSkillMD, map[string]string{
		"on_conflict": "replace", "target_id": "00000000-0000-0000-0000-000000000042", "expected_base": "a", "expected_bases": `[1]`,
	})
	if bad.Code != http.StatusBadRequest || len(h.repo.imports) != 2 {
		t.Fatalf("bad expected_bases: %d", bad.Code)
	}
}

// A caller who may create skills but not list them is told that the name is
// taken, and nothing about which skills exist.
func TestSkillImport_ConflictToACallerWhoMayNotListNamesNoSkill(t *testing.T) {
	for _, code := range []string{handler.CodeSkillNameExists, handler.CodeSkillTargetChanged} {
		h := newConflictHarnessListing(t, true, false)
		h.repo.importErr = &handler.ImportConflictError{
			Code: code, Message: `A skill named "code-reviewer" already exists`,
			Matches:        []handler.NameMatch{{Name: "code-reviewer", ID: "00000000-0000-0000-0000-000000000042", ExistingName: "code-reviewer", BaseState: "secret-state", CanReplace: true}},
			SuggestedNames: []handler.SuggestedName{{Name: "code-reviewer", SuggestedName: "code-reviewer-2"}},
		}
		fields := map[string]string{"on_conflict": "ask"}
		if code == handler.CodeSkillTargetChanged {
			fields = map[string]string{"on_conflict": "replace", "target_id": "00000000-0000-0000-0000-000000000042", "expected_base": "x"}
		}
		rec := h.importFile(t, "reviewer.md", validSkillMD, fields)
		body := rec.Body.String()
		if rec.Code != http.StatusConflict || !strings.Contains(body, code) {
			t.Fatalf("%s: %d %s", code, rec.Code, body)
		}
		for _, leak := range []string{"00000000-0000-0000-0000-000000000042", "secret-state", "created_at", "code-reviewer-2", "matches", "suggested_names"} {
			if strings.Contains(body, leak) {
				t.Fatalf("%s: the answer to a caller who may not list skills holds %q: %s", code, leak, body)
			}
		}
	}
}
