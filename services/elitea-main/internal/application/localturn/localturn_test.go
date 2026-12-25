package localturn

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"reflect"
	"strings"
	"testing"

	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

func TestBoundReportCutsAndCounts(t *testing.T) {
	report := LocalWorkReport{Commands: make([]CommandRecord, 0, 60), Paths: make([]string, 0, 210)}
	for i := 0; i < 60; i++ {
		report.Commands = append(report.Commands, CommandRecord{Command: strings.Repeat("x", 400) + "\nnext"})
	}
	for i := 0; i < 210; i++ {
		report.Paths = append(report.Paths, "src/\x00file.rs")
	}
	got := boundReport(report)
	if len(got.Commands) != MaxReportedCommands || got.CommandsTotal != 60 {
		t.Fatalf("commands = %d (total %d)", len(got.Commands), got.CommandsTotal)
	}
	if len(got.Commands[0].Command) > MaxReportedCommandBytes || strings.ContainsAny(got.Commands[0].Command, "\n") {
		t.Fatalf("command not bounded/cleaned: %q", got.Commands[0].Command)
	}
	if len(got.Paths) != MaxReportedPaths || got.PathsTotal != 210 || got.Paths[0] != "src/ file.rs" {
		t.Fatalf("paths = %d (total %d) first %q", len(got.Paths), got.PathsTotal, got.Paths[0])
	}
	action := commitAuditAction(got)
	if len([]rune(action)) > 512 || !strings.Contains(action, "60 commands") || !strings.Contains(action, "210 paths") {
		t.Fatalf("audit action = %q", action)
	}
	if strings.Contains(action, "memories") || got.MemoriesSaved == nil || got.MemoriesDeleted == nil {
		t.Fatalf("a report without memory ids: action %q, saved %v, deleted %v", action, got.MemoriesSaved, got.MemoriesDeleted)
	}
}

func TestBoundReportKeepsMemoryIDs(t *testing.T) {
	report := LocalWorkReport{MemoriesSaved: []objectids.ObjectID{objectids.ObjectIDFromTestNumber(7), {}, objectids.ObjectIDFromTestNumber(9)}, MemoriesDeleted: make([]objectids.ObjectID, 0, MaxReportedMemoryIDs+5)}
	for i := uint64(1); i <= MaxReportedMemoryIDs+5; i++ {
		report.MemoriesDeleted = append(report.MemoriesDeleted, objectids.ObjectIDFromTestNumber(i))
	}
	got := boundReport(report)
	if !reflect.DeepEqual(got.MemoriesSaved, []objectids.ObjectID{objectids.ObjectIDFromTestNumber(7), objectids.ObjectIDFromTestNumber(9)}) || got.MemoriesSavedTotal != 3 {
		t.Fatalf("saved = %v (total %d)", got.MemoriesSaved, got.MemoriesSavedTotal)
	}
	if len(got.MemoriesDeleted) != MaxReportedMemoryIDs || got.MemoriesDeletedTotal != MaxReportedMemoryIDs+5 {
		t.Fatalf("deleted = %d (total %d)", len(got.MemoriesDeleted), got.MemoriesDeletedTotal)
	}
	if action := commitAuditAction(got); !strings.Contains(action, "memories 3 saved 205 deleted") {
		t.Fatalf("audit action = %q", action)
	}
	// A report without memory ids digests as it did before the fields existed.
	encoded, err := json.Marshal(LocalWorkReport{Commands: []CommandRecord{}, Paths: []string{}})
	if err != nil || strings.Contains(string(encoded), "memories") {
		t.Fatalf("report JSON = %s (%v)", encoded, err)
	}
}

