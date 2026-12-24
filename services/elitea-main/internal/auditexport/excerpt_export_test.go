package auditexport

// The excerpt content level at export (ADR-0058 E7.2c, issue 2684): an
// excerpt only in the all-on cell of the content level matrix, never on a
// content.secret or content.pii signal, and the reason as a label otherwise.

import (
	"context"
	"crypto/sha256"
	"errors"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/excerpt"
)

type fakeExcerptSteps struct {
	metas map[securitysignal.StepKey]ExcerptStepMeta
	err   error
	calls int
}

func (f *fakeExcerptSteps) ExcerptStepMetas(_ context.Context, keys []securitysignal.StepKey) (map[securitysignal.StepKey]ExcerptStepMeta, error) {
	f.calls++
	if f.err != nil {
		return nil, f.err
	}
	out := map[securitysignal.StepKey]ExcerptStepMeta{}
	for _, k := range keys {
		if m, ok := f.metas[k]; ok {
			out[k] = m
		}
	}
	return out, nil
}

type fakeSwitches struct {
	on  map[objectids.ProjectID]bool
	err error
}

func (f fakeSwitches) ExcerptEnabled(_ context.Context, _ []objectids.ProjectID) (map[objectids.ProjectID]bool, error) {
	return f.on, f.err
}

type fakeObjects struct {
	objects map[string][]byte
	reads   map[string]int
}

func (f *fakeObjects) Get(_ context.Context, key string) ([]byte, error) {
	if f.reads == nil {
		f.reads = map[string]int{}
	}
	f.reads[key]++
	body, ok := f.objects[key]
	if !ok {
		return nil, errors.New("not found")
	}
	return body, nil
}

const excerptMarker = "PLANTED-INJECTION-MARKER"

// excerptFixture is a signal of project 3 whose locator names the marker in
// a stored tool result, with a reference already set by the reference step.
type excerptFixture struct {
	content []byte
	key     securitysignal.StepKey
	steps   *fakeExcerptSteps
	objects *fakeObjects
}

func newExcerptFixture(content string) *excerptFixture {
	key := securitysignal.StepKey{ProjectID: testProject(3), RunID: "exec-1", StepID: stepStored, Side: securitysignal.SideOutputs}
	digest := sha256.Sum256([]byte(content))
	objectKey := "3/runs/exec-1/" + stepStored.String() + "/outputs"
	return &excerptFixture{
		content: []byte(content),
		key:     key,
		steps:   &fakeExcerptSteps{metas: map[securitysignal.StepKey]ExcerptStepMeta{key: {ObjectKey: objectKey, Digest: digest[:]}}},
		objects: &fakeObjects{objects: map[string][]byte{objectKey: []byte(content)}},
	}
}

func (f *excerptFixture) event(id int64, signalType string, start, end int) Event {
	e := signalEvent(id, objectids.ProjectIDFromTestNumber(3), "exec-1", stepStored.String()+":outputs")
	e.Signal.Type = signalType
	e.Signal.Locator.ByteStart, e.Signal.Locator.ByteEnd = &start, &end
	e.Signal.Evidence = &SignalEvidence{Ref: "token"}
	return e
}

func (f *excerptFixture) excerpter(on bool) SignalExcerpter {
	return SignalExcerpter{Steps: f.steps, Switches: fakeSwitches{on: map[objectids.ProjectID]bool{objectids.ProjectIDFromTestNumber(3): on}}, Content: f.objects}
}

func markerContent() (string, int) {
	before := strings.Repeat("left ", 1000)
	return before + excerptMarker + strings.Repeat(" right", 1000), len(before)
}

func excerptOf(e Event) string {
	if e.Signal.Evidence == nil {
		return ""
	}
	return e.Signal.Evidence.Excerpt
}

// An excerpt needs both switches: the ceiling and the sink at excerpt, and
// the project's switch on. Every other cell of the matrix gives none.
func TestExcerptOnlyInTheAllOnCell(t *testing.T) {
	content, at := markerContent()
	ex, ref, meta := securitysignal.ContentLevelExcerpt, securitysignal.ContentLevelReference, securitysignal.ContentLevelMetadata
	for name, tc := range map[string]struct {
		ceiling, sink string
		project       bool
		want          bool
	}{
		"all on":                        {ex, ex, true, true},
		"project switch off":            {ex, ex, false, false},
		"sink at reference":             {ex, ref, true, false},
		"ceiling at reference":          {ref, ex, true, false},
		"sink at metadata":              {ex, meta, true, false},
		"ceiling at metadata":           {meta, ex, true, false},
		"both at reference, project on": {ref, ref, true, false},
		"ceiling unknown, project on":   {"wide", ex, true, false},
		"sink unknown, project on":      {ex, "wide", true, false},
	} {
		f := newExcerptFixture(content)
		events := []Event{f.event(77, "content.prompt_injection", at, at+len(excerptMarker))}
		if err := f.excerpter(tc.project).Apply(context.Background(), tc.ceiling, tc.sink, events); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		got := excerptOf(events[0])
		if tc.want != (got != "") {
			t.Errorf("%s: excerpt %q", name, got)
		}
		if tc.want && !strings.Contains(got, excerptMarker) {
			t.Errorf("%s: the excerpt does not hold the span: %q", name, got)
		}
		if !tc.want && (f.steps.calls != 0 || len(f.objects.reads) != 0) {
			t.Errorf("%s: a batch with no excerpt read stored content", name)
		}
	}
}

