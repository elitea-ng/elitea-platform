package main

import (
	"bytes"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/publicproject"
)

func TestResolvePublicProject(t *testing.T) {
	t.Parallel()

	one, four := objectids.ProjectIDFromTestNumber(12), objectids.ProjectIDFromTestNumber(4)

	t.Run("nothing set is no public project, not a default number", func(t *testing.T) {
		t.Parallel()
		id, err := resolvePublicProject(slog.Default(), envLookup(map[string]string{}))
		if err != nil {
			t.Fatalf("resolvePublicProject: %v", err)
		}
		if id.Valid() {
			t.Errorf("id = %s, want the zero id", id)
		}
	})

	t.Run("the canonical variable is accepted without a warning", func(t *testing.T) {
		t.Parallel()
		var log bytes.Buffer
		logger := slog.New(slog.NewTextHandler(&log, nil))
		id, err := resolvePublicProject(logger, envLookup(map[string]string{publicproject.Canonical: one.String()}))
		if err != nil {
			t.Fatalf("resolvePublicProject: %v", err)
		}
		if id != one {
			t.Errorf("id = %s, want %s", id, one)
		}
		if strings.Contains(log.String(), "deprecated") {
			t.Errorf("the canonical name must not be reported as deprecated: %s", log.String())
		}
	})

	t.Run("a deprecated alias works and is named in the log", func(t *testing.T) {
		t.Parallel()
		var log bytes.Buffer
		logger := slog.New(slog.NewTextHandler(&log, nil))
		id, err := resolvePublicProject(logger, envLookup(map[string]string{"PUBLIC_PROJECT_ID": four.String()}))
		if err != nil {
			t.Fatalf("resolvePublicProject: %v", err)
		}
		if id != four {
			t.Errorf("id = %s, want %s", id, four)
		}
		if !strings.Contains(log.String(), "PUBLIC_PROJECT_ID") ||
			!strings.Contains(log.String(), publicproject.Canonical) {
			t.Errorf("the warning must name both variables: %s", log.String())
		}
	})

	t.Run("two names that disagree stop the process", func(t *testing.T) {
		t.Parallel()
		_, err := resolvePublicProject(slog.Default(), envLookup(map[string]string{
			publicproject.Canonical: one.String(),
			"SHARED_PROJECT_ID":     four.String(),
		}))
		if err == nil {
			t.Fatal("expected a refusal, got none")
		}
		if !strings.Contains(err.Error(), "public project") {
			t.Errorf("the refusal must say what it is about: %v", err)
		}
	})

	t.Run("two names that agree are accepted", func(t *testing.T) {
		t.Parallel()
		id, err := resolvePublicProject(slog.Default(), envLookup(map[string]string{
			publicproject.Canonical: four.String(),
			"SHARED_PROJECT_ID":     four.String(),
		}))
		if err != nil {
			t.Fatalf("resolvePublicProject: %v", err)
		}
		if id != four {
			t.Errorf("id = %s, want %s", id, four)
		}
	})
}

// A number stops the start with a text that says what to do. It is never read
// as a project.
func TestResolvePublicProjectStopsOnANumber(t *testing.T) {
	t.Parallel()
	id, err := resolvePublicProject(slog.Default(), envLookup(map[string]string{publicproject.Canonical: "1"}))
	if err == nil {
		t.Fatalf("a number was read as project %s", id)
	}
	if !errors.Is(err, publicproject.ErrNumber) {
		t.Errorf("the error is not the refusal of a number: %v", err)
	}
	if !strings.Contains(err.Error(), "GUID") || !strings.Contains(err.Error(), publicproject.Canonical) {
		t.Errorf("the error does not say what is wrong: %v", err)
	}
}

// The first look at the environment is before the database is open. The upgrade
// stores the translation of an old number in the database, and the process puts
// it in place after that. So the first look lets a number through as "none yet",
// and the second look (resolvePublicProject) refuses a number nothing translated.
func TestResolvePublicProjectBeforeTheUpgradeWaitsForTheStoredTranslation(t *testing.T) {
	t.Parallel()
	id, err := resolvePublicProjectBeforeUpgrade(slog.Default(), envLookup(map[string]string{publicproject.Canonical: "7"}))
	if err != nil || id.Valid() {
		t.Fatalf("a number before the upgrade: %s, %v", id, err)
	}
	// Anything else that is wrong still stops at once.
	if _, err := resolvePublicProjectBeforeUpgrade(slog.Default(), envLookup(map[string]string{publicproject.Canonical: "nonsense"})); err == nil {
		t.Fatal("text that is neither a number nor a GUID must stop the start")
	}
	want := objectids.ProjectIDFromTestNumber(3)
	if id, err := resolvePublicProjectBeforeUpgrade(slog.Default(), envLookup(map[string]string{publicproject.Canonical: want.String()})); err != nil || id != want {
		t.Fatalf("a GUID: %s, %v", id, err)
	}
}
