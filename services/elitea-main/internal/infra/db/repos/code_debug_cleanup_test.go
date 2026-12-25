package repos

import (
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"strings"
	"testing"
)

func TestCodeDebugCleanupOwnsOnlyExactReservedProjectBucketKey(t *testing.T) {
	key := strings.Repeat("a", 64) + ".json"
	if _, err := codeDebugCleanupRef(g7Project(7), key); err != nil {
		t.Fatal(err)
	}
	for _, project := range []objectids.ProjectID{{}} {
		if _, err := codeDebugCleanupRef(project, key); err == nil {
			t.Fatal("invalid cleanup project accepted")
		}
	}
	for _, name := range []string{"../" + key, "other/" + key, strings.Repeat("A", 64) + ".json", strings.Repeat("a", 64) + ".py", strings.Repeat("λ", 32) + ".json", ""} {
		if _, err := codeDebugCleanupRef(g7Project(7), name); err == nil {
			t.Fatal("non-reserved cleanup key accepted", name)
		}
	}
}
