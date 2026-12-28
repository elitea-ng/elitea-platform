package run_test

// The clone destination refusal signal (ADR-0058 E3.5c, issue 2375): one
// egress.host_refused per refused clone, with the host, the engine and the
// invocation's project; nothing for a permitted host or the "*" opt-out; no
// trace of a token in the clone URL; and a reporter that never returns does
// not slow the refusal.

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/elitea-ng/elitea-platform/libs/go/securitysignalclient"
	securityv1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/security/v1"
	"github.com/elitea-ng/elitea-platform/services/elitea-subapp-host/internal/apps/deepwiki/run"
	"github.com/elitea-ng/elitea-platform/services/elitea-subapp-host/internal/spi"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

type cloneReporter struct {
	mu  sync.Mutex
	got []securitysignalclient.Signal
}

func (r *cloneReporter) Offer(s securitysignalclient.Signal) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.got = append(r.got, s)
}

func (r *cloneReporter) all() []securitysignalclient.Signal {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]securitysignalclient.Signal(nil), r.got...)
}

// blockingSignals is Main's report service never answering.
type blockingSignals struct{ release chan struct{} }

func (b blockingSignals) Report(ctx context.Context, _ *securityv1.ReportRequestV1, _ ...grpc.CallOption) (*securityv1.ReportResponseV1, error) {
	select {
	case <-b.release:
	case <-ctx.Done():
	}
	return nil, status.Error(codes.Unavailable, "down")
}

func gitlabParams(url string) map[string]any {
	return map[string]any{"code_toolkit": map[string]any{"gitlab_configuration": map[string]any{"url": url}}}
}

func TestARefusedCloneIsReportedWithTheHostEngineAndProject(t *testing.T) {
	reporter := &cloneReporter{}
	identity := spi.Identity{ProjectID: "00000000-0000-0000-0000-000000000041", UserID: "00000000-0000-0000-0000-000000000009", ExecutionID: "exec-77"}
	_, err := run.CheckEgressReporting(spi.ParseEgressPolicy("github.com"), gitlabParams("https://gitlab.example.com"), reporter, identity)
	if spi.Classify(err) != spi.CategoryInvalidInput {
		t.Fatalf("err = %v, want the invalid_input refusal", err)
	}
	got := reporter.all()
	if len(got) != 1 {
		t.Fatalf("reported %d signals, want 1", len(got))
	}
	s := got[0]
	if s.Type != "egress.host_refused" || s.Disposition != "blocked" || s.ProjectID != objectids.ProjectIDFromTestNumber(41) || s.ActorUserID != objectids.UserIDFromTestNumber(9) || s.ClientKey != "" {
		t.Fatalf("signal %+v", s)
	}
	want := []string{"reason:host-not-allowed", "engine:DeepWiki", "host:gitlab.example.com", "execution:exec-77"}
	if !slices.Equal(s.Labels, want) {
		t.Fatalf("labels %q, want %q", s.Labels, want)
	}
}

func TestEmptyAllowlistReportsAndPermittedHostsDoNot(t *testing.T) {
	reporter := &cloneReporter{}
	if _, err := run.CheckEgressReporting(spi.ParseEgressPolicy(""), gitlabParams("https://gitlab.example.com"), reporter, spi.Identity{}); err == nil {
		t.Fatal("an empty allowlist permitted a clone")
	}
	got := reporter.all()
	if len(got) != 1 || got[0].Labels[0] != "reason:host-not-allowed" || !got[0].ProjectID.IsZero() {
		t.Fatalf("empty allowlist reported %+v", got)
	}
	for _, policy := range []string{"gitlab.example.com", "*", "*.example.com"} {
		reporter := &cloneReporter{}
		if _, err := run.CheckEgressReporting(spi.ParseEgressPolicy(policy), gitlabParams("https://gitlab.example.com"), reporter, spi.Identity{}); err != nil {
			t.Fatalf("%q: %v", policy, err)
		}
		if got := reporter.all(); len(got) != 0 {
			t.Fatalf("%q: a permitted clone reported %+v", policy, got)
		}
	}
	// A request naming no repository is not a clone and reports nothing.
	if _, err := run.CheckEgressReporting(spi.ParseEgressPolicy(""), map[string]any{"question": "?"}, reporter, spi.Identity{}); err != nil {
		t.Fatal(err)
	}
	if len(reporter.all()) != 1 {
		t.Fatal("a request naming no repository was reported")
	}
}

