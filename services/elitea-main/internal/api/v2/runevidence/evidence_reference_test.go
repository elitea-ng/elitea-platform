package runevidence

// The evidence reference resolve routes (ADR-0058 E7.1b, issue 2682) with
// the stores faked: the project route resolves a reference of its own
// project and audits the read first; a read that cannot be audited is
// refused; the central route needs the signal view and a reason; every
// refused token answers the same body.

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/runevidence"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

var (
	refNow     = time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)
	refStepOne = uuid.MustParse("0b7c2f4e-6d1a-4b8e-9f3a-2c5d7e9a1b3c")
	refStepTwo = uuid.MustParse("1c8d3f5a-7e2b-4c9f-8a4b-3d6e8f0b2c4d")
)

// refKeys signs and verifies reference tokens in the tests.
type refKeys struct {
	pub  ed25519.PublicKey
	priv ed25519.PrivateKey
}

func newRefKeys(t *testing.T) *refKeys {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return &refKeys{pub: pub, priv: priv}
}

func (k *refKeys) SignReference(message func(string) []byte) (securitysignal.LinkSignature, error) {
	return securitysignal.LinkSignature{KeyID: "k1", Bytes: ed25519.Sign(k.priv, message("k1"))}, nil
}

func (k *refKeys) ReferencePublicKeys() ([]securitysignal.LinkPublicKey, error) {
	return []securitysignal.LinkPublicKey{{ID: "k1", Key: k.pub}}, nil
}

func (k *refKeys) mint(t *testing.T, signalID int64, step uuid.UUID, side string, at time.Time) string {
	t.Helper()
	token, err := securitysignal.ReferenceCodec{Signer: k}.Mint(signalID, "run-1", step, side, at)
	if err != nil {
		t.Fatal(err)
	}
	return token
}

// fakeReferenceStore holds signals by ledger id and the steps of run-1 of
// project 3.
type fakeReferenceStore struct {
	signals  map[int64]securitysignal.ReferencedSignal
	records  map[string]runevidence.Record
	auditErr error
	reads    []repos.ReferenceRead
	// order records what happened, to show the audit comes before the answer.
	order *[]string
}

func (f *fakeReferenceStore) Signal(_ context.Context, id int64) (securitysignal.ReferencedSignal, error) {
	s, ok := f.signals[id]
	if !ok {
		return securitysignal.ReferencedSignal{}, securitysignal.ErrReferencedSignalNotFound
	}
	return s, nil
}

func (f *fakeReferenceStore) Step(_ context.Context, projectID objectids.ProjectID, runID string, stepID string) (runevidence.Record, error) {
	r, ok := f.records[stepID]
	if !ok || projectID != objectids.ProjectIDFromTestNumber(3) || runID != "run-1" {
		return runevidence.Record{}, repos.ErrRunNotFound
	}
	return r, nil
}

func (f *fakeReferenceStore) RecordReferenceRead(_ context.Context, read repos.ReferenceRead) error {
	if f.order != nil {
		*f.order = append(*f.order, "audit")
	}
	if f.auditErr != nil {
		return f.auditErr
	}
	f.reads = append(f.reads, read)
	return nil
}

type countingBuffer struct{ inputs []securitysignal.Input }

func (b *countingBuffer) Offer(_ securitysignal.Budget, in securitysignal.Input) bool {
	b.inputs = append(b.inputs, in)
	return true
}

const referenceBody = `{"text":"stored tool result"}`

// referenceFixture is one signal (ledger id 41) of project 3 whose locator
// names the inputs of step one of run-1, and a signal of project 9 (42).
func referenceFixture() (*fakeReferenceStore, fakeContent) {
	digest := sha256.Sum256([]byte(referenceBody))
	key := "3/runs/run-1/" + refStepOne.String() + "/inputs"
	store := &fakeReferenceStore{
		signals: map[int64]securitysignal.ReferencedSignal{
			41: {ID: 41, EventID: "0193a000-0000-7000-8000-000000000041", ProjectID: objectids.ProjectIDFromTestNumber(3), Type: "content.prompt_injection", RunID: "run-1", StepRef: refStepOne.String() + ":inputs"},
			42: {ID: 42, EventID: "0193a000-0000-7000-8000-000000000042", ProjectID: objectids.ProjectIDFromTestNumber(9), Type: "content.prompt_injection", RunID: "run-1", StepRef: refStepOne.String() + ":inputs"},
		},
		records: map[string]runevidence.Record{
			refStepOne.String(): {RunID: "run-1", StepID: refStepOne.String(), ProjectID: objectids.ProjectIDFromTestNumber(3),
				Inputs: runevidence.ContentMeta{Digest: digest[:], Size: int64(len(referenceBody)), MediaType: runevidence.MediaJSON, ObjectKey: key}},
			refStepTwo.String(): {RunID: "run-1", StepID: refStepTwo.String(), ProjectID: objectids.ProjectIDFromTestNumber(3),
				Inputs: runevidence.ContentMeta{Digest: digest[:], Size: int64(len(referenceBody)), MediaType: runevidence.MediaJSON, ObjectKey: key}},
		},
	}
	return store, fakeContent{key: []byte(referenceBody)}
}

