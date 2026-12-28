package securityaudit

import (
	"bytes"
	"strings"
	"testing"

	"github.com/google/uuid"
)

// An event on a GUID chain is canonicalised as version 2 of the data schema,
// names its project by GUID, and recanonicalises to the same bytes; an event on
// an old chain still gives the version 1 bytes (ADR-0068, decision 10).
func TestAnEventOnAGUIDChainHasItsOwnCanonicalForm(t *testing.T) {
	project := uuid.MustParse("6f1d4a52-2c3b-4e8a-9d57-0a1b2c3d4e5f")
	old := sampleEvent()
	old.TenantProjectID = 42
	oldBytes, err := old.Canonical(1)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(oldBytes), DataSchema) || strings.Contains(string(oldBytes), "project_guid") {
		t.Fatalf("an old event changed: %s", oldBytes)
	}
	if old.PartitionKey() != "42" {
		t.Fatalf("old partition %q", old.PartitionKey())
	}

	ev := old.InProject(project)
	if err := ev.Validate(); err != nil {
		t.Fatal(err)
	}
	if ev.PartitionKey() != project.String() {
		t.Fatalf("partition %q", ev.PartitionKey())
	}
	got, err := ev.Canonical(1)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(got), DataSchemaV2) || !strings.Contains(string(got), project.String()) || strings.Contains(string(got), "tenant_project_id") {
		t.Fatalf("a GUID event: %s", got)
	}
	_, again, err := recanonicalize(got)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(again, got) {
		t.Fatalf("the stored bytes do not recanonicalise to themselves:\n%s\n%s", got, again)
	}

	platform := old.OnPlatform()
	if platform.PartitionKey() != PlatformPartitionGUID {
		t.Fatalf("platform partition %q", platform.PartitionKey())
	}
	if err := platform.Validate(); err != nil {
		t.Fatal(err)
	}
}

// An event that names a number and a GUID is refused; a project may have a GUID
// of any version.
func TestAnEventOnAGUIDChainRefusesAMixedProjectAndTakesAnyGUID(t *testing.T) {
	mixed := sampleEvent().InProject(uuid.New())
	mixed.TenantProjectID = 7
	if err := mixed.Validate(); err == nil {
		t.Fatal("a number next to a GUID was accepted")
	}
	v7 := sampleEvent().InProject(uuid.Must(uuid.NewV7()))
	if err := v7.Validate(); err != nil {
		t.Fatalf("a project may have any GUID, also one that is not version 4: %v", err)
	}
}
