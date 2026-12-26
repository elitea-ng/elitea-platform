// Package conditionwait is Main's half of a run that waits for an external
// condition (ADR-0045 Amendment 1, issues 4120 and 4121):
//
//   - Admit answers the AdmitExternalWait RPC: the condition, the limits and
//     the safety rules, the commit, one poll before the park, then the wait
//     row.
//   - Poller is the job runs.external_condition.poll.v1 on Main's platform
//     scheduler: one outbound poll per shared target, the schedule with
//     jitter, the rate budget, ETags, timeouts and the safety closes; it
//     decides a wait when its condition holds.
//
// The resume itself is agentexecution.ConditionResumeAdmitter: a decision
// writes a durable condition_resume wake, and the admitter admits exactly one
// continuation from it.
package conditionwait

import (
	"context"
	"errors"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"net/url"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/safety"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/externalwait"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/githubci"
)

// RunContext is the claimed run that asks for a wait, as the content
// server's claim binding resolved it.
type RunContext struct {
	ExecutionID       string
	Generation        int64
	ProjectID         objectids.ProjectID
	ActorUserID       objectids.UserID
	ApplicationID     objectids.ApplicationID
	ConversationUUID  string
	ResponseMessageID string
	// ChainRoot and ChainDeadline name the run's unattended chain.
	ChainRoot     string
	ChainDeadline time.Time
	// Governed is a run pinned to the governed credential profile (ADR-0039).
	Governed bool
}

// AdmitRequest is one AdmitExternalWait call.
type AdmitRequest struct {
	Run           RunContext
	ToolkitID     objectids.ToolkitID
	ToolCallID    string
	ConditionType string
	Spec          []byte
}

// Outcome is the answer's kind.
type Outcome int

const (
	OutcomeFinished Outcome = iota + 1
	OutcomeRefused
	OutcomeAdmitted
)

// AdmitResult is the answer to the tool.
type AdmitResult struct {
	Outcome Outcome
	WaitID  string
	Result  []byte
	Reason  string
}

// Toolkit is the toolkit configuration that polls: its type and its GitHub
// source (claim mode: the credential resolved for the actor).
type Toolkit struct {
	ID     objectids.ToolkitID
	Type   string
	Source githubci.Source
}

// Toolkits resolves a toolkit configuration of the project for the actor.
type Toolkits interface {
	Toolkit(ctx context.Context, projectID objectids.ProjectID, actorUserID objectids.UserID, toolkitID objectids.ToolkitID) (Toolkit, error)
}

// ErrToolkitNotFound is a toolkit the actor cannot use in the project.
var ErrToolkitNotFound = errors.New("toolkit not found")

// GitHub opens one poll's session.
type GitHub interface {
	Open(ctx context.Context, projectID objectids.ProjectID, source githubci.Source, repository string) (Session, error)
	// OpenWithToken opens a governed poll's session with the token the
	// credential broker released for it (A1.6).
	OpenWithToken(ctx context.Context, projectID objectids.ProjectID, base *url.URL, repository, token string,
		expiresAt time.Time, revoke bool) (Session, error)
	// RevokeToken ends an App installation token the broker minted for a poll
	// that never became a session, best effort and bounded.
	RevokeToken(ctx context.Context, base *url.URL, token string, expiresAt time.Time)
}

// Session is one poll's reads (githubci.Session).
type Session interface {
	PullRequest(ctx context.Context, number int64, etag string) (githubci.PullHead, githubci.Answer, error)
	Commit(ctx context.Context, ref string) (string, githubci.Answer, error)
	RequiredChecks(ctx context.Context, branch string) ([]string, githubci.Answer, error)
	Snapshot(ctx context.Context, sha string, etags githubci.ETags, last *externalwait.Snapshot) (externalwait.Snapshot, githubci.ETags, githubci.Answer, error)
	Close()
}

// Suspensions is the kill switch's gate.
type Suspensions interface {
	Check(ctx context.Context, subject safety.Subject) error
}

// Settings reads the approvals section's wait keys, live.
type Settings interface {
	Get(ctx context.Context) (externalwait.Settings, error)
}

// Poller reports whether the poller job can run: composed in this process
// and not switched off by an operator (A1.4). Admission refuses a wait
// otherwise, so no run is parked on a wait nothing would resume.
type Poller interface {
	PollerRunning(ctx context.Context) (bool, error)
}

// Kicker starts the resume admission after a decision commits.
type Kicker interface{ Kick() }

// NewWait is the row an admitted wait writes, with its shared target.
type NewWait struct {
	WaitID         string
	Run            RunContext
	ToolkitID      objectids.ToolkitID
	ToolkitType    string
	ToolCallID     string
	ConditionType  string
	Spec           externalwait.Spec
	WaitUntil      time.Time
	TimeoutLowered bool
	MaxPerProject  int
	Target         NewTarget
}

