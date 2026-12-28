package evaluation_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/evaluation"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

func expectText(t *testing.T, got *string, want string) {
	t.Helper()
	if got == nil || *got != want {
		t.Fatalf("expected output = %v, want %q", got, want)
	}
}

func TestParseCaseImportReadsCSV(t *testing.T) {
	t.Parallel()
	// A byte-order mark, CRLF, a quoted comma, a doubled quote, a line break
	// inside a cell, other column order and case, and empty spreadsheet rows.
	file := "\ufeffExpected_Output,INPUT\r\n" +
		"\"Rome, of course\",\"Say \"\"the capital\"\"\r\nof Italy\"\r\n" +
		",What is new?\r\n" +
		",\r\n"
	cases, err := evaluation.ParseCaseImport("Cases.CSV", []byte(file))
	if err != nil {
		t.Fatal(err)
	}
	if len(cases) != 2 {
		t.Fatalf("got %d cases, want 2: %+v", len(cases), cases)
	}
	if want := "Say \"the capital\"\nof Italy"; cases[0].Input != want {
		t.Errorf("input = %q, want %q", cases[0].Input, want)
	}
	expectText(t, cases[0].ExpectedOutput, "Rome, of course")
	if cases[1].ExpectedOutput != nil {
		t.Errorf("an empty cell became the expected answer %q; the judge would fail every answer", *cases[1].ExpectedOutput)
	}
}

func TestParseCaseImportReadsJSON(t *testing.T) {
	t.Parallel()
	cases, err := evaluation.ParseCaseImport("cases.json", []byte("\ufeff[\r\n"+
		`{"input":"Capital of {{country}}?","expected_output":"Madrid","variables":{"country":"Spain"}},{"input":"b","expected_output":""}]`))
	if err != nil {
		t.Fatal(err)
	}
	if len(cases) != 2 || cases[0].Variables["country"] != "Spain" || cases[1].ExpectedOutput != nil {
		t.Fatalf("cases = %+v", cases)
	}
	expectText(t, cases[0].ExpectedOutput, "Madrid")
}

func TestParseCaseImportRefusesAWholeFile(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("x", evaluation.MaxCaseInputBytes+1)
	rows := func(count int) string { return "input\n" + strings.Repeat("q\n", count) }
	for name, test := range map[string]struct {
		file, content string
		status        int
		message       string
	}{
		"other type":          {"cases.jsonl", `{}`, 400, ".csv or .json"},
		"not UTF-8":           {"c.csv", "input\ncaf\xe9\n", 400, "UTF-8"},
		"UTF-16":              {"c.csv", "\xff\xfei\x00n\x00", 400, "UTF-8"},
		"empty":               {"c.csv", " \n", 400, "empty"},
		"header alone":        {"c.csv", "input,expected_output\n", 400, "no cases"},
		"no header":           {"c.csv", "What is new?,Nothing\n", 400, "name the columns"},
		"input missing":       {"c.csv", "expected_output\nRome\n", 400, `"input" is missing`},
		"unknown column":      {"c.csv", "input,notes\na,b\n", 400, `"notes"`},
		"column twice":        {"c.csv", "input,input\na,b\n", 400, "more than once"},
		"cell count":          {"c.csv", "input,expected_output\na,b\nc,d,e\n", 400, "row 2 (line 3)"},
		"blank input":         {"c.csv", "input,expected_output\na,b\n ,d\n", 400, "row 2 (line 3)"},
		"unnamed column":      {"c.csv", "input,\na,b\n", 400, "row 1"},
		"open quote":          {"c.csv", "input\na\n\"b\n", 400, "line 3"},
		"input too long":      {"c.csv", "input\na\n" + long + "\n", 400, "row 2"},
		"expected too long":   {"c.csv", "input,expected_output\na," + long + "\n", 400, "row 1"},
		"over the cap":        {"c.csv", rows(evaluation.MaxCasesPerDataset + 1), 409, "11 cases"},
		"JSON syntax":         {"c.json", "[\n{\"input\":\"a\"},\n{\"input\":}]", 400, "line 3"},
		"JSON object":         {"c.json", `{"input":"a"}`, 400, "array"},
		"JSON empty array":    {"c.json", `[]`, 400, "no cases"},
		"JSON row null":       {"c.json", `[{"input":"a"},null]`, 400, "row 2"},
		"JSON input missing":  {"c.json", `[{"input":"a"},{"expected_output":"b"}]`, 400, "row 2"},
		"JSON input number":   {"c.json", `[{"input":7}]`, 400, "row 1: input must be text"},
		"JSON unknown field":  {"c.json", `[{"input":"a","source_type":"manual"}]`, 400, "source_type"},
		"JSON NUL character":  {"c.json", `[{"input":"a\u0000"}]`, 400, "row 1"},
		"JSON over the cap":   {"c.json", "[" + strings.Repeat(`{"input":"a"},`, 10) + `{"input":"a"}]`, 409, "11 cases"},
		"JSON trailing value": {"c.json", `[{"input":"a"}] []`, 400, "not valid JSON"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cases, err := evaluation.ParseCaseImport(test.file, []byte(test.content))
			var refused *apierr.APIError
			if !errors.As(err, &refused) {
				t.Fatalf("err = %v, cases = %d; want a refusal", err, len(cases))
			}
			if refused.Status != test.status || !strings.Contains(refused.Message, test.message) {
				t.Errorf("refusal = %d %q, want %d with %q", refused.Status, refused.Message, test.status, test.message)
			}
			if cases != nil {
				t.Errorf("a refused file still answered %d cases", len(cases))
			}
		})
	}
}

