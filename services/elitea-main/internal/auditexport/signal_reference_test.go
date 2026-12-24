package auditexport

// The reference content level of the signal export (ADR-0058 E7.1a, issue
// 2429), with a fake step status source and a test signing key.

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

type fakeStepStatus struct {
	statuses map[uuid.UUID]securitysignal.StepContentStatus
	calls    int
	keys     []securitysignal.StepKey
	err      error
}

func (f *fakeStepStatus) StepContentStatuses(_ context.Context, keys []securitysignal.StepKey) (map[securitysignal.StepKey]securitysignal.StepContentStatus, error) {
	f.calls++
	f.keys = append(f.keys, keys...)
	if f.err != nil {
		return nil, f.err
	}
	out := map[securitysignal.StepKey]securitysignal.StepContentStatus{}
	for _, k := range keys {
		status, ok := f.statuses[k.StepID]
		if !ok {
			status = securitysignal.StepContentAbsent
		}
		out[k] = status
	}
	return out, nil
}

type testSigner struct {
	priv ed25519.PrivateKey
	pub  ed25519.PublicKey
}

func newTestSigner(t *testing.T) *testSigner {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return &testSigner{priv: priv, pub: pub}
}

func (s *testSigner) SignReference(message func(string) []byte) (securitysignal.LinkSignature, error) {
	return securitysignal.LinkSignature{KeyID: "sign-a", Bytes: ed25519.Sign(s.priv, message("sign-a"))}, nil
}

func (s *testSigner) ReferencePublicKeys() ([]securitysignal.LinkPublicKey, error) {
	return []securitysignal.LinkPublicKey{{ID: "sign-a", Key: s.pub}}, nil
}

var (
	refExportNow = time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC)
	stepStored   = uuid.MustParse("0b7c2f4e-6d1a-4b8e-9f3a-2c5d7e9a1b3c")
	stepExpired  = uuid.MustParse("1c8d3f5a-7e2b-4c9f-8a4b-3d6e8f0b2c4d")
)

// signalEvent is a signal of project 3, run exec-1, ledger row id, with a
// locator naming step:side (no locator when step is "").
func signalEvent(id int64, project objectids.ProjectID, run, stepRef string) Event {
	e := Event{
		Source: SourceSecuritySignal, Tenant: Tenant{ProjectID: &project},
		Signal: &Signal{Type: "content.prompt_injection", Labels: []string{"detector:x"}},
		ref:    "security_signal:" + strconv.FormatInt(id, 10),
	}
	if run != "" {
		e.Correlation = &Correlation{CorrelationID: run}
	}
	if stepRef != "" {
		e.Signal.Locator = &SignalLocator{StepRef: stepRef}
	}
	return e
}

func referencer(t *testing.T, steps *fakeStepStatus) (SignalReferencer, *testSigner) {
	t.Helper()
	signer := newTestSigner(t)
	return SignalReferencer{Signer: signer, Steps: steps, Now: func() time.Time { return refExportNow }}, signer
}

func contentLabels(s *Signal) []string {
	var out []string
	for _, l := range s.Labels {
		if strings.HasPrefix(l, securitysignal.LabelContentUnavailable) {
			out = append(out, l)
		}
	}
	return out
}

func refOf(s *Signal) string {
	if s.Evidence == nil {
		return ""
	}
	return s.Evidence.Ref
}

// A reference goes only to a sink at the reference (or excerpt) level under
// a ceiling that allows it, and never at the metadata level.
func TestReferenceOnlyAtTheReferenceLevels(t *testing.T) {
	for name, tc := range map[string]struct {
		ceiling, sink string
		want          bool
	}{
		"reference sink, reference ceiling": {securitysignal.ContentLevelReference, ContentLevelReference, true},
		"excerpt sink, excerpt ceiling":     {securitysignal.ContentLevelExcerpt, ContentLevelExcerpt, true},
		"reference sink, excerpt ceiling":   {securitysignal.ContentLevelExcerpt, ContentLevelReference, true},
		"metadata sink":                     {securitysignal.ContentLevelExcerpt, ContentLevelMetadata, false},
		"metadata ceiling":                  {securitysignal.ContentLevelMetadata, ContentLevelReference, false},
	} {
		steps := &fakeStepStatus{statuses: map[uuid.UUID]securitysignal.StepContentStatus{stepStored: securitysignal.StepContentStored}}
		r, signer := referencer(t, steps)
		events := []Event{signalEvent(77, objectids.ProjectIDFromTestNumber(3), "exec-1", stepStored.String()+":outputs")}
		if err := r.Apply(context.Background(), tc.ceiling, tc.sink, events); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		s := events[0].Signal
		if got := refOf(s) != ""; got != tc.want {
			t.Fatalf("%s: reference %v, want %v", name, got, tc.want)
		}
		if !tc.want {
			if steps.calls != 0 || len(contentLabels(s)) != 0 {
				t.Fatalf("%s: a metadata export read %d times or labelled %v", name, steps.calls, contentLabels(s))
			}
			continue
		}
		ref, err := securitysignal.ReferenceCodec{Keys: signer}.Verify(refOf(s), refExportNow)
		if err != nil || ref.SignalID != 77 || ref.RunID != "exec-1" || ref.StepID != stepStored || ref.Side != "outputs" {
			t.Fatalf("%s: the token names %+v (%v)", name, ref, err)
		}
		if len(contentLabels(s)) != 0 {
			t.Fatalf("%s: a referenced signal has labels %v", name, contentLabels(s))
		}
	}
}

