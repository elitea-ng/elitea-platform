package conditionwait

import (
	"context"
	"errors"
	"strconv"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/safety"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/externalwait"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/githubci"
)

// The poller job (A1.4): runs.external_condition.poll.v1 on Main's platform
// scheduler, mode local_bounded, every minute.
const (
	JobID          = "runs.external_condition.poll.v1"
	JobCadence     = "* * * * *"
	JobTimeout     = 50 * time.Second
	JobDescription = "Polls GitHub, outbound only, for runs that wait for CI, and continues them when CI finishes, times out or the pull request moves (ADR-0045 Amendment 1)."
	// TargetsPerPass bounds one pass; the rest stay due for the next.
	TargetsPerPass = 32
	// TimeoutsPerPass bounds the deadline sweep of one pass.
	TimeoutsPerPass = 64
	// TargetLease keeps a claimed target from a second replica's pass.
	TargetLease = 2 * time.Minute
)

// PassResult counts one pass.
type PassResult struct {
	Polled  int
	Decided int
	Delayed int
}

// Pass runs one poller pass: the deadline and safety sweep, then one poll
// per due target.
func (s *Service) Pass(ctx context.Context) (PassResult, error) {
	var result PassResult
	now := s.now()
	// A sweep failure never stops the polls: each phase runs on its own.
	timedOut, err := s.store.Sweep(ctx, now, TimeoutsPerPass)
	if err != nil {
		if ctx.Err() != nil {
			return result, ctx.Err()
		}
		s.logger.WarnContext(ctx, "external wait sweep deferred", "reason", "unavailable")
	}
	// Decided waits are admitted even when the pass is cut short.
	defer func() {
		if result.Decided > 0 && s.resumes != nil {
			s.resumes.Kick()
		}
	}()
	for _, wait := range timedOut {
		if ctx.Err() != nil {
			return result, ctx.Err()
		}
		if s.timeOut(ctx, wait, now) {
			result.Decided++
		}
	}
	targets, err := s.store.ClaimTargets(ctx, now, TargetsPerPass, TargetLease)
	if err != nil {
		return result, err
	}
	s.metrics.targets(ctx, len(targets))
	for index, target := range targets {
		if ctx.Err() != nil || passOutOfTime(ctx) {
			// Give the rest back now instead of holding their lease for
			// minutes: they stay due for the next pass.
			s.release(context.WithoutCancel(ctx), targets[index:], now)
			return result, ctx.Err()
		}
		// Fresh per target: another target of the same credential may have
		// polled or been rate limited earlier in this pass.
		if budget, err := s.store.ReadBudget(ctx, target.CredentialKey); err == nil {
			target.Budget = budget
		}
		decided, polled, delayed, err := s.pollTarget(ctx, target)
		if err != nil {
			s.logger.WarnContext(ctx, "external condition poll failed", "reason", "unavailable")
			continue
		}
		result.Decided += decided
		if polled {
			result.Polled++
		}
		if delayed {
			result.Delayed++
		}
	}
	return result, nil
}

// passReserve is the time a pass keeps before its deadline: one target's
// poll (a mint, a pull request, five pages and a status) fits in it.
const passReserve = 20 * time.Second

// passOutOfTime reports a pass too close to its job timeout to poll one
// more target.
func passOutOfTime(ctx context.Context) bool {
	deadline, ok := ctx.Deadline()
	return ok && time.Until(deadline) < passReserve
}

// release gives claimed targets back unpolled, due at once.
func (s *Service) release(ctx context.Context, targets []Target, now time.Time) {
	for _, target := range targets {
		if err := s.store.RecordPoll(ctx, PollRecord{TargetID: target.ID, NextPollAt: now, ETags: target.ETags,
			ErrorKind: target.ErrorKind, ErrorStreak: target.ErrorStreak,
			TransientStreak: target.TransientStreak}); err != nil {
			s.logger.WarnContext(ctx, "external condition target release deferred", "reason", "unavailable")
		}
	}
}

