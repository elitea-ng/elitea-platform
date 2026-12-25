package securitysignal

import (
	"errors"
	"io/fs"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	migrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

const coalescingMigration = "shared/0296_security_signal_coalescing.sql"

// security_signal_references holds two ids and a time: no field of its row
// and no column of its table can hold a user id or an address.
func TestReferencesHoldNoUserIDOrAddress(t *testing.T) {
	allowed := map[reflect.Type]bool{
		reflect.TypeFor[uuid.UUID]():           true,
		reflect.TypeFor[*int64]():              true,
		reflect.TypeFor[*objectids.ObjectID](): true,
		reflect.TypeFor[time.Time]():           true,
	}
	rt := reflect.TypeFor[referenceRow]()
	var fields []string
	for f := range rt.Fields() {
		fields = append(fields, f.Name)
		if !allowed[f.Type] {
			t.Errorf("referenceRow.%s is a %s: only a uuid, a row id or a time may be stored", f.Name, f.Type)
		}
	}
	if !slices.Equal(fields, []string{"Reference", "SignalID", "WindowID", "CreatedAt"}) {
		t.Errorf("referenceRow fields %v", fields)
	}

	body, err := fs.ReadFile(migrations.Files, coalescingMigration)
	if err != nil {
		t.Fatal(err)
	}
	table := regexp.MustCompile(`(?s)CREATE TABLE IF NOT EXISTS elitea_runtime\.security_signal_references \((.*?)\n\);`).FindSubmatch(body)
	if table == nil {
		t.Fatal("the references table is not in the migration")
	}
	var columns []string
	for line := range strings.SplitSeq(string(table[1]), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "CONSTRAINT") || strings.HasPrefix(line, "--") {
			continue
		}
		f := strings.Fields(line)
		columns = append(columns, f[0]+" "+strings.TrimSuffix(f[1], ","))
	}
	want := []string{"reference uuid", "signal_id bigint", "window_id bigint", "created_at timestamptz"}
	if !slices.Equal(columns, want) {
		t.Fatalf("references columns %v, want %v", columns, want)
	}
}

func TestWindowStartIsAlignedOnTheEpoch(t *testing.T) {
	for _, c := range []struct {
		now  time.Time
		w    time.Duration
		want time.Time
	}{
		{time.Date(2026, 12, 2, 9, 0, 59, 999_999_999, time.UTC), time.Minute, time.Date(2026, 12, 2, 9, 0, 0, 0, time.UTC)},
		{time.Date(2026, 12, 2, 9, 1, 0, 0, time.UTC), time.Minute, time.Date(2026, 12, 2, 9, 1, 0, 0, time.UTC)},
		{time.Date(2026, 12, 2, 23, 59, 59, 0, time.UTC), 24 * time.Hour, time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)},
		// A local time picks the same UTC day.
		{time.Date(2026, 12, 3, 1, 0, 0, 0, time.FixedZone("UTC+3", 3*3600)), 24 * time.Hour, time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)},
		{time.Date(2026, 12, 2, 9, 0, 0, 0, time.UTC), 7 * 24 * time.Hour, time.Date(2026, 11, 26, 0, 0, 0, 0, time.UTC)},
	} {
		if got := WindowStart(c.now, c.w); !got.Equal(c.want) || got.Location() != time.UTC {
			t.Errorf("WindowStart(%s, %s) = %s, want %s", c.now, c.w, got, c.want)
		}
	}
}

func TestWindowKeys(t *testing.T) {
	r, err := buildRegistry(builtinSets, builtinDetectors)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Register(Type{
		Name: "test.subject_fixture", Title: "Fixture", Dispositions: []Disposition{DispositionObserved},
		Severity: []SeverityRow{{Disposition: DispositionObserved, Severity: SeverityLow}},
		Window:   24 * time.Hour, Key: KeySubject,
	}); err != nil {
		t.Fatal(err)
	}
	ing := NewIngester(IngesterConfig{Keys: testKeys(), Registry: r})
	now := time.Date(2026, 12, 2, 9, 0, 0, 0, time.UTC)
	person := Entry{Actor: Actor{Type: "user", ID: uuid.NewString()}, Signal: Signal{Type: "test.subject_fixture", DedupKey: "k1:dedup"}}
	in7, in9 := prepared{projectID: objectids.ProjectIDFromTestNumber(uint64(7))}, prepared{projectID: objectids.ProjectIDFromTestNumber(uint64(9))}
	w7, err := ing.windowOf(in7, person, now)
	if err != nil {
		t.Fatal(err)
	}
	w9, _ := ing.windowOf(in9, person, now)
	if w7.key == person.Signal.DedupKey || w7.key == w9.key {
		t.Fatalf("subject keys %s and %s: per person and per owning partition", w7.key, w9.key)
	}
	if w7.end.Sub(w7.start) != 24*time.Hour || !w7.start.Equal(time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("window [%s, %s)", w7.start, w7.end)
	}
	// A withheld person (or any actor that is not a person) has no
	// surrogate: the no-subject dedup key, never a per-person key.
	withheld := person
	withheld.Actor = Actor{Type: "unknown", ID: WithheldActorID}
	if w, _ := ing.windowOf(in7, withheld, now); w.key != person.Signal.DedupKey {
		t.Fatalf("withheld window key %s", w.key)
	}
	// The default key is the dedup key with a 60 s window.
	dedup := Entry{Actor: person.Actor, Signal: Signal{Type: "content.prompt_injection", DedupKey: "k1:other"}}
	if w, _ := ing.windowOf(in7, dedup, now); w.key != "k1:other" || w.end.Sub(w.start) != DefaultWindow {
		t.Fatalf("default window %+v", w)
	}
}

func TestNoticeReferenceShape(t *testing.T) {
	ing := NewIngester(IngesterConfig{Keys: testKeys()})
	for name, mutate := range map[string]func(*Input){
		"not hex":                 func(in *Input) { in.NoticeReference = "ref-1" },
		"a uuid with dashes":      func(in *Input) { in.NoticeReference = uuid.NewString() },
		"upper-case hex":          func(in *Input) { in.NoticeReference = strings.ToUpper(NewReference()) },
		"31 characters":           func(in *Input) { in.NoticeReference = NewReference()[:31] },
		"the event id":            func(in *Input) { in.NoticeReference = in.EventID },
		"the event id as hex":     func(in *Input) { in.NoticeReference = strings.ReplaceAll(in.EventID, "-", "") },
		"on a summary":            func(in *Input) { in.NoticeReference, in.Summary = NewReference(), &Summary{Count: 2} },
		"the event id urn":        func(in *Input) { in.NoticeReference = "urn:uuid:" + in.EventID },
		"a braced uuid reference": func(in *Input) { in.NoticeReference = "{" + NewReference() + "}" },
	} {
		in := validInput()
		mutate(&in)
		if _, err := ing.prepare(t.Context(), nil, in); !errors.Is(err, ErrRejected) {
			t.Errorf("%s: %v", name, err)
		}
	}
	in := validInput()
	in.NoticeReference = NewReference()
	p, err := ing.prepare(t.Context(), &recordingTx{}, in)
	if err != nil {
		t.Fatal(err)
	}
	if p.in.NoticeReference != in.NoticeReference {
		t.Fatalf("reference changed: %q, want %q", p.in.NoticeReference, in.NoticeReference)
	}
}