func TestValidCommitRules(t *testing.T) {
	base := CommitRequest{
		ProjectID: objectids.ProjectIDFromTestNumber(1), ActorUserID: objectids.UserIDFromTestNumber(2), ExecutionID: strings.Repeat("a", 32), Credential: Credential{TokenID: "00000000-0000-0000-0000-000000000070"},
		UserMessage: "q", AssistantMessage: "a",
	}
	if !validCommit(base) {
		t.Fatal("a minimal commit is valid")
	}
	withHost := base
	withHost.HITLExchanges = []HITLExchange{{InterruptID: "i", Kind: "browser_submit", Decision: "approve", Source: SourceGrant, Host: "shop.example.com"}}
	if !validCommit(withHost) {
		t.Fatal("a browser submit exchange with its host is valid")
	}
	for name, mutate := range map[string]func(*CommitRequest){
		"upper-case id":      func(r *CommitRequest) { r.ExecutionID = strings.Repeat("A", 32) },
		"no credential":      func(r *CommitRequest) { r.Credential = Credential{} },
		"empty question":     func(r *CommitRequest) { r.UserMessage = "" },
		"NUL in answer":      func(r *CommitRequest) { r.AssistantMessage = "a\x00" },
		"error without flag": func(r *CommitRequest) { r.AssistantError = "boom" },
		"unknown sandbox":    func(r *CommitRequest) { r.Report.SandboxMode = "root" },
		"model name too long": func(r *CommitRequest) {
			r.ModelName = strings.Repeat("m", MaxModelNameBytes+1)
		},
		"unknown enforcement": func(r *CommitRequest) {
			r.Report.Enforcement = "maybe"
		},
		"summary not an object": func(r *CommitRequest) {
			r.ContextSummary = json.RawMessage(`"notes"`)
		},
		"summary of another version": func(r *CommitRequest) {
			r.ContextSummary = json.RawMessage(`{"version":2}`)
		},
		"summary too large": func(r *CommitRequest) {
			r.ContextSummary = json.RawMessage(`{"version":1,"objective":"` + strings.Repeat("o", MaxContextSummaryBytes) + `"}`)
		},
		"summary with a NUL": func(r *CommitRequest) {
			r.ContextSummary = json.RawMessage(`{"version":1,"objective":"a\u0000b"}`)
		},
		"HITL without id": func(r *CommitRequest) {
			r.HITLExchanges = []HITLExchange{{Kind: "k", Decision: "approve"}}
		},
		"negative signal contract": func(r *CommitRequest) {
			negative := int64(-1)
			r.SignalContract = &negative
		},
		"HITL host that is not a host name": func(r *CommitRequest) {
			r.HITLExchanges = []HITLExchange{{InterruptID: "i", Kind: "browser_submit", Decision: "approve", Host: "https://x.example"}}
		},
	} {
		request := base
		mutate(&request)
		if validCommit(request) {
			t.Errorf("%s: accepted", name)
		}
	}
}

// TestCommitSignalContractIsOptional (ADR-0058 E9.8a): a commit without
// signal_contract (a desktop from before) is valid exactly as before, and the
// contract of the outcome enumeration and any later one are accepted.
func TestCommitSignalContractIsOptional(t *testing.T) {
	base := CommitRequest{
		ProjectID: objectids.ProjectIDFromTestNumber(1), ActorUserID: objectids.UserIDFromTestNumber(2), ExecutionID: strings.Repeat("a", 32), Credential: Credential{TokenID: "00000000-0000-0000-0000-000000000070"},
		UserMessage: "q", AssistantMessage: "a",
	}
	if !validCommit(base) || signalContract(base.SignalContract) != 0 {
		t.Fatal("a commit without signal_contract is valid and stores none")
	}
	for _, contract := range []int64{0, SignalContractOutcomeKinds, 7} {
		request := base
		request.SignalContract = &contract
		if !validCommit(request) || signalContract(request.SignalContract) != contract {
			t.Errorf("signal_contract %d refused or not kept", contract)
		}
	}
	without, err := commitDigest(base)
	if err != nil {
		t.Fatal(err)
	}
	with, _ := commitDigest(withSignalContract(base, SignalContractOutcomeKinds))
	if without != with {
		t.Error("the signal contract is not part of the commit's identity: a retry with it replays the first commit")
	}
}

func withSignalContract(request CommitRequest, contract int64) CommitRequest {
	request.SignalContract = &contract
	return request
}

