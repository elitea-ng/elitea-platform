package agentexecution

import (
	"context"

	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	executiondomain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/execution"
	"google.golang.org/protobuf/proto"
)

type recordedWouldDeny struct{ records []WouldDenyRecord }

func (r *recordedWouldDeny) RecordWouldDeny(_ context.Context, denied WouldDenyRecord) error {
	r.records = append(r.records, denied)
	return nil
}

func auditOnlyWorld(t *testing.T, bound ...objectids.ToolkitID) (*AuditOnly, *recordedWouldDeny, *fakeGovernedBindings, *fakeGovernedDefinitions, *fakeGovernedResolver) {
	t.Helper()
	stored := fakeGovernedToolkits{
		objectids.ToolkitIDFromTestNumber(21): jiraRef(map[string]any{"elitea_title": "jira-prod", "private": false, "credential_reference_id": frozenReference}),
		objectids.ToolkitIDFromTestNumber(22): jiraRef(map[string]any{"elitea_title": "jira-test", "private": false, "credential_reference_id": frozenReference}),
	}
	resolver := &fakeGovernedResolver{toolkits: stored, bound: map[objectids.ToolkitID]bool{}}
	for _, id := range bound {
		resolver.bound[id] = true
	}
	bindings := &fakeGovernedBindings{id: frozenBinding, digest: frozenDefinitionDigest}
	definitions := &fakeGovernedDefinitions{digest: frozenDefinitionDigest}
	recorder := &recordedWouldDeny{}
	audit, err := NewAuditOnly(resolver, bindings, stored, definitions, recorder, nil)
	if err != nil {
		t.Fatal(err)
	}
	return audit, recorder, bindings, definitions, resolver
}

func reasonsOf(records []WouldDenyRecord) map[objectids.ToolkitID][]string {
	out := map[objectids.ToolkitID][]string{}
	for _, record := range records {
		out[record.ToolkitID] = append(out[record.ToolkitID], record.Reasons...)
	}
	return out
}

