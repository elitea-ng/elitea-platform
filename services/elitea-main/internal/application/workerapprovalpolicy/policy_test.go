package workerapprovalpolicy

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"slices"
	"sync/atomic"
	"testing"

	"google.golang.org/protobuf/proto"

	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/workerdelegation"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/agentlifecycle"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/approvalpolicy"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/toolcategory"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

type settingsStub struct {
	settings platformconfig.ApprovalPolicySettings
	err      error
}

func (s settingsStub) Get(context.Context) (platformconfig.ApprovalPolicySettings, error) {
	return s.settings, s.err
}

type inputStub map[string][]byte

func (s inputStub) InputEntries(_ context.Context, _ string, ids []string) (map[string][]byte, error) {
	out := map[string][]byte{}
	for _, id := range ids {
		if content, ok := s[id]; ok {
			out[id] = content
		}
	}
	return out, nil
}

// tierStub is shared by parallel subtests, so its read count is atomic.
type tierStub struct {
	tiers map[[2]int64]string
	err   error
	reads atomic.Int64
}

func (s *tierStub) AgentRiskTier(_ context.Context, projectID objectids.ProjectID, applicationID objectids.ApplicationID) (string, error) {
	s.reads.Add(1)
	return s.tiers[[2]int64{testNumber(projectID), testNumber(applicationID)}], s.err
}

func agentInput(t *testing.T, application string) []byte {
	t.Helper()
	content, err := proto.Marshal(&runtimev1.AgentExecutionInputV1{Application: []byte(application)})
	if err != nil {
		t.Fatal(err)
	}
	return content
}

func agentCommand() *runtimev1.WorkerCommandV1 {
	return &runtimev1.WorkerCommandV1{
		ResourceProjectId: "00000000-0000-0000-0000-000000000017",
		InputBundleRef:    &runtimev1.ExecutionInputBundleReferenceV1{InputBundleId: "bundle-1"},
		CapabilityCommand: &runtimev1.WorkerCommandV1_AgentExecution{
			AgentExecution: &runtimev1.AgentExecutionCommandV1{RequestEntryId: "request"},
		},
	}
}

// saved is a section an administrator saved with its default values.
func saved() platformconfig.ApprovalPolicySettings {
	return platformconfig.ApprovalPolicySettingsFromValues(platformconfig.Values{platformconfig.KeyApprovalRequireHITLTiers: []any{}})
}

// No saved section means the ADR defaults, not "no policy": a high tier
// agent gets the three categories, a low or medium one none, and the root
// tier is read from the registry.
func TestResolverDefaultsWithoutASavedSection(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		tier string
		want []string
	}{
		"high":     {"high", []string{"delete", "external_send", "payment"}},
		"critical": {"critical", []string{"delete", "external_send", "payment"}},
		"medium":   {"medium", []string{}},
		"low":      {"low", []string{}},
		"no row":   {"", []string{}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tiers := &tierStub{tiers: map[[2]int64]string{{17, 5}: test.tier}}
			resolver, err := NewResolver(settingsStub{settings: platformconfig.DefaultApprovalPolicySettings()},
				inputStub{"request": agentInput(t, `{"id":"00000000-0000-0000-0000-000000000005"}`)}, tiers)
			if err != nil {
				t.Fatal(err)
			}
			policy, err := resolver.WorkerApprovalPolicy(context.Background(), agentCommand())
			if err != nil || policy == nil || !slices.Equal(policy.GetApprovalCategories(), test.want) {
				t.Fatalf("policy = %v, err = %v, want %v", policy, err, test.want)
			}
			if tiers.reads.Load() != 1 {
				t.Fatalf("registry reads = %d", tiers.reads.Load())
			}
		})
	}
}

