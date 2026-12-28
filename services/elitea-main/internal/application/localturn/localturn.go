// Package localturn records agent turns that run on the user's machine
// (ADR-0029 decision 5c, client contract 1.5).
//
// The desktop runs the agent loop locally and never joins the worker
// protocol. The platform's part is two calls:
//
//   - Start opens an execution owned by the caller in one project
//     conversation. Its id is what the desktop sends to /llm as
//     X-Elitea-Execution-Id, so model usage is attributed to the turn. Start
//     is refused while the native client policy's `local_work.allowed` is
//     false. Its answer carries the turn's memory recall, computed by the same
//     resolver a cloud turn's admission uses, from the primary database, on
//     every call (decision 8): it is never cached here or on the device.
//   - Commit appends the turn to the conversation through the existing chat
//     and trace projection tables, marks it `executed_by: desktop`, stamps
//     `memories_used`, and writes an audit event with a bounded summary of
//     the commands the client ran and the paths it touched. It is idempotent
//     on the execution id.
//
// A turn the desktop never commits expires after DeadlineTTL, the cloud agent
// deadline, the way an unclaimed cloud run does.
//
// The server cannot verify what happened on the device. The audit is a record
// of what the client reported, not of what it did.
package localturn

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"log/slog"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"

	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/unattended"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

// Bounds. The request bounds keep one commit a bounded write; the report
// bounds keep the record of what the client did a bounded row.
const (
	// DeadlineTTL is how long a started turn may stay uncommitted. It is the
	// cloud agent deadline (runtimecomposition agentDeadlineTTL).
	DeadlineTTL = 24 * time.Hour

	MaxUserMessageBytes      = 256 * 1024
	MaxAssistantMessageBytes = 1024 * 1024
	MaxAssistantErrorBytes   = 4 * 1024
	// MaxModelNameBytes bounds the model the turn ran on (the gateway's
	// model header bound).
	MaxModelNameBytes = 256
	MaxToolCalls      = 512
	MaxThinkingSteps  = 512
	MaxHITLExchanges  = 64
	MaxHITLFieldBytes = 4 * 1024
	MaxHITLTokenBytes = 128

	// MaxContextSummaryBytes bounds the turn's context summary: the shared v1
	// record's own limit (elitea-agent-runtime context_summary).
	MaxContextSummaryBytes = 32 * 1024

	// The local work report: at most MaxReportedCommands commands of at most
	// MaxReportedCommandBytes each, and MaxReportedPaths paths of at most
	// MaxReportedPathBytes. Longer entries are cut and further entries are
	// dropped, never refused; the totals record what the client reported.
	MaxReportedCommands     = 50
	MaxReportedCommandBytes = 300
	MaxReportedPaths        = 200
	MaxReportedPathBytes    = 400
	// MaxFullAutoAnswered bounds the Full auto count a commit may report: a
	// turn answering more questions than this is refused, not stored.
	MaxFullAutoAnswered = 10_000
	// MaxReportedInstructionFiles bounds the project instruction files a
	// commit's record keeps (issue 3130).
	MaxReportedInstructionFiles = 20
	// MaxReportedMemoryIDs bounds each of the report's memory id lists
	// (memories_saved, memories_deleted); further ids are counted only.
	MaxReportedMemoryIDs = 200

	// auditPreviewItems is how many commands and paths the audit event names.
	auditPreviewItems = 3
	// auditEntityType is the audit event's entity type for both calls.
	auditEntityType = "local_turn"
	// ExecutedByDesktop is the `executed_by` meta value of a committed turn.
	ExecutedByDesktop = "desktop"
)

var (
	ErrInvalid = errors.New("invalid local turn request")
	// ErrLocalWorkDisabled: the native client policy does not allow local work.
	ErrLocalWorkDisabled = errors.New("local work is disabled by the native client policy")
	// ErrUnavailable: the policy or the memory recall could not be read. The
	// start is refused rather than run without either (decision 8: a turn
	// that cannot reach start does not run).
	ErrUnavailable = errors.New("local turn dependencies are unavailable")
	// ErrNotFound: the conversation, or the execution, does not exist for this
	// caller. One error for both, so a caller learns nothing about another
	// caller's turns.
	ErrNotFound = errors.New("local turn target not found")
	// ErrParticipant: the answering participant is not an agent or model
	// participant of the conversation.
	ErrParticipant = errors.New("local turn participant is not in the conversation")
	// ErrConflict: the question id is already bound to another conversation
	// or participant, or names a message that already exists.
	ErrConflict = errors.New("local turn request conflicts with an existing turn")
	// ErrAlreadyCommitted: the execution was committed with a different body,
	// or a start was retried after the commit.
	ErrAlreadyCommitted = errors.New("local turn is already committed")
	// ErrExpired: the execution passed its deadline before the commit.
	ErrExpired = errors.New("local turn has expired")
	// ErrThreadExecutorIsCloud: the thread is handed off (ADR-0034 decision
	// 7): a local turn starts and commits only while the desktop owns it.
	ErrThreadExecutorIsCloud = errors.New("thread executor is the cloud")
)

// PolicyReader is the native client policy (*nativepolicy.Service).
type PolicyReader interface {
	Policy(ctx context.Context) (platformconfig.NativeClientPolicy, error)
}

// Store persists local turn executions and their commit.
//
// StartLocalTurn MUST run record.Admit inside its transaction and write the
// record Admit returns (issue 1888): the routing and the memory recall run
// there. It returns the started turn through record.Admitted, which carries
// the admission's evidence: the service refuses a turn without it (a store
// that skipped Admit, or one that answers for another start), a replayed
// start included, and a decorator forwards the record to the store it wraps
// untouched.
type Store interface {
	StartLocalTurn(ctx context.Context, record StartRecord) (StartedTurn, error)
	CommitLocalTurn(ctx context.Context, record CommitRecord) (CommittedTurn, error)
}

