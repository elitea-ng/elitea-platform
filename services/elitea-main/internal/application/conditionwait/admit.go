package conditionwait

import (
	"context"
	"errors"
	"log/slog"
	"math/rand/v2"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/safety"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/externalwait"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/githubci"
)

// Service is Main's wait admission and poller.
type Service struct {
	store       Store
	toolkits    Toolkits
	github      GitHub
	governed    Governed
	suspensions Suspensions
	settings    Settings
	resumes     Kicker
	poller      Poller
	actions     ActionStore
	metrics     *Metrics
	logger      *slog.Logger
	now         func() time.Time
	draw        func() float64
}

// Config is the service's dependencies. Suspensions and Resumes may be nil
// in tests only.
type Config struct {
	Store    Store
	Toolkits Toolkits
	GitHub   GitHub
	// Governed asks the credential broker for a governed run's polls; nil
	// where credential governance is off.
	Governed    Governed
	Suspensions Suspensions
	Settings    Settings
	Resumes     Kicker
	// Poller is nil when no poller runs in this process: every wait is
	// then refused with poller_unavailable.
	Poller Poller
	// Actions backs Check now, Continue now and the card's list; nil where
	// the routes are not composed.
	Actions ActionStore
	Metrics *Metrics
	Logger  *slog.Logger
	// Now and Draw are the clock and the jitter draw in [0, 1); tests fix them.
	Now  func() time.Time
	Draw func() float64
}