// A ref the event carries in is removed for a metadata sink, and its digest
// is kept.
func TestMetadataSinkNeverGetsAReference(t *testing.T) {
	r, _ := referencer(t, &fakeStepStatus{})
	e := signalEvent(77, objectids.ProjectIDFromTestNumber(3), "exec-1", stepStored.String()+":outputs")
	e.Signal.Evidence = &SignalEvidence{Digest: "k1:abc", Ref: "planted"}
	events := []Event{e}
	if err := r.Apply(context.Background(), securitysignal.ContentLevelExcerpt, ContentLevelMetadata, events); err != nil {
		t.Fatal(err)
	}
	if got := events[0].Signal.Evidence; got == nil || got.Ref != "" || got.Digest != "k1:abc" {
		t.Fatalf("evidence = %+v", got)
	}
}

// A signal with no locator step (a direct /llm call, a desktop local turn,
// the user's own turn) carries no reference and says why.
func TestSignalWithoutAStepHasNoReference(t *testing.T) {
	steps := &fakeStepStatus{}
	r, _ := referencer(t, steps)
	events := []Event{
		signalEvent(1, objectids.ProjectIDFromTestNumber(3), "", ""),                   // a direct /llm call: no run, no locator
		signalEvent(2, objectids.ProjectIDFromTestNumber(3), "exec-1", ""),             // a run with no locator step
		signalEvent(3, objectids.ProjectIDFromTestNumber(3), "exec-1", "turn-7"),       // a step reference that names no stored step
		signalEvent(4, objectids.ProjectID{}, "exec-1", stepStored.String()+":inputs"), // the platform partition
	}
	if err := r.Apply(context.Background(), securitysignal.ContentLevelReference, ContentLevelReference, events); err != nil {
		t.Fatal(err)
	}
	for i, e := range events {
		if refOf(e.Signal) != "" || !slices.Equal(contentLabels(e.Signal), []string{"content_unavailable:no_step_content"}) {
			t.Errorf("event %d: ref %q labels %v", i, refOf(e.Signal), e.Signal.Labels)
		}
	}
	if steps.calls != 0 {
		t.Fatalf("no candidate, yet %d status reads", steps.calls)
	}
}

// A signal whose step content expired before the export is exported at the
// metadata level with the reason as a label; a step side with nothing
// stored is no step content.
func TestExpiredStepContentHasNoReference(t *testing.T) {
	empty := uuid.MustParse("2d9e4a6b-8f3c-4dab-9b5c-4e7f9a1c3d5e")
	steps := &fakeStepStatus{statuses: map[uuid.UUID]securitysignal.StepContentStatus{
		stepExpired: securitysignal.StepContentExpired,
		empty:       securitysignal.StepContentEmpty,
	}}
	r, _ := referencer(t, steps)
	events := []Event{
		signalEvent(1, objectids.ProjectIDFromTestNumber(3), "exec-1", stepExpired.String()+":outputs"),
		signalEvent(2, objectids.ProjectIDFromTestNumber(3), "exec-1", empty.String()+":inputs"),
	}
	if err := r.Apply(context.Background(), securitysignal.ContentLevelReference, ContentLevelReference, events); err != nil {
		t.Fatal(err)
	}
	if s := events[0].Signal; refOf(s) != "" || !slices.Equal(contentLabels(s), []string{"content_unavailable:expired"}) {
		t.Fatalf("expired: ref %q labels %v", refOf(s), s.Labels)
	}
	if s := events[1].Signal; refOf(s) != "" || !slices.Equal(contentLabels(s), []string{"content_unavailable:no_step_content"}) {
		t.Fatalf("empty: ref %q labels %v", refOf(s), s.Labels)
	}
}