// A retry that sends an absent list where the first attempt sent an empty one
// (or the reverse) is the same body, not an ErrAlreadyCommitted conflict.
func TestCommitDigestTreatsAbsentAndEmptyAsTheSame(t *testing.T) {
	absent := CommitRequest{ExecutionID: "x", UserMessage: "q", AssistantMessage: "a"}
	empty := CommitRequest{ExecutionID: "x", UserMessage: "q", AssistantMessage: "a",
		ToolCalls: json.RawMessage(` {} `), ThinkingSteps: []json.RawMessage{}, HITLExchanges: []HITLExchange{},
		Report: LocalWorkReport{Commands: []CommandRecord{}, Paths: []string{}}}
	null := CommitRequest{ExecutionID: "x", UserMessage: "q", AssistantMessage: "a", ToolCalls: json.RawMessage(`null`)}
	da, err := commitDigest(absent)
	if err != nil {
		t.Fatal(err)
	}
	de, _ := commitDigest(empty)
	dn, _ := commitDigest(null)
	if da != de || da != dn {
		t.Fatal("absent, empty and null parts must digest the same")
	}
	withPath := empty
	withPath.Report.Paths = []string{"a"}
	if dp, _ := commitDigest(withPath); dp == da {
		t.Fatal("the digest must still see content")
	}
}

func TestCommitDigestIgnoresWhitespaceOnly(t *testing.T) {
	a := CommitRequest{ExecutionID: "x", ToolCalls: json.RawMessage(`{"r": {"a": 1}}`)}
	b := CommitRequest{ExecutionID: "x", ToolCalls: json.RawMessage("{\"r\":{\"a\":1}}\n")}
	c := CommitRequest{ExecutionID: "x", ToolCalls: json.RawMessage(`{"r":{"a":2}}`)}
	da, _ := commitDigest(a)
	db, _ := commitDigest(b)
	dc, _ := commitDigest(c)
	if da != db || da == dc {
		t.Fatal("digest must ignore whitespace and see content")
	}
}

func TestResponseMessageIDIsStableAndOwnNamespace(t *testing.T) {
	const question = "11111111-2222-4333-8444-555555555555"
	first, second := ResponseMessageID(question), ResponseMessageID(question)
	if first != second || !ValidUUID(first) {
		t.Fatal("response id must be a stable lowercase uuid")
	}
	if first == ResponseMessageID("11111111-2222-4333-8444-555555555556") {
		t.Fatal("response id must depend on the question")
	}
}

func TestCleanReportedReplacesControlAndFormatRunes(t *testing.T) {
	cases := map[string]string{
		"a\u202eb":         "a b", // bidi override
		"a\u2066b\u2069c":  "a b c",
		"a\u200eb\u200fc":  "a b c",
		"a\u200bb":         "a b", // zero width space (Cf)
		"a\u0085b":         "a b", // C1 control
		"a\x7fb\tc":        "a b c",
		"  trimmed\u202d ": "trimmed",
		"bad\xffutf8":      "badutf8",
	}
	for in, want := range cases {
		if got := cleanReported(in, 100); got != want {
			t.Errorf("cleanReported(%q) = %q, want %q", in, got, want)
		}
	}
	// Multi-byte runes are never split by the byte limit.
	if got := cleanReported("ééé", 5); got != "éé" {
		t.Errorf("limit cut = %q", got)
	}
}

type commitFakeStore struct {
	commits int
	last    CommitRecord
}

func (s *commitFakeStore) StartLocalTurn(context.Context, StartRecord) (StartedTurn, error) {
	return StartedTurn{}, nil
}

func (s *commitFakeStore) CommitLocalTurn(_ context.Context, record CommitRecord) (CommittedTurn, error) {
	s.commits++
	s.last = record
	return CommittedTurn{}, nil
}

type commitFakePolicy struct {
	allowed bool
	err     error
}

func (p commitFakePolicy) Policy(context.Context) (platformconfig.NativeClientPolicy, error) {
	policy := platformconfig.DefaultNativeClientPolicy()
	policy.LocalWork.Allowed = p.allowed
	return policy, p.err
}

type commitFakeMemories struct{}

func (commitFakeMemories) ResolveCurrentMemoryRecall(context.Context, objectids.ProjectID, objectids.UserID, string) (agentexecutionapp.CurrentMemoryRecall, error) {
	return agentexecutionapp.CurrentMemoryRecall{}, nil
}

func (commitFakeMemories) RecordCurrentMemoryUsage(context.Context, objectids.ProjectID, string, int) error {
	return nil
}

type commitFakeAudit struct{}