// IDGenerator mints an execution id: 32 lowercase hex characters.
type IDGenerator func() (string, error)

// StartRequest is one start call.
type StartRequest struct {
	ProjectID        objectids.ProjectID
	ActorUserID      objectids.UserID
	TokenID          string
	NativeClientID   string
	ConversationUUID string
	QuestionID       string
	UserInput        string
	// ParticipantID names the conversation's agent participant that answers;
	// 0 means the conversation's model (dummy) participant.
	ParticipantID objectids.ParticipantID
	// AuditRoute is the matched route pattern for the audit event.
	AuditRoute string
	// Unattended is the turn's grant (ADR-0045); nil for an attended turn.
	Unattended *unattended.Request
	// AddressedTo are the agent participants the person addressed (ADR-0050
	// decision 7c, issue 1806); empty is no address. Main routes the message
	// by the conversation's floor (floor.go).
	AddressedTo []objectids.ParticipantID
	// FloorTurn names a later turn of a routed message: the turn at
	// Position of the message whose first turn's question is QuestionID.
	// Nil for a person's message.
	FloorTurn *FloorTurnRef
}

// MemoryRecall is the turn's recalled memory, the same value a cloud turn's
// admission splices onto its instructions.
type MemoryRecall struct {
	Text  string
	Count int
	IDs   []string
}

// StartOutcome answers a start.
type StartOutcome struct {
	ExecutionID       string
	QuestionID        string
	ResponseMessageID string
	ConversationUUID  string
	ParticipantID     objectids.ParticipantID
	ExpiresAt         time.Time
	Created           bool
	// Executor is where the answering agent runs: ExecutorLocal or
	// ExecutorCloud (floor.go).
	Executor string
	Recall   MemoryRecall
	// Unattended is the turn's chain; nil for an attended turn.
	Unattended *UnattendedStarted
	// Floor is the message's routed order in a conversation with several
	// agents; nil otherwise.
	Floor *FloorStarted
	// HandOff is the hand-off a handed turn starts (ADR-0061 decision 3c);
	// nil otherwise.
	HandOff *HandOffStarted
}

// StartRecord is what the store writes for a start.
type StartRecord struct {
	ExecutionID       string
	ProjectID         objectids.ProjectID
	ActorUserID       objectids.UserID
	TokenID           string
	NativeClientID    string
	ConversationUUID  string
	QuestionID        string
	ResponseMessageID string
	ParticipantID     objectids.ParticipantID
	MemoriesUsed      int
	TTL               time.Duration
	// Grant is the admitted grant; nil for an attended turn.
	Grant *StartGrant
	// FloorTargets is the routed order of a person's message (the first is
	// ParticipantID); empty when the floor does not apply.
	FloorTargets []objectids.ParticipantID
	// FloorTurn is set on a later turn of a routed message.
	FloorTurn *FloorTurnRef

	// route and recall are the start's admission (issue 1888), run by the
	// store inside its transaction through Admit: nil leaves ParticipantID,
	// FloorTargets and MemoriesUsed as given.
	route  func(ConversationFloor) (floorPlan, error)
	recall func(context.Context) (int, error)
	// expected is the start's own proof, made by the service. Admit moves
	// it to admission, and Admitted hands it back on the StartedTurn
	// (issue 1940): a store that forwards the record without running Admit
	// has no admission to hand back, and the service refuses the start
	// instead of losing the routing and the recall silently.
	expected  *admissionProof
	admission *admissionProof
	// logger records why the floor could not be read (the answer is a bare
	// ErrUnavailable).
	logger *slog.Logger
}

// Routes reports whether the start is routed by the conversation's floor:
// the store then reads the floor inside its transaction for Admit.
func (record StartRecord) Routes() bool { return record.route != nil }

// Admit runs the start's admission, in order, inside the store's
// transaction (issue 1888): the routing of the message on the floor `read`
// answers (read only when Routes), then the memory recall, so a refused
// routing costs no recall and the routing is decided on what the start's
// transaction reads. It answers the record with the participant that
// answers, the routed order and the recall's count set.
func (record StartRecord) Admit(ctx context.Context, read func() (ConversationFloor, error)) (StartRecord, error) {
	record.admission = record.expected
	if record.route != nil {
		floor, err := read()
		if err != nil {
			if errors.Is(err, ErrNotFound) || errors.Is(err, ErrInvalid) {
				return StartRecord{}, err
			}
			if record.logger != nil {
				record.logger.ErrorContext(ctx, "local turn: floor unreadable", "err", err)
			}
			return StartRecord{}, fmt.Errorf("local turn: floor unreadable: %w", errors.Join(err, ErrUnavailable))
		}
		plan, err := record.route(floor)
		if err != nil {
			return StartRecord{}, err
		}
		record.ParticipantID, record.FloorTargets = plan.participant, plan.targets
	}
	if record.recall != nil {
		count, err := record.recall(ctx)
		if err != nil {
			return StartRecord{}, err
		}
		record.MemoriesUsed = count
	}
	return record, nil
}

// admissionProof is the evidence that Admit ran for one start: one value per
// Service.Start, compared by identity.
type admissionProof struct{ _ byte }

// Admitted marks turn as the answer of the start this record (as Admit
// returned it) admitted. A store calls it on the turn it returns, a replay
// of an earlier start too: the replay is admitted like the first.
func (record StartRecord) Admitted(turn StartedTurn) StartedTurn {
	turn.admission = record.admission
	return turn
}

// StartedTurn is the stored execution after a start (new or replayed).
type StartedTurn struct {
	// admission is the evidence Admitted sets.
	admission *admissionProof

	ExecutionID       string
	ResponseMessageID string
	ParticipantID     objectids.ParticipantID
	ExpiresAt         time.Time
	Created           bool
	// Chain is the turn's chain link; nil for an attended turn.
	Chain *unattended.Chain
	// FloorQuestionID and FloorTargets are the routed message the turn
	// belongs to (its own question id for the first turn); empty when the
	// floor does not apply.
	FloorQuestionID string
	FloorTargets    []objectids.ParticipantID
	// Executor is where the answering participant runs: ExecutorLocal or
	// ExecutorCloud (its mapping's entity_settings.executor).
	Executor string
	// HandOff is the queued hand-off the start admitted; nil otherwise.
	HandOff *HandOff
}