// sourceRepo records what the handlers pass to the store.
type sourceRepo struct {
	evaluation.DatasetRepository
	imported  []evaluation.CaseWriteInput
	filter    evaluation.CaseTurnFilter
	messageID string
	confirmed bool
	calls     int
}

func (r *sourceRepo) ImportCases(_ context.Context, _, _ string, cases []evaluation.CaseWriteInput) ([]evaluation.DatasetCase, error) {
	r.calls++
	r.imported = cases
	return make([]evaluation.DatasetCase, len(cases)), nil
}

func (r *sourceRepo) ListCaseTurns(_ context.Context, _ string, filter evaluation.CaseTurnFilter) (evaluation.CaseTurnPage, error) {
	r.calls++
	r.filter = filter
	return evaluation.CaseTurnPage{}, nil
}

func (r *sourceRepo) AddCaseFromTurn(_ context.Context, _, _, messageID string, copyPrivate bool) (evaluation.DatasetCase, error) {
	r.calls++
	r.messageID, r.confirmed = messageID, copyPrivate
	return evaluation.DatasetCase{}, nil
}

func sourceRouter(repo evaluation.DatasetRepository) http.Handler {
	handler := evaluation.NewDatasetHandler(repo)
	r := chi.NewRouter()
	r.Post("/import/{projectID}/{datasetID}", handler.ImportCases)
	r.Get("/sources/{projectID}/{applicationID}", handler.ListCaseTurns)
	r.Post("/promote/{projectID}/{datasetID}", handler.AddCaseFromTurn)
	return r
}

func postFile(t *testing.T, router http.Handler, filename string, content []byte) *httptest.ResponseRecorder {
	t.Helper()
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	part, err := form.CreateFormFile("file", filename)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = part.Write(content)
	_ = form.Close()
	request := httptest.NewRequest(http.MethodPost, "/import/00000000-0000-0000-0000-000000000001/00000000-0000-0000-0000-000000000005", &body)
	request.Header.Set("Content-Type", form.FormDataContentType())
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, request)
	return recorder
}

