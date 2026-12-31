package upgrade

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

const testToken = "tok-secret-1234"

// fakeAPI is a small Kubernetes API server: the objects of one release in one
// namespace, and the few calls the fence makes.
type fakeAPI struct {
	t  *testing.T
	mu sync.Mutex

	rel, ns string
	// denied rights, as "verb resource[/sub]"
	denied map[string]bool
	keda   bool
	// dryRunFails makes every dry-run patch fail.
	dryRunFails bool

	deployments map[string]*fDeploy
	cronjobs    map[string]*fCron
	jobs        map[string]*fJob
	pods        map[string]*fPod
	scaled      map[string]*fScaled

	// calls is every "METHOD path" the server saw, for the tests that count them.
	calls []string
	// podListFn is called on every list of pods, with the lock held.
	podListFn func(*fakeAPI)
}

type fDeploy struct {
	labels map[string]string
	// tmpl are the labels of the pod template. A chart that labels pods only
	// (the sandbox supervisor up to 9.0.0) has labels nil and tmpl set.
	tmpl     map[string]string
	replicas int
	// readyAfter: the number of reads before the Deployment reports ready.
	readyAfter int
	reads      int
	// images are the images of the pod template's containers.
	images []string
}
type fCron struct {
	labels  map[string]string
	suspend bool
}
type fJob struct {
	labels map[string]string
	done   bool
}
type fPod struct {
	labels      map[string]string
	owner, kind string
	phase       string
	terminating int // list calls before it is gone
	isTerm      bool
}
type fScaled struct {
	labels map[string]string
	annot  map[string]string
	// target is the Deployment this ScaledObject scales (spec.scaleTargetRef).
	target string
}

func inst(rel string, extra ...string) map[string]string {
	m := map[string]string{LabelInstance: rel}
	for i := 0; i+1 < len(extra); i += 2 {
		m[extra[i]] = extra[i+1]
	}
	return m
}

func newFakeAPI(t *testing.T) (*fakeAPI, *httptest.Server, string) {
	t.Helper()
	f := &fakeAPI{t: t, rel: "rel", ns: "ns1", denied: map[string]bool{}, keda: true,
		deployments: map[string]*fDeploy{}, cronjobs: map[string]*fCron{}, jobs: map[string]*fJob{}, pods: map[string]*fPod{}, scaled: map[string]*fScaled{}}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	tokenFile := filepath.Join(t.TempDir(), "token")
	require.NoError(t, os.WriteFile(tokenFile, []byte(testToken+"\n"), 0o600))
	return f, srv, tokenFile
}

func (f *fakeAPI) cfg(srv *httptest.Server, tokenFile string) KubeConfig {
	return KubeConfig{Server: srv.URL, Namespace: f.ns, Release: f.rel, TokenFile: tokenFile, Client: srv.Client(), Self: "upgrade-pod", Poll: time.Millisecond}
}

func (f *fakeAPI) fail(w http.ResponseWriter, code int, msg string) {
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]any{"kind": "Status", "message": msg})
}