// HITLExchange is one approval or question the desktop resolved during the
// turn.
type HITLExchange struct {
	InterruptID string `json:"interrupt_id"`
	Kind        string `json:"kind"`
	ToolRunID   string `json:"tool_run_id,omitempty"`
	Prompt      string `json:"prompt"`
	Decision    string `json:"decision"`
	Value       string `json:"value,omitempty"`
	// Source is who answered (ADR-0045 decision 3): person, grant, bypass
	// or timeout. Absent is a person (a client from before the contract).
	Source string `json:"source,omitempty"`
	// Host is the page host a browser_submit exchange answered for
	// (ADR-0048 decision 8, client contract 1.38): the ledger checks it
	// against the stored grant's browser_submits.
	Host string `json:"host,omitempty"`
}

// CommandRecord is one command the client reports it ran.
type CommandRecord struct {
	Command  string `json:"command"`
	ExitCode *int   `json:"exit_code,omitempty"`
	// Execution is ExecutionHost when the command ran outside the OS sandbox
	// in a trusted folder (ADR-0061 decision 5i, client contract 1.67); ""
	// for a sandboxed one. omitempty keeps older digests unchanged.
	Execution string `json:"execution,omitempty"`
}

// ExecutionHost is the one CommandRecord.Execution value stored: the command
// ran on the host, outside the sandbox (ADR-0061 decision 5c).
const ExecutionHost = "host"

// LocalWorkReport is what the client reports it did on the device.
type LocalWorkReport struct {
	SandboxMode string          `json:"sandbox_mode,omitempty"`
	Enforcement string          `json:"enforcement,omitempty"`
	Commands    []CommandRecord `json:"commands"`
	Paths       []string        `json:"paths_touched"`
	// MemoriesSaved and MemoriesDeleted are the ids of the person's memories
	// the turn's memory tools saved and deleted, in call order (#1415).
	// omitempty keeps the commit digest of a report without them unchanged.
	MemoriesSaved   []objectids.ObjectID `json:"memories_saved,omitempty"`
	MemoriesDeleted []objectids.ObjectID `json:"memories_deleted,omitempty"`
	// HostCommands is how many commands ran outside the OS sandbox in a
	// trusted folder, and Trusted whether the folder was trusted when the
	// turn ran (ADR-0061 decision 5i, client contract 1.67). omitempty keeps
	// the commit digest of a report without them unchanged.
	HostCommands int  `json:"host_commands,omitempty"`
	Trusted      bool `json:"trusted,omitempty"`
	// FullAuto is present when the turn ran in Full auto (ADR-0061 amendment
	// of 2026-11-26, client contract 1.69): the questions it answered. A
	// pointer with omitempty keeps the commit digest of a report without it
	// unchanged.
	FullAuto *FullAutoReport `json:"full_auto,omitempty"`
	// ProjectInstructions is present when the turn's folder held project
	// instruction files (AGENTS.md, SOUL.md; issue 3130, client contract
	// 1.70): whether the thread applied them. A pointer with omitempty keeps
	// the commit digest of a report without it unchanged.
	ProjectInstructions *ProjectInstructionsReport `json:"project_instructions,omitempty"`
}

// ProjectInstructionsReport says whether a turn applied the project
// instruction files its folder held ("Respect AGENTS.md"), and which.
type ProjectInstructionsReport struct {
	Applied bool     `json:"applied"`
	Files   []string `json:"files"`
}

// FullAutoReport is what Full auto answered in a turn: how many questions,
// and the first of them.
type FullAutoReport struct {
	Answered int           `json:"answered"`
	Asks     []FullAutoAsk `json:"asks"`
}

// FullAutoAsk is one question Full auto answered, or one on its hard-deny
// list that it left to the person (Held).
type FullAutoAsk struct {
	Command string `json:"command"`
	Reason  string `json:"reason"`
	Tainted bool   `json:"tainted"`
	Held    bool   `json:"held"`
}

// Credential names the credential family a caller authenticated with: the
// auth_core__token id (a native device session's anchor, which stays the same
// while its access tokens rotate, or a personal access token) and the native
// client id ("" for a PAT). A started turn is bound to the family that started
// it: commit, a remote toolkit call and /llm attribution all require the same
// one, so another device or token of the same user cannot act in the turn.
type Credential struct {
	TokenID        string
	NativeClientID string
}

// CommitRequest is one commit call.
type CommitRequest struct {
	ProjectID        objectids.ProjectID
	ActorUserID      objectids.UserID
	Credential       Credential
	ExecutionID      string
	UserMessage      string
	SteeringMessages []string // taken while the turn ran, in that order (steering.go)
	AssistantMessage string
	AssistantIsError bool
	AssistantError   string
	// ModelName is the model the turn ran on (the agent's, or the one the
	// person chose for the turn); "" when the client does not say.
	ModelName string
	// ContextSummary is the latest v1 context summary the turn's model
	// requests started from or made (#1368); absent when none did. Stored in
	// the answer's meta, for the cloud executor that takes the thread over.
	ContextSummary json.RawMessage
	// ToolCalls is the runtime's `tool_calls` object, keyed by run id, in the
	// shape a worker streams in partial_message.response_metadata.
	ToolCalls json.RawMessage
	// ThinkingSteps are the runtime's `thinking_steps` entries.
	ThinkingSteps []json.RawMessage
	HITLExchanges []HITLExchange
	Report        LocalWorkReport
	AuditRoute    string
	// ChainOutcome is the chain's end state, sent only on the commit of the
	// chain's last turn (ADR-0045); "" otherwise.
	ChainOutcome string
	// Consults are the consults of thread members the turn ran locally
	// (ADR-0061 decision 3e, consult.go), in call order.
	Consults []Consult
	// SignalContract is what the desktop says its step records can report
	// (ADR-0058 §3 and §12, client contract 1.79): SignalContractOutcomeKinds
	// when every computer, browser and refused local step carries an
	// `outcome_kind`. Nil (absent) is a desktop from before; it commits
	// exactly as before and yields no device signal (E9.8b).
	SignalContract *int64
}

