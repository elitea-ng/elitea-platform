package agentexecution

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"google.golang.org/protobuf/proto"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	executionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/execution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/credentialgovernance/profile"
)

// modeStore records the context the admission store was called with.
type modeStore struct {
	recordingAdmissionStore
	ctx context.Context
}

func (s *modeStore) AdmitAgentExecution(ctx context.Context, admission Admission) (executionapp.AdmissionOutcome, error) {
	s.ctx = ctx
	return s.recordingAdmissionStore.AdmitAgentExecution(ctx, admission)
}

type scriptedModes struct {
	modes []profile.Mode
	reads int
}

func (s *scriptedModes) Mode(context.Context) profile.Mode {
	mode := s.modes[min(s.reads, len(s.modes)-1)]
	s.reads++
	return mode
}

type fakeContinuations struct {
	governed bool
	err      error
	scopes   []string
}

func (f *fakeContinuations) GovernedContinuationScope(_ context.Context, scope string) (bool, error) {
	f.scopes = append(f.scopes, scope)
	return f.governed, f.err
}

type recordingEvaluator struct {
	calls []SubmitRequest
}

func (r *recordingEvaluator) EvaluateAuditOnly(_ context.Context, request SubmitRequest) {
	r.calls = append(r.calls, request)
	// A careless evaluator that edits what it was given.
	if request.Input != nil {
		request.Input.UserInput = []byte(`"edited by the evaluator"`)
	}
}

type modeWorld struct {
	service      *AdmissionService
	store        *modeStore
	resolver     *fakeGovernedResolver
	modes        *scriptedModes
	continued    *fakeContinuations
	evaluator    *recordingEvaluator
	definitions  *fakeGovernedDefinitions
	admissionPin profile.Admission
}

func newModeWorld(t *testing.T, modes ...profile.Mode) *modeWorld {
	t.Helper()
	stored := fakeGovernedToolkits{objectids.ToolkitIDFromTestNumber(21): jiraRef(map[string]any{"elitea_title": "jira-prod", "private": false, "credential_reference_id": frozenReference})}
	credentials, resolver, _, _, definitions := governedWorldWithDefinitions(t, stored, objectids.ToolkitIDFromTestNumber(21))
	reader := &scriptedModes{modes: modes}
	admission := governedAdmissionForTest(t).WithModeReader(reader)
	store := &modeStore{recordingAdmissionStore: *successfulRecordingStore()}
	continued := &fakeContinuations{}
	evaluator := &recordingEvaluator{}
	service := testAdmissionService(t, &store.recordingAdmissionStore)
	service.store = store
	service.WithGovernedCredentials(credentials).WithCredentialModes(admission, continued).WithAuditOnlyEvaluator(evaluator)
	return &modeWorld{service: service, store: store, resolver: resolver, modes: reader, continued: continued,
		evaluator: evaluator, definitions: definitions, admissionPin: admission}
}

func governedAdmissionForTest(t *testing.T) profile.Admission {
	t.Helper()
	doc, canonical, err := profile.ParsePolicyDocument([]byte(`{"schema":"elitea.credential-policy.v1","allowed_identity_modes":["dedicated_agent"],"vault_required_credential_classes":[],"max_mandate_ttl_seconds":3600,"audit_backlog_alert_threshold":100}`))
	if err != nil {
		t.Fatal(err)
	}
	return profile.GovernedAdmission(profile.PolicyRevision{ID: "r1", Digest: profile.Digest(canonical), Document: doc, Canonical: canonical})
}

func (w *modeWorld) submit(t *testing.T, request SubmitRequest) {
	t.Helper()
	if _, err := w.service.Submit(context.Background(), request); err != nil {
		t.Fatalf("submit: %v", err)
	}
}

func (w *modeWorld) carried(t *testing.T) profile.Resolution {
	t.Helper()
	resolution, ok := profile.ResolutionFrom(w.store.ctx)
	if !ok {
		t.Fatal("the admission store was called with no resolution")
	}
	return resolution
}

