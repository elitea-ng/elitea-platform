package securitysignal

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// A row of the form before the switch names an agent by its number and keeps
// it in the legacy hold columns; a row of the form after it never writes the
// number, so the same number in its chained form is no hold key. The verifier
// holds each row to the keys of its own form.
func TestHoldKeysAreHeldToTheFormOfTheRow(t *testing.T) {
	at := time.Date(2026, 12, 2, 9, 0, 0, 0, time.UTC)
	signal := Signal{Type: "access.authz_denied", Category: "access", Severity: SeverityLow}
	number := &Target{Type: "application", ID: "42"}
	project := objectids.V4FromTestNumber[objectids.ProjectID](7)

	oldForm, err := json.Marshal(LegacyCanonical{
		Form: LegacyCanonicalForm, Partition: "7", Epoch: 1, PartitionSeq: 1, EventID: "e", Time: at.Format(time.RFC3339Nano),
		ProjectID: 7, Target: number, Signal: signal,
	})
	if err != nil {
		t.Fatal(err)
	}
	newForm, err := json.Marshal(Canonical{
		Form: CanonicalForm, Partition: project.String(), Epoch: 1, PartitionSeq: 1, EventID: "e", Time: at.Format(time.RFC3339Nano),
		ProjectGUID: project.String(), Target: number, Signal: signal,
	})
	if err != nil {
		t.Fatal(err)
	}
	seven := int64(7)
	row := func(canonical []byte, hold HoldKeys) storedRow {
		r := storedRow{
			partition: "7", epoch: 1, partitionSeq: 1, eventID: "e", signalType: signal.Type, category: "access",
			severity: string(signal.Severity), occurredAt: at, canonical: canonical, hold: hold,
		}
		if strings.Contains(string(canonical), `"`+CanonicalForm+`"`) {
			r.partition, r.projectGUID = project.String(), &project
		} else {
			r.projectNumber = &seven
		}
		return r
	}

	for _, c := range []struct {
		name    string
		row     storedRow
		wantErr bool
	}{
		{"an old row holds its agent number", row(oldForm, HoldKeys{LegacyAgentID: 42}), false},
		{"an old row without its agent number is a break", row(oldForm, HoldKeys{}), true},
		{"a new row holds no number", row(newForm, HoldKeys{}), false},
		{"a new row with an agent number is a break", row(newForm, HoldKeys{LegacyAgentID: 42}), true},
	} {
		t.Run(c.name, func(t *testing.T) {
			err := c.row.agrees()
			if (err != nil) != c.wantErr {
				t.Fatalf("agrees = %v, want error %v", err, c.wantErr)
			}
			if err != nil && !strings.Contains(err.Error(), "legal hold") {
				t.Fatalf("the break is %q, want the legal hold columns", err)
			}
		})
	}
}