func (commitFakeAudit) Record(context.Context, audit.Event) {}

func TestCommitHonoursTheLocalWorkPolicy(t *testing.T) {
	commit := CommitRequest{
		ProjectID: objectids.ProjectIDFromTestNumber(1), ActorUserID: objectids.UserIDFromTestNumber(2), ExecutionID: strings.Repeat("a", 32), Credential: Credential{TokenID: "00000000-0000-0000-0000-000000000070"},
		UserMessage: "hi", AssistantMessage: "hello",
	}
	for name, test := range map[string]struct {
		policy commitFakePolicy
		want   error
		writes int
	}{
		"allowed":    {commitFakePolicy{allowed: true}, nil, 1},
		"disabled":   {commitFakePolicy{allowed: false}, ErrLocalWorkDisabled, 0},
		"unreadable": {commitFakePolicy{allowed: true, err: errors.New("db down")}, ErrUnavailable, 0},
	} {
		t.Run(name, func(t *testing.T) {
			store := &commitFakeStore{}
			service, err := NewService(store, test.policy, commitFakeMemories{}, commitFakeAudit{},
				func() (string, error) { return strings.Repeat("b", 32), nil }, nil)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := service.Commit(context.Background(), commit); !errors.Is(err, test.want) {
				t.Fatalf("Commit = %v, want %v", err, test.want)
			}
			if store.commits != test.writes {
				t.Fatalf("store commits = %d, want %d", store.commits, test.writes)
			}
		})
	}
}

// The answer carries the model the turn ran on (#1228), as a cloud turn's
// does; a client that does not say leaves the meta and the digest as before.
func TestCommitStampsTheTurnsModel(t *testing.T) {
	commit := CommitRequest{
		ProjectID: objectids.ProjectIDFromTestNumber(1), ActorUserID: objectids.UserIDFromTestNumber(2), ExecutionID: strings.Repeat("a", 32), Credential: Credential{TokenID: "00000000-0000-0000-0000-000000000070"},
		UserMessage: "hi", AssistantMessage: "hello",
	}
	for name, test := range map[string]struct {
		model string
		want  any
	}{
		"named":   {"gpt-other", "gpt-other"},
		"unnamed": {"", nil},
	} {
		t.Run(name, func(t *testing.T) {
			store := &commitFakeStore{}
			service, err := NewService(store, commitFakePolicy{allowed: true}, commitFakeMemories{}, commitFakeAudit{},
				func() (string, error) { return strings.Repeat("b", 32), nil }, nil)
			if err != nil {
				t.Fatal(err)
			}
			request := commit
			request.ModelName = test.model
			if _, err := service.Commit(context.Background(), request); err != nil {
				t.Fatal(err)
			}
			var meta map[string]any
			if err := json.Unmarshal(store.last.ResponseMeta, &meta); err != nil {
				t.Fatal(err)
			}
			if got := meta["model_name"]; got != test.want {
				t.Fatalf("model_name = %v, want %v", got, test.want)
			}
		})
	}
	unnamed, _ := commitDigest(commit)
	named := commit
	named.ModelName = "gpt-other"
	if digest, _ := commitDigest(named); digest == unnamed {
		t.Fatal("the digest must see the model")
	}
}

