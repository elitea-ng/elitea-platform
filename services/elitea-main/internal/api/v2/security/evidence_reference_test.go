package security

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

type refSigner struct {
	priv ed25519.PrivateKey
	pub  ed25519.PublicKey
}

func newRefSigner(t *testing.T) *refSigner {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return &refSigner{priv: priv, pub: pub}
}

func (s *refSigner) SignReference(message func(string) []byte) (securitysignal.LinkSignature, error) {
	return securitysignal.LinkSignature{KeyID: "sign-a", Bytes: ed25519.Sign(s.priv, message("sign-a"))}, nil
}

func (s *refSigner) ReferencePublicKeys() ([]securitysignal.LinkPublicKey, error) {
	return []securitysignal.LinkPublicKey{{ID: "sign-a", Key: s.pub}}, nil
}

// stepStatuses answers one status for every key, and records the keys.
type stepStatuses struct {
	status securitysignal.StepContentStatus
	err    error
	keys   []securitysignal.StepKey
}

func (s *stepStatuses) StepContentStatuses(_ context.Context, keys []securitysignal.StepKey) (map[securitysignal.StepKey]securitysignal.StepContentStatus, error) {
	s.keys = append(s.keys, keys...)
	if s.err != nil {
		return nil, s.err
	}
	out := map[securitysignal.StepKey]securitysignal.StepContentStatus{}
	for _, k := range keys {
		out[k] = s.status
	}
	return out, nil
}

// holds answers held for the surface it stands for, and records the project
// it was asked about.
type holds struct {
	held  bool
	err   error
	asked []string
}

func (h *holds) check(_ *http.Request, projectID string) (bool, error) {
	h.asked = append(h.asked, projectID)
	return h.held, h.err
}

var refNow = time.Date(2026, 12, 13, 9, 0, 0, 0, time.UTC)

// stepSignal is a row of project 7 whose locator names the inputs of a step
// of run exec-1, with a stored digest and a ref the ledger must never pass
// through.
func stepSignal(t *testing.T, step uuid.UUID) Record {
	t.Helper()
	s := signal("content.prompt_injection", "high")
	s.Locator = &securitysignal.SignalLocator{StepRef: step.String() + ":" + securitysignal.SideInputs}
	s.Evidence = &securitysignal.SignalEvidence{Digest: "d1", Ref: "stored-ref-never-passed-through"}
	return record(t, 41, 7, securitysignal.Canonical{
		Signal:      s,
		Correlation: &securitysignal.Correlation{CorrelationID: "exec-1"},
	})
}

type refWorld struct {
	signer           *refSigner
	steps            *stepStatuses
	central, project *holds
	handler          http.Handler
	row              Record
	step             uuid.UUID
}

func newRefWorld(t *testing.T, records ...Record) *refWorld {
	t.Helper()
	w := &refWorld{
		signer: newRefSigner(t), steps: &stepStatuses{status: securitysignal.StepContentStored},
		central: &holds{}, project: &holds{}, step: uuid.New(),
	}
	w.row = stepSignal(t, w.step)
	store := &fakeStore{records: append([]Record{w.row}, records...)}
	h := NewHandler(store).WithEvidenceReferences(EvidenceReferences{
		Signer: w.signer, Steps: w.steps, CentralRead: w.central.check, ProjectRead: w.project.check,
		Now: func() time.Time { return refNow },
	})
	w.handler = router(h)
	return w
}

func (w *refWorld) detail(t *testing.T, path string) SignalDetail {
	t.Helper()
	rec := get(t, w.handler, path)
	if rec.Code != http.StatusOK {
		t.Fatalf("%s: %d %s", path, rec.Code, rec.Body)
	}
	return decodeBody[SignalDetail](t, rec)
}

func refOf(d SignalDetail) string {
	if d.Signal.Evidence == nil {
		return ""
	}
	return d.Signal.Evidence.Ref
}

// The reference names the signal's row, run, step and side, and verifies.
func TestADetailCarriesAReferenceForAnEvidenceReader(t *testing.T) {
	w := newRefWorld(t)
	w.central.held = true
	d := w.detail(t, "/console/security_signals/"+w.row.EventID)
	ref, err := securitysignal.ReferenceCodec{Keys: w.signer}.Verify(refOf(d), refNow)
	if err != nil {
		t.Fatalf("the detail's reference does not verify: %v (%+v)", err, d.Signal.Evidence)
	}
	if ref.SignalID != w.row.ID || ref.RunID != "exec-1" || ref.StepID != w.step || ref.Side != securitysignal.SideInputs {
		t.Fatalf("reference = %+v", ref)
	}
	if d.Signal.Evidence.Digest != "d1" {
		t.Fatalf("the digest was lost: %+v", d.Signal.Evidence)
	}
	if len(w.steps.keys) != 1 || w.steps.keys[0].ProjectID != objectids.ProjectIDFromTestNumber(uint64(7)) {
		t.Fatalf("status keys = %+v", w.steps.keys)
	}
}