// A content.secret or content.pii signal never carries an excerpt, not even
// in the all-on cell.
func TestNoExcerptOnSecretOrPersonalDataSignals(t *testing.T) {
	content, at := markerContent()
	for _, typ := range []string{securitysignal.TypeContentSecret, securitysignal.TypeContentPII} {
		f := newExcerptFixture(content)
		events := []Event{f.event(77, typ, at, at+len(excerptMarker))}
		if err := f.excerpter(true).Apply(context.Background(), securitysignal.ContentLevelExcerpt, securitysignal.ContentLevelExcerpt, events); err != nil {
			t.Fatal(err)
		}
		if got := excerptOf(events[0]); got != "" || len(contentLabels(events[0].Signal)) != 0 {
			t.Errorf("%s: excerpt %q, labels %v", typ, got, events[0].Signal.Labels)
		}
		if len(f.objects.reads) != 0 {
			t.Errorf("%s: stored content was read", typ)
		}
	}
}

// A signal with no reference (no step, expired, no key) gets no excerpt and
// keeps the reference step's label.
func TestNoExcerptWithoutAReference(t *testing.T) {
	content, at := markerContent()
	f := newExcerptFixture(content)
	e := f.event(77, "content.prompt_injection", at, at+len(excerptMarker))
	e.Signal.Evidence = nil
	addContentLabel(e.Signal, securitysignal.ContentUnavailableExpired)
	events := []Event{e}
	if err := f.excerpter(true).Apply(context.Background(), securitysignal.ContentLevelExcerpt, securitysignal.ContentLevelExcerpt, events); err != nil {
		t.Fatal(err)
	}
	if excerptOf(events[0]) != "" || !hasLabel(events[0].Signal, securitysignal.ContentUnavailableExpired) {
		t.Fatalf("evidence %+v labels %v", events[0].Signal.Evidence, events[0].Signal.Labels)
	}
}

func hasLabel(s *Signal, reason string) bool {
	for _, l := range s.Labels {
		if l == securitysignal.LabelContentUnavailable+reason {
			return true
		}
	}
	return false
}

// The reasons without an excerpt, each as one label; the reference stays.
func TestExcerptReasons(t *testing.T) {
	content, at := markerContent()
	end := at + len(excerptMarker)
	for name, tc := range map[string]struct {
		change func(f *excerptFixture, e *Event)
		want   string
	}{
		"reference-only attachment step": {func(f *excerptFixture, _ *Event) {
			m := f.steps.metas[f.key]
			m.Filtered = true
			f.steps.metas[f.key] = m
		}, securitysignal.ContentUnavailableReferenceOnly},
		"truncated part below the range": {func(f *excerptFixture, e *Event) {
			m := f.steps.metas[f.key]
			m.Truncated = true
			f.steps.metas[f.key] = m
			far := len(content) + 10
			e.Signal.Locator.ByteEnd = &far
		}, securitysignal.ContentUnavailableTruncated},
		"range outside the part": {func(_ *excerptFixture, e *Event) {
			far := len(content) + 10
			e.Signal.Locator.ByteEnd = &far
		}, securitysignal.ContentUnavailableRangeOutside},
		"locator with no byte range": {func(_ *excerptFixture, e *Event) {
			e.Signal.Locator.ByteStart, e.Signal.Locator.ByteEnd = nil, nil
		}, securitysignal.ContentUnavailableRangeOutside},
		"not valid utf-8": {func(f *excerptFixture, _ *Event) {
			bad := []byte{0xff, 0xfe, 0xfd}
			digest := sha256.Sum256(bad)
			m := f.steps.metas[f.key]
			m.Digest = digest[:]
			f.steps.metas[f.key] = m
			f.objects.objects[m.ObjectKey] = bad
		}, securitysignal.ContentUnavailableNotText},
		"digest mismatch": {func(f *excerptFixture, _ *Event) {
			m := f.steps.metas[f.key]
			f.objects.objects[m.ObjectKey] = []byte("changed")
		}, securitysignal.ContentUnavailableUnreadable},
		"object missing": {func(f *excerptFixture, _ *Event) {
			f.objects.objects = map[string][]byte{}
		}, securitysignal.ContentUnavailableUnreadable},
		"step row gone": {func(f *excerptFixture, _ *Event) {
			f.steps.metas = map[securitysignal.StepKey]ExcerptStepMeta{}
		}, securitysignal.ContentUnavailableNoStepContent},
		"step read fails": {func(f *excerptFixture, _ *Event) {
			f.steps.err = errors.New("down")
		}, securitysignal.ContentUnavailableUnreadable},
	} {
		f := newExcerptFixture(content)
		e := f.event(77, "content.prompt_injection", at, end)
		tc.change(f, &e)
		events := []Event{e}
		if err := f.excerpter(true).Apply(context.Background(), securitysignal.ContentLevelExcerpt, securitysignal.ContentLevelExcerpt, events); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		s := events[0].Signal
		if excerptOf(events[0]) != "" {
			t.Errorf("%s: an excerpt was exported: %q", name, excerptOf(events[0]))
		}
		if got := contentLabels(s); len(got) != 1 || got[0] != securitysignal.LabelContentUnavailable+tc.want {
			t.Errorf("%s: labels %v, want only %s", name, s.Labels, tc.want)
		}
		if refOf(s) != "token" {
			t.Errorf("%s: the reference was lost", name)
		}
	}
}

