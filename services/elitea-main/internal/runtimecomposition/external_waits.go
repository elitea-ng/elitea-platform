package runtimecomposition

// A run that waits for an external condition (ADR-0045 Amendment 1, issues
// 4120 and 4121): the AdmitExternalWait service, the poller job on Main's
// platform scheduler, and the condition_resume admitter. All of it lives in
// elitea-main: no internal hop, outbound calls only.

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/conditionwait"
	configurationapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/configurations"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/safety"
	schedulingapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/scheduling"
	toolkitexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/toolkitexecution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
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

func (t conditionWaitToolkits) Toolkit(ctx context.Context, projectID, actorUserID, toolkitID int64) (conditionwait.Toolkit, error) {
	if projectID <= 0 || projectID > 1<<31-1 || actorUserID <= 0 || actorUserID > 1<<31-1 || toolkitID <= 0 ||
		toolkitID > 1<<31-1 {
		return conditionwait.Toolkit{}, conditionwait.ErrToolkitNotFound
	}
	project, actor := int32(projectID), int32(actorUserID)
	toolkit, found, err := t.reader.GetCurrentMCPToolkit(ctx, project, actor, int32(toolkitID))
	if err != nil {
		return conditionwait.Toolkit{}, err
	}
	if !found || int64(toolkit.ID) != toolkitID {
		return conditionwait.Toolkit{}, conditionwait.ErrToolkitNotFound
	}
	references, err := t.settings.Resolve(ctx, configurationapp.CurrentToolkitSettingsRequest{ToolkitType: toolkit.Type,
		Settings: toolkit.Settings, ProjectID: project, UserID: actor, Mode: configurationapp.CurrentToolkitSettingsReferenceMode})
	if err != nil {
		return conditionwait.Toolkit{}, conditionwait.ErrToolkitNotFound
	}
	resolved, err := t.settings.Resolve(ctx, configurationapp.CurrentToolkitSettingsRequest{ToolkitType: toolkit.Type,
		Settings: references, ProjectID: project, UserID: actor, Mode: configurationapp.CurrentToolkitSettingsClaimMode})
	if err != nil {
		return conditionwait.Toolkit{}, conditionwait.ErrToolkitNotFound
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

func (g conditionWaitGitHub) Open(ctx context.Context, projectID int64, source githubci.Source, repository string) (conditionwait.Session, error) {
	session, err := g.client.Open(ctx, projectID, source, repository)
	if err != nil {
		return nil, err
	}
	return session, nil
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
}

// composeExternalWaits builds the service and the resume admitter. Without
// the Code workspace's host allowlist the deployment admits no wait: the
// content route stays Unimplemented, and the tool says so.
func composeExternalWaits(pool *pgxpool.Pool, workspace *CodeWorkspaceConfig, interrupts *repos.ExecutionInterruptRepository,
	continuer agentexecutionapp.ConditionResumeContinuer, reader toolkitexecutionapp.CurrentMCPToolkitReader,
	settings toolkitexecutionapp.CurrentToolkitSettingsResolver, gate *safety.Gate, logger *slog.Logger) (*externalWaitParts, error) {
	if pool == nil || workspace == nil || interrupts == nil || continuer == nil || reader == nil || settings == nil {
		return nil, nil
	}
	allowed, err := workspace.egressPolicy()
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
	service, err := conditionwait.NewService(conditionwait.Config{
		Store: store, Toolkits: conditionWaitToolkits{reader: reader, settings: settings},
		GitHub: conditionWaitGitHub{client: client}, Suspensions: conditionWaitSuspensions{gate: gate},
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
	return &externalWaitParts{service: service, admitter: admitter, store: store}, nil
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

// externalConditionPollJob is the job, or false without the service.
func externalConditionPollJob(service *conditionwait.Service) (schedulingapp.Job, bool, error) {
	if service == nil {
		return schedulingapp.Job{}, false, nil
	}
	schedule, err := schedulingapp.ParseCron(conditionwait.JobCadence)
	if err != nil {
		return schedulingapp.Job{}, false, err
	}
	return schedulingapp.Job{
		ID: conditionwait.JobID, Revision: externalConditionPollRevision, Mode: schedulingapp.ModeLocalBounded,
		Schedule: schedule, Timeout: conditionwait.JobTimeout, Handler: &externalConditionPoll{service: service},
		Description: conditionwait.JobDescription, Cadence: conditionwait.JobCadence, MinInterval: time.Minute,
	}, true, nil
}