// timeOut decides a wait past its deadline with the last state seen, or
// cancels it when the chain's deadline came first.
func (s *Service) timeOut(ctx context.Context, wait TimedOut, now time.Time) bool {
	if wait.ChainDeadline {
		if err := s.store.Cancel(ctx, wait.Wait.WaitID, externalwait.EndChainDeadline); err != nil {
			s.logger.WarnContext(ctx, "external wait chain deadline close deferred", "reason", "unavailable")
			return false
		}
		if wait.ChainRoot != "" {
			if err := s.store.EndChainAtDeadline(ctx, wait.ChainRoot); err != nil {
				s.logger.WarnContext(ctx, "external wait chain end deferred", "reason", "unavailable")
			}
		}
		return false
	}
	var eval *externalwait.Evaluation
	if wait.LastState != nil {
		evaluated := externalwait.Evaluate(*wait.LastState, wait.Wait.Spec.WatchedNames())
		eval = &evaluated
	}
	result := s.result(wait.Wait, externalwait.StatusTimedOut, "", wait.Repository, wait.SHA, "", wait.Host, eval,
		wait.LastPolled, now)
	decided, err := s.store.Decide(ctx, Decision{WaitID: wait.Wait.WaitID, Result: result,
		Status: externalwait.StatusTimedOut, ResumedBy: externalwait.ResumedByTimeout, Summary: summary(eval)})
	if err != nil {
		s.logger.WarnContext(ctx, "external wait timeout deferred", "reason", "unavailable")
		return false
	}
	if decided {
		s.metrics.decided(ctx, externalwait.StatusTimedOut)
	}
	return decided
}

func summary(eval *externalwait.Evaluation) []byte {
	if eval == nil {
		return nil
	}
	return externalwait.Summary(*eval)
}

func (s *Service) result(wait TargetWait, status, reason, repository, sha, newSHA, host string,
	eval *externalwait.Evaluation, lastChecked, now time.Time) []byte {
	loweredTo := 0
	if wait.TimeoutLowered {
		loweredTo = int(wait.WaitUntil.Sub(wait.CreatedAt).Round(time.Minute) / time.Minute)
	}
	return externalwait.BuildResult(externalwait.ResultInput{
		Status: status, Reason: reason, Repository: wait.Spec.Repository, PRNumber: wait.Spec.PRNumber,
		Ref: wait.Spec.Ref, SHA: sha, NewSHA: newSHA, Evaluation: eval, LinkHost: externalwait.WebHost(host),
		TimeoutLoweredTo: loweredTo, AdmittedAt: wait.CreatedAt, LastCheckedAt: lastChecked, Now: now,
	})
}