// SignalContractOutcomeKinds is the signal contract of the closed outcome
// enumeration in the step records (`outcome_kind`, client contract 1.79).
const SignalContractOutcomeKinds = 1

// CommitRecord is what the store writes for a commit.
type CommitRecord struct {
	ProjectID        objectids.ProjectID
	ActorUserID      objectids.UserID
	Credential       Credential
	ExecutionID      string
	UserMessage      string
	SteeringMessages []string // stored as user messages after the question
	AssistantMessage string
	// QuestionMeta and ResponseMeta are server-built JSON objects.
	QuestionMeta  json.RawMessage
	ResponseMeta  json.RawMessage
	ToolCalls     json.RawMessage
	ThinkingSteps []json.RawMessage
	Digest        [32]byte
	// Exchanges are the turn's HITL exchanges, for the approval ledger.
	Exchanges []HITLExchange
	// ChainOutcome ends the turn's chain; "" leaves it open.
	ChainOutcome string
	// Consults are written as side messages before the answer.
	Consults []Consult
	// SignalContract is the commit's signal contract, 0 when absent (a
	// desktop from before). At or above SignalContractOutcomeKinds the
	// commit's refused steps give device signals and its rejected exchanges
	// tool.approval_rejected (E9.8b, device_signals.go); below it neither,
	// and the commit is counted as skipped.
	SignalContract int64
}

// CommittedTurn answers a commit.
type CommittedTurn struct {
	ExecutionID       string
	ConversationUUID  string
	QuestionMessageID string
	ResponseMessageID string
	MemoriesUsed      int
	CommittedAt       time.Time
	Created           bool
}

// Service is the local turn use case.
type Service struct {
	store    Store
	policy   PolicyReader
	memories agentexecutionapp.CurrentMemoryRecallResolver
	recorder audit.Recorder
	newID    IDGenerator
	now      func() time.Time
	logger   *slog.Logger
	// unattended reads the grant settings (WithUnattended).
	unattended UnattendedSettingsReader
	// routes: a start is routed by the conversation's floor (WithFloor).
	routes bool
}

