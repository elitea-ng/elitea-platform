package runtimecomposition

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/safety"
)

func TestRequireSuspensionGateRefusesAMissingGate(t *testing.T) {
	if _, err := requireSuspensionGate(nil, "the delegated launch"); !errors.Is(err, errSuspensionGateMissing) ||
		!strings.Contains(err.Error(), "the delegated launch") {
		t.Fatalf("a missing gate must stop the construction naming the place, got %v", err)
	}
	gate := &safety.Gate{}
	got, err := requireSuspensionGate(gate, "x")
	if err != nil || got != gate {
		t.Fatalf("a present gate must be returned unchanged, got %v, %v", got, err)
	}
}

// Every place that builds the delegated-launch repository or the saved agent
// version service must also give it the gate. A new construction site without
// the gate fails here, so the control cannot be left off without a sign.
func TestEveryConstructionSiteGivesTheSuspensionGate(t *testing.T) {
	root := filepath.Join("..", "..")
	sites := map[string]string{
		"repos.NewOrchestratorCapabilitiesRepository(": ".WithSuspensionGate(",
		"storage.NewRuntimeApplicationVersionService(": ".WithSuspensionGate(",
	}
	found := map[string]int{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return walkErr
		}
		raw, readErr := os.ReadFile(path)
		if readErr != nil {
			return readErr
		}
		text := string(raw)
		for build, gate := range sites {
			if strings.Contains(text, build) {
				found[build]++
				if !strings.Contains(text, gate) || !strings.Contains(text, "requireSuspensionGate(") {
					t.Errorf("%s builds with %s but never gives it the suspension gate", path, build)
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for build := range sites {
		if found[build] == 0 {
			t.Errorf("no construction site found for %s: the test is out of date", build)
		}
	}
}