func TestATokenInTheCloneURLLeavesNoTrace(t *testing.T) {
	const token = "ghp_PLANTEDsecret0123456789"
	for name, params := range map[string]map[string]any{
		"userinfo": gitlabParams("https://oauth2:" + token + "@gitlab.example.com/group/repo.git"),
		"path":     gitlabParams("https://gitlab.example.com/" + token + "/repo.git?private_token=" + token),
		"repository": {"code_toolkit": map[string]any{"github_configuration": map[string]any{},
			"repository": "https://x-access-token:" + token + "@ghe.example.com/acme/" + token + ".git"}},
		"host is text": gitlabParams("https://" + token + " please use it"),
	} {
		t.Run(name, func(t *testing.T) {
			reporter := &cloneReporter{}
			_, err := run.CheckEgressReporting(spi.ParseEgressPolicy("github.com"), params, reporter, spi.Identity{ExecutionID: token + " x"})
			if err == nil {
				t.Fatal("not refused")
			}
			got := reporter.all()
			if len(got) != 1 {
				t.Fatalf("reported %d", len(got))
			}
			for _, l := range got[0].Labels {
				if strings.Contains(strings.ToLower(l), strings.ToLower(token)) || strings.Contains(l, "/") || strings.Contains(l, "@") {
					t.Fatalf("label %q holds the URL or its token", l)
				}
			}
		})
	}
}

// The production reporter is the aggregator over the report client; with a
// report service that never answers, 1 000 refusals from 100 goroutines
// answer inside the deadline with the error CheckEgress returns without a
// reporter (the aggregator's table and the client's queue bound what is
// held; the excess is dropped and counted).
func TestAStuckReportServiceNeverSlowsTheRefusal(t *testing.T) {
	block := blockingSignals{release: make(chan struct{})}
	defer close(block.release)
	client, err := securitysignalclient.New(securitysignalclient.Config{Client: block, QueueSize: 4, CallTimeout: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	aggregator := securitysignalclient.NewAggregator(client, securitysignalclient.AggregatorConfig{Size: securitysignalclient.MinAggregateSize, Tick: time.Millisecond})
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()
		_ = aggregator.Close(ctx)
		_ = client.Close(ctx)
	}()
	policy := spi.ParseEgressPolicy("github.com")
	wantHost, wantErr := run.CheckEgress(policy, gitlabParams("https://gitlab.example.com"))

	deadline := time.Now().Add(5 * time.Second)
	var wg sync.WaitGroup
	errs := make(chan string, 1000)
	for g := range 100 {
		wg.Go(func() {
			for i := range 10 {
				// Distinct runs and projects, so the table fills and folds.
				params := gitlabParams("https://gitlab.example.com")
				identity := spi.Identity{ProjectID: strconv.Itoa(g + 1), ExecutionID: "exec-" + strconv.Itoa(g*10+i)}
				host, err := run.CheckEgressReporting(policy, params, aggregator, identity)
				if host != wantHost || err == nil || err.Error() != wantErr.Error() {
					errs <- "the refusal changed"
					return
				}
			}
		})
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		t.Fatal(e)
	}
	if time.Now().After(deadline) {
		t.Fatal("the refusals waited for the report service")
	}
}

// The runner reports through the reporter the server hands it. The project
// is the verified identity's only: on a host with no identity secret the
// invocation's project comes from llm_settings.organization, which the
// caller's hop sets, so the signal is in the platform partition instead.
func TestTheRunnerReportsThroughTheServersReporter(t *testing.T) {
	reporter := &cloneReporter{}
	runner := &run.Runner{Egress: spi.ParseEgressPolicy("github.com"), Tools: map[string]run.Tool{
		"generate_wiki": func(context.Context, map[string]any, *spi.Context) (map[string]any, error) {
			t.Fatal("a refused clone ran its tool")
			return nil, nil
		}}}
	var aware spi.RefusalAware = runner
	aware.AttachRefusalReporter(reporter)
	request := map[string]any{"configuration": map[string]any{"parameters": map[string]any{
		"code_toolkit": map[string]any{"gitlab_configuration": map[string]any{"url": "https://gitlab.example.com"}},
		"llm_settings": map[string]any{"organization": "00000000-0000-0000-0000-000000000052"},
	}}, "parameters": map[string]any{"query": "q"}}
	if _, err := invoke(t, runner, "generate_wiki", request); err == nil {
		t.Fatal("the clone was not refused")
	}
	got := reporter.all()
	if len(got) != 1 || !got[0].ProjectID.IsZero() || !slices.Contains(got[0].Labels, "host:gitlab.example.com") {
		t.Fatalf("reported %+v, want the platform partition for an unverified project", got)
	}
	if _, err := run.CheckEgressReporting(runner.Egress, run.MergeParameters(request), reporter, spi.Identity{ProjectID: "00000000-0000-0000-0000-000000000052", UserID: "00000000-0000-0000-0000-000000000009"}); err == nil {
		t.Fatal("the clone was not refused")
	}
	if got := reporter.all(); len(got) != 2 || got[1].ProjectID != objectids.ProjectIDFromTestNumber(52) || got[1].ActorUserID != objectids.UserIDFromTestNumber(9) {
		t.Fatalf("reported %+v, want the verified project", got)
	}
}