// NewService builds the use case. Every dependency is required: a start
// without a policy reader could not refuse, and one without a recall resolver
// would break the next-turn memory guarantee.
func NewService(
	store Store,
	policy PolicyReader,
	memories agentexecutionapp.CurrentMemoryRecallResolver,
	recorder audit.Recorder,
	newID IDGenerator,
	logger *slog.Logger,
) (*Service, error) {
	if store == nil || policy == nil || memories == nil || recorder == nil || newID == nil {
		return nil, errors.New("local turn dependencies are required")
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &Service{
		store: store, policy: policy, memories: memories, recorder: recorder,
		newID: newID, now: time.Now, logger: logger,
	}, nil
}

var (
	canonicalUUID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	executionID   = regexp.MustCompile(`^[0-9a-f]{32}$`)
)

// ValidExecutionID reports whether id has the execution id shape.
func ValidExecutionID(id string) bool { return executionID.MatchString(id) }

// ValidUUID reports whether id is a lowercase canonical UUID.
func ValidUUID(id string) bool { return canonicalUUID.MatchString(id) }

// Start opens (or replays) a local turn and answers its memory recall.
func (s *Service) Start(ctx context.Context, request StartRequest) (StartOutcome, error) {
	started := s.now()
	if !validStart(request) {
		return StartOutcome{}, ErrInvalid
	}
	policy, err := s.policy.Policy(ctx)
	if err != nil {
		s.logger.ErrorContext(ctx, "local turn: native client policy unreadable", "err", err)
		return StartOutcome{}, ErrUnavailable
	}
	if !policy.LocalWork.Allowed {
		return StartOutcome{}, ErrLocalWorkDisabled
	}
	var grant *StartGrant
	if request.Unattended != nil {
		if grant, err = s.admitGrant(ctx, *request.Unattended); err != nil {
			return StartOutcome{}, err
		}
	}
	if !s.routes && (len(request.AddressedTo) > 0 || request.FloorTurn != nil) {
		// A client that addresses agents is told the deployment cannot
		// route, rather than having its address dropped.
		return StartOutcome{}, ErrAddressee
	}
	id, err := s.newID()
	if err != nil || !ValidExecutionID(id) {
		return StartOutcome{}, fmt.Errorf("local turn: mint execution id: %w", errors.Join(err, ErrUnavailable))
	}
	// The routing, then the recall, inside the start's transaction (issue
	// 1888, StartRecord.Admit): a refused routing pays for no recall. The
	// recall is always fresh: the store writes nothing to the conversation
	// at start, so the user's previous turn is still the one the
	// reservation rule compares against (MemoriesRepo.ResolveCurrentMemoryRecall).
	plan := floorPlan{participant: request.ParticipantID}
	var recall agentexecutionapp.CurrentMemoryRecall
	record := StartRecord{
		ExecutionID: id, ProjectID: request.ProjectID, ActorUserID: request.ActorUserID,
		TokenID: request.TokenID, NativeClientID: request.NativeClientID,
		ConversationUUID: request.ConversationUUID, QuestionID: request.QuestionID,
		ResponseMessageID: ResponseMessageID(request.QuestionID),
		ParticipantID:     request.ParticipantID, TTL: DeadlineTTL,
		Grant: grant, FloorTurn: request.FloorTurn, logger: s.logger,
		recall: func(ctx context.Context) (int, error) {
			resolved, err := s.memories.ResolveCurrentMemoryRecall(
				ctx, request.ProjectID, request.ActorUserID, strings.TrimSpace(request.UserInput))
			if err != nil {
				s.logger.ErrorContext(ctx, "local turn: memory recall failed", "err", err)
				return 0, ErrUnavailable
			}
			recall = resolved
			return resolved.Count, nil
		},
	}
	if s.routes {
		record.route = func(floor ConversationFloor) (floorPlan, error) {
			routed, err := routeFloor(request, floor)
			if err == nil {
				plan = routed
			}
			return routed, err
		}
	}
	record.expected = &admissionProof{}
	turn, err := s.store.StartLocalTurn(ctx, record)
	if err != nil {
		return StartOutcome{}, err
	}
	// The store's contract (issue 1940): it runs StartRecord.Admit in its
	// transaction. A store that did not has not routed the message or
	// recalled the memory, so the start is refused, never answered.
	if turn.admission == nil || turn.admission != record.expected {
		s.logger.ErrorContext(ctx, "local turn: the store did not run the start's admission")
		return StartOutcome{}, fmt.Errorf("local turn: the store did not admit the start: %w", ErrUnavailable)
	}
	if turn.Created {
		s.record(ctx, request.ActorUserID, request.ProjectID, request.AuditRoute, started,
			"local turn started", turn.ExecutionID)
	}
	ids := recall.IDs
	if ids == nil {
		ids = []string{}
	}
	outcome := StartOutcome{
		ExecutionID: turn.ExecutionID, QuestionID: request.QuestionID,
		ResponseMessageID: turn.ResponseMessageID, ConversationUUID: request.ConversationUUID,
		ParticipantID: turn.ParticipantID, ExpiresAt: turn.ExpiresAt, Created: turn.Created,
		Executor: executorOrLocal(turn.Executor),
		Recall:   MemoryRecall{Text: recall.Text, Count: recall.Count, IDs: ids},
	}
	if chain := turn.Chain; chain != nil {
		outcome.Unattended = &UnattendedStarted{
			GrantID: chain.GrantID, ChainRootExecutionID: chain.RootExecutionID,
			ContinuationIndex: chain.ContinuationIndex, Limits: chain.Limits,
		}
	}
	outcome.Floor = plan.started(turn)
	if hand := turn.HandOff; hand != nil {
		agents := plan.agents
		if agents == nil {
			agents = []FloorAgent{}
		}
		outcome.HandOff = &HandOffStarted{
			HandID: hand.HandID, FromParticipantID: hand.FromParticipantID, FromName: hand.FromName,
			Message: hand.Message, UserInput: agentexecutionapp.FloorPeerUserInput(hand.FromName, hand.Message),
			Agents: agents,
		}
	}
	return outcome, nil
}

// Commit appends the turn to the conversation, once.
func (s *Service) Commit(ctx context.Context, request CommitRequest) (CommittedTurn, error) {
	started := s.now()
	if !validCommit(request) {
		return CommittedTurn{}, ErrInvalid
	}
	// The policy is read at commit too: turning local work off stops a turn
	// already started, not only new ones. Unreadable means refused, like Start.
	policy, err := s.policy.Policy(ctx)
	if err != nil {
		s.logger.ErrorContext(ctx, "local turn: native client policy unreadable", "err", err)
		return CommittedTurn{}, ErrUnavailable
	}
	if !policy.LocalWork.Allowed {
		return CommittedTurn{}, ErrLocalWorkDisabled
	}
	report := boundReport(request.Report)
	exchanges := request.HITLExchanges
	if exchanges == nil {
		exchanges = []HITLExchange{}
	}
	resolved := make([]string, 0, len(exchanges))
	for _, exchange := range exchanges {
		resolved = append(resolved, exchange.InterruptID)
	}
	questionMeta, err := json.Marshal(map[string]any{
		"executed_by":        ExecutedByDesktop,
		"local_execution_id": request.ExecutionID,
	})
	if err != nil {
		return CommittedTurn{}, err
	}
	response := map[string]any{
		"executed_by":                 ExecutedByDesktop,
		"local_execution_id":          request.ExecutionID,
		"is_error":                    request.AssistantIsError,
		"error":                       request.AssistantError,
		"hitl_exchanges":              exchanges,
		"resolved_hitl_interrupt_ids": resolved,
		"local_work":                  report,
	}
	// The model the turn ran on, as a cloud turn's answer carries it.
	if request.ModelName != "" {
		response["model_name"] = request.ModelName
	}
	// The thread's context summary, for the executor that resumes it.
	if summary := contextSummary(request.ContextSummary); summary != nil {
		response["context_summary"] = summary
	}
	responseMeta, err := json.Marshal(response)
	if err != nil {
		return CommittedTurn{}, err
	}
	digest, err := commitDigest(request)
	if err != nil {
		return CommittedTurn{}, ErrInvalid
	}
	turn, err := s.store.CommitLocalTurn(ctx, CommitRecord{
		ProjectID: request.ProjectID, ActorUserID: request.ActorUserID, Credential: request.Credential,
		ExecutionID: request.ExecutionID, UserMessage: request.UserMessage,
		SteeringMessages: request.SteeringMessages, AssistantMessage: request.AssistantMessage,
		QuestionMeta: questionMeta, ResponseMeta: responseMeta,
		ToolCalls: request.ToolCalls, ThinkingSteps: request.ThinkingSteps, Digest: digest,
		Exchanges: exchanges, ChainOutcome: request.ChainOutcome, Consults: request.Consults,
		SignalContract: signalContract(request.SignalContract),
	})
	if err != nil {
		return CommittedTurn{}, err
	}
	// The SAME post-admission stamp a cloud turn gets
	// (CurrentMemoryRecallResolver.RecordCurrentMemoryUsage), after the
	// transcript is written. Repeated on a replayed commit, so a stamp a
	// failed first attempt missed is written by the retry; the write is a
	// merge and idempotent.
	if turn.MemoriesUsed > 0 {
		if err := s.memories.RecordCurrentMemoryUsage(ctx, request.ProjectID, turn.ResponseMessageID, turn.MemoriesUsed); err != nil {
			s.logger.WarnContext(ctx, "local turn: memories_used stamp failed",
				"execution_id", request.ExecutionID, "err", err)
		}
	}
	if turn.Created {
		s.record(ctx, request.ActorUserID, request.ProjectID, request.AuditRoute, started,
			withSteering(commitAuditAction(report), request.SteeringMessages), request.ExecutionID)
	}
	return turn, nil
}

func (s *Service) record(ctx context.Context, userID objectids.UserID, projectID objectids.ProjectID, route string, started time.Time, action, executionID string) {
	status := int32(200)
	duration := float64(s.now().Sub(started).Microseconds()) / 1000
	s.recorder.Record(ctx, audit.Event{
		Timestamp:  s.now().UTC(),
		UserGUID:   audit.UserGUID(userID),
		ProjectID:  &projectID,
		EventType:  audit.EventTypeAgent,
		Action:     action,
		HTTPMethod: "POST",
		HTTPRoute:  route,
		StatusCode: &status,
		DurationMS: &duration,
		EntityType: auditEntityType,
		EntityName: executionID,
	})
}

// ResponseMessageID is the answer's message uuid for a question: derived, so a
// retried start answers the same id. The namespace is this package's own, so
// it never equals the id a cloud admission derives for the same question.
func ResponseMessageID(questionID string) string {
	return uuid.NewSHA1(localTurnNamespace, []byte(questionID+"\x00local-response")).String()
}

var localTurnNamespace = uuid.MustParse("6a0e7a36-63d1-4f3b-9a51-0c2d1d6b2a29")

func validStart(request StartRequest) bool {
	return request.ProjectID.Valid() &&
		request.ActorUserID.Valid() &&
		request.TokenID != "" &&
		ValidUUID(request.ConversationUUID) && ValidUUID(request.QuestionID) &&
		validText(request.UserInput, MaxUserMessageBytes, false) &&
		validAddressedTo(request.AddressedTo) && validFloorTurn(request)
}

func validCommit(request CommitRequest) bool {
	if !request.ProjectID.Valid() ||
		!request.ActorUserID.Valid() ||
		request.Credential.TokenID == "" ||
		!ValidExecutionID(request.ExecutionID) ||
		!validText(request.UserMessage, MaxUserMessageBytes, false) ||
		!validText(request.AssistantMessage, MaxAssistantMessageBytes, true) ||
		!validText(request.AssistantError, MaxAssistantErrorBytes, true) ||
		!validText(request.ModelName, MaxModelNameBytes, true) ||
		len(request.ThinkingSteps) > MaxThinkingSteps ||
		len(request.HITLExchanges) > MaxHITLExchanges ||
		!validSteeringMessages(request.SteeringMessages) || !validConsults(request.Consults) {
		return false
	}
	if !request.AssistantIsError && request.AssistantError != "" {
		return false
	}
	if request.ChainOutcome != "" && !unattended.ValidEndState(request.ChainOutcome) {
		return false
	}
	// The signal contract is a non-negative integer; absent is a desktop
	// from before and is accepted as before.
	if request.SignalContract != nil && *request.SignalContract < 0 {
		return false
	}
	if !validContextSummary(request.ContextSummary) {
		return false
	}
	if mode := request.Report.SandboxMode; mode != "" && !platformconfig.ValidSandboxMode(mode) {
		return false
	}
	switch request.Report.Enforcement {
	case "", "full", "partial", "none":
	default:
		return false
	}
	if len(request.Report.Commands) > 10*MaxReportedCommands || len(request.Report.Paths) > 10*MaxReportedPaths {
		return false
	}
	if instructions := request.Report.ProjectInstructions; instructions != nil &&
		len(instructions.Files) > 10*MaxReportedInstructionFiles {
		return false
	}
	if fullAuto := request.Report.FullAuto; fullAuto != nil &&
		(len(fullAuto.Asks) > 10*MaxReportedCommands || fullAuto.Answered < 0 || fullAuto.Answered > MaxFullAutoAnswered) {
		return false
	}
	for _, exchange := range request.HITLExchanges {
		if !validToken(exchange.InterruptID) || !validToken(exchange.Kind) || !validToken(exchange.Decision) ||
			(exchange.ToolRunID != "" && !validToken(exchange.ToolRunID)) ||
			!validText(exchange.Prompt, MaxHITLFieldBytes, true) ||
			!validText(exchange.Value, MaxHITLFieldBytes, true) ||
			!validExchangeSource(exchange.Source) ||
			(exchange.Host != "" && !unattended.ValidBrowserSubmitHost(exchange.Host)) {
			return false
		}
	}
	return true
}

// contextSummary is the stored form of a commit's context summary: compacted,
// or nil when the client sent none (absent or null).
func contextSummary(raw json.RawMessage) json.RawMessage {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	var buffer bytes.Buffer
	if err := json.Compact(&buffer, trimmed); err != nil {
		return nil
	}
	return json.RawMessage(buffer.Bytes())
}

// validContextSummary admits an absent summary, or a JSON object of at most
// MaxContextSummaryBytes (compacted) whose `version` is 1. The rest of the
// record is the runtime's contract: the server stores it as sent, and the
// executor that reads it validates it as it validates its own.
func validContextSummary(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return true
	}
	summary := contextSummary(trimmed)
	// A NUL escape is refused as in every text field: the meta is jsonb,
	// which cannot hold one.
	if summary == nil || len(summary) > MaxContextSummaryBytes || !utf8.Valid(summary) ||
		bytes.Contains(summary, []byte(`\u0000`)) {
		return false
	}
	var record struct {
		Version json.RawMessage `json:"version"`
	}
	if summary[0] != '{' || json.Unmarshal(summary, &record) != nil {
		return false
	}
	return string(record.Version) == "1"
}