// A failed read of the project switches fails the batch: the switch is
// never read as on.
func TestExcerptSwitchReadFailureFailsTheBatch(t *testing.T) {
	content, at := markerContent()
	f := newExcerptFixture(content)
	x := f.excerpter(true)
	x.Switches = fakeSwitches{err: errors.New("down")}
	events := []Event{f.event(77, "content.prompt_injection", at, at+len(excerptMarker))}
	if err := x.Apply(context.Background(), securitysignal.ContentLevelExcerpt, securitysignal.ContentLevelExcerpt, events); err == nil {
		t.Fatal("a failed switch read sent the batch")
	}
}

// One read per object key per batch, and an excerpt a signal arrived with is
// dropped (the excerpt is the export's to add).
func TestExcerptReadsEachObjectOnce(t *testing.T) {
	content, at := markerContent()
	f := newExcerptFixture(content)
	events := []Event{
		f.event(77, "content.prompt_injection", at, at+len(excerptMarker)),
		f.event(78, "content.jailbreak", at, at+len(excerptMarker)),
	}
	if err := f.excerpter(true).Apply(context.Background(), securitysignal.ContentLevelExcerpt, securitysignal.ContentLevelExcerpt, events); err != nil {
		t.Fatal(err)
	}
	for _, n := range f.objects.reads {
		if n != 1 {
			t.Fatalf("an object was read %d times in one batch", n)
		}
	}
	if excerptOf(events[0]) == "" || excerptOf(events[1]) == "" {
		t.Fatal("both signals should carry an excerpt")
	}
	stale := f.event(79, "content.prompt_injection", at, at+len(excerptMarker))
	stale.Signal.Evidence.Excerpt = "stale text"
	batch := []Event{stale}
	if err := f.excerpter(false).Apply(context.Background(), securitysignal.ContentLevelExcerpt, securitysignal.ContentLevelExcerpt, batch); err != nil {
		t.Fatal(err)
	}
	if excerptOf(batch[0]) != "" {
		t.Fatal("an excerpt the signal arrived with was kept")
	}
}

// A part whose recorded size is over what the masker reads whole is labelled
// truncated and never read; the locator's part index does not move the
// range, which is relative to the stored side (the envelope's inner text).
func TestExcerptSkipsAnOversizedPartWithoutReadingIt(t *testing.T) {
	content, at := markerContent()
	f := newExcerptFixture(content)
	meta := f.steps.metas[f.key]
	meta.Size = excerpt.MaxPartBytes + 1
	f.steps.metas[f.key] = meta
	events := []Event{f.event(77, "content.prompt_injection", at, at+len(excerptMarker))}
	if err := f.excerpter(true).Apply(context.Background(), securitysignal.ContentLevelExcerpt, securitysignal.ContentLevelExcerpt, events); err != nil {
		t.Fatal(err)
	}
	if excerptOf(events[0]) != "" || len(f.objects.reads) != 0 {
		t.Fatalf("an oversized part was read (%v) or excerpted", f.objects.reads)
	}
	if labels := contentLabels(events[0].Signal); len(labels) != 1 || labels[0] != securitysignal.LabelContentUnavailable+securitysignal.ContentUnavailableTruncated {
		t.Fatalf("labels %v", events[0].Signal.Labels)
	}

	g := newExcerptFixture(content)
	inPart := g.event(78, "content.prompt_injection", at, at+len(excerptMarker))
	part := 2
	inPart.Signal.Locator.PartIndex = &part
	batch := []Event{inPart}
	if err := g.excerpter(true).Apply(context.Background(), securitysignal.ContentLevelExcerpt, securitysignal.ContentLevelExcerpt, batch); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(excerptOf(batch[0]), excerptMarker) {
		t.Fatalf("a part index moved the range: %q", excerptOf(batch[0]))
	}
}
