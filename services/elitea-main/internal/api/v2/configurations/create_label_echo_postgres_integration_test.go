package configurations_test

// The CREATE route's echo, against a real PostgreSQL.
//
// The defect: the create statement stored `label` and the response struct
// never carried it. The field is `omitempty`, so the key simply vanished from
// the 201 while both read routes served it — a client that rendered its list
// from the create's own answer showed a credential with no label until
// something else reloaded the row, and there was no error anywhere to say why.
//
// This is the same class as the `elitea_title`/`name` gap one field over in
// the same struct, and it is why the assertions below compare the ECHO with
// the STORED COLUMN rather than with the request body: an echo that agreed
// with the request while the column held something else is the other half of
// the same failure, and only the read-back can tell them apart.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/configurations"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
)

// TestCreateEchoesTheStoredLabel is the acceptance test.
func TestCreateEchoesTheStoredLabel(t *testing.T) {
	pool := newCreateEchoPool(t)
	router := createEchoRouter(pool)

	const title = "autotest_label_echo_cfg"
	const label = "autotest label echo"
	created := createEchoDo(t, router, map[string]any{
		"elitea_title": title,
		"label":        label,
		"type":         "figma",
		"section":      "credentials",
		"data":         map[string]any{},
	})
	if created.Code != http.StatusCreated {
		t.Fatalf("create status = %d, body = %s", created.Code, created.Body.String())
	}

	var echo map[string]any
	if err := json.Unmarshal(created.Body.Bytes(), &echo); err != nil {
		t.Fatalf("decode create response %q: %v", created.Body.String(), err)
	}
	// The KEY must be present, not merely equal. `omitempty` is what removed
	// it, so a test that read the value with a zero default would have passed
	// against the defect.
	raw, present := echo["label"]
	if !present {
		t.Fatalf("the create answered no label: %s", created.Body.String())
	}
	if raw != label {
		t.Errorf("echoed label = %#v, want %q", raw, label)
	}

	// …and the echo agrees with the column. The response is assembled in Go
	// from values the handler chose, so only the row says what the next reader
	// will find.
	id, ok := parseConfigurationID(echo["id"])
	if !ok {
		t.Fatalf("the create answered no id: %s", created.Body.String())
	}
	var stored string
	if err := pool.QueryRow(context.Background(), fmt.Sprintf(
		`SELECT COALESCE(label, '') FROM %q.configuration WHERE id = $1`,
		schemaOf(globalScopeProject)), id).Scan(&stored); err != nil {
		t.Fatalf("read back the created row: %v", err)
	}
	if stored != label {
		t.Errorf("stored label = %q, want %q", stored, label)
	}

	// The detail route already served the field. It is read here so the two
	// answers about one row are compared in one test: a client reads the
	// create's answer and then reloads through this route, and the pair
	// disagreeing is the bug the user actually saw.
	detail := createEchoRead(t, router, id)
	if detail["label"] != label {
		t.Errorf("the detail route says label = %#v and the create said %q", detail["label"], label)
	}
}

// TestCreateWithoutALabelIsRefused pins the other side of `omitempty`.
//
// A row with no label used to be created and to answer no `label` key, so a
// client could not tell "not set" from "set to nothing". That row can no
// longer exist: `label` is required by every type's own schema, and the create
// refuses a body that omits it (required_fields.go). The distinction the
// assertion below used to draw is therefore settled at the door instead, which
// is the only place it can be settled without inventing a value.
//
// The refusal is asserted THROUGH THE DATABASE — the project holds no row
// afterwards — because a 400 that still wrote is the failure this pair of
// tests exists to tell apart.
func TestCreateWithoutALabelIsRefused(t *testing.T) {
	pool := newCreateEchoPool(t)
	router := createEchoRouter(pool)

	const title = "autotest_no_label_cfg"
	created := createEchoDo(t, router, map[string]any{
		"elitea_title": title,
		"type":         "figma",
		"section":      "credentials",
		"data":         map[string]any{},
	})
	if created.Code != http.StatusBadRequest {
		t.Fatalf("create status = %d, body = %s", created.Code, created.Body.String())
	}
	if !strings.Contains(created.Body.String(), "label") {
		t.Errorf("the refusal must name the missing field: %s", created.Body.String())
	}

	var rows int
	if err := pool.QueryRow(context.Background(),
		fmt.Sprintf("SELECT count(*) FROM %s.configuration WHERE elitea_title = $1", schemaOf(globalScopeProject)),
		title).Scan(&rows); err != nil {
		t.Fatalf("count the rows the refusal must not have written: %v", err)
	}
	if rows != 0 {
		t.Errorf("a refused create wrote %d row(s)", rows)
	}
}

/* ── helpers ───────────────────────────────────────────────────────────── */

// createEchoRouter mounts the two compatibility routes this file exercises.
//
// No permission middleware: the gate is applied at the mount and covered
// there. What is under test is the answer a caller gets once admitted.
func createEchoRouter(pool *pgxpool.Pool) chi.Router {
	handler := configurations.NewHandler(pool,
		configurations.WithPublicProjectID(globalScopeProject))
	r := chi.NewRouter()
	r.Post("/configurations/configurations/{projectID}", handler.Create)
	r.Get("/configurations/configuration/{projectID}/{configID}", handler.Get)
	return r
}

func createEchoDo(t *testing.T, router chi.Router, body any) *httptest.ResponseRecorder {
	t.Helper()
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal body: %v", err)
	}
	target := fmt.Sprintf("/configurations/configurations/%s", globalScopeProject.String())
	request := httptest.NewRequest(http.MethodPost, target, bytes.NewReader(encoded))
	request.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, request)
	return recorder
}

func createEchoRead(t *testing.T, router chi.Router, id objectids.ConfigurationID) map[string]any {
	t.Helper()
	target := fmt.Sprintf("/configurations/configuration/%s/%s", globalScopeProject.String(), id)
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, target, nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("detail status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode detail %q: %v", recorder.Body.String(), err)
	}
	return body
}

// newCreateEchoPool opens an isolated converted database: the PRODUCTION
// migration chain, run to the end, with tenant 1 provisioned.
//
// Not this package's `newGlobalScopePool`, which builds the table from
// internal/db/schema/configuration_baseline.sql, the sqlc projection. The
// create is tested against the table the migrations build.
func newCreateEchoPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	return dbtest.New(t).Pool
}

// parseConfigurationID reads the id of an answered row.
func parseConfigurationID(value any) (objectids.ConfigurationID, bool) {
	text, _ := value.(string)
	return objectids.Param[objectids.ConfigurationID](text)
}
