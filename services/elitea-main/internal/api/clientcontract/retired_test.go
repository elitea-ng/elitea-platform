package clientcontract_test

import (
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/clientcontract"
)

// An operation that leaves the subset without a retirement is still a
// breaking change, and one that is named in the spec with its version and its
// reason is not. The same removal with the entry missing, malformed or still
// tagged `client` fails, so the list cannot silence the gate by accident.
func TestRetiredOperations(t *testing.T) {
	locked := normalizeYAML(t, fixture)
	const key = "POST /things/{id}"
	if locked.Operations[key] == nil {
		t.Fatalf("the fixture has no %s", key)
	}
	// The fixture without its operation: untagged, as a removal.
	removed := strings.Replace(fixture, "tags: [things, client]", "tags: [things]", 1)
	if removed == fixture {
		t.Fatal("the fixture's tag line did not change")
	}

	t.Run("a removal without an entry still fails", func(t *testing.T) {
		problems := clientcontract.Compare(locked, normalizeYAML(t, removed))
		if len(problems) != 1 || !strings.Contains(problems[0], "the operation is gone or no longer tagged `client`") {
			t.Fatalf("want one removal problem, got %v", problems)
		}
	})

	retire := func(doc, entry string) string {
		return strings.Replace(doc, `  x-elitea-client-contract: "1.0"`, `  x-elitea-client-contract: "1.0"`+"\n  x-elitea-client-retired:\n"+entry, 1)
	}
	const entry = "    \"POST /things/{id}\": { since: \"1.1\", reason: \"moved to a neutral address\" }\n"

	t.Run("a removal with an entry is accepted and recorded", func(t *testing.T) {
		current := normalizeYAML(t, retire(removed, entry))
		if problems := clientcontract.Compare(locked, current); len(problems) != 0 {
			t.Fatalf("a retired operation was refused: %v", problems)
		}
		data, err := clientcontract.Marshal(current)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(data), `"retired_operations"`) || !strings.Contains(string(data), "moved to a neutral address") {
			t.Fatalf("the lock does not record the retirement:\n%s", data)
		}
		// A lock keeps its other operations; the fixture has only the one that left.
		withOthers := normalizeYAML(t, fixture)
		withOthers.Retired = current.Retired
		data, err = clientcontract.Marshal(withOthers)
		if err != nil {
			t.Fatal(err)
		}
		again, err := clientcontract.Unmarshal(data)
		if err != nil || again.Retired[key] == nil || again.Retired[key].Since != "1.1" {
			t.Fatalf("the lock does not read back: %v %+v", err, again)
		}
	})

	t.Run("an entry for an operation that is still tagged is an error", func(t *testing.T) {
		loader := retire(fixture, entry)
		_, err := normalizeErr(loader)
		if err == nil || !strings.Contains(err.Error(), "still tagged") {
			t.Fatalf("want a still-tagged error, got %v", err)
		}
	})

	t.Run("an entry without a reason or a version is an error", func(t *testing.T) {
		for _, bad := range []string{
			"    \"POST /things/{id}\": { since: \"1.1\", reason: \"\" }\n",
			"    \"POST /things/{id}\": { since: \"x\", reason: \"why\" }\n",
			"    \"POST /things/{id}\": moved\n",
		} {
			if _, err := normalizeErr(retire(removed, bad)); err == nil {
				t.Errorf("the entry %q was accepted", bad)
			}
		}
	})

	t.Run("a retirement stays once the lock has it", func(t *testing.T) {
		retiredSurface := normalizeYAML(t, retire(removed, entry))
		problems := clientcontract.Compare(retiredSurface, normalizeYAML(t, removed))
		if len(problems) != 1 || !strings.Contains(problems[0], "a retirement is history") {
			t.Fatalf("want the forgotten retirement reported, got %v", problems)
		}
	})
}