// Enforce is today's admission: the freeze runs, the input carries the frozen
// reference, and the store sees the Enforce resolution with the boot revision.
func TestEnforceAdmissionIsTodays(t *testing.T) {
	w := newModeWorld(t, profile.ModeEnforce)
	w.submit(t, governedSubmit(t, objectids.ToolkitIDFromTestNumber(21)))
	if w.store.admission.GovernedCredentials == nil || len(w.store.admission.GovernedCredentials.References) != 1 {
		t.Fatalf("freeze = %+v", w.store.admission.GovernedCredentials)
	}
	if got := w.carried(t); !got.Enforcing() || got.RevisionID != "r1" || got.GovernedContinuation {
		t.Fatalf("resolution = %+v", got)
	}
	// With no mode wiring at all (an upgrade) the admission is the same.
	stored := fakeGovernedToolkits{objectids.ToolkitIDFromTestNumber(21): jiraRef(map[string]any{"elitea_title": "jira-prod", "private": false, "credential_reference_id": frozenReference})}
	credentials, _, _ := governedWorld(t, stored, objectids.ToolkitIDFromTestNumber(21))
	plain := &modeStore{recordingAdmissionStore: *successfulRecordingStore()}
	service := testAdmissionService(t, &plain.recordingAdmissionStore)
	service.store = plain
	service.WithGovernedCredentials(credentials)
	if _, err := service.Submit(context.Background(), governedSubmit(t, objectids.ToolkitIDFromTestNumber(21))); err != nil {
		t.Fatal(err)
	}
	if plain.admission.Record.RequestDigest != w.store.admission.Record.RequestDigest ||
		string(plain.admission.Record.InputBundle.Entries[0].Content) != string(w.store.admission.Record.InputBundle.Entries[0].Content) {
		t.Fatal("Enforce must admit byte for byte as a deployment with no mode wiring")
	}
	if got, _ := profile.ResolutionFrom(plain.ctx); !got.Enforcing() {
		t.Fatalf("no mode wiring must be Enforce: %+v", got)
	}
}

// Off and Audit only never freeze, never refuse and never rewrite: the input
// is byte for byte the input of a run with no governance.
func TestOffAndAuditOnlyDoNotFreezeOrRewrite(t *testing.T) {
	legacy := &modeStore{recordingAdmissionStore: *successfulRecordingStore()}
	legacyService := testAdmissionService(t, &legacy.recordingAdmissionStore)
	legacyService.store = legacy
	if _, err := legacyService.Submit(context.Background(), governedSubmit(t, objectids.ToolkitIDFromTestNumber(21))); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []profile.Mode{profile.ModeOff, profile.ModeAudit} {
		t.Run(string(mode), func(t *testing.T) {
			w := newModeWorld(t, mode)
			// A resolver that would refuse: the freeze must not even run.
			w.resolver.revoked = true
			w.submit(t, governedSubmit(t, objectids.ToolkitIDFromTestNumber(21)))
			if len(w.resolver.governed) != 0 {
				t.Fatalf("the freeze resolved %d toolkits", len(w.resolver.governed))
			}
			if w.store.admission.GovernedCredentials != nil {
				t.Fatal("no governed freeze may reach the admission transaction")
			}
			if w.store.admission.Record.RequestDigest != legacy.admission.Record.RequestDigest ||
				string(w.store.admission.Record.InputBundle.Entries[0].Content) != string(legacy.admission.Record.InputBundle.Entries[0].Content) {
				t.Fatal("the input must be byte for byte the legacy input")
			}
			if got := w.carried(t); got.Mode != mode || got.Enforcing() {
				t.Fatalf("resolution = %+v", got)
			}
		})
	}
}

// Audit only runs its evaluation on a copy: whatever the evaluator does to it,
// the admitted input is unchanged.
func TestAuditOnlyEvaluatesACopy(t *testing.T) {
	w := newModeWorld(t, profile.ModeAudit)
	request := governedSubmit(t, objectids.ToolkitIDFromTestNumber(21))
	before, err := proto.Marshal(request.Input)
	if err != nil {
		t.Fatal(err)
	}
	w.submit(t, request)
	if len(w.evaluator.calls) != 1 {
		t.Fatalf("evaluator calls = %d", len(w.evaluator.calls))
	}
	after, _ := proto.Marshal(request.Input)
	if string(before) != string(after) {
		t.Fatal("the evaluator changed the request input")
	}
	off := newModeWorld(t, profile.ModeOff)
	off.submit(t, governedSubmit(t, objectids.ToolkitIDFromTestNumber(21)))
	if len(off.evaluator.calls) != 0 {
		t.Fatal("Off must not evaluate")
	}
}

// The mode is read ONCE for an admission, whatever it does after: a mode that
// flips between calls cannot produce a mixed admission.
func TestTheModeIsResolvedOnce(t *testing.T) {
	w := newModeWorld(t, profile.ModeOff, profile.ModeEnforce, profile.ModeEnforce)
	w.submit(t, governedSubmit(t, objectids.ToolkitIDFromTestNumber(21)))
	if w.modes.reads != 1 {
		t.Fatalf("the mode was read %d times, want once", w.modes.reads)
	}
	if got := w.carried(t); got.Mode != profile.ModeOff {
		t.Fatalf("resolution = %+v", got)
	}
	if w.store.admission.GovernedCredentials != nil || len(w.resolver.governed) != 0 {
		t.Fatal("the freeze followed a later read, not the one resolution")
	}
}