// With the signing key missing the export goes on, with no reference and
// the label no_key: there is no unsigned token.
func TestMissingKeyExportsWithoutAReference(t *testing.T) {
	steps := &fakeStepStatus{statuses: map[uuid.UUID]securitysignal.StepContentStatus{stepStored: securitysignal.StepContentStored}}
	for name, signer := range map[string]securitysignal.ReferenceSigner{
		"no signer":   nil,
		"key missing": failingSigner{},
	} {
		r := SignalReferencer{Signer: signer, Steps: steps}
		events := []Event{signalEvent(77, objectids.ProjectIDFromTestNumber(3), "exec-1", stepStored.String()+":outputs")}
		if err := r.Apply(context.Background(), securitysignal.ContentLevelReference, ContentLevelReference, events); err != nil {
			t.Fatalf("%s: the export failed: %v", name, err)
		}
		s := events[0].Signal
		if s.Evidence != nil || !slices.Equal(contentLabels(s), []string{"content_unavailable:no_key"}) {
			t.Fatalf("%s: evidence %+v labels %v", name, s.Evidence, s.Labels)
		}
	}
}

type failingSigner struct{}

func (failingSigner) SignReference(func(string) []byte) (securitysignal.LinkSignature, error) {
	return securitysignal.LinkSignature{}, errors.New("security signal key is not available")
}

// The status of a batch is one read for all its signals; a read failure
// fails the batch (the position does not move).
func TestReferenceStatusIsOneReadPerBatch(t *testing.T) {
	steps := &fakeStepStatus{statuses: map[uuid.UUID]securitysignal.StepContentStatus{
		stepStored: securitysignal.StepContentStored, stepExpired: securitysignal.StepContentExpired,
	}}
	r, _ := referencer(t, steps)
	var events []Event
	for i := range 20 {
		step := stepStored
		if i%2 == 1 {
			step = stepExpired
		}
		events = append(events, signalEvent(int64(i+1), objectids.ProjectIDFromTestNumber(3), "exec-"+strconv.Itoa(i%3), step.String()+":outputs"))
	}
	if err := r.Apply(context.Background(), securitysignal.ContentLevelReference, ContentLevelReference, events); err != nil {
		t.Fatal(err)
	}
	if steps.calls != 1 || len(steps.keys) != 20 {
		t.Fatalf("status reads = %d over %d keys, want one read", steps.calls, len(steps.keys))
	}
}