func TestImportRouteStoresTheFileOrNothing(t *testing.T) {
	t.Parallel()
	repo := &sourceRepo{}
	response := postFile(t, sourceRouter(repo), "cases.csv", []byte("input,expected_output\na,b\nc,d\n"))
	var answer struct {
		Imported int               `json:"imported"`
		Cases    []json.RawMessage `json:"cases"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil || response.Code != http.StatusCreated ||
		answer.Imported != 2 || len(answer.Cases) != 2 || len(repo.imported) != 2 {
		t.Fatalf("import answered %d %s, stored %d", response.Code, response.Body, len(repo.imported))
	}

	repo = &sourceRepo{}
	if response := postFile(t, sourceRouter(repo), "cases.csv", []byte("input,expected_output\na,b\n,d\n")); response.Code != http.StatusBadRequest {
		t.Fatalf("a bad row answered %d", response.Code)
	}
	for _, size := range []int{evaluation.MaxImportFileBytes + 1, 2 * evaluation.MaxImportFileBytes} {
		if response := postFile(t, sourceRouter(repo), "cases.csv", bytes.Repeat([]byte("a"), size)); response.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("a file of %d bytes answered %d, want 413: %s", size, response.Code, response.Body)
		}
	}
	if response := do(t, sourceRouter(repo), http.MethodPost, "/import/00000000-0000-0000-0000-000000000001/00000000-0000-0000-0000-000000000005", `{}`); response.Code != http.StatusBadRequest {
		t.Fatalf("a JSON body answered %d", response.Code)
	}
	if repo.calls != 0 {
		t.Fatalf("a refused import reached the store %d times", repo.calls)
	}
}

func TestCaseTurnRoutesTakeOnlyBoundedInput(t *testing.T) {
	t.Parallel()
	repo := &sourceRepo{}
	router := sourceRouter(repo)
	response := do(t, router, http.MethodGet, "/sources/00000000-0000-0000-0000-000000000001/00000000-0000-0000-0000-000000000009?kind=runs&query=%20canada%20&limit=5&offset=10", "")
	want := evaluation.CaseTurnFilter{ApplicationID: objectids.ApplicationIDFromTestNumber(9), Kind: evaluation.CaseTurnKindRuns, Query: "canada", Limit: 5, Offset: 10}
	if response.Code != http.StatusOK || repo.filter != want {
		t.Fatalf("list answered %d with the filter %+v", response.Code, repo.filter)
	}
	if !strings.Contains(response.Body.String(), `"rows":[]`) {
		t.Errorf("an empty page has no rows array: %s", response.Body)
	}
	const id = "0f8fad5b-d9cb-469f-a165-70867728950e"
	if response := do(t, router, http.MethodPost, "/promote/00000000-0000-0000-0000-000000000001/00000000-0000-0000-0000-000000000005", `{"message_id":"`+id+`"}`); response.Code != http.StatusCreated || repo.messageID != id || repo.confirmed {
		t.Fatalf("promote answered %d for %q, confirmed %v", response.Code, repo.messageID, repo.confirmed)
	}
	if do(t, router, http.MethodPost, "/promote/00000000-0000-0000-0000-000000000001/00000000-0000-0000-0000-000000000005", `{"message_id":"`+id+`","confirm_private_copy":true}`); !repo.confirmed {
		t.Fatal("the confirmation did not reach the store")
	}

	repo.calls = 0
	for _, path := range []string{
		"/sources/00000000-0000-0000-0000-000000000001/00000000-0000-0000-0000-000000000009?kind=all", "/sources/00000000-0000-0000-0000-000000000001/00000000-0000-0000-0000-000000000009?limit=51", "/sources/00000000-0000-0000-0000-000000000001/00000000-0000-0000-0000-000000000009?limit=0",
		"/sources/00000000-0000-0000-0000-000000000001/00000000-0000-0000-0000-000000000009?offset=-1", "/sources/00000000-0000-0000-0000-000000000001/00000000-0000-0000-0000-000000000009?offset=1001", "/sources/00000000-0000-0000-0000-000000000001/00000000-0000-0000-0000-000000000009?query=%00",
		fmt.Sprintf("/sources/00000000-0000-0000-0000-000000000001/00000000-0000-0000-0000-000000000009?query=%s", strings.Repeat("q", evaluation.MaxCaseTurnQueryRunes+1)),
	} {
		if response := do(t, router, http.MethodGet, path, ""); response.Code != http.StatusBadRequest {
			t.Errorf("GET %s answered %d, want 400", path, response.Code)
		}
	}
	// An application that is not a GUID (a number, text, upper case, the nil GUID)
	// answers like an application nobody has, and never reaches the store.
	for _, bad := range []string{"9", "x", "00000000-0000-0000-0000-00000000000A", "00000000-0000-0000-0000-000000000000"} {
		if response := do(t, router, http.MethodGet, "/sources/00000000-0000-0000-0000-000000000001/"+bad, ""); response.Code != http.StatusNotFound {
			t.Errorf("GET /sources/00000000-0000-0000-0000-000000000001/%s answered %d, want 404", bad, response.Code)
		}
	}
	// Text from the client is refused, not ignored.
	for _, body := range []string{`{}`, `{"message_id":"7"}`, `{"message_id":"` + id + `","input":"mine"}`} {
		if response := do(t, router, http.MethodPost, "/promote/00000000-0000-0000-0000-000000000001/00000000-0000-0000-0000-000000000005", body); response.Code != http.StatusBadRequest {
			t.Errorf("POST %s answered %d, want 400", body, response.Code)
		}
	}
	if repo.calls != 0 {
		t.Errorf("refused input reached the store %d times", repo.calls)
	}
}