func (f *fakeAPI) ok(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func matches(labels map[string]string, sel string) bool {
	if sel == "" {
		return true
	}
	k, v, _ := strings.Cut(sel, "=")
	return labels[k] == v
}

func meta(name string, labels map[string]string, extra map[string]any) map[string]any {
	m := map[string]any{"name": name, "labels": labels}
	for k, v := range extra {
		m[k] = v
	}
	return m
}

func (f *fakeAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Header.Get("Authorization") != "Bearer "+testToken {
		f.fail(w, 401, "Unauthorized")
		return
	}
	f.calls = append(f.calls, r.Method+" "+r.URL.Path+"?"+r.URL.RawQuery)
	p := r.URL.Path
	sel := r.URL.Query().Get("labelSelector")
	pre := "/namespaces/" + f.ns + "/"
	switch {
	case r.Method == http.MethodPost && p == "/apis/authorization.k8s.io/v1/selfsubjectaccessreviews":
		var in struct {
			Spec struct {
				ResourceAttributes struct{ Verb, Resource, Subresource, Namespace string } `json:"resourceAttributes"`
			} `json:"spec"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		ra := in.Spec.ResourceAttributes
		name := ra.Resource
		if ra.Subresource != "" {
			name += "/" + ra.Subresource
		}
		f.ok(w, map[string]any{"status": map[string]any{"allowed": !f.denied[ra.Verb+" "+name] && ra.Namespace == f.ns}})
	case p == "/version":
		f.ok(w, map[string]any{"major": "1", "minor": "31"})
	case p == "/apis/keda.sh/v1alpha1":
		if !f.keda {
			f.fail(w, 404, "not found")
			return
		}
		f.ok(w, map[string]any{})
	case strings.HasSuffix(p, pre+"deployments") && r.Method == http.MethodGet:
		var items []any
		for n, d := range f.deployments {
			if matches(d.labels, sel) {
				items = append(items, f.deployJSON(n, d))
			}
		}
		f.ok(w, map[string]any{"items": items})
	case strings.Contains(p, pre+"deployments/") && strings.HasSuffix(p, "/scale") && r.Method == http.MethodPatch:
		n := strings.TrimSuffix(strings.TrimPrefix(p[strings.Index(p, pre+"deployments/"):], pre+"deployments/"), "/scale")
		d := f.deployments[n]
		if d == nil {
			f.fail(w, 404, "deployments.apps "+n+" not found")
			return
		}
		if r.URL.Query().Get("dryRun") != "" {
			if f.dryRunFails {
				f.fail(w, 403, "dry-run is not allowed")
				return
			}
			f.ok(w, map[string]any{})
			return
		}
		var in struct{ Spec struct{ Replicas int } }
		_ = json.NewDecoder(r.Body).Decode(&in)
		d.replicas = in.Spec.Replicas
		d.reads = 0
		if d.replicas == 0 {
			for _, pd := range f.pods {
				if trimHash(pd.owner) == n && pd.terminating == 0 && !pd.isTerm {
					pd.isTerm, pd.terminating = true, 3
				}
			}
		}
		f.ok(w, map[string]any{})
	case strings.HasSuffix(p, pre+"deployments/") || strings.Contains(p, pre+"deployments/"):
		n := p[strings.LastIndex(p, "/")+1:]
		d := f.deployments[n]
		if d == nil {
			f.fail(w, 404, "not found")
			return
		}
		d.reads++
		f.ok(w, f.deployJSON(n, d))
	case strings.HasSuffix(p, pre+"cronjobs") && r.Method == http.MethodGet:
		var items []any
		for n, c := range f.cronjobs {
			if matches(c.labels, sel) {
				items = append(items, map[string]any{"metadata": meta(n, c.labels, nil), "spec": map[string]any{"suspend": c.suspend}})
			}
		}
		f.ok(w, map[string]any{"items": items})
	case strings.Contains(p, pre+"cronjobs/") && r.Method == http.MethodPatch:
		c := f.cronjobs[p[strings.LastIndex(p, "/")+1:]]
		if c == nil {
			f.fail(w, 404, "not found")
			return
		}
		var in struct{ Spec struct{ Suspend bool } }
		_ = json.NewDecoder(r.Body).Decode(&in)
		c.suspend = in.Spec.Suspend
		f.ok(w, map[string]any{})
	case strings.HasSuffix(p, pre+"jobs") && r.Method == http.MethodGet:
		var items []any
		for n, j := range f.jobs {
			if !matches(j.labels, sel) {
				continue
			}
			var conds []any
			if j.done {
				conds = []any{map[string]any{"type": "Complete", "status": "True"}}
			}
			items = append(items, map[string]any{"metadata": meta(n, j.labels, nil), "status": map[string]any{"conditions": conds}})
		}
		f.ok(w, map[string]any{"items": items})
	case strings.Contains(p, pre+"jobs/") && r.Method == http.MethodDelete:
		n := p[strings.LastIndex(p, "/")+1:]
		if f.jobs[n] == nil {
			f.fail(w, 404, "not found")
			return
		}
		delete(f.jobs, n)
		for _, pd := range f.pods {
			if pd.owner == n && !pd.isTerm {
				pd.isTerm, pd.terminating = true, 2
			}
		}
		f.ok(w, map[string]any{})
	case strings.HasSuffix(p, pre+"pods") && r.Method == http.MethodGet:
		if f.podListFn != nil {
			f.podListFn(f)
		}
		var items []any
		for n, pd := range f.pods {
			if !matches(pd.labels, sel) {
				continue
			}
			extra := map[string]any{"ownerReferences": []any{map[string]any{"kind": pd.kind, "name": pd.owner}}}
			if pd.isTerm {
				extra["deletionTimestamp"] = time.Now().UTC().Format(time.RFC3339)
			}
			items = append(items, map[string]any{"metadata": meta(n, pd.labels, extra), "status": map[string]any{"phase": pd.phase}})
		}
		for n, pd := range f.pods {
			if pd.isTerm {
				if pd.terminating--; pd.terminating <= 0 {
					delete(f.pods, n)
				}
			}
		}
		f.ok(w, map[string]any{"items": items})
	case strings.Contains(p, pre+"pods/") && r.Method == http.MethodGet:
		pd := f.pods[p[strings.LastIndex(p, "/")+1:]]
		if pd == nil {
			f.fail(w, 404, "not found")
			return
		}
		f.ok(w, map[string]any{"metadata": meta("x", pd.labels, map[string]any{"ownerReferences": []any{map[string]any{"kind": pd.kind, "name": pd.owner}}})})
	case strings.HasSuffix(p, pre+"scaledobjects") && r.Method == http.MethodGet:
		var items []any
		for n, s := range f.scaled {
			if matches(s.labels, sel) {
				items = append(items, map[string]any{"metadata": meta(n, s.labels, map[string]any{"annotations": s.annot}),
					"spec": map[string]any{"scaleTargetRef": map[string]any{"name": s.target}}})
			}
		}
		f.ok(w, map[string]any{"items": items})
	case strings.Contains(p, pre+"scaledobjects/") && r.Method == http.MethodPatch:
		s := f.scaled[p[strings.LastIndex(p, "/")+1:]]
		if s == nil {
			f.fail(w, 404, "not found")
			return
		}
		if r.URL.Query().Get("dryRun") != "" {
			if f.dryRunFails {
				f.fail(w, 403, "dry-run is not allowed")
				return
			}
			f.ok(w, map[string]any{})
			return
		}
		var in struct {
			Metadata struct{ Annotations map[string]*string }
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		for k, v := range in.Metadata.Annotations {
			if v == nil {
				delete(s.annot, k)
			} else {
				s.annot[k] = *v
			}
		}
		f.ok(w, map[string]any{})
	default:
		f.fail(w, 500, "the fake API has no route for "+r.Method+" "+p)
	}
}

func (f *fakeAPI) deployJSON(n string, d *fDeploy) map[string]any {
	ready := 0
	if d.reads >= d.readyAfter {
		ready = d.replicas
	}
	containers := []any{}
	for _, img := range d.images {
		containers = append(containers, map[string]any{"name": "c", "image": img})
	}
	return map[string]any{
		"metadata": meta(n, d.labels, map[string]any{"generation": 2}),
		"spec": map[string]any{"replicas": d.replicas,
			"template": map[string]any{"metadata": map[string]any{"labels": d.tmpl}, "spec": map[string]any{"containers": containers}}},
		"status": map[string]any{"readyReplicas": ready, "updatedReplicas": ready, "observedGeneration": 2},
	}
}

// release is a release as the old chart renders it: workloads with the instance
// label and nothing else of this release.
func (f *fakeAPI) release() {
	f.deployments["elitea-main"] = &fDeploy{labels: inst("rel", LabelName, "elitea-main"), replicas: 2}
	f.deployments["elitea-scheduler"] = &fDeploy{labels: inst("rel", LabelName, "elitea-scheduler"), replicas: 1}
	f.deployments["elitea-pgbouncer"] = &fDeploy{labels: inst("rel", LabelName, "elitea-pgbouncer"), replicas: 2}
	f.deployments["elitea-worker"] = &fDeploy{labels: inst("rel", LabelName, "elitea-worker"), replicas: 3}
	f.deployments["elitea-web"] = &fDeploy{labels: inst("rel", LabelName, "elitea-web"), replicas: 1}
	f.cronjobs["session-renew"] = &fCron{labels: inst("rel")}
	f.cronjobs["paused-by-owner"] = &fCron{labels: inst("rel"), suspend: true}
	f.jobs["reindex-1"] = &fJob{labels: inst("rel")}
	f.jobs["old-migrate"] = &fJob{labels: inst("rel"), done: true}
	f.scaled["worker"] = &fScaled{labels: inst("rel"), annot: map[string]string{}}
	f.scaled["web"] = &fScaled{labels: inst("rel"), annot: map[string]string{AnnotationKedaPause: "3"}}
	for n, d := range f.deployments {
		for i := range d.replicas {
			f.pods[n+"-"+string(rune('a'+i))] = &fPod{labels: inst("rel", LabelName, n), owner: n + "-5d9f8c", kind: "ReplicaSet", phase: "Running"}
		}
	}
	// the stores: a StatefulSet pod of a subchart carries the instance label too
	f.pods["nats-0"] = &fPod{labels: inst("rel", LabelName, "nats"), owner: "nats", kind: "StatefulSet", phase: "Running"}
	// an ended pod, and the pods of the upgrade itself
	f.pods["old-migrate-x"] = &fPod{labels: inst("rel"), owner: "old-migrate", kind: "Job", phase: "Succeeded"}
	f.pods["upgrade-pod"] = &fPod{labels: inst("rel"), owner: "upgrade", kind: "Job", phase: "Running"}
	f.pods["watchdog-1"] = &fPod{labels: inst("rel", LabelExempt, ExemptValue), owner: "watchdog-1", kind: "Job", phase: "Running"}
	f.cronjobs["watchdog"] = &fCron{labels: inst("rel", LabelExempt, ExemptValue)}
	f.deployments["upgrade-sidecar"] = &fDeploy{labels: inst("rel", LabelExempt, ExemptValue), replicas: 1}
}

func (f *fakeAPI) replicas(n string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.deployments[n].replicas
}

func (f *fakeAPI) podNames() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for n := range f.pods {
		out = append(out, n)
	}
	return out
}

func kubeFence(t *testing.T, f *fakeAPI, srv *httptest.Server, tok string) (*fence, Env) {
	t.Helper()
	fe, _ := NewKubeFence(f.cfg(srv, tok))
	return fastFence(fe), fenceEnv(t, newMemLedger())
}

func TestKubeProbe(t *testing.T) {
	cases := []struct {
		name   string
		setup  func(*fakeAPI)
		wantIn string
	}{
		{name: "everything allowed"},
		{name: "no KEDA in the cluster: its rights are not asked", setup: func(f *fakeAPI) { f.keda = false; f.denied["patch scaledobjects"] = true }},
		{name: "a missing right is named", setup: func(f *fakeAPI) { f.denied["patch deployments/scale"] = true }, wantIn: "patch deployments/scale.apps"},
		{name: "a missing KEDA right is named", setup: func(f *fakeAPI) { f.denied["patch scaledobjects"] = true }, wantIn: "patch scaledobjects.keda.sh"},
		{name: "delete of jobs is needed", setup: func(f *fakeAPI) { f.denied["delete jobs"] = true }, wantIn: "delete jobs.batch"},
		{name: "a failing dry run is a refusal", setup: func(f *fakeAPI) { f.dryRunFails = true }, wantIn: "dry-run"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f, srv, tok := newFakeAPI(t)
			f.release()
			if tc.setup != nil {
				tc.setup(f)
			}
			fe, env := kubeFence(t, f, srv, tok)
			err := fe.Probe(context.Background(), env)
			if tc.wantIn == "" {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			require.ErrorIs(t, err, ErrRefused, "a probe failure needs a person, before anything changed")
			require.Contains(t, err.Error(), tc.wantIn)
			require.NotContains(t, err.Error(), testToken)
			// nothing was changed by the probe
			require.Equal(t, 2, f.replicas("elitea-main"))
			require.Equal(t, 3, f.replicas("elitea-worker"))
		})
	}
}

func TestKubeProbeAPINotReachable(t *testing.T) {
	f, srv, tok := newFakeAPI(t)
	cfg := f.cfg(srv, tok)
	srv.Close()
	fe, _ := NewKubeFence(cfg)
	err := fastFence(fe).Probe(context.Background(), fenceEnv(t, newMemLedger()))
	require.Error(t, err)
	require.Contains(t, err.Error(), "upgrade.kubernetesApi.egress", "the message points at the setting that opens the API to the job")
}

func TestKubeSelectsByInstanceLabelAndKindOnly(t *testing.T) {
	f, srv, tok := newFakeAPI(t)
	f.release()
	// a workload of another release in the namespace
	f.deployments["other-main"] = &fDeploy{labels: inst("other", LabelName, "elitea-main"), replicas: 4}
	fe, env := kubeFence(t, f, srv, tok)
	require.NoError(t, fe.Record(context.Background(), env))

	saved, err := env.Ledger.Saved(context.Background(), ScopeRun, KindWriter)
	require.NoError(t, err)
	keys := map[string]bool{}
	for k := range saved {
		keys[k] = true
	}
	for _, k := range []string{"deployment/elitea-main", "deployment/elitea-worker", "cronjob/session-renew", "cronjob/paused-by-owner", "job/reindex-1", "scaledobject/worker", "scaledobject/web"} {
		require.True(t, keys[k], "%s is a writer", k)
	}
	for _, k := range []string{"deployment/other-main", "job/old-migrate", "cronjob/watchdog", "deployment/upgrade-sidecar"} {
		require.False(t, keys[k], "%s is not ours to stop", k)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.calls {
		if strings.Contains(c, "/pods?") {
			require.Contains(t, c, "labelSelector=app.kubernetes.io%2Finstance%3Drel")
			require.Contains(t, c, "/namespaces/ns1/")
		}
		if strings.Contains(c, "/deployments?") {
			// the template labels cannot be selected on: the list is the namespace's
			require.NotContains(t, c, "labelSelector")
		}
	}
}

func TestKubeStopInTwoWavesAndProof(t *testing.T) {
	f, srv, tok := newFakeAPI(t)
	f.release()
	fe, env := kubeFence(t, f, srv, tok)
	ctx := tctx(t)
	require.NoError(t, fe.Record(ctx, env))

	require.NoError(t, fe.Stop(ctx, env, WaveOne))
	require.Equal(t, 0, f.replicas("elitea-worker"))
	require.Equal(t, 0, f.replicas("elitea-web"))
	require.Equal(t, 2, f.replicas("elitea-main"), "wave one leaves main: it runs the audit relay")
	require.Equal(t, 1, f.replicas("elitea-scheduler"))
	require.Equal(t, 2, f.replicas("elitea-pgbouncer"))
	f.mu.Lock()
	require.True(t, f.cronjobs["session-renew"].suspend)
	require.True(t, f.cronjobs["watchdog"].suspend == false, "the watchdog is exempt")
	require.NotContains(t, f.jobs, "reindex-1", "a running Job is deleted")
	require.Equal(t, "0", f.scaled["worker"].annot[AnnotationKedaPause], "KEDA is paused at zero")
	require.Equal(t, "0", f.scaled["web"].annot[AnnotationKedaPause])
	f.mu.Unlock()
	// the proof of wave one does not see main; the whole proof does
	require.Error(t, fe.Prove(ctx, env))

	require.NoError(t, fe.Stop(ctx, env, WaveTwo))
	require.Equal(t, 0, f.replicas("elitea-main"))
	require.Equal(t, 0, f.replicas("elitea-pgbouncer"))
	require.NoError(t, fe.Prove(ctx, env), "stores, the ended pod, the job's own pod and the exempt pods are not writers")
	left := f.podNames()
	require.ElementsMatch(t, []string{"nats-0", "old-migrate-x", "upgrade-pod", "watchdog-1"}, left)
	require.Equal(t, 1, f.deployments["upgrade-sidecar"].replicas)
}

func TestKubeStopWaitsForTerminatingPods(t *testing.T) {
	f, srv, tok := newFakeAPI(t)
	f.release()
	fe, env := kubeFence(t, f, srv, tok)
	ctx := tctx(t)
	require.NoError(t, fe.Record(ctx, env))
	pods := 0
	f.podListFn = func(*fakeAPI) { pods++ }
	require.NoError(t, fe.Stop(ctx, env, WaveOne))
	require.Greater(t, pods, 2, "the stop looked again until the terminating pods were gone")
}

func TestKubeProofCountsATerminatingPod(t *testing.T) {
	f, srv, tok := newFakeAPI(t)
	f.release()
	fe, env := kubeFence(t, f, srv, tok)
	ctx := tctx(t)
	require.NoError(t, fe.Record(ctx, env))
	require.NoError(t, fe.Stop(ctx, env, WaveOne))
	require.NoError(t, fe.Stop(ctx, env, WaveTwo))
	f.mu.Lock()
	f.pods["elitea-main-zz"] = &fPod{labels: inst("rel", LabelName, "elitea-main"), owner: "elitea-main-5d9f8c", kind: "ReplicaSet", phase: "Running", isTerm: true, terminating: 100}
	f.mu.Unlock()
	err := fe.Prove(ctx, env)
	var w errWriter
	require.ErrorAs(t, err, &w)
	require.Contains(t, w.left, "pod/elitea-main-zz (terminating)")
}

func TestKubeStopTimesOutWithTheNames(t *testing.T) {
	f, srv, tok := newFakeAPI(t)
	f.release()
	fe, env := kubeFence(t, f, srv, tok)
	require.NoError(t, fe.Record(context.Background(), env))
	f.podListFn = func(f *fakeAPI) {
		// a controller that brings a pod back at once
		f.pods["elitea-worker-ghost"] = &fPod{labels: inst("rel", LabelName, "elitea-worker"), owner: "elitea-worker-5d9f8c", kind: "ReplicaSet", phase: "Running"}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	err := fe.Stop(ctx, env, WaveOne)
	require.Error(t, err)
	require.Contains(t, err.Error(), "pod/elitea-worker-ghost")
}

func TestKubeWatcherAlarmsOnAReappearingPod(t *testing.T) {
	f, srv, tok := newFakeAPI(t)
	f.release()
	fe, env := kubeFence(t, f, srv, tok)
	ctx := tctx(t)
	require.NoError(t, fe.Record(ctx, env))
	require.NoError(t, fe.Stop(ctx, env, WaveOne))
	require.NoError(t, fe.Stop(ctx, env, WaveTwo))

	alarms := make(chan error, 4)
	stop := fe.Watch(ctx, env, nil, func(err error) { alarms <- err })
	defer stop()
	select {
	case err := <-alarms:
		t.Fatalf("an alarm with no writer: %v", err)
	case <-time.After(60 * time.Millisecond):
	}
	f.mu.Lock()
	f.pods["elitea-web-new"] = &fPod{labels: inst("rel", LabelName, "elitea-web"), owner: "elitea-web-5d9f8c", kind: "ReplicaSet", phase: "Pending"}
	f.mu.Unlock()
	select {
	case err := <-alarms:
		require.Contains(t, err.Error(), "pod/elitea-web-new")
	case <-time.After(2 * time.Second):
		t.Fatal("the watcher did not see the pod")
	}
	stop()
	select {
	case err := <-alarms:
		t.Fatalf("a second alarm: %v", err)
	case <-time.After(30 * time.Millisecond):
	}
}

func TestKubeWatcherAlarmsWhenKedaIsUnpaused(t *testing.T) {
	f, srv, tok := newFakeAPI(t)
	f.release()
	fe, env := kubeFence(t, f, srv, tok)
	ctx := tctx(t)
	require.NoError(t, fe.Record(ctx, env))
	require.NoError(t, fe.Stop(ctx, env, WaveOne))
	require.NoError(t, fe.Stop(ctx, env, WaveTwo))
	alarms := make(chan error, 1)
	stop := fe.Watch(ctx, env, nil, func(err error) { alarms <- err })
	defer stop()
	f.mu.Lock()
	delete(f.scaled["worker"].annot, AnnotationKedaPause) // a reconcile removed the pause
	f.mu.Unlock()
	select {
	case err := <-alarms:
		require.Contains(t, err.Error(), "scaledobject/worker")
	case <-time.After(2 * time.Second):
		t.Fatal("no alarm")
	}
}

func TestWatcherToleratesABlinkButNotAnUnprovenFence(t *testing.T) {
	f, srv, tok := newFakeAPI(t)
	f.release()
	fe, env := kubeFence(t, f, srv, tok)
	ctx := tctx(t)
	require.NoError(t, fe.Record(ctx, env))
	require.NoError(t, fe.Stop(ctx, env, WaveOne))
	require.NoError(t, fe.Stop(ctx, env, WaveTwo))
	// the API fails twice and answers again: no alarm
	var failures int
	var mu sync.Mutex
	fe.p.(*kubePlatform).cfg.Client = &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		mu.Lock()
		defer mu.Unlock()
		if failures < 2 && strings.Contains(r.URL.Path, "/pods") {
			failures++
			return nil, errors.New("connection reset")
		}
		return srv.Client().Transport.RoundTrip(r)
	})}
	alarms := make(chan error, 1)
	stop := fe.Watch(ctx, env, nil, func(err error) { alarms <- err })
	select {
	case err := <-alarms:
		t.Fatalf("a blink raised the alarm: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	stop()
	// an API that stays down is an alarm after three tries
	fe.p.(*kubePlatform).cfg.Client = &http.Client{Transport: roundTrip(func(*http.Request) (*http.Response, error) { return nil, errors.New("connection refused") })}
	stop = fe.Watch(ctx, env, nil, func(err error) { alarms <- err })
	defer stop()
	select {
	case err := <-alarms:
		require.Contains(t, err.Error(), "3 times in a row")
	case <-time.After(2 * time.Second):
		t.Fatal("an unproven fence did not raise the alarm")
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestKubeExtraProofIsPartOfTheWatch(t *testing.T) {
	f, srv, tok := newFakeAPI(t)
	f.release()
	fe, env := kubeFence(t, f, srv, tok)
	ctx := tctx(t)
	require.NoError(t, fe.Record(ctx, env))
	require.NoError(t, fe.Stop(ctx, env, WaveOne))
	require.NoError(t, fe.Stop(ctx, env, WaveTwo))
	alarms := make(chan error, 1)
	stop := fe.Watch(ctx, env, func(context.Context) error { return fmt.Errorf("%w: the original accepts connections", ErrGuardBroken) }, func(err error) { alarms <- err })
	defer stop()
	select {
	case err := <-alarms:
		require.Contains(t, err.Error(), "accepts connections")
	case <-time.After(2 * time.Second):
		t.Fatal("no alarm")
	}
}

// The guard could not be read (the database blinked): that is not a writer, and a
// return would throw away the window. It is counted like an API that is silent.
func TestAGuardThatCannotBeReadIsTolerated(t *testing.T) {
	f, srv, tok := newFakeAPI(t)
	f.release()
	fe, env := kubeFence(t, f, srv, tok)
	ctx := tctx(t)
	require.NoError(t, fe.Record(ctx, env))
	require.NoError(t, fe.Stop(ctx, env, WaveOne))
	require.NoError(t, fe.Stop(ctx, env, WaveTwo))
	var calls int
	var mu sync.Mutex
	extra := func(context.Context) error {
		mu.Lock()
		defer mu.Unlock()
		calls++
		if calls <= 2 {
			return errors.New("connect to the admin database: connection refused")
		}
		return nil
	}
	alarms := make(chan error, 1)
	stop := fe.Watch(ctx, env, extra, func(err error) { alarms <- err })
	select {
	case err := <-alarms:
		t.Fatalf("a blink of the database raised the alarm: %v", err)
	case <-time.After(150 * time.Millisecond):
	}
	stop()
	mu.Lock()
	require.Greater(t, calls, 2, "the proof went on after the blink")
	mu.Unlock()

	// a database that stays unreadable is an alarm after the limit
	stop = fe.Watch(ctx, env, func(context.Context) error { return errors.New("connect: refused") }, func(err error) { alarms <- err })
	defer stop()
	select {
	case err := <-alarms:
		require.Contains(t, err.Error(), "times in a row")
	case <-time.After(2 * time.Second):
		t.Fatal("an unreadable guard did not raise the alarm")
	}
}

func TestKubeRestorePutsBackWhatWasSaved(t *testing.T) {
	f, srv, tok := newFakeAPI(t)
	f.release()
	fe, env := kubeFence(t, f, srv, tok)
	ctx := tctx(t)
	require.NoError(t, fe.Record(ctx, env))
	require.NoError(t, fe.Stop(ctx, env, WaveOne))
	require.NoError(t, fe.Stop(ctx, env, WaveTwo))
	// a crash and a second instance: Record runs again and reads live zeros
	require.NoError(t, fe.Record(ctx, env))

	require.NoError(t, fe.Restore(ctx, env))
	require.Equal(t, 2, f.replicas("elitea-main"), "the saved count wins over the live zero")
	require.Equal(t, 3, f.replicas("elitea-worker"))
	require.Equal(t, 1, f.replicas("elitea-web"))
	f.mu.Lock()
	defer f.mu.Unlock()
	require.False(t, f.cronjobs["session-renew"].suspend)
	require.True(t, f.cronjobs["paused-by-owner"].suspend, "a CronJob that was suspended before stays suspended")
	require.NotContains(t, f.scaled["worker"].annot, AnnotationKedaPause, "no pause before: no pause after")
	require.Equal(t, "3", f.scaled["web"].annot[AnnotationKedaPause], "an old pause value comes back")
	require.NotContains(t, f.jobs, "reindex-1", "a deleted Job cannot come back")
}

func TestKubeRestoreWithNothingSavedDoesNothing(t *testing.T) {
	f, srv, tok := newFakeAPI(t)
	f.release()
	fe, env := kubeFence(t, f, srv, tok)
	before := len(f.calls)
	require.NoError(t, fe.Restore(context.Background(), env))
	require.Equal(t, before, len(f.calls), "no call at all")
}

func TestKubeRestoreTriesEveryItemAndReportsTheFailures(t *testing.T) {
	f, srv, tok := newFakeAPI(t)
	f.release()
	fe, env := kubeFence(t, f, srv, tok)
	ctx := tctx(t)
	require.NoError(t, fe.Record(ctx, env))
	require.NoError(t, fe.Stop(ctx, env, WaveOne))
	require.NoError(t, fe.Stop(ctx, env, WaveTwo))
	// the API fails on the worker only
	orig := srv.Client().Transport
	fe.p.(*kubePlatform).cfg.Client = &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodPatch && strings.Contains(r.URL.Path, "/deployments/elitea-worker/") {
			return nil, errors.New("timeout")
		}
		return orig.RoundTrip(r)
	})}
	err := fe.Restore(ctx, env)
	require.Error(t, err)
	require.Contains(t, err.Error(), "deployment/elitea-worker")
	require.Equal(t, 2, f.replicas("elitea-main"), "the others were put back")
	// the next try finishes it
	fe.p.(*kubePlatform).cfg.Client = srv.Client()
	require.NoError(t, fe.Restore(ctx, env))
	require.Equal(t, 3, f.replicas("elitea-worker"))
}

func TestKubeOpenScalesToTheNewManifestAndWaits(t *testing.T) {
	f, srv, tok := newFakeAPI(t)
	f.release()
	fe, env := kubeFence(t, f, srv, tok)
	ctx := tctx(t)
	require.NoError(t, fe.Record(ctx, env))
	require.NoError(t, fe.Stop(ctx, env, WaveOne))
	require.NoError(t, fe.Stop(ctx, env, WaveTwo))
	kp := fe.p.(*kubePlatform)
	// the new manifest renders other counts, and one Deployment that is new
	kp.cfg.OpenReplicas = map[string]int{"elitea-main": 3, "elitea-worker": 2, "elitea-new": 1}
	f.deployments["elitea-new"] = &fDeploy{labels: inst("rel"), replicas: 0}
	f.deployments["elitea-main"].readyAfter = 3 // not ready at once

	require.NoError(t, fe.Open(ctx, env))
	require.Equal(t, 3, f.replicas("elitea-main"))
	require.Equal(t, 2, f.replicas("elitea-worker"), "the manifest wins over the saved count of 3")
	require.Equal(t, 1, f.replicas("elitea-new"))
	require.Equal(t, 0, f.replicas("elitea-web"), "a Deployment the manifest does not name stays at zero: it may still be the old version")
	f.mu.Lock()
	require.False(t, f.cronjobs["session-renew"].suspend)
	require.NotContains(t, f.scaled["worker"].annot, AnnotationKedaPause)
	f.mu.Unlock()
	// idempotent
	require.NoError(t, fe.Open(ctx, env))
	require.NoError(t, fe.Health(ctx, env))
}

func TestKubeOpenFailsWhenAWriterNeverGetsReady(t *testing.T) {
	f, srv, tok := newFakeAPI(t)
	f.release()
	fe, env := kubeFence(t, f, srv, tok)
	ctx := tctx(t)
	require.NoError(t, fe.Record(ctx, env))
	require.NoError(t, fe.Stop(ctx, env, WaveOne))
	require.NoError(t, fe.Stop(ctx, env, WaveTwo))
	f.deployments["elitea-worker"].readyAfter = 1 << 30
	octx, cancel := context.WithTimeout(ctx, 80*time.Millisecond)
	defer cancel()
	err := fe.Open(octx, env)
	require.Error(t, err)
	require.Contains(t, err.Error(), "elitea-worker")
}

func TestKubeExtraHealthCheckRuns(t *testing.T) {
	f, srv, tok := newFakeAPI(t)
	f.release()
	cfg := f.cfg(srv, tok)
	cfg.Extra = func(context.Context, Env) error { return errors.New("one chat turn failed") }
	fe, _ := NewKubeFence(cfg)
	fenceFast := fastFence(fe)
	err := fenceFast.Health(context.Background(), fenceEnv(t, newMemLedger()))
	require.ErrorContains(t, err, "one chat turn failed")
}

func TestKubeErrorsNeverHoldTheToken(t *testing.T) {
	f, srv, tok := newFakeAPI(t)
	f.release()
	fe, env := kubeFence(t, f, srv, tok)
	kp := fe.p.(*kubePlatform)
	kp.cfg.Client = &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 500, Body: io.NopCloser(strings.NewReader("boom")), Header: http.Header{}}, nil
	})}
	err := fe.Record(context.Background(), env)
	require.Error(t, err)
	require.NotContains(t, err.Error(), testToken)
	// a wrong token is a 401 from the server, and still no token in the text
	require.NoError(t, os.WriteFile(tok, []byte("wrong"), 0o600))
	kp.cfg.Client = srv.Client()
	err = fe.Record(context.Background(), env)
	require.Error(t, err)
	require.Contains(t, err.Error(), "401")
	require.NotContains(t, err.Error(), "wrong")
}

func TestKubeTokenIsReadOnEveryCall(t *testing.T) {
	f, srv, tok := newFakeAPI(t)
	f.release()
	fe, env := kubeFence(t, f, srv, tok)
	require.NoError(t, fe.Record(context.Background(), env))
	require.NoError(t, os.WriteFile(tok, []byte("rotated"), 0o600))
	require.Error(t, fe.Prove(context.Background(), env), "the new token is the one that is sent")
	require.NoError(t, os.WriteFile(tok, []byte(testToken), 0o600))
	_ = fe.Prove(context.Background(), env)
}

func TestKubeReleaseFromTheOwnPodLabels(t *testing.T) {
	f, srv, tok := newFakeAPI(t)
	f.release()
	cfg := f.cfg(srv, tok)
	cfg.Release = ""
	fe, _ := NewKubeFence(cfg)
	env := fenceEnv(t, newMemLedger())
	require.NoError(t, fastFence(fe).Record(context.Background(), env))
	saved, _ := env.Ledger.Saved(context.Background(), ScopeRun, KindWriter)
	require.Contains(t, saved, "deployment/elitea-main")

	cfg.Self = ""
	fe, _ = NewKubeFence(cfg)
	err := fastFence(fe).Record(context.Background(), fenceEnv(t, newMemLedger()))
	require.ErrorIs(t, err, ErrRefused)
	require.Contains(t, err.Error(), EnvRelease)
}

func TestKubeConfigFromEnvOutsideAPod(t *testing.T) {
	_, err := KubeConfigFromEnv(func(string) (string, bool) { return "", false })
	require.ErrorIs(t, err, ErrUsage)
	// the constructor of the fence reads nothing: a converted deployment has no token
	f, o := NewKubeFenceFromEnv(func(string) (string, bool) { return "", false })
	require.NotNil(t, f)
	require.NotNil(t, o)
	err = f.Probe(context.Background(), fenceEnv(t, newMemLedger()))
	require.ErrorIs(t, err, ErrUsage, "the first use says what is missing")
}

func TestKubeWaveTwoNamesAreSettable(t *testing.T) {
	f, srv, tok := newFakeAPI(t)
	f.release()
	cfg := f.cfg(srv, tok)
	cfg.LastStop = "elitea-worker"
	fe, _ := NewKubeFence(cfg)
	fx := fastFence(fe)
	env := fenceEnv(t, newMemLedger())
	require.NoError(t, fx.Record(context.Background(), env))
	require.NoError(t, fx.Stop(context.Background(), env, WaveOne))
	require.Equal(t, 3, f.replicas("elitea-worker"), "a name in the list stops in wave two")
	require.Equal(t, 0, f.replicas("elitea-main"), "and the defaults no longer apply")
}