// post serves one resolve request as user 8.
func post(t *testing.T, pattern, target string, handler http.HandlerFunc, body string) *httptest.ResponseRecorder {
	t.Helper()
	router := chi.NewRouter()
	router.Post(pattern, handler)
	request := httptest.NewRequest(http.MethodPost, target, strings.NewReader(body))
	request = request.WithContext(auth.ContextWithUser(request.Context(), auth.User{ID: "00000000-0000-0000-0000-000000000008", UserID: "00000000-0000-0000-0000-000000000008"}))
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, request)
	return recorder
}

func requestBody(t *testing.T, reference, reason string) string {
	t.Helper()
	raw, err := json.Marshal(ReferenceRequest{Reference: reference, ReasonCode: reason})
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

const (
	projectTarget = "/evidence_references/prompt_lib/00000000-0000-0000-0000-000000000003/resolve"
	centralTarget = "/evidence_references/administration/resolve"
)

func viewAll(*http.Request, objectids.ProjectID) (bool, error) { return true, nil }

// The project route resolves a reference of a signal of its project: the
// referenced side only, audited before the answer.
func TestProjectReferenceResolvesAndAudits(t *testing.T) {
	keys := newRefKeys(t)
	store, content := referenceFixture()
	var order []string
	store.order = &order
	h := NewReferenceHandler(ReferenceConfig{Store: store, Content: content, Keys: keys, Now: func() time.Time { return refNow }})
	token := keys.mint(t, 41, refStepOne, securitysignal.SideInputs, refNow)
	recorder := post(t, ProjectReferencePath, projectTarget, h.ResolveProject, requestBody(t, token, ""))
	if recorder.Code != http.StatusOK {
		t.Fatalf("status %d: %s", recorder.Code, recorder.Body)
	}
	got := decode[ReferenceContent](t, recorder)
	if got.Content.Content == nil || *got.Content.Content != referenceBody || got.StepID != refStepOne.String() || got.Side != "inputs" {
		t.Fatalf("answer %+v", got)
	}
	if got.SignalEventID != store.signals[41].EventID {
		t.Fatalf("the answer names signal %q", got.SignalEventID)
	}
	if len(store.reads) != 1 || store.reads[0].Central || store.reads[0].SignalEventID != "0193a000-0000-7000-8000-000000000041" || store.reads[0].UserID != (objectids.UserIDFromTestNumber(8)) {
		t.Fatalf("audit %+v", store.reads)
	}
	if len(order) != 1 || order[0] != "audit" {
		t.Fatalf("order %v", order)
	}
	// A signal of another project is refused on this project's route.
	other := keys.mint(t, 42, refStepOne, securitysignal.SideInputs, refNow)
	if recorder := post(t, ProjectReferencePath, projectTarget, h.ResolveProject, requestBody(t, other, "")); recorder.Code != http.StatusNotFound {
		t.Fatalf("another project's signal: %d", recorder.Code)
	}
}

// A read the audit cannot record is refused, and nothing is answered.
func TestReferenceReadThatCannotBeAuditedIsRefused(t *testing.T) {
	keys := newRefKeys(t)
	for name, resolve := range map[string]func(h *ReferenceHandler) (string, string, http.HandlerFunc, string){
		"project": func(h *ReferenceHandler) (string, string, http.HandlerFunc, string) {
			return ProjectReferencePath, projectTarget, h.ResolveProject, ""
		},
		"central": func(h *ReferenceHandler) (string, string, http.HandlerFunc, string) {
			return CentralReferencePath, centralTarget, h.ResolveCentral, ReasonIncidentInvestigation
		},
	} {
		store, content := referenceFixture()
		store.auditErr = errors.New("audit store down")
		signals := &countingBuffer{}
		h := NewReferenceHandler(ReferenceConfig{Store: store, Content: content, Keys: keys, View: viewAll, Signals: signals, Now: func() time.Time { return refNow }})
		pattern, target, handler, reason := resolve(h)
		recorder := post(t, pattern, target, handler, requestBody(t, keys.mint(t, 41, refStepOne, securitysignal.SideInputs, refNow), reason))
		if recorder.Code != http.StatusServiceUnavailable || strings.Contains(recorder.Body.String(), "stored tool result") {
			t.Fatalf("%s: status %d body %s", name, recorder.Code, recorder.Body)
		}
		if len(signals.inputs) != 0 {
			t.Fatalf("%s: an unaudited read raised a signal", name)
		}
	}
}

// The central route: the signal view and a reason code are required, each
// accepted read is audited with the reason and raises one access.evidence_read.
func TestCentralReferenceNeedsTheViewAndAReason(t *testing.T) {
	keys := newRefKeys(t)
	store, content := referenceFixture()
	signals := &countingBuffer{}
	viewOf := map[objectids.ProjectID]bool{objectids.ProjectIDFromTestNumber(3): true}
	view := func(_ *http.Request, project objectids.ProjectID) (bool, error) { return viewOf[project], nil }
	h := NewReferenceHandler(ReferenceConfig{Store: store, Content: content, Keys: keys, View: view, Signals: signals, Now: func() time.Time { return refNow }})
	token := keys.mint(t, 41, refStepOne, securitysignal.SideInputs, refNow)

	if recorder := post(t, CentralReferencePath, centralTarget, h.ResolveCentral, requestBody(t, token, "")); recorder.Code != http.StatusBadRequest {
		t.Fatalf("no reason: %d", recorder.Code)
	}
	if recorder := post(t, CentralReferencePath, centralTarget, h.ResolveCentral, requestBody(t, token, "because I wanted to")); recorder.Code != http.StatusBadRequest {
		t.Fatalf("free text reason: %d", recorder.Code)
	}
	// legal_hold is a code of the contract's AccessReasonCode for
	// re-identification only (E7.3): an evidence read refuses it.
	if recorder := post(t, CentralReferencePath, centralTarget, h.ResolveCentral, requestBody(t, token, "legal_hold")); recorder.Code != http.StatusBadRequest {
		t.Fatalf("legal_hold reason: %d", recorder.Code)
	}
	if recorder := post(t, CentralReferencePath, centralTarget, h.ResolveCentral, `{"reference":"`+token+`","reason_code":"other","run_id":"run-1"}`); recorder.Code != http.StatusBadRequest {
		t.Fatalf("a run id in the body: %d", recorder.Code)
	}
	if len(store.reads) != 0 || len(signals.inputs) != 0 {
		t.Fatal("a refused read was audited or raised a signal")
	}
	recorder := post(t, CentralReferencePath, centralTarget, h.ResolveCentral, requestBody(t, token, ReasonUserReport))
	if recorder.Code != http.StatusOK {
		t.Fatalf("status %d: %s", recorder.Code, recorder.Body)
	}
	if len(store.reads) != 1 || !store.reads[0].Central || store.reads[0].ReasonCode != ReasonUserReport {
		t.Fatalf("audit %+v", store.reads)
	}
	if len(signals.inputs) != 1 || signals.inputs[0].Type != securitysignal.TypeEvidenceRead ||
		signals.inputs[0].ProjectID != objectids.ProjectIDFromTestNumber(3) || len(signals.inputs[0].Labels) != 1 || signals.inputs[0].Labels[0] != "reason:user_report" {
		t.Fatalf("signals %+v", signals.inputs)
	}
	// A signal the caller may not view: the same refusal as a bad token.
	notViewed := keys.mint(t, 42, refStepOne, securitysignal.SideInputs, refNow)
	if recorder := post(t, CentralReferencePath, centralTarget, h.ResolveCentral, requestBody(t, notViewed, ReasonUserReport)); recorder.Code != http.StatusNotFound {
		t.Fatalf("a signal the caller may not view: %d", recorder.Code)
	}
}

// A token with a changed byte, an expired token, a token of a signal the
// caller may not view, a token of a step that no signal carries, and a token
// whose signal is gone: each refused with the same status and body.
func TestRefusedReferencesAnswerTheSameBody(t *testing.T) {
	keys := newRefKeys(t)
	store, content := referenceFixture()
	// Signal 43 names step two; a token for step two of signal 41 names a
	// step that signal does not carry (another step of the same run).
	store.signals[43] = securitysignal.ReferencedSignal{ID: 43, ProjectID: objectids.ProjectIDFromTestNumber(3), RunID: "run-1", StepRef: refStepTwo.String() + ":inputs"}
	// Signal 44 has no step at all (a run with no signal for that step).
	store.signals[44] = securitysignal.ReferencedSignal{ID: 44, ProjectID: objectids.ProjectIDFromTestNumber(3)}
	view := func(_ *http.Request, project objectids.ProjectID) (bool, error) {
		return project == objectids.ProjectIDFromTestNumber(3), nil
	}
	h := NewReferenceHandler(ReferenceConfig{Store: store, Content: content, Keys: keys, View: view, Signals: &countingBuffer{}, Now: func() time.Time { return refNow }})
	good := keys.mint(t, 41, refStepOne, securitysignal.SideInputs, refNow)
	changed := []byte(good)
	changed[5] ^= 1
	cases := map[string]string{
		"a changed byte":                   string(changed),
		"expired":                          keys.mint(t, 41, refStepOne, securitysignal.SideInputs, refNow.Add(-securitysignal.ReferenceTTL-time.Second)),
		"a signal the caller may not view": keys.mint(t, 42, refStepOne, securitysignal.SideInputs, refNow),
		"another step of the same run":     keys.mint(t, 41, refStepTwo, securitysignal.SideInputs, refNow),
		"another side of the step":         keys.mint(t, 41, refStepOne, securitysignal.SideOutputs, refNow),
		"a signal with no step":            keys.mint(t, 44, refStepOne, securitysignal.SideInputs, refNow),
		"a signal no longer in the ledger": keys.mint(t, 99, refStepOne, securitysignal.SideInputs, refNow),
		"another key":                      newRefKeys(t).mint(t, 41, refStepOne, securitysignal.SideInputs, refNow),
	}
	var bodies []string
	for name, token := range cases {
		recorder := post(t, CentralReferencePath, centralTarget, h.ResolveCentral, requestBody(t, token, ReasonRoutineReview))
		if recorder.Code != http.StatusNotFound {
			t.Errorf("%s: status %d", name, recorder.Code)
		}
		bodies = append(bodies, recorder.Body.String())
	}
	for _, b := range bodies {
		if b != bodies[0] {
			t.Fatalf("the refusals differ: %q vs %q", b, bodies[0])
		}
	}
	if len(store.reads) != 0 {
		t.Fatalf("a refused reference was read: %+v", store.reads)
	}
}

// An expired step answers its expiry, as GetContent does, with no content
// and no audit row.
func TestReferenceToExpiredContentAnswersTheExpiry(t *testing.T) {
	keys := newRefKeys(t)
	store, content := referenceFixture()
	at := refNow.Add(-time.Hour)
	r := store.records[refStepOne.String()]
	r.ContentExpiredAt, r.ContentExpiredPolicy = &at, "retention.step_content:30d"
	store.records[refStepOne.String()] = r
	h := NewReferenceHandler(ReferenceConfig{Store: store, Content: content, Keys: keys, Now: func() time.Time { return refNow }})
	recorder := post(t, ProjectReferencePath, projectTarget, h.ResolveProject, requestBody(t, keys.mint(t, 41, refStepOne, securitysignal.SideInputs, refNow), ""))
	got := decode[ReferenceContent](t, recorder)
	if recorder.Code != http.StatusOK || got.Status != string(runevidence.ContentExpired) || got.ExpiredAt == nil || got.Policy == nil || got.Content.Content != nil {
		t.Fatalf("status %d answer %+v", recorder.Code, got)
	}
}

func TestReferenceHandlerWithoutAStoreAnswers503(t *testing.T) {
	h := NewReferenceHandler(ReferenceConfig{})
	if recorder := post(t, CentralReferencePath, centralTarget, h.ResolveCentral, `{"reference":"x"}`); recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("status %d", recorder.Code)
	}
}