// Audit only records what Enforce would refuse and refuses nothing: it changes
// neither the request nor its input.
func TestAuditOnlyRecordsWhatEnforceWouldRefuseAndChangesNothing(t *testing.T) {
	audit, recorder, bindings, _, _ := auditOnlyWorld(t, objectids.ToolkitIDFromTestNumber(21))
	request := governedSubmit(t, objectids.ToolkitIDFromTestNumber(21), objectids.ToolkitIDFromTestNumber(22))
	before := proto.Clone(request.Input)
	audit.EvaluateAuditOnly(context.Background(), request)
	// 21 is bound and resolves; 22 is not pinned to the identity.
	got := reasonsOf(recorder.records)
	want := map[objectids.ToolkitID][]string{objectids.ToolkitIDFromTestNumber(22): {"toolkit_not_bound"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("would-deny = %v, want %v", got, want)
	}
	if !proto.Equal(before, request.Input) {
		t.Fatal("the evaluation changed the input of the request")
	}
	if bindings.calls == 0 {
		t.Fatal("the binding was not read")
	}
	for _, record := range recorder.records {
		if record.TenantProjectID != objectids.ProjectIDFromTestNumber(7) || record.ApplicationVersionID != objectids.ApplicationVersionIDFromTestNumber(4) {
			t.Fatalf("a record names project %d version %d, want 7 and 4", record.TenantProjectID, record.ApplicationVersionID)
		}
	}
}

func TestAuditOnlyRecordsEveryCredentialedToolkitOfAnUnboundVersion(t *testing.T) {
	audit, recorder, bindings, _, _ := auditOnlyWorld(t, objectids.ToolkitIDFromTestNumber(21), objectids.ToolkitIDFromTestNumber(22))
	bindings.id = ""
	audit.EvaluateAuditOnly(context.Background(), governedSubmit(t, objectids.ToolkitIDFromTestNumber(21), objectids.ToolkitIDFromTestNumber(22)))
	got := reasonsOf(recorder.records)
	want := map[objectids.ToolkitID][]string{objectids.ToolkitIDFromTestNumber(21): {WouldDenyBindingNotActive}, objectids.ToolkitIDFromTestNumber(22): {WouldDenyBindingNotActive}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("would-deny = %v, want %v", got, want)
	}
}

func TestAuditOnlyRecordsAChangedDefinition(t *testing.T) {
	audit, recorder, _, definitions, _ := auditOnlyWorld(t, objectids.ToolkitIDFromTestNumber(21))
	definitions.digest = [32]byte{0x99}
	audit.EvaluateAuditOnly(context.Background(), governedSubmit(t, objectids.ToolkitIDFromTestNumber(21)))
	got := reasonsOf(recorder.records)
	if !slices.Equal(got[objectids.ToolkitIDFromTestNumber(21)], []string{WouldDenyBindingDigestMismatch}) {
		t.Fatalf("would-deny = %v, want the digest mismatch of toolkit 21", got)
	}
	if len(definitions.mismatches) != 0 {
		t.Fatalf("the evaluation wrote a mismatch event: %v", definitions.mismatches)
	}
}

func TestAuditOnlyRecordsNothingForARunThatEnforceWouldAdmit(t *testing.T) {
	audit, recorder, _, _, _ := auditOnlyWorld(t, objectids.ToolkitIDFromTestNumber(21), objectids.ToolkitIDFromTestNumber(22))
	audit.EvaluateAuditOnly(context.Background(), governedSubmit(t, objectids.ToolkitIDFromTestNumber(21), objectids.ToolkitIDFromTestNumber(22)))
	if len(recorder.records) != 0 {
		t.Fatalf("a run Enforce admits recorded %+v", recorder.records)
	}
}

func TestAuditOnlyReadsNoSecretAndIgnoresAdhocRuns(t *testing.T) {
	audit, recorder, bindings, _, _ := auditOnlyWorld(t, objectids.ToolkitIDFromTestNumber(21))
	adhoc := governedSubmit(t, objectids.ToolkitIDFromTestNumber(21))
	adhoc.CapabilityID, adhoc.CurrentTurn = executiondomain.AgentAdhocCapability, nil
	calls := bindings.calls
	audit.EvaluateAuditOnly(context.Background(), adhoc)
	if len(recorder.records) != 0 || bindings.calls != calls {
		t.Fatalf("an ad hoc run was evaluated: %+v, binding reads %d", recorder.records, bindings.calls-calls)
	}
}

func TestNewAuditOnlyRequiresEveryDependency(t *testing.T) {
	if _, err := NewAuditOnly(nil, nil, nil, nil, nil, nil); err == nil {
		t.Fatal("an evaluator with no dependency was built")
	}
}

type slowWouldDeny struct{ block bool }

func (r slowWouldDeny) RecordWouldDeny(ctx context.Context, _ WouldDenyRecord) error {
	if r.block {
		<-ctx.Done() // a recorder stuck on a busy audit chain, or an exhausted pool
		return ctx.Err()
	}
	panic("recorder exploded")
}

// A slow recorder cannot hold an admission: the evaluation is cut off, and a
// panicking one is caught. The admission goes on either way.
func TestAuditOnlyNeverHoldsOrBreaksAnAdmission(t *testing.T) {
	for name, recorder := range map[string]slowWouldDeny{"slow": {block: true}, "panic": {}} {
		t.Run(name, func(t *testing.T) {
			audit, _, bindings, _, _ := auditOnlyWorld(t, objectids.ToolkitIDFromTestNumber(21))
			audit.recorder = recorder
			audit.timeout = 50 * time.Millisecond
			bindings.id = "" // an unbound version: every credentialed toolkit would be recorded
			done := make(chan struct{})
			go func() {
				defer close(done)
				audit.EvaluateAuditOnly(context.Background(), governedSubmit(t, objectids.ToolkitIDFromTestNumber(21)))
			}()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("the evaluation held the admission")
			}
		})
	}
}