// A failed status read never stops the sink: every candidate goes with
// content_unavailable:status_unavailable and no token, and the failure is
// logged. A cancelled context is still an error (the relay is stopping).
func TestStatusReadFailureDeliversWithoutReferences(t *testing.T) {
	failing := &fakeStepStatus{err: errors.New("database down")}
	r, _ := referencer(t, failing)
	var log strings.Builder
	r.Logger = slog.New(slog.NewTextHandler(&log, nil))
	events := []Event{
		signalEvent(1, objectids.ProjectIDFromTestNumber(3), "exec-1", stepStored.String()+":outputs"),
		signalEvent(2, objectids.ProjectIDFromTestNumber(3), "", ""),
	}
	if err := r.Apply(context.Background(), securitysignal.ContentLevelReference, ContentLevelReference, events); err != nil {
		t.Fatalf("a status read failure failed the batch: %v", err)
	}
	for i, want := range []string{"content_unavailable:status_unavailable", "content_unavailable:no_step_content"} {
		if got := contentLabels(events[i].Signal); refOf(events[i].Signal) != "" || len(got) != 1 || got[0] != want {
			t.Errorf("event %d: ref %q labels %v, want %s", i, refOf(events[i].Signal), events[i].Signal.Labels, want)
		}
	}
	if !strings.Contains(log.String(), "database down") {
		t.Fatalf("the failure was not logged: %q", log.String())
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	events = []Event{signalEvent(1, objectids.ProjectIDFromTestNumber(3), "exec-1", stepStored.String()+":outputs")}
	if err := r.Apply(ctx, securitysignal.ContentLevelReference, ContentLevelReference, events); !errors.Is(err, context.Canceled) {
		t.Fatalf("a cancelled read: %v", err)
	}
}

// The reference of one sink does not reach another sink's copy, and the
// referenced envelope still validates against the schema.
func TestReferenceIsPerSinkAndValidates(t *testing.T) {
	schema := compileSchema(t)
	steps := &fakeStepStatus{statuses: map[uuid.UUID]securitysignal.StepContentStatus{stepStored: securitysignal.StepContentStored}}
	r, _ := referencer(t, steps)
	event, err := FromSignalRow(goldenRow(t, func(c *securitysignal.Canonical) {
		c.Signal.Locator = &securitysignal.SignalLocator{StepRef: stepStored.String() + ":outputs"}
		c.Correlation = &securitysignal.Correlation{CorrelationID: "exec-1"}
	}))
	if err != nil {
		t.Fatal(err)
	}
	shared := []Event{event}
	before := refOf(shared[0].Signal)
	forReference := slices.Clone(shared)
	if err := r.Apply(context.Background(), securitysignal.ContentLevelReference, ContentLevelReference, forReference); err != nil {
		t.Fatal(err)
	}
	if got := refOf(forReference[0].Signal); got == "" || got == before {
		t.Fatalf("no token: %+v", forReference[0].Signal)
	}
	if refOf(shared[0].Signal) != before {
		t.Fatal("the reference reached the event another sink is sent")
	}
	seq := int64(1)
	forReference[0].DeliverySeq = &seq
	if err := validate(t, schema, forReference[0]); err != nil {
		t.Fatalf("a referenced signal does not validate: %v", err)
	}
}

// The content label never removes a label the signal was recorded with:
// a full signal goes without the reason, and an earlier content label is
// replaced, not added to.
func TestContentLabelKeepsTheRecordedLabels(t *testing.T) {
	s := &Signal{}
	for i := range maxSignalLabels {
		s.Labels = append(s.Labels, "l"+strconv.Itoa(i))
	}
	recorded := slices.Clone(s.Labels)
	addContentLabel(s, securitysignal.ContentUnavailableExpired)
	if !slices.Equal(s.Labels, recorded) {
		t.Fatalf("a full signal: labels = %v", s.Labels)
	}

	s = &Signal{Labels: []string{"project:7", "content_unavailable:no_key"}}
	addContentLabel(s, securitysignal.ContentUnavailableExpired)
	if !slices.Equal(s.Labels, []string{"project:7", "content_unavailable:expired"}) {
		t.Fatalf("a replaced reason: labels = %v", s.Labels)
	}
	s = &Signal{Labels: append(slices.Clone(recorded[:maxSignalLabels-1]), "content_unavailable:no_key")}
	addContentLabel(s, securitysignal.ContentUnavailableExpired)
	if len(s.Labels) != maxSignalLabels || s.Labels[maxSignalLabels-1] != "content_unavailable:expired" {
		t.Fatalf("a full signal with an earlier reason: labels = %v", s.Labels)
	}
}

// A client or client_attested signal whose locator names a stored step, and
// that arrives with a producer-set ref and excerpt, leaves the export with
// neither and the no_step_content label, at both the reference and the
// excerpt level (issue 3661). The same signal of origin server gets a fresh
// reference and an excerpt (the positive control).
func TestClientOriginSignalDropsAProducerSetRefAndExcerpt(t *testing.T) {
	content, at := markerContent()
	for _, origin := range []string{securitysignal.OriginServer, securitysignal.OriginClient, securitysignal.OriginClientAttested} {
		for _, sink := range []string{ContentLevelReference, ContentLevelExcerpt} {
			f := newExcerptFixture(content)
			start, end := at, at+len(excerptMarker)
			e := signalEvent(77, objectids.ProjectIDFromTestNumber(3), "exec-1", stepStored.String()+":outputs")
			e.Signal.Origin = origin
			e.Signal.Locator.ByteStart, e.Signal.Locator.ByteEnd = &start, &end
			e.Signal.Evidence = &SignalEvidence{Digest: "k1:abc", Ref: "planted", Excerpt: "planted excerpt"}
			events := []Event{e}
			r, _ := referencer(t, &fakeStepStatus{statuses: map[uuid.UUID]securitysignal.StepContentStatus{stepStored: securitysignal.StepContentStored}})
			if err := r.Apply(context.Background(), securitysignal.ContentLevelExcerpt, sink, events); err != nil {
				t.Fatal(err)
			}
			if err := f.excerpter(true).Apply(context.Background(), securitysignal.ContentLevelExcerpt, sink, events); err != nil {
				t.Fatal(err)
			}
			s := events[0].Signal
			if s.Evidence == nil || s.Evidence.Digest != "k1:abc" || s.Evidence.Ref == "planted" || s.Evidence.Excerpt == "planted excerpt" {
				t.Fatalf("%s at %s: evidence %+v", origin, sink, s.Evidence)
			}
			if origin == securitysignal.OriginServer {
				if s.Evidence.Ref == "" || (sink == ContentLevelExcerpt) != strings.Contains(s.Evidence.Excerpt, excerptMarker) || len(contentLabels(s)) != 0 {
					t.Fatalf("server at %s: evidence %+v labels %v", sink, s.Evidence, s.Labels)
				}
				continue
			}
			if s.Evidence.Ref != "" || s.Evidence.Excerpt != "" || !slices.Equal(contentLabels(s), []string{"content_unavailable:no_step_content"}) {
				t.Errorf("%s at %s: evidence %+v labels %v", origin, sink, s.Evidence, s.Labels)
			}
		}
	}
}