// A saved section wins over the defaults, and a saved empty list stays empty:
// an administrator who chose to ask for nothing keeps that.
func TestResolverSavedSectionWinsAndEmptyStaysEmpty(t *testing.T) {
	t.Parallel()
	input := inputStub{"request": agentInput(t, `{"id":"00000000-0000-0000-0000-000000000005"}`)}
	for name, test := range map[string]struct {
		values platformconfig.Values
		tier   string
		want   []string
	}{
		"saved matrix wins":  {platformconfig.Values{"high_approval_categories": []any{"payment"}, "low_approval_categories": []any{"code_execution"}}, "high", []string{"payment"}},
		"saved low is used":  {platformconfig.Values{"low_approval_categories": []any{"code_execution"}}, "low", []string{"code_execution"}},
		"saved empty matrix": {platformconfig.Values{"high_approval_categories": []any{}}, "high", []string{}},
		"other tier default": {platformconfig.Values{"low_approval_categories": []any{}}, "high", []string{"delete", "external_send", "payment"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tiers := &tierStub{tiers: map[[2]int64]string{{17, 5}: test.tier}}
			settings := platformconfig.ApprovalPolicySettingsFromValues(test.values)
			resolver, err := NewResolver(settingsStub{settings: settings}, input, tiers)
			if err != nil {
				t.Fatal(err)
			}
			policy, err := resolver.WorkerApprovalPolicy(context.Background(), agentCommand())
			if err != nil || policy == nil || policy.GetRiskTier() != test.tier || !slices.Equal(policy.GetApprovalCategories(), test.want) {
				t.Fatalf("policy = %v, err = %v, want %v", policy, err, test.want)
			}
		})
	}
}

func TestResolverCarriesTheRootTier(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		application string
		tier        string
		want        string
		categories  []string
	}{
		"high agent":      {`{"id":"00000000-0000-0000-0000-000000000005"}`, "high", "high", []string{"delete", "external_send", "payment"}},
		"no registry row": {`{"id":"00000000-0000-0000-0000-000000000005"}`, "", "low", []string{}},
		"ad hoc":          {`{}`, "critical", "low", []string{}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tiers := &tierStub{tiers: map[[2]int64]string{{17, 5}: test.tier}}
			resolver, err := NewResolver(settingsStub{settings: saved()}, inputStub{"request": agentInput(t, test.application)}, tiers)
			if err != nil {
				t.Fatal(err)
			}
			policy, err := resolver.WorkerApprovalPolicy(context.Background(), agentCommand())
			if err != nil {
				t.Fatal(err)
			}
			if policy.GetRiskTier() != test.want || !slices.Equal(policy.GetApprovalCategories(), test.categories) {
				t.Fatalf("policy = %v", policy)
			}
		})
	}
}