// A retry of a committed admission is replayed before anything is resolved.
func TestAReplayReadsNoMode(t *testing.T) {
	stored := fakeGovernedToolkits{objectids.ToolkitIDFromTestNumber(21): jiraRef(map[string]any{"elitea_title": "jira-prod", "private": false, "credential_reference_id": frozenReference})}
	credentials, _, _, replays := governedWorldWithReplays(t, stored, objectids.ToolkitIDFromTestNumber(21))
	first := newModeWorld(t, profile.ModeEnforce)
	first.submit(t, governedSubmit(t, objectids.ToolkitIDFromTestNumber(21)))
	replays.outcome, replays.digest, replays.found = executionapp.AdmissionOutcome{ExecutionID: "e", CommandID: "c"}, first.store.admission.Record.RequestDigest, true

	reader := &scriptedModes{modes: []profile.Mode{profile.ModeEnforce}}
	replayStore := successfulRecordingStore()
	service := testAdmissionService(t, replayStore).WithGovernedCredentials(credentials).
		WithCredentialModes(governedAdmissionForTest(t).WithModeReader(reader), &fakeContinuations{})
	if _, err := service.Submit(context.Background(), governedSubmit(t, objectids.ToolkitIDFromTestNumber(21))); err != nil {
		t.Fatal(err)
	}
	if reader.reads != 0 {
		t.Fatalf("a replay read the mode %d times", reader.reads)
	}
}

// A deployment with the flag off has no governed freeze and reads no mode.
func TestFlagOffAdmissionReadsNoMode(t *testing.T) {
	reader := &scriptedModes{modes: []profile.Mode{profile.ModeOff}}
	store := &modeStore{recordingAdmissionStore: *successfulRecordingStore()}
	service := testAdmissionService(t, &store.recordingAdmissionStore)
	service.store = store
	service.WithCredentialModes(profile.LegacyAdmission(false).WithModeReader(reader), &fakeContinuations{})
	if _, err := service.Submit(context.Background(), governedSubmit(t, objectids.ToolkitIDFromTestNumber(21))); err != nil {
		t.Fatal(err)
	}
	if reader.reads != 0 {
		t.Fatalf("the flag-off admission read the mode %d times", reader.reads)
	}
	if _, ok := profile.ResolutionFrom(store.ctx); ok {
		t.Fatal("the flag-off admission carried a resolution")
	}
}

func continuedRequest(t *testing.T) SubmitRequest {
	t.Helper()
	request := governedSubmit(t, objectids.ToolkitIDFromTestNumber(21))
	turn := request.CurrentTurn
	request.CurrentTurn = nil
	request.SIOEvent = "chat_continue_predict"
	request.Input.ThreadId = proto.String("thread-hitl-1")
	request.Input.ShouldContinue = true
	request.Input.HitlResume = true
	request.Input.HitlAction = proto.String("approve")
	request.Input.HitlDecisions = []byte(`[{"interrupt_id":"interrupt-root-1","action":"approve","value":""}]`)
	request.CurrentContinueTurn = &CurrentContinueTurn{
		ProjectID: objectids.ProjectIDFromTestNumber(7), ActorUserID: objectids.UserIDFromTestNumber(19), ConversationUUID: turn.ConversationUUID,
		TargetParticipantID: turn.TargetParticipantID, Kind: CurrentRegenerationApplication,
		ApplicationID: turn.ApplicationID, ApplicationVersionID: turn.ApplicationVersionID, QuestionID: turn.QuestionID,
		ResponseMessageID: turn.ResponseMessageID, ExecutionGeneration: turn.QuestionID,
		ThreadID: "thread-hitl-1", InterruptID: "interrupt-root-1", Action: "approve",
		HITLDecisions: json.RawMessage(`[{"interrupt_id":"interrupt-root-1","action":"approve"}]`),
	}
	return request
}

// A run paused under Enforce and resumed after a lowering is Enforce: the
// freeze stores its credential references again (and so the definition digest
// check runs), in every mode.
func TestAGovernedContinuationIsEnforceInEveryMode(t *testing.T) {
	for _, mode := range []profile.Mode{profile.ModeOff, profile.ModeAudit, profile.ModeEnforce} {
		t.Run(string(mode), func(t *testing.T) {
			w := newModeWorld(t, mode)
			w.continued.governed = true
			w.submit(t, continuedRequest(t))
			if w.store.admission.GovernedCredentials == nil || len(w.store.admission.GovernedCredentials.References) != 1 {
				t.Fatalf("a governed continuation lost its credential references: %+v", w.store.admission.GovernedCredentials)
			}
			if got := w.carried(t); !got.Enforcing() || !got.GovernedContinuation || got.RevisionID != "r1" {
				t.Fatalf("resolution = %+v", got)
			}
			if w.modes.reads != 0 {
				t.Fatal("a governed continuation is Enforce without reading the mode")
			}
			if len(w.continued.scopes) != 1 || w.continued.scopes[0] != ContinuationScope(
				continuedRequest(t).CurrentContinueTurn.ConversationUUID, continuedRequest(t).CurrentContinueTurn.ResponseMessageID) {
				t.Fatalf("looked up %v", w.continued.scopes)
			}
		})
	}
}

