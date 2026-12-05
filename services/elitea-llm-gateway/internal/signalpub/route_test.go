package signalpub

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/natsconn"
)

// signalTaxonomy is the registry of elitea-main (internal/securitysignal,
// E0.1b #2626) as its generated taxonomy file states it.
const signalTaxonomy = "../../../../libs/jsonschema/audit/v1/signal-taxonomy.json"

// The route table over every type of the registry (ADR-0058 E1.20a, #2569):
// resource.* and access.authn_* go to the volume stream, every other type to
// the signal stream, and no content.* type ever goes to the volume stream.
func TestRouteOverTheRegistry(t *testing.T) {
	raw, err := os.ReadFile(signalTaxonomy)
	if err != nil {
		t.Fatalf("the registry's taxonomy file is the route test's input: %v", err)
	}
	var doc struct {
		Types []struct {
			Type string `json:"type"`
		} `json:"types"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Types) < 20 {
		t.Fatalf("the taxonomy file lists %d types; the route test would cover almost nothing", len(doc.Types))
	}
	volume := 0
	for _, entry := range doc.Types {
		typ, err := ParseType(entry.Type)
		if err != nil {
			t.Fatalf("registry type %q does not parse: %v", entry.Type, err)
		}
		wantVolume := strings.HasPrefix(entry.Type, "resource.") || strings.HasPrefix(entry.Type, "access.authn_")
		stream, subject := typ.Stream(), typ.Subject()
		switch {
		case strings.HasPrefix(entry.Type, "content.") && (stream != natsconn.SecuritySignalStreamLabel || !strings.HasPrefix(subject, SubjectPrefix)):
			t.Errorf("%s routes to %s (%s): a content signal must never wait behind a flood", entry.Type, stream, subject)
		case wantVolume && (stream != natsconn.SecuritySignalVolumeStreamLabel || !strings.HasPrefix(subject, VolumeSubjectPrefix)):
			t.Errorf("%s routes to %s (%s); want the volume stream", entry.Type, stream, subject)
		case !wantVolume && (stream != natsconn.SecuritySignalStreamLabel || !strings.HasPrefix(subject, SubjectPrefix)):
			t.Errorf("%s routes to %s (%s); want the signal stream", entry.Type, stream, subject)
		}
		if wantVolume {
			volume++
		}
	}
	if volume == 0 {
		t.Fatal("no registry type routes to the volume stream")
	}
}

// Both subject roots are their stream's filter without the wildcard.
func TestSubjectRootsAreTheStreamFilters(t *testing.T) {
	if SubjectPrefix+"*" != natsconn.SecuritySignalSubjects || VolumeSubjectPrefix+"*" != natsconn.SecuritySignalVolumeSubjects {
		t.Fatalf("roots %q %q, filters %q %q", SubjectPrefix, VolumeSubjectPrefix,
			natsconn.SecuritySignalSubjects, natsconn.SecuritySignalVolumeSubjects)
	}
}
