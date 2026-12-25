package upgrade

import (
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// The job's own Job has no label here (as if a chart forgot it) and the KEDA
// operator is named in the exempt list: neither is stopped or counted, and the
// operator's pods are not writers.
func TestKubeLeavesTheOwnJobAndTheNamedDeploymentsAlone(t *testing.T) {
	f, srv, tok := newFakeAPI(t)
	f.release()
	f.jobs["upgrade"] = &fJob{labels: inst("rel")}
	f.deployments["keda-operator"] = &fDeploy{labels: inst("rel", LabelName, "keda-operator"), replicas: 1}
	f.pods["keda-operator-a"] = &fPod{labels: inst("rel", LabelName, "keda-operator"), owner: "keda-operator-5d9f8c", kind: "ReplicaSet", phase: "Running"}
	cfg := f.cfg(srv, tok)
	cfg.Exempt = []string{"keda-operator"}
	fe, _ := NewKubeFence(cfg)
	fe = fastFence(fe)
	env := fenceEnv(t, newMemLedger())
	ctx := tctx(t)

	require.NoError(t, fe.Record(ctx, env))
	saved, err := env.Ledger.Saved(ctx, ScopeRun, KindWriter)
	require.NoError(t, err)
	require.NotContains(t, saved, "job/upgrade", "the upgrade must never stop itself")
	require.NotContains(t, saved, "deployment/keda-operator")

	require.NoError(t, fe.Stop(ctx, env, WaveOne))
	require.NoError(t, fe.Stop(ctx, env, WaveTwo))
	require.NoError(t, fe.Prove(ctx, env), "the operator's pod and the upgrade's own Job are not writers")
	f.mu.Lock()
	defer f.mu.Unlock()
	require.Contains(t, f.jobs, "upgrade", "the Job of the upgrade was deleted by its own fence")
	require.Equal(t, 1, f.deployments["keda-operator"].replicas)
}

// The chart and this package agree on the names. Each side has its own tests
// with a fake of the other, so this one reads the chart template itself.
func TestChartUsesTheNamesTheFenceReads(t *testing.T) {
	root := filepath.Join("..", "..", "..", "..", "deploy", "helm", "elitea", "templates", "upgrade", "_helpers.tpl")
	raw, err := os.ReadFile(root)
	require.NoError(t, err, "the chart is read from the repository checkout")
	text := string(raw)
	require.Contains(t, text, LabelExempt+": \""+ExemptValue+"\"", "the chart does not set the label the fence reads")
	require.Contains(t, text, "name: "+EnvOpenReplicas, "the chart does not set the open replica map")
	require.Contains(t, text, "name: "+EnvExempt, "the chart does not set the exempt names")
}

func TestRestoreSaysWhichJobsCannotComeBack(t *testing.T) {
	f, srv, tok := newFakeAPI(t)
	f.release()
	fe, env := kubeFence(t, f, srv, tok)
	var buf strings.Builder
	env.Log = slog.New(slog.NewTextHandler(&buf, nil))
	ctx := tctx(t)
	require.NoError(t, fe.Record(ctx, env))
	require.NoError(t, fe.Stop(ctx, env, WaveOne))
	require.NoError(t, fe.Restore(ctx, env))
	require.Contains(t, buf.String(), "reindex-1")
	require.Contains(t, buf.String(), "cannot come back")
}