func validText(value string, limit int, allowEmpty bool) bool {
	if value == "" {
		return allowEmpty
	}
	return len(value) <= limit && utf8.ValidString(value) && !strings.ContainsRune(value, '\x00')
}

// validToken is the shape of an identifier-like HITL field: 1 to 128 bytes of
// printable ASCII without spaces.
func validToken(value string) bool {
	if value == "" || len(value) > MaxHITLTokenBytes {
		return false
	}
	for i := 0; i < len(value); i++ {
		if value[i] <= ' ' || value[i] > '~' {
			return false
		}
	}
	return true
}

// boundedReport is the stored local work record: the bounded entries plus the
// totals the client reported.
type boundedReport struct {
	SandboxMode   string          `json:"sandbox_mode"`
	Enforcement   string          `json:"enforcement"`
	Commands      []CommandRecord `json:"commands"`
	CommandsTotal int             `json:"commands_total"`
	Paths         []string        `json:"paths_touched"`
	PathsTotal    int             `json:"paths_total"`
	// The memory ids (at most MaxReportedMemoryIDs each) and
	// how many the client reported.
	MemoriesSaved        []objectids.ObjectID `json:"memories_saved"`
	MemoriesSavedTotal   int                  `json:"memories_saved_total"`
	MemoriesDeleted      []objectids.ObjectID `json:"memories_deleted"`
	MemoriesDeletedTotal int                  `json:"memories_deleted_total"`
	Reported             string               `json:"reported_by"`
	// HostCommands and Trusted as the client reported them, and
	// RanOutsideSandbox when HostCommands is above 0: the "Ran outside the
	// sandbox" marker web and mobile show on the turn (ADR-0061, issue 3069).
	HostCommands      int  `json:"host_commands,omitempty"`
	Trusted           bool `json:"trusted,omitempty"`
	RanOutsideSandbox bool `json:"ran_outside_sandbox,omitempty"`
	// FullAuto: the turn ran in Full auto, with at most MaxReportedCommands
	// asks cut to MaxReportedCommandBytes; Answered is at least the kept asks
	// that were not Held.
	// Its presence is the "Full auto" marker web and mobile show.
	FullAuto *FullAutoReport `json:"full_auto,omitempty"`
	// ProjectInstructions: whether the turn applied its folder's project
	// instruction files, with at most MaxReportedInstructionFiles of them cut
	// to MaxReportedPathBytes. Web and mobile show it read-only.
	ProjectInstructions *ProjectInstructionsReport `json:"project_instructions,omitempty"`
}