// NewTarget is the shared poll target of a wait (A1.4) and the state the
// admission poll saw.
type NewTarget struct {
	Provider      string
	Host          string
	APIPath       string
	Repository    string
	SHA           string
	CredentialKey string
	NextPollAt    time.Time
	ETags         githubci.ETags
	LastState     *externalwait.Snapshot
	// CheckSeen is true when the admission poll saw a watched check.
	CheckSeen bool
	// Budget carries the rate-limit headers the admission saw; the store
	// adds the admission's one poll to the credential's shared count.
	Budget externalwait.Budget
}

// TargetWait is one armed, open wait of a claimed target.
type TargetWait struct {
	WaitID         string
	ProjectID      objectids.ProjectID
	ApplicationID  objectids.ApplicationID
	ActorUserID    objectids.UserID
	Spec           externalwait.Spec
	CreatedAt      time.Time
	WaitUntil      time.Time
	TimeoutLowered bool
	Governed       bool
	ToolkitID      objectids.ToolkitID
	// ExecutionID and Generation are the parked run: the identity a governed
	// poll's credential-use decision is made for.
	ExecutionID string
	Generation  int64
}

// Target is one claimed target with its open waits.
type Target struct {
	ID               string
	Provider         string
	Host             string
	APIPath          string
	Repository       string
	SHA              string
	CredentialKey    string
	ProjectID        objectids.ProjectID
	ToolkitID        objectids.ToolkitID
	Governed         bool
	PollCount        int
	ErrorKind        string
	ErrorStreak      int
	TransientStreak  int
	ETags            githubci.ETags
	LastState        *externalwait.Snapshot
	FirstCheckSeenAt time.Time
	LastPolledAt     time.Time
	Budget           externalwait.Budget
	Waits            []TargetWait
	// Manual is a poll a person asked for (Check now): it is not charged to
	// the credential's share and skips the reserve, but a block holds it.
	Manual bool
}

// PollRecord is what one poll of a target writes back.
type PollRecord struct {
	TargetID        string
	CredentialKey   string
	Polled          bool
	NextPollAt      time.Time
	ETags           githubci.ETags
	LastState       *externalwait.Snapshot
	ErrorKind       string
	ErrorStreak     int
	TransientStreak int
	CheckSeen       bool
	// Budget carries this poll's observations (rate headers, a block); the
	// store merges them into the credential's shared row: polls_used grows
	// by Charged, blocked_until only moves later, so targets of one
	// credential never overwrite each other's counts.
	Budget  externalwait.Budget
	Charged int
	// Summaries are the counts-only summaries per open wait.
	Summaries map[string][]byte
}

// Decision decides one wait's card and queues its resume (A1.1).
type Decision struct {
	WaitID    string
	Result    []byte
	Status    string
	ResumedBy externalwait.ResumedBy
	// PersonID is the person of a Continue now (C3), else 0.
	PersonID objectids.UserID
	Summary  []byte
}

// TimedOut is a wait past its deadline with what its result needs.
type TimedOut struct {
	Wait       TargetWait
	Repository string
	SHA        string
	Host       string
	LastState  *externalwait.Snapshot
	LastPolled time.Time
	// ChainDeadline is true when the chain's deadline came first: the wait
	// is cancelled and nothing resumes (A1.2).
	ChainDeadline bool
	ChainRoot     string
}

// Store is the durable side (repos.ExternalWaitRepository).
type Store interface {
	// InsertWait writes the wait and joins or creates its target, under the
	// project's lock: it refuses with too_many_waits or
	// one_wait_per_response.
	InsertWait(ctx context.Context, wait NewWait) (refusal string, err error)
	// WaitLimitRefusal answers, without writing, the refusal InsertWait would
	// give for the run's response or project (one_wait_per_response,
	// too_many_waits), or "" when there is none yet.
	WaitLimitRefusal(ctx context.Context, run RunContext, maxPerProject int) (refusal string, err error)
	// RecordRefusal writes the run.external_wait.refused audit event.
	RecordRefusal(ctx context.Context, run RunContext, toolkitID objectids.ToolkitID, conditionType, repository, reason string) error
	// Sweep closes waits that can no longer resume (not parked, suspended)
	// and answers the waits past their deadline.
	Sweep(ctx context.Context, now time.Time, limit int) ([]TimedOut, error)
	// ClaimTargets claims due targets with at least one armed open wait,
	// and deletes targets with none.
	ClaimTargets(ctx context.Context, now time.Time, limit int, lease time.Duration) ([]Target, error)
	// RecordPoll writes one poll's outcome and releases the target's lease.
	RecordPoll(ctx context.Context, record PollRecord) error
	// Decide decides one wait. It answers false when the wait is no longer
	// open (stop, a suspension, a replay).
	Decide(ctx context.Context, decision Decision) (bool, error)
	// Cancel ends one open wait for good (CANCELLED, reason) and closes its
	// card.
	Cancel(ctx context.Context, waitID, reason string) error
	// ReadBudget reads one credential's shared rate budget, fresh.
	ReadBudget(ctx context.Context, credentialKey string) (externalwait.Budget, error)
	// EndChainAtDeadline ends a chain whose deadline came before the wait
	// (limit_reached, deadline).
	EndChainAtDeadline(ctx context.Context, chainRoot string) error
}