// The commit's context summary (#1368) is stored in the answer's meta for the
// executor that takes the thread over; absent or null leaves the meta and the
// digest as they were.
func TestCommitStoresTheContextSummary(t *testing.T) {
	commit := CommitRequest{
		ProjectID: objectids.ProjectIDFromTestNumber(1), ActorUserID: objectids.UserIDFromTestNumber(2), ExecutionID: strings.Repeat("a", 32), Credential: Credential{TokenID: "00000000-0000-0000-0000-000000000070"},
		UserMessage: "hi", AssistantMessage: "hello",
	}
	record := `{"version": 1, "objective": "Fix the build", "key_facts": []}`
	for name, test := range map[string]struct {
		summary json.RawMessage
		want    any
	}{
		"sent":   {json.RawMessage(record), map[string]any{"version": float64(1), "objective": "Fix the build", "key_facts": []any{}}},
		"absent": {nil, nil},
		"null":   {json.RawMessage(`null`), nil},
	} {
		t.Run(name, func(t *testing.T) {
			store := &commitFakeStore{}
			service, err := NewService(store, commitFakePolicy{allowed: true}, commitFakeMemories{}, commitFakeAudit{},
				func() (string, error) { return strings.Repeat("b", 32), nil }, nil)
			if err != nil {
				t.Fatal(err)
			}
			request := commit
			request.ContextSummary = test.summary
			if _, err := service.Commit(context.Background(), request); err != nil {
				t.Fatal(err)
			}
			var meta map[string]any
			if err := json.Unmarshal(store.last.ResponseMeta, &meta); err != nil {
				t.Fatal(err)
			}
			got, present := meta["context_summary"]
			if test.want == nil {
				if present {
					t.Fatalf("context_summary = %v, want it absent", got)
				}
				return
			}
			if !reflect.DeepEqual(got, test.want) {
				t.Fatalf("context_summary = %#v, want %#v", got, test.want)
			}
		})
	}
	plain, _ := commitDigest(commit)
	null := commit
	null.ContextSummary = json.RawMessage(`null`)
	if digest, _ := commitDigest(null); digest != plain {
		t.Fatal("a null summary digests as an absent one")
	}
	spaced := commit
	spaced.ContextSummary = json.RawMessage(record)
	compact := commit
	compact.ContextSummary = json.RawMessage(`{"version":1,"objective":"Fix the build","key_facts":[]}`)
	first, _ := commitDigest(spaced)
	second, _ := commitDigest(compact)
	if first == plain || first != second {
		t.Fatal("the digest sees the summary, not its whitespace")
	}
}

func TestSteeringMessagesAreValidatedDigestedAndAudited(t *testing.T) {
	base := CommitRequest{
		ProjectID: objectids.ProjectIDFromTestNumber(1), ActorUserID: objectids.UserIDFromTestNumber(2), ExecutionID: strings.Repeat("a", 32), Credential: Credential{TokenID: "00000000-0000-0000-0000-000000000070"},
		UserMessage: "q", AssistantMessage: "a", SteeringMessages: []string{"skip the tests", "only the build"},
	}
	if !validCommit(base) {
		t.Fatal("a commit with steering messages is valid")
	}
	for name, steering := range map[string][]string{
		"empty":     {""},
		"blank":     {" \n\t"},
		"NUL":       {"a\x00"},
		"not UTF-8": {"\xff"},
		"too long":  {strings.Repeat("x", MaxSteeringMessageBytes+1)},
		"too many":  make([]string, MaxSteeringMessages+1),
	} {
		request := base
		request.SteeringMessages = steering
		if name == "too many" {
			for i := range request.SteeringMessages {
				request.SteeringMessages[i] = "x"
			}
		}
		if validCommit(request) {
			t.Errorf("%s steering messages are valid", name)
		}
	}
	limit := base
	limit.SteeringMessages = []string{strings.Repeat("x", MaxSteeringMessageBytes)}
	if !validCommit(limit) {
		t.Fatal("a steering message of exactly the limit is valid")
	}

	// No steering messages digest as a body did before the field existed;
	// other texts or another order are another body.
	plain := base
	plain.SteeringMessages = nil
	empty := base
	empty.SteeringMessages = []string{}
	dp, _ := commitDigest(plain)
	if de, _ := commitDigest(empty); de != dp {
		t.Fatal("absent and empty steering messages digest differently")
	}
	db, _ := commitDigest(base)
	reordered := base
	reordered.SteeringMessages = []string{"only the build", "skip the tests"}
	if dr, _ := commitDigest(reordered); db == dp || dr == db {
		t.Fatal("steering messages are not part of the digest in order")
	}

	// The audit names them by count and digest, first, never by text.
	action := withSteering(commitAuditAction(boundReport(LocalWorkReport{})), base.SteeringMessages)
	if !strings.HasPrefix(action, "local turn committed: 2 steering messages (content sha256 ") ||
		strings.Contains(action, "skip the tests") || !strings.Contains(action, "28 bytes") {
		t.Fatalf("audit action = %q", action)
	}
	if got := withSteering("local turn committed: 0 commands", nil); got != "local turn committed: 0 commands" {
		t.Fatalf("audit action without steering = %q", got)
	}
}