// boundProjectInstructions bounds a project instructions record: the first
// MaxReportedInstructionFiles non-empty files, each cut. A record with no
// file left is dropped (nothing was found to apply).
func boundProjectInstructions(report *ProjectInstructionsReport) *ProjectInstructionsReport {
	if report == nil {
		return nil
	}
	out := &ProjectInstructionsReport{Applied: report.Applied, Files: []string{}}
	for _, file := range report.Files {
		if len(out.Files) == MaxReportedInstructionFiles {
			break
		}
		if text := cleanReported(file, MaxReportedPathBytes); text != "" {
			out.Files = append(out.Files, text)
		}
	}
	if len(out.Files) == 0 {
		return nil
	}
	return out
}

// boundFullAuto bounds a Full auto record: the first MaxReportedCommands asks
// with a command, each cut, and a count no lower than the kept answered asks.
func boundFullAuto(report *FullAutoReport) *FullAutoReport {
	if report == nil {
		return nil
	}
	out := &FullAutoReport{Asks: []FullAutoAsk{}}
	answered := 0
	for _, ask := range report.Asks {
		if len(out.Asks) == MaxReportedCommands {
			break
		}
		command := cleanReported(ask.Command, MaxReportedCommandBytes)
		if command == "" {
			continue
		}
		out.Asks = append(out.Asks, FullAutoAsk{
			Command: command, Reason: cleanReported(ask.Reason, MaxReportedCommandBytes),
			Tainted: ask.Tainted, Held: ask.Held,
		})
		if !ask.Held {
			answered++
		}
	}
	// A held ask was not answered: only the kept answered ones floor the count.
	out.Answered = max(report.Answered, answered)
	return out
}

func boundReport(report LocalWorkReport) boundedReport {
	out := boundedReport{
		SandboxMode: report.SandboxMode, Enforcement: report.Enforcement,
		Commands: []CommandRecord{}, Paths: []string{}, Reported: "client",
		CommandsTotal: len(report.Commands), PathsTotal: len(report.Paths),
		MemoriesSaved: boundMemoryIDs(report.MemoriesSaved), MemoriesSavedTotal: len(report.MemoriesSaved),
		MemoriesDeleted: boundMemoryIDs(report.MemoriesDeleted), MemoriesDeletedTotal: len(report.MemoriesDeleted),
		HostCommands: max(report.HostCommands, 0), Trusted: report.Trusted,
		FullAuto:            boundFullAuto(report.FullAuto),
		ProjectInstructions: boundProjectInstructions(report.ProjectInstructions),
	}
	out.RanOutsideSandbox = out.HostCommands > 0
	for _, command := range report.Commands {
		if len(out.Commands) == MaxReportedCommands {
			break
		}
		text := cleanReported(command.Command, MaxReportedCommandBytes)
		if text == "" {
			continue
		}
		record := CommandRecord{Command: text, ExitCode: command.ExitCode}
		if command.Execution == ExecutionHost {
			record.Execution = ExecutionHost
		}
		out.Commands = append(out.Commands, record)
	}
	for _, path := range report.Paths {
		if len(out.Paths) == MaxReportedPaths {
			break
		}
		if text := cleanReported(path, MaxReportedPathBytes); text != "" {
			out.Paths = append(out.Paths, text)
		}
	}
	return out
}

