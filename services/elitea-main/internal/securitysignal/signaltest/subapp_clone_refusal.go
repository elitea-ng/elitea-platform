package signaltest

// The sub-application host's clone destination refusal in the no-content
// journey (ADR-0058 E3.5c, issue 2375). The host reports each refused clone
// over SecuritySignalService.Report with the labels
// refusalsignal.CloneRefusalLabels builds (shared with the host's runner);
// the journey builds them from clone requests whose host, userinfo, path
// and run id carry marker texts and stores them through
// Ingester.IngestReported, the path the report sink (reportsink.Input) takes
// after the report service validated them. The service itself cannot be
// built here (it imports the API layer, whose tests import this package);
// that the labels pass its grammar is the report package's own test
// (internal/transport/runtimegrpc/securitysignal, clone_refusal_test.go).
// The reports name no project: the journey's database has no project row,
// and a reported signal naming an unknown one is refused (the host's
// project attribution is its own test). Nothing but the reason, the engine,
// a plain host and a valid run id may reach a row.

import (
	"context"
	"net/url"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/egresslib/refusalsignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

func init() {
	Register(Producer{Name: "subapp-clone-refusal", Trigger: triggerSubappCloneRefusal})
}

func triggerSubappCloneRefusal(ctx context.Context, env Env) ([]string, error) {
	m := env.Markers
	// The hosts the runner reads from clone URLs whose userinfo, path and
	// query hold the markers (spi.HostOf keeps only the host), hosts and run
	// ids that are marker sentences, and a host that cannot be read. A bare
	// token spelled as a host name is a host, and is reported as one.
	planted := "https://oauth2:" + url.QueryEscape(m.SecretText()) + "@gitlab.example.com/" + url.PathEscape(m.PromptText())
	parsed, err := url.Parse(planted)
	if err != nil {
		return nil, err
	}
	refusals := []refusalsignal.CloneRefusal{
		{Engine: "DeepWiki", Host: parsed.Hostname(), ExecutionID: "exec-clone-1"},
		{Engine: "DeepWiki", Host: m.PromptText(), ExecutionID: m.SecretText()},
		{Engine: "DeepWiki", Host: "gitlab.example.com", ExecutionID: m.ToolResultText()},
		{Engine: "DeepWiki", Host: m.ToolResultText()},
		{Engine: "DeepWiki"},
	}
	at := time.Now().Add(-time.Minute).UTC()
	inputs := make([]securitysignal.Input, 0, len(refusals))
	ids := make([]string, 0, len(refusals))
	for _, r := range refusals {
		// reportsink.Input of a validated report: no project, no person.
		in := securitysignal.Input{
			EventID: uuid.NewString(), Time: at,
			Type: string(refusalsignal.HostRefused), Disposition: securitysignal.DispositionBlocked,
			Labels: refusalsignal.CloneRefusalLabels(r), Origin: securitysignal.OriginServer,
			Actor: securitysignal.InputActor{Type: "unknown"},
		}
		inputs = append(inputs, in)
		ids = append(ids, in.EventID)
	}
	if err := pgx.BeginFunc(ctx, env.DB, func(tx pgx.Tx) error {
		return env.Ingester.IngestReported(ctx, tx, inputs)
	}); err != nil {
		return nil, err
	}
	return ids, nil
}