// pollTarget polls one target and decides its waits.
func (s *Service) pollTarget(ctx context.Context, target Target) (decided int, polled, delayed bool, err error) {
	now := s.now()
	record := PollRecord{TargetID: target.ID, CredentialKey: target.CredentialKey, ETags: target.ETags,
		LastState: target.LastState, ErrorKind: target.ErrorKind, ErrorStreak: target.ErrorStreak,
		TransientStreak: target.TransientStreak, Budget: target.Budget, Summaries: map[string][]byte{},
		CheckSeen: !target.FirstCheckSeenAt.IsZero()}
	// A1.6: a covered wait ends for good, and no outbound call is made for
	// it.
	open := make([]TargetWait, 0, len(target.Waits))
	for _, wait := range target.Waits {
		if s.covered(ctx, wait) {
			if err := s.store.Cancel(ctx, wait.WaitID, externalwait.EndSuspended); err != nil {
				return decided, false, false, err
			}
			continue
		}
		open = append(open, wait)
	}
	if len(open) == 0 {
		record.NextPollAt = now.Add(externalwait.SteadyInterval)
		return decided, false, false, s.store.RecordPoll(ctx, record)
	}
	if retry, held := s.heldBack(target, now); held {
		// A rate limit only delays a wait (A1.4).
		record.NextPollAt = retry.Add(time.Duration(s.draw() * float64(30*time.Second)))
		s.metrics.rateDelay(ctx)
		return decided, false, true, s.store.RecordPoll(ctx, record)
	}
	var session Session
	if target.Governed {
		var done bool
		session, done, err = s.openGovernedPoll(ctx, target, open[0])
		if done {
			return s.governedDefinite(ctx, target, open, record, err, now)
		}
	} else {
		var toolkit Toolkit
		toolkit, err = s.toolkits.Toolkit(ctx, target.ProjectID, open[0].ActorUserID, target.ToolkitID)
		switch {
		case errors.Is(err, ErrToolkitNotFound), errors.Is(err, githubci.ErrInvalid):
			// The toolkit is gone or no longer a GitHub toolkit.
			return s.definite(ctx, target, open, record, externalwait.ReasonNotFound, now)
		case errors.Is(err, githubci.ErrCredentialUnsupported):
			return s.definite(ctx, target, open, record, externalwait.ReasonLacksPermission, now)
		case err != nil:
			// A settings or secret store blip: back off and keep waiting.
			return s.failed(ctx, target, open, record, githubci.ErrTransient, now)
		}
		session, err = s.github.Open(ctx, target.ProjectID, toolkit.Source, target.Repository)
	}
	if err != nil {
		return s.failed(ctx, target, open, record, err, now)
	}
	defer session.Close()
	record.Polled = true
	if !target.Manual {
		record.Budget, record.Charged = record.Budget.Charge(now), 1
	}
	// The pull request waits: a moved head resumes superseded (A1.3).
	heads := map[int64]githubci.PullHead{}
	for _, wait := range open {
		if wait.Spec.PRNumber <= 0 {
			continue
		}
		if _, read := heads[wait.Spec.PRNumber]; read {
			continue
		}
		key := "pull_" + strconv.FormatInt(wait.Spec.PRNumber, 10)
		head, answer, err := session.PullRequest(ctx, wait.Spec.PRNumber, target.ETags[key])
		record.Budget = observe(record.Budget, answer)
		if err != nil {
			return s.failed(ctx, target, open, record, err, now)
		}
		if record.ETags == nil {
			record.ETags = githubci.ETags{}
		}
		record.ETags[key] = answer.ETag
		if answer.NotModified {
			head = githubci.PullHead{SHA: target.SHA}
		}
		heads[wait.Spec.PRNumber] = head
	}
	snapshot, etags, answer, err := session.Snapshot(ctx, target.SHA, target.ETags, target.LastState)
	record.Budget = observe(record.Budget, answer)
	if err != nil {
		return s.failed(ctx, target, open, record, err, now)
	}
	s.metrics.poll(ctx, "ok", answer.NotModified)
	for key, value := range etags {
		if record.ETags == nil {
			record.ETags = githubci.ETags{}
		}
		record.ETags[key] = value
	}
	record.LastState, record.ErrorKind, record.ErrorStreak, record.TransientStreak = &snapshot, "", 0, 0
	for _, wait := range open {
		eval := externalwait.Evaluate(snapshot, wait.Spec.WatchedNames())
		if eval.Watched > 0 {
			record.CheckSeen = true
		}
		status, newSHA := "", ""
		switch head, isPR := heads[wait.Spec.PRNumber]; {
		case isPR && wait.Spec.PRNumber > 0 && head.SHA != "" && head.SHA != target.SHA:
			status, newSHA = externalwait.StatusSuperseded, head.SHA
		case eval.Done:
			status = externalwait.StatusCompleted
		case eval.Watched == 0 && now.Sub(wait.CreatedAt) >= externalwait.NoChecksAfter:
			status = externalwait.StatusNoChecks
		}
		if status == "" {
			record.Summaries[wait.WaitID] = externalwait.Summary(eval)
			continue
		}
		result := s.result(wait, status, "", target.Repository, target.SHA, newSHA, target.Host, &eval, now, now)
		ok, err := s.store.Decide(ctx, Decision{WaitID: wait.WaitID, Result: result, Status: status,
			ResumedBy: externalwait.ResumedByCondition, Summary: externalwait.Summary(eval)})
		if err != nil {
			return decided, true, false, err
		}
		if ok {
			decided++
			s.metrics.decided(ctx, status)
		}
	}
	record.NextPollAt = now.Add(externalwait.Jittered(externalwait.NextInterval(target.PollCount), s.draw()))
	return decided, true, false, s.store.RecordPoll(ctx, record)
}

// heldBack reports a poll the credential's budget does not allow now, and
// when to try again. A person's Check now is held only by a block (a rate
// limit GitHub announced), not by the poller's 10% share or its reserve.
func (s *Service) heldBack(target Target, now time.Time) (time.Time, bool) {
	if target.Manual {
		blocked, until := target.Budget.Blocked(now)
		return until, blocked
	}
	ok, retry := target.Budget.Admit(now)
	return retry, !ok
}

// covered reports a wait a suspension covers (A1.6).
func (s *Service) covered(ctx context.Context, wait TargetWait) bool {
	if s.suspensions == nil {
		return false
	}
	err := s.suspensions.Check(ctx, safety.Subject{ProjectID: wait.ProjectID, ApplicationID: wait.ApplicationID,
		ToolkitType: externalwait.ToolkitTypeGitHub})
	return errors.Is(err, safety.ErrExecutionSuspended)
}