// boundMemoryIDs keeps the first MaxReportedMemoryIDs ids; the empty GUID names
// no memory.
func boundMemoryIDs(ids []objectids.ObjectID) []objectids.ObjectID {
	out := []objectids.ObjectID{}
	for _, id := range ids {
		if len(out) == MaxReportedMemoryIDs {
			break
		}
		if id.Valid() {
			out = append(out, id)
		}
	}
	return out
}

// cleanReported makes one reported string storable: control characters and
// format characters (bidi overrides and isolates, zero-width marks) become
// spaces, invalid UTF-8 is dropped, and the result is cut to limit bytes on a
// rune boundary.
func cleanReported(value string, limit int) string {
	var builder strings.Builder
	for _, r := range strings.ToValidUTF8(value, "") {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			r = ' '
		}
		if builder.Len()+utf8.RuneLen(r) > limit {
			break
		}
		builder.WriteRune(r)
	}
	return strings.TrimSpace(builder.String())
}

// commitAuditAction is the audit event's action: a bounded summary of what the
// client reported (audit.Event.Action holds 512 characters).
func commitAuditAction(report boundedReport) string {
	preview := func(items []string) string {
		if len(items) > auditPreviewItems {
			items = items[:auditPreviewItems]
		}
		for i, item := range items {
			if utf8.RuneCountInString(item) > 60 {
				items[i] = string([]rune(item)[:60]) + "…"
			}
		}
		return strings.Join(items, "; ")
	}
	commands := make([]string, 0, len(report.Commands))
	for _, command := range report.Commands {
		commands = append(commands, command.Command)
	}
	paths := append([]string(nil), report.Paths...)
	action := "local turn committed: " + strconv.Itoa(report.CommandsTotal) + " commands"
	if len(commands) > 0 {
		action += " (" + preview(commands) + ")"
	}
	action += ", " + strconv.Itoa(report.PathsTotal) + " paths"
	if len(paths) > 0 {
		action += " (" + preview(paths) + ")"
	}
	if report.MemoriesSavedTotal > 0 || report.MemoriesDeletedTotal > 0 {
		action += ", memories " + strconv.Itoa(report.MemoriesSavedTotal) + " saved " +
			strconv.Itoa(report.MemoriesDeletedTotal) + " deleted"
	}
	if report.SandboxMode != "" {
		action += ", sandbox " + report.SandboxMode
	}
	if report.Enforcement != "" {
		action += ", enforcement " + report.Enforcement
	}
	if runes := []rune(action); len(runes) > 512 {
		action = string(runes[:511]) + "…"
	}
	return action
}

// commitDigest identifies a commit body, so a retried commit is recognised as
// the same one. It hashes the normalized request: the JSON of a struct with
// fixed field order and compacted raw parts. An absent list and an empty one
// are the same body (a client that omits `hitl_exchanges` on the retry it sent
// as `[]` the first time is retrying, not changing the turn), and so are an
// absent and a null `tool_calls` and the empty object.
func commitDigest(request CommitRequest) ([32]byte, error) {
	compact := func(raw json.RawMessage) (json.RawMessage, error) {
		if trimmed := bytes.TrimSpace(raw); len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
			return json.RawMessage("null"), nil
		}
		var buffer bytes.Buffer
		if err := json.Compact(&buffer, raw); err != nil {
			return nil, err
		}
		return json.RawMessage(buffer.Bytes()), nil
	}
	toolCalls, err := compact(request.ToolCalls)
	if err != nil {
		return [32]byte{}, err
	}
	if bytes.Equal(toolCalls, []byte("{}")) {
		toolCalls = json.RawMessage("null")
	}
	exchanges := request.HITLExchanges
	if exchanges == nil {
		exchanges = []HITLExchange{}
	}
	report := request.Report
	if report.Commands == nil {
		report.Commands = []CommandRecord{}
	}
	if report.Paths == nil {
		report.Paths = []string{}
	}
	steps := make([]json.RawMessage, 0, len(request.ThinkingSteps))
	for _, step := range request.ThinkingSteps {
		compacted, err := compact(step)
		if err != nil {
			return [32]byte{}, err
		}
		steps = append(steps, compacted)
	}
	encoded, err := json.Marshal(struct {
		ExecutionID      string            `json:"execution_id"`
		UserMessage      string            `json:"user_message"`
		SteeringMessages []string          `json:"steering_messages,omitempty"`
		AssistantMessage string            `json:"assistant_message"`
		AssistantIsError bool              `json:"assistant_is_error"`
		AssistantError   string            `json:"assistant_error"`
		ModelName        string            `json:"model_name,omitempty"`
		ContextSummary   json.RawMessage   `json:"context_summary,omitempty"`
		ToolCalls        json.RawMessage   `json:"tool_calls"`
		ThinkingSteps    []json.RawMessage `json:"thinking_steps"`
		HITLExchanges    []HITLExchange    `json:"hitl_exchanges"`
		Report           LocalWorkReport   `json:"local_work"`
		ChainOutcome     string            `json:"chain_outcome,omitempty"`
		Consults         []Consult         `json:"consults,omitempty"`
	}{
		request.ExecutionID, request.UserMessage, request.SteeringMessages, request.AssistantMessage,
		request.AssistantIsError, request.AssistantError, request.ModelName,
		contextSummary(request.ContextSummary), toolCalls, steps, exchanges, report, request.ChainOutcome,
		request.Consults,
	})
	if err != nil {
		return [32]byte{}, err
	}
	return sha256.Sum256(encoded), nil
}

// signalContract is the stored form of a commit's signal contract: 0 when the
// desktop sent none.
func signalContract(contract *int64) int64 {
	if contract == nil {
		return 0
	}
	return *contract
}