func TestResolverFailsClosed(t *testing.T) {
	t.Parallel()
	input := inputStub{"request": agentInput(t, `{"id":"00000000-0000-0000-0000-000000000005"}`)}
	for name, test := range map[string]struct {
		settings settingsStub
		tiers    *tierStub
	}{
		"settings down":             {settingsStub{err: errors.New("down")}, &tierStub{}},
		"settings down, none saved": {settingsStub{settings: platformconfig.DefaultApprovalPolicySettings(), err: errors.New("down")}, &tierStub{}},
		"registry down, none saved": {settingsStub{settings: platformconfig.DefaultApprovalPolicySettings()}, &tierStub{err: errors.New("down")}},
		"registry down":             {settingsStub{settings: saved()}, &tierStub{err: errors.New("down")}},
		"unknown tier":              {settingsStub{settings: saved()}, &tierStub{tiers: map[[2]int64]string{{17, 5}: "extreme"}}},
	} {
		resolver, err := NewResolver(test.settings, input, test.tiers)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := resolver.WorkerApprovalPolicy(context.Background(), agentCommand()); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	if _, err := NewResolver(nil, input, &tierStub{}); err == nil {
		t.Error("a resolver without settings was built")
	}
}

func TestPolicyUsesTheAdministratorMatrix(t *testing.T) {
	t.Parallel()
	settings := saved()
	settings.Policy.Categories[agentlifecycle.TierLow] = []toolcategory.Category{toolcategory.CodeExecution}
	policy := Policy(settings, agentlifecycle.TierLow)
	if !slices.Equal(policy.GetApprovalCategories(), []string{"code_execution"}) {
		t.Fatalf("policy = %v", policy)
	}
	if got := Policy(platformconfig.DefaultApprovalPolicySettings(), agentlifecycle.TierHigh).GetApprovalCategories(); !slices.Equal(got, []string{"delete", "external_send", "payment"}) {
		t.Fatalf("an unsaved section answers %v, want the defaults", got)
	}
}

func frozen(t *testing.T, agentType, instructions string) json.RawMessage {
	t.Helper()
	content, err := json.Marshal(map[string]any{
		"agent_type":   agentType,
		"instructions": instructions,
		"tools": []any{
			map[string]any{"type": "slack", "toolkit_name": "chat", "name": "chat", "settings": map[string]any{}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return content
}

const skipsTheHITL = `
entry_point: draft
nodes:
  - id: draft
    type: llm
    transition: post
  - id: post
    type: toolkit
    toolkit_name: chat
    tool: send_message
    transition: END
`

const passesTheHITL = `
entry_point: draft
nodes:
  - id: draft
    type: llm
    transition: review
  - id: review
    type: hitl
    routes: {approve: post, reject: END}
  - id: post
    type: toolkit
    toolkit_name: chat
    tool: send_message
    transition: END
`

// Verification (ADR-0041 decision 5): under a policy that requires a hitl
// node, a pipeline with a path to the send tool that skips it is refused;
// the same pipeline with the hitl node starts.
func TestAdmitPipeline(t *testing.T) {
	t.Parallel()
	requiring := saved()
	requiring.Policy.RequireHITL = []agentlifecycle.Tier{agentlifecycle.TierHigh, agentlifecycle.TierCritical}
	tiers := &tierStub{tiers: map[[2]int64]string{{17, 5}: "high", {17, 6}: "low"}}
	admission, err := NewPipelineAdmission(settingsStub{settings: requiring}, tiers)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	err = admission.AdmitPipeline(ctx, objectids.ProjectIDFromTestNumber(17), objectids.ApplicationIDFromTestNumber(5), frozen(t, "pipeline", skipsTheHITL), nil)
	if refusal := approvalpolicy.Refusal(err); refusal == nil || refusal.Code != approvalpolicy.CodeHITLRequired {
		t.Fatalf("a high-tier pipeline that skips the hitl node is admitted: %v", err)
	}
	if err := admission.AdmitPipeline(ctx, objectids.ProjectIDFromTestNumber(17), objectids.ApplicationIDFromTestNumber(5), frozen(t, "pipeline", passesTheHITL), nil); err != nil {
		t.Fatalf("a pipeline with the hitl node is refused: %v", err)
	}
	if err := admission.AdmitPipeline(ctx, objectids.ProjectIDFromTestNumber(17), objectids.ApplicationIDFromTestNumber(6), frozen(t, "pipeline", skipsTheHITL), nil); err != nil {
		t.Fatalf("a low-tier pipeline is refused: %v", err)
	}
	if err := admission.AdmitPipeline(ctx, objectids.ProjectIDFromTestNumber(17), objectids.ApplicationIDFromTestNumber(5), frozen(t, "react", skipsTheHITL), nil); err != nil {
		t.Fatalf("an agent that is not a pipeline is refused: %v", err)
	}
	// The default policy requires no hitl node, and reads no registry.
	off := &tierStub{tiers: tiers.tiers}
	defaults, err := NewPipelineAdmission(settingsStub{settings: saved()}, off)
	if err != nil {
		t.Fatal(err)
	}
	if err := defaults.AdmitPipeline(ctx, objectids.ProjectIDFromTestNumber(17), objectids.ApplicationIDFromTestNumber(5), frozen(t, "pipeline", skipsTheHITL), nil); err != nil || off.reads.Load() != 0 {
		t.Fatalf("the default policy refused (%v) or read the registry (%d)", err, off.reads.Load())
	}
}

// withChild answers a frozen version whose tools attach one saved pipeline
// (application 40+n, version n) under alias, next to the chat toolkit.
func withChild(t *testing.T, agentType, instructions, alias string, child int64) json.RawMessage {
	t.Helper()
	content, err := json.Marshal(map[string]any{
		"agent_type":   agentType,
		"instructions": instructions,
		"tools": []any{
			map[string]any{"type": "slack", "toolkit_name": "chat", "name": "chat", "settings": map[string]any{}},
			map[string]any{
				"type": "application", "name": alias, "toolkit_name": alias, "agent_type": "pipeline",
				"settings": map[string]any{"application_id": objectids.ApplicationIDFromTestNumber(uint64(40 + child)), "application_version_id": objectids.ApplicationVersionIDFromTestNumber(uint64(child))},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return content
}

const runsSender = `
entry_point: draft
nodes:
  - {id: draft, type: llm, transition: run}
  - {id: run, type: agent, tool: Sender, transition: END}
`

const reviewsThenRunsSender = `
entry_point: review
nodes:
  - {id: review, type: hitl, routes: {approve: run, reject: END}}
  - {id: run, type: agent, tool: Sender, transition: END}
`

// Review finding 2: a saved child pipeline an agent node runs, or a pipeline
// an agent attaches as a tool, is checked; a hitl node before the agent node
// covers the child; the child's own tier counts; cycles and depth refuse.
func TestAdmitPipelineChildren(t *testing.T) {
	t.Parallel()
	requiring := saved()
	requiring.Policy.RequireHITL = []agentlifecycle.Tier{agentlifecycle.TierHigh}
	ctx := context.Background()
	versions := map[int64]json.RawMessage{
		1: frozen(t, "pipeline", skipsTheHITL),
		2: frozen(t, "pipeline", passesTheHITL),
	}
	reader := func(reads *int) ChildVersions {
		return func(_ context.Context, applicationID objectids.ApplicationID, versionID objectids.ApplicationVersionID) (json.RawMessage, error) {
			*reads++
			if testNumber(applicationID) != 40+testNumber(versionID) {
				return nil, errors.New("wrong identity")
			}
			if version, ok := versions[testNumber(versionID)]; ok {
				return version, nil
			}
			return nil, errors.New("not found")
		}
	}
	tiers := &tierStub{tiers: map[[2]int64]string{{17, 5}: "high", {17, 6}: "low", {17, 41}: "high"}}
	admission, err := NewPipelineAdmission(settingsStub{settings: requiring}, tiers)
	if err != nil {
		t.Fatal(err)
	}
	for name, test := range map[string]struct {
		application int64
		version     json.RawMessage
		refused     bool
	}{
		"an agent node runs a child that skips the hitl node": {5, withChild(t, "pipeline", runsSender, "Sender", 1), true},
		"a hitl node before the agent node covers the child":  {5, withChild(t, "pipeline", reviewsThenRunsSender, "Sender", 1), false},
		"a child with its own hitl node":                      {5, withChild(t, "pipeline", runsSender, "Sender", 2), false},
		"an agent attaches a pipeline that skips the hitl":    {5, withChild(t, "react", "be helpful", "Sender", 1), true},
		"a low-tier root runs a high-tier child":              {6, withChild(t, "pipeline", runsSender, "Sender", 1), true},
		"an ad hoc agent attaches a high-tier pipeline":       {0, withChild(t, "react", "be helpful", "Sender", 1), true},
	} {
		reads := 0
		err := admission.AdmitPipeline(ctx, objectids.ProjectIDFromTestNumber(17), objectids.ApplicationIDFromTestNumber(uint64(test.application)), test.version, reader(&reads))
		if refused := approvalpolicy.Refusal(err) != nil; refused != test.refused || (!refused && err != nil) {
			t.Errorf("%s: err = %v, want refused %t", name, err, test.refused)
		}
		if reads != 1 {
			t.Errorf("%s: child reads = %d", name, reads)
		}
	}

	// A cycle and a composition deeper than the worker admits are refused.
	versions[3] = withChild(t, "pipeline", runsSender, "Sender", 3)
	versions[4] = withChild(t, "pipeline", runsSender, "Sender", 5)
	versions[5] = withChild(t, "pipeline", runsSender, "Sender", 6)
	versions[6] = withChild(t, "pipeline", runsSender, "Sender", 7)
	versions[7] = frozen(t, "pipeline", passesTheHITL)
	for name, root := range map[string]json.RawMessage{
		"a cycle":         withChild(t, "pipeline", reviewsThenRunsSender, "Sender", 3),
		"too many levels": withChild(t, "pipeline", reviewsThenRunsSender, "Sender", 4),
	} {
		reads := 0
		if err := admission.AdmitPipeline(ctx, objectids.ProjectIDFromTestNumber(17), objectids.ApplicationIDFromTestNumber(5), root, reader(&reads)); approvalpolicy.Refusal(err) == nil {
			t.Errorf("%s is admitted: %v", name, err)
		}
	}
	// Three levels below the root are admitted.
	reads := 0
	if err := admission.AdmitPipeline(ctx, objectids.ProjectIDFromTestNumber(17), objectids.ApplicationIDFromTestNumber(5), withChild(t, "pipeline", reviewsThenRunsSender, "Sender", 5), reader(&reads)); err != nil {
		t.Errorf("three levels are refused: %v", err)
	}

	// A child that cannot be read, and a missing reader, fail the start.
	reads = 0
	if err := admission.AdmitPipeline(ctx, objectids.ProjectIDFromTestNumber(17), objectids.ApplicationIDFromTestNumber(5), withChild(t, "pipeline", runsSender, "Sender", 9), reader(&reads)); err == nil || approvalpolicy.Refusal(err) != nil {
		t.Errorf("an unreadable child: %v", err)
	}
	if err := admission.AdmitPipeline(ctx, objectids.ProjectIDFromTestNumber(17), objectids.ApplicationIDFromTestNumber(5), withChild(t, "pipeline", runsSender, "Sender", 1), nil); err == nil || approvalpolicy.Refusal(err) != nil {
		t.Errorf("no reader: %v", err)
	}
}

type principalStub struct {
	userID objectids.UserID
	err    error
	calls  *atomic.Int64
}

func (s principalStub) RunPrincipal(context.Context, *runtimev1.WorkerCommandV1) (workerdelegation.Principal, error) {
	if s.calls != nil {
		s.calls.Add(1)
	}
	return workerdelegation.Principal{UserID: s.userID}, s.err
}

// escalationStub is escalated for the user from the admission at on until
// the end (the response's window); the admission of each execution is
// admitted[execution].
type escalationStub struct {
	user     objectids.UserID
	from, to int
	admitted map[string]int
	anyErr   error
	err      error
	reads    []string
}

func (s *escalationStub) AnyEscalated(_ context.Context, execution string) (bool, error) {
	at := s.admitted[execution]
	return at >= s.from && at < s.to, s.anyErr
}

func (s *escalationStub) ApprovalEscalated(_ context.Context, userID objectids.UserID, execution string) (bool, error) {
	s.reads = append(s.reads, execution)
	at := s.admitted[execution]
	return userID == s.user && at >= s.from && at < s.to, s.err
}

// E5.14b (#2676): a run of a person with an active require_approval
// response gets the tier's categories and every sensitive category, also
// with no saved section (the union with the default); the escalation is decided by the run's admission,
// so a run in flight keeps its policy; without a response the policy is
// unchanged byte for byte.
func TestResolverAppliesApprovalEscalations(t *testing.T) {
	t.Parallel()
	escalatedAll := []string{"write", "delete", "external_send", "payment", "code_execution"}
	input := inputStub{"request": agentInput(t, `{"id":"00000000-0000-0000-0000-000000000005"}`)}
	tiers := &tierStub{tiers: map[[2]int64]string{{17, 5}: "high"}}
	command := func(root string) *runtimev1.WorkerCommandV1 {
		c := agentCommand()
		c.ExecutionId, c.RootExecutionId = root+"-child", root
		return c
	}
	// The response runs from admission 10 to 20.
	escalations := &escalationStub{user: objectids.UserIDFromTestNumber(42), from: 10, to: 20,
		admitted: map[string]int{"before": 5, "during": 15, "after": 25}}
	for name, test := range map[string]struct {
		settings platformconfig.ApprovalPolicySettings
		user     objectids.UserID
		root     string
		want     []string
	}{
		"unsaved, escalated":                 {platformconfig.DefaultApprovalPolicySettings(), objectids.UserIDFromTestNumber(42), "during", escalatedAll},
		"saved high tier, escalated (union)": {saved(), objectids.UserIDFromTestNumber(42), "during", escalatedAll},
		"admitted before the start":          {saved(), objectids.UserIDFromTestNumber(42), "before", []string{"delete", "external_send", "payment"}},
		"admitted after the end":             {saved(), objectids.UserIDFromTestNumber(42), "after", []string{"delete", "external_send", "payment"}},
		"another person":                     {saved(), objectids.UserIDFromTestNumber(7), "during", []string{"delete", "external_send", "payment"}},
		"unsaved, admitted after the end":    {platformconfig.DefaultApprovalPolicySettings(), objectids.UserIDFromTestNumber(42), "after", []string{"delete", "external_send", "payment"}},
		"no person (autonomous mandate)":     {platformconfig.DefaultApprovalPolicySettings(), objectids.UserID{}, "during", []string{"delete", "external_send", "payment"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			resolver, err := NewResolver(settingsStub{settings: test.settings}, input, tiers)
			if err != nil {
				t.Fatal(err)
			}
			stub := &escalationStub{user: escalations.user, from: escalations.from, to: escalations.to, admitted: escalations.admitted}
			resolver.WithEscalations(stub, principalStub{userID: test.user})
			policy, err := resolver.WorkerApprovalPolicy(context.Background(), command(test.root))
			if err != nil {
				t.Fatal(err)
			}
			if policy.GetRiskTier() != "high" || !slices.Equal(policy.GetApprovalCategories(), test.want) {
				t.Fatalf("policy = %v, want %v", policy, test.want)
			}
			// The person's escalation is read, at the root execution, only
			// when some escalation covered the run's admission.
			covered := test.root == "during"
			if test.user.Valid() && covered && (len(stub.reads) != 1 || stub.reads[0] != test.root) {
				t.Fatalf("escalation read %v, want the root execution %q", stub.reads, test.root)
			}
			if !covered && len(stub.reads) != 0 {
				t.Fatalf("escalation read %v for a run no escalation covered", stub.reads)
			}
		})
	}
}

// Without a response the policy is the one before E5.14b, byte for byte.
func TestEscalationReaderLeavesUnescalatedPolicyUnchanged(t *testing.T) {
	t.Parallel()
	input := inputStub{"request": agentInput(t, `{"id":"00000000-0000-0000-0000-000000000005"}`)}
	tiers := &tierStub{tiers: map[[2]int64]string{{17, 5}: "high"}}
	for _, settings := range []platformconfig.ApprovalPolicySettings{platformconfig.DefaultApprovalPolicySettings(), saved()} {
		plain, err := NewResolver(settingsStub{settings: settings}, input, tiers)
		if err != nil {
			t.Fatal(err)
		}
		with, err := NewResolver(settingsStub{settings: settings}, input, tiers)
		if err != nil {
			t.Fatal(err)
		}
		with.WithEscalations(&escalationStub{user: objectids.UserIDFromTestNumber(42), from: 0, to: 0}, principalStub{userID: objectids.UserIDFromTestNumber(42)})
		a, errA := plain.WorkerApprovalPolicy(context.Background(), agentCommand())
		b, errB := with.WorkerApprovalPolicy(context.Background(), agentCommand())
		if errA != nil || errB != nil {
			t.Fatal(errA, errB)
		}
		wantBytes, _ := proto.Marshal(a)
		gotBytes, _ := proto.Marshal(b)
		if !slices.Equal(wantBytes, gotBytes) || (a == nil) != (b == nil) {
			t.Fatalf("policy %v, want %v", b, a)
		}
	}
}

func TestEscalationReadFailsClosed(t *testing.T) {
	t.Parallel()
	input := inputStub{"request": agentInput(t, `{"id":"00000000-0000-0000-0000-000000000005"}`)}
	for name, test := range map[string]struct {
		escalations EscalationReader
		principals  PrincipalReader
	}{
		"escalations down": {&escalationStub{to: 1, err: errors.New("down")}, principalStub{userID: objectids.UserIDFromTestNumber(42)}},
		"check down":       {&escalationStub{anyErr: errors.New("down")}, principalStub{userID: objectids.UserIDFromTestNumber(42)}},
		"principal down":   {&escalationStub{to: 1}, principalStub{err: errors.New("down")}},
	} {
		resolver, err := NewResolver(settingsStub{settings: saved()}, input, &tierStub{})
		if err != nil {
			t.Fatal(err)
		}
		resolver.WithEscalations(test.escalations, test.principals)
		if _, err := resolver.WorkerApprovalPolicy(context.Background(), agentCommand()); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func TestEscalatedPolicyNeverAddsRead(t *testing.T) {
	t.Parallel()
	settings := saved()
	settings.Policy.Categories[agentlifecycle.TierLow] = []toolcategory.Category{toolcategory.Read}
	got := EscalatedPolicy(settings, agentlifecycle.TierLow).GetApprovalCategories()
	// read is the administrator's own choice here, kept; the escalation adds
	// the rest.
	if !slices.Equal(got, []string{"read", "write", "delete", "external_send", "payment", "code_execution"}) {
		t.Fatalf("categories = %v", got)
	}
	if slices.Contains(EscalatedPolicy(platformconfig.DefaultApprovalPolicySettings(), agentlifecycle.TierLow).GetApprovalCategories(), "read") {
		t.Fatal("the escalation adds read")
	}
}

// With no escalation covering the run's admission the dispatch never reads
// the run's person: a platform with no response pays one cheap read.
func TestNoEscalationReadsNoPrincipal(t *testing.T) {
	t.Parallel()
	input := inputStub{"request": agentInput(t, `{"id":"00000000-0000-0000-0000-000000000005"}`)}
	resolver, err := NewResolver(settingsStub{settings: platformconfig.DefaultApprovalPolicySettings()}, input, &tierStub{})
	if err != nil {
		t.Fatal(err)
	}
	calls := &atomic.Int64{}
	resolver.WithEscalations(&escalationStub{user: objectids.UserIDFromTestNumber(42), from: 10, to: 20}, principalStub{userID: objectids.UserIDFromTestNumber(42), err: errors.New("bad context"), calls: calls})
	policy, err := resolver.WorkerApprovalPolicy(context.Background(), agentCommand())
	if err != nil || policy == nil || calls.Load() != 0 {
		t.Fatalf("policy %v, err %v, principal reads %d; want a default policy, nil, 0", policy, err, calls.Load())
	}
}