// failed classifies a poll error (A1.4): a rate limit waits for its time, a
// network error or 5xx backs off to at most 15 minutes, the same 401, 403
// or 404 three times in a row resumes unavailable, and a refused host
// resumes unavailable at once.
func (s *Service) failed(ctx context.Context, target Target, open []TargetWait, record PollRecord, err error,
	now time.Time) (int, bool, bool, error) {
	var limited *githubci.RateLimitError
	var refusal *githubci.HTTPError
	switch {
	case errors.As(err, &limited):
		until := limited.Until.Add(externalwait.Jittered(30*time.Second, s.draw()))
		record.Budget = record.Budget.Block(until)
		record.NextPollAt = until
		s.metrics.rateDelay(ctx)
		s.metrics.poll(ctx, "rate_limited", false)
		return 0, true, true, s.store.RecordPoll(ctx, record)
	case errors.Is(err, githubci.ErrEgressRefused):
		s.metrics.poll(ctx, "egress_refused", false)
		return s.definite(ctx, target, open, record, externalwait.ReasonEgressRefused, now)
	case errors.As(err, &refusal):
		s.metrics.poll(ctx, refusal.Reason, false)
		if record.ErrorKind == refusal.Reason {
			record.ErrorStreak++
		} else {
			record.ErrorKind, record.ErrorStreak = refusal.Reason, 1
		}
		if record.ErrorStreak >= externalwait.ErrorStreakLimit {
			return s.definite(ctx, target, open, record, refusal.Reason, now)
		}
		record.NextPollAt = now.Add(externalwait.Jittered(externalwait.NextInterval(target.PollCount), s.draw()))
		return 0, true, false, s.store.RecordPoll(ctx, record)
	default:
		s.metrics.poll(ctx, "transient", false)
		record.TransientStreak++
		record.NextPollAt = now.Add(externalwait.CapTransient(
			externalwait.Jittered(externalwait.TransientInterval(record.TransientStreak), s.draw())))
		return 0, true, false, s.store.RecordPoll(ctx, record)
	}
}

// definite resumes every open wait of the target with unavailable and the
// reason.
func (s *Service) definite(ctx context.Context, target Target, open []TargetWait, record PollRecord, reason string,
	now time.Time) (int, bool, bool, error) {
	decided := 0
	var eval *externalwait.Evaluation
	for _, wait := range open {
		if target.LastState != nil {
			evaluated := externalwait.Evaluate(*target.LastState, wait.Spec.WatchedNames())
			eval = &evaluated
		}
		result := s.result(wait, externalwait.StatusUnavailable, reason, target.Repository, target.SHA, "",
			target.Host, eval, target.LastPolledAt, now)
		ok, err := s.store.Decide(ctx, Decision{WaitID: wait.WaitID, Result: result,
			Status: externalwait.StatusUnavailable, ResumedBy: externalwait.ResumedByCondition, Summary: summary(eval)})
		if err != nil {
			return decided, true, false, err
		}
		if ok {
			decided++
			s.metrics.decided(ctx, externalwait.StatusUnavailable)
		}
	}
	record.NextPollAt = now.Add(externalwait.SteadyInterval)
	return decided, true, false, s.store.RecordPoll(ctx, record)
}

// openGovernedPoll makes one governed poll's credential-use decision and
// opens the session with the token it released (A1.6). done is true for an
// answer that ends the wait: the err then says why (a refusal, a repository
// the toolkit no longer allows, a toolkit that is gone). Any other error is
// returned with done false: the poll is tried again.
func (s *Service) openGovernedPoll(ctx context.Context, target Target, wait TargetWait) (Session, bool, error) {
	if s.governed == nil {
		return nil, true, ErrCredentialUseRefused
	}
	source, err := s.governed.Source(ctx, wait.ExecutionID, target.ProjectID, wait.ActorUserID, target.ToolkitID)
	switch {
	case errors.Is(err, ErrToolkitNotFound):
		return nil, true, ErrToolkitNotFound
	case err != nil:
		return nil, false, githubci.ErrTransient
	case source.ToolkitType != externalwait.ToolkitTypeGitHub || !governedRepositoryAllowed(source, target.Repository):
		// The toolkit's saved repository or allowed targets changed since the
		// wait began: the credential is not used on another repository.
		return nil, true, errRepositoryNotAllowed
	}
	session, err := s.openGoverned(ctx, GovernedPoll{ExecutionID: wait.ExecutionID, Generation: wait.Generation,
		ProjectID: target.ProjectID, ToolkitID: target.ToolkitID, ProviderType: source.ProviderType,
		Repository: target.Repository, WaitID: wait.WaitID}, source)
	if errors.Is(err, ErrCredentialUseRefused) || errors.Is(err, ErrToolkitNotFound) {
		return nil, true, err
	}
	return session, false, err
}

var errRepositoryNotAllowed = errors.New("repository not allowed")

// governedDefinite resumes the wait of a governed poll that ended it.
func (s *Service) governedDefinite(ctx context.Context, target Target, open []TargetWait, record PollRecord, err error,
	now time.Time) (int, bool, bool, error) {
	reason := externalwait.ReasonCredentialUseRefused
	switch {
	case errors.Is(err, ErrToolkitNotFound):
		reason = externalwait.ReasonNotFound
	case errors.Is(err, errRepositoryNotAllowed):
		reason = externalwait.RefusalRepositoryNotAllowed
	}
	s.metrics.poll(ctx, reason, false)
	return s.definite(ctx, target, open, record, reason, now)
}
