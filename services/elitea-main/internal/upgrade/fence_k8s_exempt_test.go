package upgrade

import (
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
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

// The sandbox supervisor of 7.11, 8.1 and 9.0.0 has no label on the Deployment,
// only on its pods (issue 4766). The fence finds it by its pod template, stops
// it, proves it gone and puts it back.
func TestKubeFindsADeploymentByTheLabelsOfItsPodTemplate(t *testing.T) {
	f, srv, tok := newFakeAPI(t)
	f.release()
	f.deployments["elitea-sandbox-supervisor"] = &fDeploy{tmpl: inst("rel", "app.kubernetes.io/component", "sandbox-supervisor"), replicas: 1}
	f.pods["supervisor-a"] = &fPod{labels: inst("rel", "app.kubernetes.io/component", "sandbox-supervisor"), owner: "elitea-sandbox-supervisor-7c9d", kind: "ReplicaSet", phase: "Running"}
	fe, env := kubeFence(t, f, srv, tok)
	ctx := tctx(t)

	require.NoError(t, fe.Probe(ctx, env), "the supervisor's pod belongs to a Deployment that is stopped")
	require.NoError(t, fe.Record(ctx, env))
	saved, err := env.Ledger.Saved(ctx, ScopeRun, KindWriter)
	require.NoError(t, err)
	require.Contains(t, saved, "deployment/elitea-sandbox-supervisor")

	require.NoError(t, fe.Stop(ctx, env, WaveOne))
	require.NoError(t, fe.Stop(ctx, env, WaveTwo))
	require.Equal(t, 0, f.replicas("elitea-sandbox-supervisor"))
	require.NoError(t, fe.Prove(ctx, env))

	// the return and the open step handle the same set
	require.NoError(t, fe.Restore(ctx, env))
	require.Equal(t, 1, f.replicas("elitea-sandbox-supervisor"))
}

func TestKubeOpenScalesAFoundDeploymentToo(t *testing.T) {
	f, srv, tok := newFakeAPI(t)
	f.release()
	f.deployments["elitea-sandbox-supervisor"] = &fDeploy{tmpl: inst("rel"), replicas: 1}
	cfg := f.cfg(srv, tok)
	cfg.OpenReplicas = map[string]int{"elitea-sandbox-supervisor": 1, "elitea-main": 2}
	fe, opener := NewKubeFence(cfg)
	fe = fastFence(fe)
	env := fenceEnv(t, newMemLedger())
	ctx := tctx(t)
	require.NoError(t, fe.Record(ctx, env))
	require.NoError(t, fe.Stop(ctx, env, WaveOne))
	require.Equal(t, 0, f.replicas("elitea-sandbox-supervisor"))
	require.NoError(t, opener.Open(ctx, env))
	require.Equal(t, 1, f.replicas("elitea-sandbox-supervisor"))
}

// A Deployment of another chart with the same release name is named in
// ELITEA_UPGRADE_EXEMPT: it is neither stopped nor counted, and its pods are not
// writers.
func TestKubeLeavesAForeignDeploymentOfTheSameReleaseNameRunning(t *testing.T) {
	f, srv, tok := newFakeAPI(t)
	f.release()
	f.deployments["rustfs"] = &fDeploy{labels: inst("rel"), tmpl: inst("rel"), replicas: 1}
	f.pods["rustfs-a"] = &fPod{labels: inst("rel"), owner: "rustfs-6b7f", kind: "ReplicaSet", phase: "Running"}
	cfg := f.cfg(srv, tok)
	cfg.Exempt = []string{"rustfs"}
	fe, _ := NewKubeFence(cfg)
	fe = fastFence(fe)
	env := fenceEnv(t, newMemLedger())
	ctx := tctx(t)

	require.NoError(t, fe.Probe(ctx, env))
	require.NoError(t, fe.Record(ctx, env))
	require.NoError(t, fe.Stop(ctx, env, WaveOne))
	require.NoError(t, fe.Stop(ctx, env, WaveTwo))
	require.NoError(t, fe.Prove(ctx, env))
	require.Equal(t, 1, f.replicas("rustfs"))
}

// Without the name, the same Deployment is stopped, and the probe says so in the
// log before anything stops.
func TestKubeProbeNamesADeploymentTheChartDoesNotKnow(t *testing.T) {
	f, srv, tok := newFakeAPI(t)
	f.release()
	f.deployments["rustfs"] = &fDeploy{labels: inst("rel"), replicas: 1}
	f.pods["rustfs-a"] = &fPod{labels: inst("rel"), owner: "rustfs-6b7f", kind: "ReplicaSet", phase: "Running"}
	cfg := f.cfg(srv, tok)
	cfg.OpenReplicas = map[string]int{"elitea-main": 2}
	fe, _ := NewKubeFence(cfg)
	env := fenceEnv(t, newMemLedger())
	var buf strings.Builder
	env.Log = slog.New(slog.NewTextHandler(&buf, nil))
	require.NoError(t, fastFence(fe).Probe(tctx(t), env))
	require.Contains(t, buf.String(), "deployment=rustfs")
	require.Contains(t, buf.String(), "upgrade.exempt")
	require.NotContains(t, buf.String(), "deployment=elitea-main")
}

// A writer pod that no stop reaches is a refusal in step A1, before the platform
// stops: the proof could never succeed, and the job would wait and then return.
func TestKubeProbeRefusesAWriterPodThatNothingStops(t *testing.T) {
	for name, pod := range map[string]*fPod{
		"a pod of a Deployment that has no label of the release": {labels: inst("rel"), owner: "supervisor-7c9d", kind: "ReplicaSet", phase: "Running"},
		"a pod with no owner":               {labels: inst("rel"), phase: "Running"},
		"a pod of a Job that is not listed": {labels: inst("rel"), owner: "stray-job", kind: "Job", phase: "Pending"},
	} {
		t.Run(name, func(t *testing.T) {
			f, srv, tok := newFakeAPI(t)
			f.release()
			f.pods["stray-1"] = pod
			fe, env := kubeFence(t, f, srv, tok)
			err := fe.Probe(tctx(t), env)
			require.ErrorIs(t, err, ErrRefused)
			require.Contains(t, err.Error(), "pod/stray-1")
			require.Contains(t, err.Error(), "upgrade.exempt")
			require.Equal(t, 2, f.replicas("elitea-main"), "nothing was stopped")
		})
	}
}

func TestKubeProbeAcceptsThePodsOfACronJobAndOfAListedJob(t *testing.T) {
	f, srv, tok := newFakeAPI(t)
	f.release()
	f.pods["renew-1"] = &fPod{labels: inst("rel"), owner: "session-renew-29012345", kind: "Job", phase: "Running"}
	f.pods["reindex-pod"] = &fPod{labels: inst("rel"), owner: "reindex-1", kind: "Job", phase: "Running"}
	fe, env := kubeFence(t, f, srv, tok)
	require.NoError(t, fe.Probe(tctx(t), env))
}

func TestChartOfReadsTheNameOfAHelmChartLabel(t *testing.T) {
	for label, want := range map[string]string{
		"rustfs-0.8.0":                 "rustfs",
		"elitea-9.0.0":                 "elitea",
		"elitea-sandbox-runtime-9.0.0": "elitea-sandbox-runtime",
		"prometheus-adapter-5.3.0":     "prometheus-adapter",
		"keda-2.21.0":                  "keda",
		"elitea-9.0.1-rc.1_build":      "elitea",
		"nameonly":                     "nameonly",
	} {
		require.Equal(t, want, chartOf(label), label)
	}
}

// RustFS installed as release "rel" has the instance label and asks for replicas:
// stopping it would lose the object store that the copy of the files needs, and
// the window with it. It is a refusal in step A1, before anything stops.
func TestKubeProbeRefusesAForeignChartThatWouldBeStopped(t *testing.T) {
	setup := func(t *testing.T, replicas int, exempt []string) (*fakeAPI, *fence, Env) {
		f, srv, tok := newFakeAPI(t)
		f.release()
		f.deployments["rustfs"] = &fDeploy{labels: inst("rel", LabelChart, "rustfs-0.8.0"), replicas: replicas}
		if replicas > 0 {
			f.pods["rustfs-a"] = &fPod{labels: inst("rel"), owner: "rustfs-6b7f", kind: "ReplicaSet", phase: "Running"}
		}
		cfg := f.cfg(srv, tok)
		cfg.OpenReplicas = map[string]int{"elitea-main": 2}
		cfg.Exempt = exempt
		fe, _ := NewKubeFence(cfg)
		return f, fastFence(fe), fenceEnv(t, newMemLedger())
	}
	t.Run("refused", func(t *testing.T) {
		f, fe, env := setup(t, 1, nil)
		err := fe.Probe(tctx(t), env)
		require.ErrorIs(t, err, ErrRefused)
		require.Contains(t, err.Error(), "rustfs (chart rustfs-0.8.0)")
		require.Contains(t, err.Error(), "upgrade.exempt")
		require.Contains(t, err.Error(), "scale it to 0")
		require.Equal(t, 1, f.replicas("rustfs"), "nothing was stopped")
	})
	t.Run("passes when exempt", func(t *testing.T) {
		_, fe, env := setup(t, 1, []string{"rustfs"})
		require.NoError(t, fe.Probe(tctx(t), env))
	})
	t.Run("passes at zero replicas", func(t *testing.T) {
		_, fe, env := setup(t, 0, nil)
		require.NoError(t, fe.Probe(tctx(t), env))
	})
}

// A Deployment of an older release of our own chart that the new chart no longer
// renders is still stopped (and the log names it).
func TestKubeStopsADeploymentOfOurOwnChartThatIsNoLongerRendered(t *testing.T) {
	f, srv, tok := newFakeAPI(t)
	f.release()
	f.deployments["elitea-retired"] = &fDeploy{labels: inst("rel", LabelChart, "elitea-8.1.0"), replicas: 1}
	f.pods["elitea-retired-a"] = &fPod{labels: inst("rel"), owner: "elitea-retired-6b7f", kind: "ReplicaSet", phase: "Running"}
	cfg := f.cfg(srv, tok)
	cfg.OpenReplicas = map[string]int{"elitea-main": 2}
	fe, _ := NewKubeFence(cfg)
	fe = fastFence(fe)
	env := fenceEnv(t, newMemLedger())
	var buf strings.Builder
	env.Log = slog.New(slog.NewTextHandler(&buf, nil))
	ctx := tctx(t)

	require.NoError(t, fe.Probe(ctx, env))
	require.Contains(t, buf.String(), "deployment=elitea-retired")
	require.NoError(t, fe.Record(ctx, env))
	require.NoError(t, fe.Stop(ctx, env, WaveOne))
	require.NoError(t, fe.Stop(ctx, env, WaveTwo))
	require.Equal(t, 0, f.replicas("elitea-retired"))
}

// Every part of the platform chart names itself in the helm.sh/chart label. A
// name that is missing in ownCharts makes the job refuse an upgrade that also
// switches that part off, as if it belonged to somebody else.
func TestOwnChartsHoldsEveryLabelOfThePlatformChart(t *testing.T) {
	var (
		included = regexp.MustCompile(`include "([a-z-]+)\.name"`)
		literal  = regexp.MustCompile(`printf "%s-%s" "([a-z-]+)"`)
		provider = regexp.MustCompile(`"elitea\.provider\.labels" \(dict "ctx" \. "provider" "([a-z]+)"\)`)
		names    = map[string]string{}
	)
	root := filepath.Join("..", "..", "..", "..", "deploy", "helm", "elitea", "templates")
	require.NoError(t, filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() || filepath.Ext(path) != ".tpl" {
			return err
		}
		text, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for _, match := range provider.FindAllStringSubmatch(string(text), -1) {
			names["elitea-"+match[1]] = path
		}
		for line := range strings.Lines(string(text)) {
			if !strings.Contains(line, "helm.sh/chart:") {
				continue
			}
			switch {
			case strings.Contains(line, `include "elitea.provider.name"`):
				// Its values are the providers found above.
			case included.MatchString(line):
				names[included.FindStringSubmatch(line)[1]] = path
			case literal.MatchString(line):
				names[literal.FindStringSubmatch(line)[1]] = path
			case strings.Contains(line, "Chart.Name"):
				names["elitea"] = path
			default:
				t.Errorf("%s: this test cannot read the chart name of %q", path, strings.TrimSpace(line))
			}
		}
		return nil
	}))
	require.GreaterOrEqual(t, len(names), 11, "found only %v", names)
	for name, path := range names {
		require.True(t, ownCharts[name], "%s labels a workload with the chart %q, which ownCharts does not hold", path, name)
	}
}