// A view-only caller never receives a capability token, on either surface,
// and the stored ref is never passed through.
func TestAViewOnlyCallerGetsNoReference(t *testing.T) {
	w := newRefWorld(t)
	for _, path := range []string{"/console/security_signals/", "/elitea_core/security_signals/prompt_lib/00000000-0000-0000-0000-000000000007/"} {
		d := w.detail(t, path+w.row.EventID)
		if refOf(d) != "" {
			t.Fatalf("%s: a view-only caller got a reference", path)
		}
		if d.Signal.Evidence == nil || d.Signal.Evidence.Digest != "d1" {
			t.Fatalf("%s: the digest was dropped with the ref: %+v", path, d.Signal.Evidence)
		}
	}
	if len(w.steps.keys) != 0 {
		t.Fatal("the step status was read for a caller who may not follow the reference")
	}
}

// Each surface asks its own scope: the central detail the administration
// mode, the project detail the path project, never the other.
func TestEachSurfaceChecksItsOwnScope(t *testing.T) {
	w := newRefWorld(t)
	w.central.held = true
	if refOf(w.detail(t, "/elitea_core/security_signals/prompt_lib/00000000-0000-0000-0000-000000000007/"+w.row.EventID)) != "" {
		t.Fatal("a central evidence reader got a reference on the project surface without the project grant")
	}
	if len(w.project.asked) != 1 || w.project.asked[0] != objectids.ProjectIDFromTestNumber(7).String() || len(w.central.asked) != 0 {
		t.Fatalf("project surface asked central %v, project %v", w.central.asked, w.project.asked)
	}
	w.central.held, w.project.held = false, true
	if refOf(w.detail(t, "/elitea_core/security_signals/prompt_lib/00000000-0000-0000-0000-000000000007/"+w.row.EventID)) == "" {
		t.Fatal("a project evidence reader got no reference on the project surface")
	}
	if refOf(w.detail(t, "/console/security_signals/"+w.row.EventID)) != "" {
		t.Fatal("a project evidence reader got a reference on the central surface")
	}
}

// No step, no stored content, no key, a failed status read or a failed
// permission check: no reference, and the detail is still answered.
func TestNoReferenceWithoutAStoredStepOrAKey(t *testing.T) {
	noStep := signal("content.prompt_injection", "high")
	direct := record(t, 42, 7, securitysignal.Canonical{Signal: noStep})
	w := newRefWorld(t, direct)
	w.central.held = true
	if refOf(w.detail(t, "/console/security_signals/"+direct.EventID)) != "" {
		t.Fatal("a signal with no step got a reference")
	}
	for _, status := range []securitysignal.StepContentStatus{
		securitysignal.StepContentEmpty, securitysignal.StepContentNotStored, securitysignal.StepContentAbsent,
	} {
		w.steps.status = status
		if refOf(w.detail(t, "/console/security_signals/"+w.row.EventID)) != "" {
			t.Fatalf("status %s got a reference", status)
		}
	}
	w.steps.status, w.steps.err = securitysignal.StepContentStored, errors.New("down")
	if refOf(w.detail(t, "/console/security_signals/"+w.row.EventID)) != "" {
		t.Fatal("a failed status read got a reference")
	}
	w.steps.err, w.central.err = nil, errors.New("resolver down")
	if refOf(w.detail(t, "/console/security_signals/"+w.row.EventID)) != "" {
		t.Fatal("a failed permission check got a reference")
	}

	keyless := NewHandler(&fakeStore{records: []Record{w.row}}).WithEvidenceReferences(EvidenceReferences{
		Steps: w.steps, CentralRead: func(*http.Request, string) (bool, error) { return true, nil },
	})
	if refOf(decodeBody[SignalDetail](t, get(t, router(keyless), "/console/security_signals/"+w.row.EventID))) != "" {
		t.Fatal("a handler with no signing key minted a reference")
	}
	if refOf(decodeBody[SignalDetail](t, get(t, router(NewHandler(&fakeStore{records: []Record{w.row}})), "/console/security_signals/"+w.row.EventID))) != "" {
		t.Fatal("a handler without references passed the stored ref through")
	}
}

// Expired content is still referenced for the console: the resolve route
// answers the expiry, which the drawer shows instead of an error.
func TestExpiredContentIsReferencedForTheConsole(t *testing.T) {
	w := newRefWorld(t)
	w.central.held = true
	w.steps.status = securitysignal.StepContentExpired
	if refOf(w.detail(t, "/console/security_signals/"+w.row.EventID)) == "" {
		t.Fatal("expired content got no reference")
	}
}

// The reference is a capability: no log line holds it, even when the status
// read fails after the permission check.
func TestTheReferenceIsNeverLogged(t *testing.T) {
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(previous) })

	w := newRefWorld(t)
	w.central.held = true
	token := refOf(w.detail(t, "/console/security_signals/"+w.row.EventID))
	if token == "" {
		t.Fatal("no reference minted")
	}
	w.steps.err = errors.New("down")
	w.detail(t, "/console/security_signals/"+w.row.EventID)
	payload, _, _ := strings.Cut(token, ".")
	if strings.Contains(logs.String(), payload) {
		t.Fatalf("a log line holds the reference: %s", logs.String())
	}
}
