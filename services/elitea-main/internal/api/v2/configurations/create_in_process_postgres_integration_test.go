package configurations_test

// The create and delete routes, run in process for a project restore (issue
// 3920). The restore writes saved credentials through them and through nothing
// else, so each rule of the route is tested here, against a real PostgreSQL.

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/configurations"
)

var restorePerson = objectids.UserIDFromTestNumber(7)

var allowedForRestore = []string{"credentials", "ai_credentials", "llm", "embedding", "image_generation", "asr", "tts", "vectorstorage", "storage"}

// Removing the call of the create route makes the row appear with a status that
// the file chose; this test fails when the row is written with a status_ok of
// true or without the mark, the author or the section of its type.
func TestACredentialIsWrittenThroughTheCreateRouteWithTheStatusOfTheRoute(t *testing.T) {
	pool := newCreateEchoPool(t)
	handler := configurations.NewHandler(pool, configurations.WithPublicProjectID(globalScopeProject))
	created, err := handler.CreateCredential(context.Background(), globalScopeProject, restorePerson, configurations.CredentialWrite{
		Title: "restored_figma", Label: "Restored figma", Type: "figma", Section: "credentials", Data: map[string]any{},
		Meta: map[string]any{"restored_by_job": "job-1"},
	}, allowedForRestore)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	var title, section, job string
	var status bool
	var author string
	if err := pool.QueryRow(context.Background(), fmt.Sprintf(
		`SELECT elitea_title, section, status_ok, meta ->> 'restored_by_job', author_id::text FROM %s.configuration WHERE id = $1`,
		schemaOf(globalScopeProject)), created.ID).Scan(&title, &section, &status, &job, &author); err != nil {
		t.Fatal(err)
	}
	if title != "restored_figma" || section != "credentials" || job != "job-1" || author != restorePerson.String() {
		t.Errorf("row: %q %q %q %q", title, section, job, author)
	}
	if status != created.StatusOK {
		t.Errorf("the answer says status_ok %v and the row %v", created.StatusOK, status)
	}
}

// Removing the section gate lets a hand-made file write a project setting
// through the credential path; removing the route's own checks lets a row with no
// label in. Each refusal writes nothing.
func TestTheCreateRouteRefusesWhatItRefusesAndWritesNothing(t *testing.T) {
	pool := newCreateEchoPool(t)
	handler := configurations.NewHandler(pool, configurations.WithPublicProjectID(globalScopeProject))
	for name, row := range map[string]struct {
		write configurations.CredentialWrite
		kind  string
	}{
		"unknown type":     {configurations.CredentialWrite{Title: "t1", Label: "l", Type: "no_such_type", Data: map[string]any{}}, "type"},
		"section not open": {configurations.CredentialWrite{Title: "t2", Label: "l", Type: "figma", Section: "elsewhere", Data: map[string]any{}}, "type"},
		"missing data":     {configurations.CredentialWrite{Title: "t3", Label: "l", Type: "github", Section: "credentials", Data: map[string]any{"username": "u"}}, "invalid"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := handler.CreateCredential(context.Background(), globalScopeProject, restorePerson, row.write, allowedForRestore)
			var refusal *configurations.CredentialRefusal
			if !errors.As(err, &refusal) || refusal.Kind != row.kind {
				t.Fatalf("error %v, want a %s refusal", err, row.kind)
			}
			var rows int
			if err := pool.QueryRow(context.Background(), fmt.Sprintf(
				`SELECT count(*) FROM %s.configuration WHERE elitea_title = $1`, schemaOf(globalScopeProject)), row.write.Title).Scan(&rows); err != nil || rows != 0 {
				t.Errorf("a refused row was written: %d %v", rows, err)
			}
		})
	}
}

// The delete route takes the row out, and a row that is gone is no error.
func TestADeletedCredentialIsGoneAndDeletingAgainIsQuiet(t *testing.T) {
	pool := newCreateEchoPool(t)
	handler := configurations.NewHandler(pool, configurations.WithPublicProjectID(globalScopeProject))
	created, err := handler.CreateCredential(context.Background(), globalScopeProject, restorePerson, configurations.CredentialWrite{
		Title: "to_delete", Label: "l", Type: "figma", Section: "credentials", Data: map[string]any{},
	}, allowedForRestore)
	if err != nil {
		t.Fatal(err)
	}
	for attempt := 0; attempt < 2; attempt++ {
		if err := handler.DeleteCredential(context.Background(), globalScopeProject, restorePerson, created.ID); err != nil {
			t.Fatalf("delete %d: %v", attempt, err)
		}
	}
	var rows int
	if err := pool.QueryRow(context.Background(), fmt.Sprintf(`SELECT count(*) FROM %s.configuration WHERE id = $1`, schemaOf(globalScopeProject)), created.ID).Scan(&rows); err != nil || rows != 0 {
		t.Errorf("the row is still there: %d %v", rows, err)
	}
}
