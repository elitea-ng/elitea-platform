package projectbackup

import (
	"bytes"
	"errors"
	"strings"
	"testing"
)

const historyCanary = "Sup3rS3cretCanaryValue9"

func openHistory(t *testing.T, lines string) *Opened {
	t.Helper()
	data := buildArchive(t, map[string][]byte{HistoryName: []byte(lines)})
	r, err := Open(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	return &Opened{Reader: r, Manifest: r.Manifest()}
}

// Removing the second scan in readHistory lets a hand-written password reach
// the history table.
func TestReadHistoryScansTextsAgain(t *testing.T) {
	opened := openHistory(t, `{"kind":"pipeline_run","title":"nightly","error":"failed with password=`+historyCanary+`"}`+"\n")
	var seen []HistoryRecord
	if err := readHistory(opened, func(r HistoryRecord) error { seen = append(seen, r); return nil }); err != nil {
		t.Fatal(err)
	}
	if len(seen) != 1 || seen[0].Title != "nightly" {
		t.Fatalf("read %+v", seen)
	}
	if strings.Contains(seen[0].Error, historyCanary) {
		t.Fatal("a password of a hand-written error text was read through")
	}
}

// Removing the kind check lets an unknown kind reach the sink.
func TestReadHistoryRefusesAnUnknownKindAndBrokenLines(t *testing.T) {
	for _, lines := range []string{`{"kind":"execution"}` + "\n", `{"kind":` + "\n", `[1,2]` + "\n"} {
		opened := openHistory(t, lines)
		err := readHistory(opened, func(HistoryRecord) error { return nil })
		if !errors.Is(err, ErrUnreadable) {
			t.Errorf("%q: got %v, want ErrUnreadable", lines, err)
		}
	}
}