// NewService builds the service.
func NewService(cfg Config) (*Service, error) {
	if cfg.Store == nil || cfg.Toolkits == nil || cfg.GitHub == nil || cfg.Settings == nil || cfg.Logger == nil {
		return nil, errors.New("condition wait dependencies are required")
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Draw == nil {
		cfg.Draw = rand.Float64
	}
	return &Service{store: cfg.Store, toolkits: cfg.Toolkits, github: cfg.GitHub, governed: cfg.Governed, suspensions: cfg.Suspensions,
		settings: cfg.Settings, resumes: cfg.Resumes, poller: cfg.Poller, actions: cfg.Actions, metrics: cfg.Metrics, logger: cfg.Logger, now: cfg.Now,
		draw: cfg.Draw}, nil
}

// SetResumes installs the resume admitter's kick (composition order).
func (s *Service) SetResumes(resumes Kicker) {
	if s != nil {
		s.resumes = resumes
	}
}

// Admit answers one AdmitExternalWait call (A1.1): finished (the condition
// already holds), refused (a reason the tool returns; the run goes on), or
// admitted (the wait row is written and the run will pause).
func (s *Service) Admit(ctx context.Context, request AdmitRequest) (AdmitResult, error) {
	result, repository, err := s.admit(ctx, request)
	if err != nil {
		return AdmitResult{}, err
	}
	switch result.Outcome {
	case OutcomeRefused:
		s.metrics.admission(ctx, "refused")
		if auditErr := s.store.RecordRefusal(ctx, request.Run, request.ToolkitID, request.ConditionType, repository,
			result.Reason); auditErr != nil {
			return AdmitResult{}, auditErr
		}
		s.logger.InfoContext(ctx, "external wait refused", "code", externalwait.FaultCode(result.Reason),
			"project_id", request.Run.ProjectID)
	case OutcomeFinished:
		s.metrics.admission(ctx, "finished")
	default:
		s.metrics.admission(ctx, "admitted")
	}
	return result, nil
}

func refused(reason string) AdmitResult {
	return AdmitResult{Outcome: OutcomeRefused, Reason: reason, Result: externalwait.RefusalResult(reason)}
}

func (s *Service) admit(ctx context.Context, request AdmitRequest) (AdmitResult, string, error) {
	run := request.Run
	settings, err := s.settings.Get(ctx)
	if err != nil {
		return AdmitResult{}, "", err
	}
	if !settings.Enabled {
		return refused(externalwait.RefusalDisabled), "", nil
	}
	if s.poller == nil {
		return refused(externalwait.RefusalPollerUnavailable), "", nil
	}
	if running, err := s.poller.PollerRunning(ctx); err != nil {
		return AdmitResult{}, "", err
	} else if !running {
		return refused(externalwait.RefusalPollerUnavailable), "", nil
	}
	if request.ConditionType != externalwait.ConditionCIChecksCompleted || !request.ToolkitID.Valid() ||
		request.ToolCallID == "" || len(request.ToolCallID) > 512 || strings.ContainsRune(request.ToolCallID, '\x00') {
		return refused(externalwait.RefusalInvalidSpec), "", nil
	}
	if run.ResponseMessageID == "" || run.ConversationUUID == "" {
		// Only a chat run's response can park and resume (A1.6: not a
		// pipeline node, not a desktop local turn).
		return refused(externalwait.RefusalSurfaceUnsupported), "", nil
	}
	if s.suspensions != nil {
		subject := safety.Subject{ProjectID: run.ProjectID, ApplicationID: run.ApplicationID,
			ToolkitType: externalwait.ToolkitTypeGitHub}
		if err := s.suspensions.Check(ctx, subject); err != nil {
			if errors.Is(err, safety.ErrExecutionSuspended) {
				return refused(externalwait.RefusalSuspended), "", nil
			}
			return AdmitResult{}, "", err
		}
	}
	var toolkit Toolkit
	var source GovernedSource
	if run.Governed {
		// A governed run's toolkit is read without its secret (A1.6).
		if s.governed == nil {
			return refused(externalwait.ReasonCredentialUseRefused), "", nil
		}
		source, err = s.governed.Source(ctx, run.ExecutionID, run.ProjectID, run.ActorUserID, request.ToolkitID)
		switch {
		case errors.Is(err, ErrToolkitNotFound):
			return refused(externalwait.RefusalToolkitUnsupported), "", nil
		case err != nil:
			return AdmitResult{}, "", err
		case source.ToolkitType != externalwait.ToolkitTypeGitHub:
			return refused(externalwait.RefusalToolkitUnsupported), "", nil
		}
		toolkit = governedToolkit(request.ToolkitID, source)
	} else {
		toolkit, err = s.toolkits.Toolkit(ctx, run.ProjectID, run.ActorUserID, request.ToolkitID)
		switch {
		case errors.Is(err, ErrToolkitNotFound):
			return refused(externalwait.RefusalToolkitUnsupported), "", nil
		case errors.Is(err, githubci.ErrCredentialUnsupported):
			return refused(externalwait.RefusalCredentialUnsupported), "", nil
		case errors.Is(err, githubci.ErrInvalid):
			return refused(externalwait.RefusalToolkitUnsupported), "", nil
		case err != nil:
			return AdmitResult{}, "", err
		}
		if toolkit.Type != externalwait.ToolkitTypeGitHub {
			return refused(externalwait.RefusalToolkitUnsupported), "", nil
		}
	}
	spec, err := externalwait.ParseSpec(request.Spec, toolkit.Source.Repository)
	if err != nil {
		return refused(externalwait.RefusalInvalidSpec), "", nil
	}
	if run.Governed && !governedRepositoryAllowed(source, spec.Repository) {
		// A1.6: a governed run waits only on its toolkit's saved repository,
		// inside the toolkit's allowed targets (ADR-0044 Amendment 2).
		return refused(externalwait.RefusalRepositoryNotAllowed), spec.Repository, nil
	}
	if run.Governed {
		// The cheap limits come before the broker's decision, so a run that
		// repeats the call does not make a decision (and an audit record)
		// each time. The insert keeps its own check under the lock.
		refusal, err := s.store.WaitLimitRefusal(ctx, run, settings.MaxParkedPerProject)
		if err != nil {
			return AdmitResult{}, "", err
		}
		if refusal != "" {
			return refused(refusal), spec.Repository, nil
		}
	}
	now := s.now()
	minutes, lowered := settings.Timeout(spec)
	waitUntil, ok := externalwait.WaitUntil(now, minutes, run.ChainDeadline)
	if !ok {
		return refused(externalwait.RefusalChainDeadline), spec.Repository, nil
	}
	var session Session
	if run.Governed {
		// The first poll of a governed wait is a credential-use decision like
		// every later one.
		session, err = s.openGoverned(ctx, GovernedPoll{ExecutionID: run.ExecutionID, Generation: run.Generation,
			ProjectID: run.ProjectID, ToolkitID: toolkit.ID, ProviderType: source.ProviderType,
			Repository: spec.Repository, WaitID: request.ToolCallID, Admission: true}, source)
		switch {
		case errors.Is(err, ErrCredentialUseRefused):
			return refused(externalwait.ReasonCredentialUseRefused), spec.Repository, nil
		case errors.Is(err, ErrToolkitNotFound):
			return refused(externalwait.RefusalToolkitUnsupported), spec.Repository, nil
		}
	} else {
		session, err = s.github.Open(ctx, run.ProjectID, toolkit.Source, spec.Repository)
	}
	if errors.Is(err, githubci.ErrEgressRefused) {
		// The host is not on the poller's allowlist: nothing could ever
		// poll this wait.
		return refused(externalwait.RefusalEgressNotAllowed), spec.Repository, nil
	}
	if err != nil {
		return s.finishUnavailable(spec, toolkit, err, now)
	}
	defer session.Close()
	sha, baseBranch := "", ""
	var budget externalwait.Budget
	if spec.PRNumber > 0 {
		head, answer, err := session.PullRequest(ctx, spec.PRNumber, "")
		budget = observe(budget, answer)
		if err != nil {
			return s.finishUnavailable(spec, toolkit, err, now)
		}
		sha, baseBranch = head.SHA, head.BaseBranch
	} else {
		resolved, answer, err := session.Commit(ctx, spec.Ref)
		budget = observe(budget, answer)
		if err != nil {
			return s.finishUnavailable(spec, toolkit, err, now)
		}
		sha, baseBranch = resolved, spec.Ref
	}
	if spec.RequiredOnly {
		names, answer, err := session.RequiredChecks(ctx, baseBranch)
		budget = observe(budget, answer)
		if err != nil {
			return s.finishUnavailable(spec, toolkit, err, now)
		}
		if len(names) == 0 {
			return refused(externalwait.RefusalNoRequiredChecks), spec.Repository, nil
		}
		spec.RequiredChecks = names
		if _, err := spec.Encode(); err != nil {
			// More required checks than one wait can store: the agent names
			// the ones to wait for instead.
			return refused(externalwait.RefusalInvalidSpec), spec.Repository, nil
		}
	}
	// Poll once before the park (A1.1): a finished CI answers at once.
	snapshot, etags, answer, err := session.Snapshot(ctx, sha, nil, nil)
	budget = observe(budget, answer)
	if err != nil {
		return s.finishUnavailable(spec, toolkit, err, now)
	}
	s.metrics.poll(ctx, "admission", answer.NotModified)
	eval := externalwait.Evaluate(snapshot, spec.WatchedNames())
	loweredTo := 0
	if lowered {
		loweredTo = minutes
	}
	if eval.Done {
		return AdmitResult{Outcome: OutcomeFinished, Result: externalwait.BuildResult(externalwait.ResultInput{
			Status: externalwait.StatusCompleted, Repository: spec.Repository, PRNumber: spec.PRNumber, Ref: spec.Ref,
			SHA: sha, Evaluation: &eval, LinkHost: externalwait.WebHost(toolkit.Source.Host()),
			TimeoutLoweredTo: loweredTo, AdmittedAt: now, LastCheckedAt: now, Now: now,
		})}, spec.Repository, nil
	}
	waitID := uuid.NewString()
	refusal, err := s.store.InsertWait(ctx, NewWait{
		WaitID: waitID, Run: run, ToolkitID: toolkit.ID, ToolkitType: toolkit.Type, ToolCallID: request.ToolCallID,
		ConditionType: request.ConditionType, Spec: spec, WaitUntil: waitUntil, TimeoutLowered: lowered,
		MaxPerProject: settings.MaxParkedPerProject,
		Target: NewTarget{
			Provider: externalwait.ProviderGitHub, Host: toolkit.Source.Host(), APIPath: toolkit.Source.APIPath(),
			Repository: strings.ToLower(spec.Repository), SHA: sha,
			CredentialKey: credentialKey(run, toolkit, spec.Repository, source.CredentialReferenceID),
			NextPollAt:    now.Add(externalwait.Jittered(externalwait.NextInterval(0), s.draw())),
			ETags:         etags, LastState: &snapshot, CheckSeen: eval.Watched > 0, Budget: budget.Charge(now),
		},
	})
	if err != nil {
		return AdmitResult{}, "", err
	}
	if refusal != "" {
		return refused(refusal), spec.Repository, nil
	}
	return AdmitResult{Outcome: OutcomeAdmitted, WaitID: waitID}, spec.Repository, nil
}

// credentialKey keys a target by its credential (A1.4): the toolkit
// configuration for a token, the App and repository for a GitHub App, so
// Main never reads for one project with another project's credential. A
// governed run's target is its own.
func credentialKey(run RunContext, toolkit Toolkit, repository, referenceID string) string {
	key := "toolkit:" + run.ProjectID.String() + ":" + toolkit.ID.String()
	if toolkit.Source.Credential.IsApp() {
		key = "app:" + toolkit.Source.Host() + ":" + toolkit.Source.Credential.AppID() + ":" + strings.ToLower(repository)
	}
	if run.Governed {
		// The hourly rate share is the credential reference's, whatever run
		// uses it (externalwait.BudgetKey cuts the run off); the target is
		// the run's own.
		key = "reference:" + run.ProjectID.String() + ":" + referenceID
		key += ":run:" + run.ExecutionID
	}
	return key
}

func observe(budget externalwait.Budget, answer githubci.Answer) externalwait.Budget {
	if answer.Rate.Known {
		return budget.Observe(answer.Rate.Limit, answer.Rate.Remaining, answer.Rate.Reset)
	}
	return budget
}

// finishUnavailable answers an admission whose GitHub read failed for good:
// the result is unavailable with the reason, and the run goes on. A rate
// limit or a transient error is unavailable too: nothing is parked on a
// commit Main could not resolve.
func (s *Service) finishUnavailable(spec externalwait.Spec, toolkit Toolkit, err error, now time.Time) (AdmitResult, string, error) {
	reason := unavailableReason(err)
	return AdmitResult{Outcome: OutcomeFinished, Result: externalwait.BuildResult(externalwait.ResultInput{
		Status: externalwait.StatusUnavailable, Reason: reason, Repository: spec.Repository, PRNumber: spec.PRNumber,
		Ref: spec.Ref, LinkHost: externalwait.WebHost(toolkit.Source.Host()), Now: now,
	})}, spec.Repository, nil
}

func unavailableReason(err error) string {
	var refusal *githubci.HTTPError
	var limited *githubci.RateLimitError
	switch {
	case errors.Is(err, githubci.ErrEgressRefused):
		return externalwait.ReasonEgressRefused
	case errors.As(err, &refusal):
		return refusal.Reason
	case errors.As(err, &limited):
		return externalwait.ReasonRateLimited
	default:
		return externalwait.ReasonGitHubUnavailable
	}
}
