package signaltest

// The sub-application host's clone destination refusal in the no-content
// journey (ADR-0058 E3.5c, issue 2375). The host reports each refused clone
// over SecuritySignalService.Report with the labels
// refusalsignal.CloneRefusalLabels builds (shared with the host's runner);
// the journey builds them from clone requests whose host, userinfo, path
// and run id carry marker texts, sends them through Main's real report
// service as the host's callback identity, and stores them through the
// production sink. The reports name no project: the journey's database has
// no project row, and the report service refuses an unknown one (the host's
// project attribution is its own test, repoconfig_signal_test.go). Nothing
// but the reason, the engine, a plain host and a
// valid run id may reach a row.

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"net/url"
	"time"

	"github.com/google/uuid"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/peer"

	"github.com/elitea-ng/elitea-platform/libs/go/egresslib/refusalsignal"
	securityv1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/security/v1"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/reportsink"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/transport/grpcauth"
	report "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/transport/runtimegrpc/securitysignal"
)

func init() {
	Register(Producer{Name: "subapp-clone-refusal", Trigger: triggerSubappCloneRefusal})
}

// subappCaller is the certificate identity the journey reports as.
const subappCaller = "elitea-subapp-callback"

func triggerSubappCloneRefusal(ctx context.Context, env Env) ([]string, error) {
	m := env.Markers
	sink, err := reportsink.New(env.Ingester, env.DB)
	if err != nil {
		return nil, err
	}
	clients, err := grpcauth.NewAllowlist([]string{"dns:" + subappCaller})
	if err != nil {
		return nil, err
	}
	server, err := report.NewServer(report.Config{Ingester: sink, Clients: clients})
	if err != nil {
		return nil, err
	}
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
	now := time.Now().Add(-time.Minute).UnixMilli()
	request := &securityv1.ReportRequestV1{}
	ids := make([]string, 0, len(refusals))
	for _, r := range refusals {
		id := uuid.NewString()
		ids = append(ids, id)
		request.Signals = append(request.Signals, &securityv1.ReportedSignalV1{
			EventId: id, Type: string(refusalsignal.HostRefused), Disposition: "blocked",
			OccurredAtUnixMs: now, Labels: refusalsignal.CloneRefusalLabels(r),
		})
	}
	callerCtx := peer.NewContext(ctx, &peer.Peer{AuthInfo: credentials.TLSInfo{
		State: tls.ConnectionState{VerifiedChains: [][]*x509.Certificate{{{DNSNames: []string{subappCaller}}}}},
	}})
	if _, err := server.Report(callerCtx, request); err != nil {
		return nil, fmt.Errorf("report the clone refusals: %w", err)
	}
	return ids, nil
}