// A continuation of a run that was never governed follows the mode; only a
// governed predecessor forces Enforce. A fresh turn looks up no predecessor.
func TestAContinuationOfALegacyRunFollowsTheMode(t *testing.T) {
	w := newModeWorld(t, profile.ModeOff)
	w.submit(t, continuedRequest(t))
	if got := w.carried(t); got.Mode != profile.ModeOff || got.GovernedContinuation {
		t.Fatalf("resolution = %+v", got)
	}
	if w.store.admission.GovernedCredentials != nil {
		t.Fatal("a legacy continuation was frozen")
	}
	fresh := newModeWorld(t, profile.ModeOff)
	fresh.submit(t, governedSubmit(t, objectids.ToolkitIDFromTestNumber(21)))
	if len(fresh.continued.scopes) != 0 {
		t.Fatalf("a fresh turn looked up a predecessor: %v", fresh.continued.scopes)
	}
}

// An unreadable predecessor is Enforce: fail closed.
func TestAnUnreadablePredecessorIsEnforce(t *testing.T) {
	w := newModeWorld(t, profile.ModeOff)
	w.continued.err = errors.New("database unavailable")
	w.submit(t, continuedRequest(t))
	if got := w.carried(t); !got.Enforcing() {
		t.Fatalf("resolution = %+v, want Enforce", got)
	}
	if w.store.admission.GovernedCredentials == nil {
		t.Fatal("Enforce must freeze")
	}
}

// A schedule, trigger or index schedule that resolved the mode for its mandate
// check keeps that one resolution for the admission.
func TestACarriedResolutionIsKept(t *testing.T) {
	w := newModeWorld(t, profile.ModeEnforce)
	ctx := profile.WithResolution(context.Background(), profile.Resolution{Mode: profile.ModeAudit, RevisionID: "r1"})
	if _, err := w.service.Submit(ctx, governedSubmit(t, objectids.ToolkitIDFromTestNumber(21))); err != nil {
		t.Fatal(err)
	}
	if got := w.carried(t); got.Mode != profile.ModeAudit || w.modes.reads != 0 {
		t.Fatalf("resolution = %+v reads=%d", got, w.modes.reads)
	}
	if w.store.admission.GovernedCredentials != nil {
		t.Fatal("the carried Audit only resolution was overruled")
	}
}

func TestContinuationOf(t *testing.T) {
	turn := &CurrentApplicationTurn{ConversationUUID: "c", ResponseMessageID: "r"}
	scope, continuation := ContinuationOf(turn, nil, nil, nil, nil, nil)
	if scope != ContinuationScope("c", "r") || continuation {
		t.Fatalf("fresh turn: %q %v", scope, continuation)
	}
	scope, continuation = ContinuationOf(nil, nil, nil, &CurrentContinueTurn{ConversationUUID: "c", ResponseMessageID: "r"}, nil, nil)
	if scope != ContinuationScope("c", "r") || !continuation {
		t.Fatalf("continue: %q %v", scope, continuation)
	}
	scope, continuation = ContinuationOf(nil, nil, nil, nil, &CurrentFanoutWakeTurn{ConversationUUID: "c", ResponseMessageID: "r"}, nil)
	if scope == "" || !continuation {
		t.Fatalf("fan-out wake: %q %v", scope, continuation)
	}
	scope, continuation = ContinuationOf(nil, nil, nil, nil, nil, &CurrentIdleCompactionTurn{ConversationUUID: "c", ResponseMessageID: "r"})
	if scope == "" || !continuation {
		t.Fatalf("idle compaction: %q %v", scope, continuation)
	}
	if scope, continuation = ContinuationOf(nil, nil, nil, nil, nil, nil); scope != "" || continuation {
		t.Fatalf("no turn: %q %v", scope, continuation)
	}
	if scope, _ = ContinuationOf(&CurrentApplicationTurn{ConversationUUID: "c"}, nil, nil, nil, nil, nil); scope != "" {
		t.Fatalf("a turn with no response has no scope: %q", scope)
	}
}
