package runtimecomposition

// A run that waits for an external condition (ADR-0045 Amendment 1, issues
// 4120 and 4121): the AdmitExternalWait service, the poller job on Main's
// platform scheduler, and the condition_resume admitter. All of it lives in
// elitea-main: no internal hop, outbound calls only.

import (
	"context"
	"errors"
	"fmt"
	"net/url"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/conditionwait"
	configurationapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/configurations"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/safety"
	schedulingapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/scheduling"
	toolkitexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/toolkitexecution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/egress"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/githubci"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

// externalConditionPollRevision versions the poller job's schedule.
const externalConditionPollRevision = "external-condition-poll-r1"

// conditionWaitToolkits resolves a GitHub toolkit configuration for the
// run's owner, credential resolved (claim mode), as the Code workspace copy
// does.
type conditionWaitToolkits struct {
	reader   toolkitexecutionapp.CurrentMCPToolkitReader
	settings toolkitexecutionapp.CurrentToolkitSettingsResolver
}

func (t conditionWaitToolkits) Toolkit(ctx context.Context, projectID objectids.ProjectID, actorUserID objectids.UserID, toolkitID objectids.ToolkitID) (conditionwait.Toolkit, error) {
	if !projectID.Valid() || !actorUserID.Valid() || !toolkitID.Valid() {
		return conditionwait.Toolkit{}, conditionwait.ErrToolkitNotFound
	}
	actor := actorUserID
	toolkit, found, err := t.reader.GetCurrentMCPToolkit(ctx, projectID, actor, toolkitID)
	if err != nil {
		return conditionwait.Toolkit{}, err
	}
	if !found || toolkit.ID != toolkitID {
		return conditionwait.Toolkit{}, conditionwait.ErrToolkitNotFound
	}
	// A resolve failure is returned as it is: a vault or database blip is
	// transient (the poller backs off; the admission answers unavailable),
	// never "the toolkit is gone".
	references, err := t.settings.Resolve(ctx, configurationapp.CurrentToolkitSettingsRequest{ToolkitType: toolkit.Type,
		Settings: toolkit.Settings, ProjectID: projectID, UserID: actor, Mode: configurationapp.CurrentToolkitSettingsReferenceMode})
	if err != nil {
		return conditionwait.Toolkit{}, fmt.Errorf("resolve toolkit settings: %w", err)
	}
	resolved, err := t.settings.Resolve(ctx, configurationapp.CurrentToolkitSettingsRequest{ToolkitType: toolkit.Type,
		Settings: references, ProjectID: projectID, UserID: actor, Mode: configurationapp.CurrentToolkitSettingsClaimMode})
	if err != nil {
		return conditionwait.Toolkit{}, fmt.Errorf("resolve toolkit credential: %w", err)
	}
	out := conditionwait.Toolkit{ID: toolkitID, Type: toolkit.Type}
	if toolkit.Type != "github" {
		return out, nil
	}
	out.Source, err = githubci.SourceFromSettings(resolved)
	return out, err
}

// conditionWaitGitHub adapts the guarded client to the service's sessions.
type conditionWaitGitHub struct{ client *githubci.Client }

func (g conditionWaitGitHub) Open(ctx context.Context, projectID objectids.ProjectID, source githubci.Source, repository string) (conditionwait.Session, error) {
	session, err := g.client.Open(ctx, projectID, source, repository)
	if err != nil {
		return nil, err
	}
	return session, nil
}

func (g conditionWaitGitHub) OpenWithToken(ctx context.Context, projectID objectids.ProjectID, base *url.URL, repository, token string,
	expiresAt time.Time, revoke bool) (conditionwait.Session, error) {
	session, err := g.client.OpenWithToken(ctx, projectID, base, repository, token, expiresAt, revoke)
	if err != nil {
		return nil, err
	}
	return session, nil
}

func (g conditionWaitGitHub) RevokeToken(ctx context.Context, base *url.URL, token string, _ time.Time) {
	g.client.RevokeToken(ctx, base, token)
}

// conditionWaitSuspensions adapts the kill switch's gate; nil checks
// nothing (a deployment without the gate refuses no wait for it).
type conditionWaitSuspensions struct{ gate *safety.Gate }

func (s conditionWaitSuspensions) Check(ctx context.Context, subject safety.Subject) error {
	if s.gate == nil {
		return nil
	}
	return s.gate.Check(ctx, subject)
}

// externalWaitParts are the composed pieces.
type externalWaitParts struct {
	service  *conditionwait.Service
	admitter *agentexecutionapp.ConditionResumeAdmitter
	store    *repos.ExternalWaitRepository
	// runner is the poller job's own platform-scheduler runner. Like the
	// pipeline schedule runner, it does not ride the index scheduler: it
	// runs wherever waits are composed, whatever
	// ELITEA_RUNTIME_INDEX_SCHEDULING_ENABLED says.
	runner *schedulingapp.Runner
}

// composeExternalWaits builds the service, the resume admitter and the
// poller's runner. allowlist is ELITEA_EXTERNAL_CONDITION_EGRESS_ALLOWLIST
// (empty: the default, api.github.com and the toolkit's own GitHub
// Enterprise host).
func composeExternalWaits(pool *pgxpool.Pool, allowlist string, interrupts *repos.ExecutionInterruptRepository,
	continuer agentexecutionapp.ConditionResumeContinuer, reader toolkitexecutionapp.CurrentMCPToolkitReader,
	settings toolkitexecutionapp.CurrentToolkitSettingsResolver, gate *safety.Gate, logger *slog.Logger,
	schedulerInstanceID string, governed conditionwait.Governed) (*externalWaitParts, error) {
	if pool == nil || interrupts == nil || continuer == nil || reader == nil || settings == nil {
		return nil, nil
	}
	allowed, err := egress.ParseExternalConditionAllowlist(allowlist)
	if err != nil {
		return nil, err
	}
	client, err := githubci.NewClient(allowed)
	if err != nil {
		return nil, err
	}
	store, err := repos.NewExternalWaitRepository(pool, interrupts)
	if err != nil {
		return nil, err
	}
	chains := repos.NewRunChainsRepository(pool)
	store.SetChains(chains)
	// The poller first: a wait is admitted only where its poller runs.
	runner, err := externalConditionPollRunner(pool, schedulerInstanceID, logger)
	if err != nil {
		return nil, err
	}
	service, err := conditionwait.NewService(conditionwait.Config{
		Store: store, Poller: store, Actions: store, Toolkits: conditionWaitToolkits{reader: reader, settings: settings},
		GitHub: conditionWaitGitHub{client: client}, Governed: governed, Suspensions: conditionWaitSuspensions{gate: gate},
		Settings: platformconfig.ExternalWaitSettingsSource{Pool: pool}, Metrics: conditionwait.NewMetrics(nil),
		Logger: logger,
	})
	if err != nil {
		return nil, err
	}
	admitter, err := agentexecutionapp.NewConditionResumeAdmitter(store, continuer, chains, logger)
	if err != nil {
		return nil, err
	}
	service.SetResumes(admitter)
	if err := runner.Bind(&externalConditionPoll{service: service}); err != nil {
		return nil, err
	}
	return &externalWaitParts{service: service, admitter: admitter, store: store, runner: runner.runner}, nil
}

// externalConditionRunner builds the poller's runner before the service
// exists, then binds the service as the job's handler.
type externalConditionRunner struct {
	runner *schedulingapp.Runner
	poll   *externalConditionPoll
}

// Bind gives the job its service.
func (r *externalConditionRunner) Bind(poll *externalConditionPoll) error {
	if r == nil || r.poll == nil || poll == nil {
		return errors.New("external condition poller is not composed")
	}
	r.poll.service = poll.service
	return nil
}

// externalConditionPollRunner is the poller job on its own runner of Main's
// platform scheduler (the occurrence store, the cross-replica lease and the
// Schedules page controls), as the pipeline schedule job has.
func externalConditionPollRunner(pool *pgxpool.Pool, instanceID string, logger *slog.Logger) (*externalConditionRunner, error) {
	poll := &externalConditionPoll{}
	job, err := externalConditionPollJob(poll)
	if err != nil {
		return nil, err
	}
	config := schedulingapp.Config{
		InstanceID: externalConditionInstanceID(instanceID), LeaseDuration: 2 * time.Minute,
		MaxParallel: 1, PageSize: 1, MaxPagesPerTick: 2,
	}
	registry, err := schedulingapp.NewRegistry(config.LeaseDuration, job)
	if err != nil {
		return nil, err
	}
	occurrences, err := repos.NewScheduleOccurrenceRepository(pool)
	if err != nil {
		return nil, err
	}
	runner, err := schedulingapp.NewRunner(occurrences, registry, config, logger)
	if err != nil {
		return nil, err
	}
	controls, err := repos.NewPlatformRoutineControls(pool)
	if err != nil {
		return nil, err
	}
	runner.WithControls(controls)
	return &externalConditionRunner{runner: runner, poll: poll}, nil
}

// externalConditionInstanceID names this replica for the runner: the
// operator's scheduler name when set, else the host name (the pod in
// Kubernetes), projected onto the scheduler's identifier alphabet.
func externalConditionInstanceID(configured string) string {
	for _, raw := range []string{configured, hostName()} {
		var builder strings.Builder
		for index := 0; index < len(raw) && builder.Len() < 128; index++ {
			character := raw[index]
			if character >= 'A' && character <= 'Z' {
				character += 'a' - 'A'
			}
			switch {
			case (character >= 'a' && character <= 'z') || (character >= '0' && character <= '9'):
				builder.WriteByte(character)
			case (character == '.' || character == '_' || character == '-') && builder.Len() > 0:
				builder.WriteByte(character)
			}
		}
		if builder.Len() > 0 {
			return builder.String()
		}
	}
	return "elitea-main"
}

func hostName() string {
	name, err := os.Hostname()
	if err != nil {
		return ""
	}
	return name
}

// externalConditionPoll is the poller job's handler.
type externalConditionPoll struct {
	service *conditionwait.Service
}

var errExternalConditionPollInvalidOccurrence = errors.New("invalid external condition poll occurrence")

func (*externalConditionPoll) Name() string { return conditionwait.JobID }

func (p *externalConditionPoll) Execute(ctx context.Context, occurrence schedulingapp.Occurrence) (schedulingapp.Outcome, error) {
	if p == nil || p.service == nil || ctx == nil || occurrence.InvocationID == "" ||
		occurrence.JobID != conditionwait.JobID || occurrence.ScheduleRevision != externalConditionPollRevision ||
		occurrence.DueAt.IsZero() || occurrence.LeaseEpoch <= 0 || occurrence.ClaimFence == "" {
		return "", errExternalConditionPollInvalidOccurrence
	}
	if _, err := p.service.Pass(ctx); err != nil {
		return "", err
	}
	return schedulingapp.OutcomeLocalCompleted, nil
}

var _ schedulingapp.Handler = (*externalConditionPoll)(nil)

// externalConditionPollJob is the poller job with its handler.
func externalConditionPollJob(poll *externalConditionPoll) (schedulingapp.Job, error) {
	schedule, err := schedulingapp.ParseCron(conditionwait.JobCadence)
	if err != nil {
		return schedulingapp.Job{}, err
	}
	return schedulingapp.Job{
		ID: conditionwait.JobID, Revision: externalConditionPollRevision, Mode: schedulingapp.ModeLocalBounded,
		Schedule: schedule, Timeout: conditionwait.JobTimeout, Handler: poll,
		Description: conditionwait.JobDescription, Cadence: conditionwait.JobCadence, MinInterval: time.Minute,
	}, nil
}
