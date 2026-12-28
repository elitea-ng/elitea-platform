package upgrade

import (
	"context"
	"encoding/json"
	"net"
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

// fakeEngine is a Docker-compatible engine on a Unix socket: the containers of
// one compose project and of another, and the calls the fence makes.
type fakeEngine struct {
	mu         sync.Mutex
	containers []*fCont
	// denyStop and denyStart answer 403, as a socket proxy that does not allow it.
	denyStop, denyStart bool
	calls               []string
	listFn              func(*fakeEngine)
}

type fCont struct {
	id, service, project, state, status string
	labels                              map[string]string
	// stopLag: number of list calls the container stays "running" after a stop.
	stopLag  int
	stopping bool
	podman   bool
}

func (c *fCont) json() map[string]any {
	labels := map[string]string{labelComposeService: c.service}
	if c.podman {
		labels[labelPodmanProject] = c.project
	} else {
		labels[labelComposeProject] = c.project
	}
	for k, v := range c.labels {
		labels[k] = v
	}
	return map[string]any{"Id": c.id, "Names": []string{"/" + c.service}, "Labels": labels, "State": c.state, "Status": c.status}
}

func newFakeEngine(t *testing.T) (*fakeEngine, EngineConfig) {
	t.Helper()
	e := &fakeEngine{}
	dir, err := os.MkdirTemp("/tmp", "upg")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "e.sock")
	l, err := net.Listen("unix", sock)
	require.NoError(t, err)
	srv := httptest.NewUnstartedServer(e)
	srv.Listener = l
	srv.Start()
	t.Cleanup(srv.Close)
	return e, EngineConfig{Socket: sock, BaseURL: "http://engine", Self: "aaaaaaaaaaaa", Client: &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", sock)
		},
	}}, Poll: time.Millisecond, StopGrace: 1}
}

func (e *fakeEngine) add(id, svc, state string, opts ...func(*fCont)) *fCont {
	c := &fCont{id: id + strings.Repeat("0", 64-len(id)), service: svc, project: "stack", state: state, status: "Up 2 minutes"}
	if state == "exited" {
		c.status = "Exited (0) 2 minutes ago"
	}
	for _, o := range opts {
		o(c)
	}
	e.containers = append(e.containers, c)
	return c
}

func (e *fakeEngine) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.calls = append(e.calls, r.Method+" "+r.URL.Path)
	switch {
	case r.URL.Path == "/_ping":
		_, _ = w.Write([]byte("OK"))
	case r.URL.Path == "/containers/json" && r.Method == http.MethodGet:
		if e.listFn != nil {
			e.listFn(e)
		}
		var want [2]string
		if f := r.URL.Query().Get("filters"); f != "" {
			var m map[string][]string
			_ = json.Unmarshal([]byte(f), &m)
			want[0], want[1], _ = strings.Cut(m["label"][0], "=")
		}
		var out []any
		for _, c := range e.containers {
			if r.URL.Query().Get("all") != "true" && c.state != "running" {
				continue
			}
			j := c.json()
			if want[0] != "" && j["Labels"].(map[string]string)[want[0]] != want[1] {
				continue
			}
			out = append(out, j)
		}
		for _, c := range e.containers {
			if c.stopping {
				if c.stopLag--; c.stopLag <= 0 {
					c.state, c.status, c.stopping = "exited", "Exited (0) now", false
				}
			}
		}
		_ = json.NewEncoder(w).Encode(out)
	case strings.HasPrefix(r.URL.Path, "/containers/") && r.Method == http.MethodPost:
		parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/containers/"), "/")
		var c *fCont
		for _, x := range e.containers {
			if x.id == parts[0] {
				c = x
			}
		}
		if c == nil {
			w.WriteHeader(404)
			_, _ = w.Write([]byte(`{"message":"No such container"}`))
			return
		}
		switch parts[1] {
		case "stop":
			if e.denyStop {
				w.WriteHeader(403)
				_, _ = w.Write([]byte(`{"message":"stop is not allowed by the proxy"}`))
				return
			}
			if c.state != "running" {
				w.WriteHeader(304)
				return
			}
			if c.stopLag > 0 {
				c.state, c.stopping = "removing", true
			} else {
				c.state, c.status = "exited", "Exited (0) now"
			}
		case "start":
			if e.denyStart {
				w.WriteHeader(403)
				_, _ = w.Write([]byte(`{"message":"start is not allowed by the proxy"}`))
				return
			}
			if c.state == "running" {
				w.WriteHeader(304)
				return
			}
			c.state, c.status = "running", "Up 1 second"
		}
		w.WriteHeader(204)
	default:
		w.WriteHeader(500)
	}
}

func (e *fakeEngine) state(id string) string {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, c := range e.containers {
		if strings.HasPrefix(c.id, id) {
			return c.state
		}
	}
	return "missing"
}

// stack is an old compose deployment: no label of this release on anything.
func (e *fakeEngine) stack() {
	e.add("aaaaaaaaaaaa", "elitea-upgrade", "running") // the job itself
	e.add("b1", "postgres", "running")
	e.add("b2", "nats", "running")
	e.add("b3", "qdrant", "running")
	e.add("b4", "rustfs", "running")
	e.add("b5", "pgbouncer", "running")
	e.add("b6", "elitea-vector", "running")
	e.add("b7", "oidc-mock", "running")
	e.add("c1", "elitea-main", "running")
	e.add("c2", "elitea-scheduler", "running")
	e.add("c3", "elitea-worker", "running")
	e.add("c4", "elitea-web", "running")
	e.add("c5", "elitea-llm-gateway", "running")
	e.add("d1", "db-init", "exited")
	e.add("d2", "elitea-migrate", "exited")
	// another project on the same engine
	e.add("e1", "elitea-main", "running", func(c *fCont) { c.project = "other" })
}

func engineFence(t *testing.T, e *fakeEngine, cfg EngineConfig) (*fence, Env) {
	t.Helper()
	fe, _ := NewEngineFence(cfg)
	return fastFence(fe), fenceEnv(t, newMemLedger())
}

func TestEngineProbe(t *testing.T) {
	cases := []struct {
		name   string
		setup  func(*fakeEngine)
		wantIn string
	}{
		{name: "the engine answers and allows stop and start"},
		{name: "a proxy that does not allow stop", setup: func(e *fakeEngine) { e.denyStop = true }, wantIn: "stop containers"},
		{name: "a proxy that does not allow start", setup: func(e *fakeEngine) { e.denyStart = true }, wantIn: "start containers"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e, cfg := newFakeEngine(t)
			e.stack()
			if tc.setup != nil {
				tc.setup(e)
			}
			fe, env := engineFence(t, e, cfg)
			err := fe.Probe(context.Background(), env)
			if tc.wantIn == "" {
				require.NoError(t, err)
				// the probe stopped nothing
				require.Equal(t, "running", e.state("c1"))
				return
			}
			require.ErrorIs(t, err, ErrRefused)
			require.Contains(t, err.Error(), tc.wantIn)
			require.Equal(t, "running", e.state("c1"))
		})
	}
}

func TestEngineProbeEngineDown(t *testing.T) {
	_, cfg := newFakeEngine(t)
	cfg.Client = &http.Client{Transport: roundTrip(func(*http.Request) (*http.Response, error) { return nil, os.ErrNotExist })}
	fe, _ := NewEngineFence(cfg)
	err := fastFence(fe).Probe(context.Background(), fenceEnv(t, newMemLedger()))
	require.ErrorContains(t, err, "socket")
}

func TestEngineProjectIsFoundFromTheOwnContainer(t *testing.T) {
	e, cfg := newFakeEngine(t)
	e.stack()
	for _, c := range e.containers {
		if c.project == "stack" {
			c.podman = true // podman-compose labels
		}
	}
	fe, env := engineFence(t, e, cfg)
	require.NoError(t, fe.Record(context.Background(), env))
	saved, _ := env.Ledger.Saved(context.Background(), ScopeRun, KindWriter)
	require.Len(t, saved, 5, "main, scheduler, worker, web, gateway")

	cfg.Self = "ffffffffffff"
	other, _ := NewEngineFence(cfg)
	err := fastFence(other).Record(context.Background(), fenceEnv(t, newMemLedger()))
	require.ErrorIs(t, err, ErrRefused, "no own container, no project: it does not guess")

	cfg.Project = "stack"
	named, _ := NewEngineFence(cfg)
	require.NoError(t, fastFence(named).Record(context.Background(), fenceEnv(t, newMemLedger())), "the setting names it")
}

func TestEngineStopsWritersInTwoWavesAndKeepsTheRest(t *testing.T) {
	e, cfg := newFakeEngine(t)
	e.stack()
	// a writer with a name in the keep list but the label says it writes, and a
	// service that is not in the list and says it does not
	e.add("f1", "postgres-exporter", "running", func(c *fCont) { c.labels = map[string]string{LabelWriter: "false"} })
	e.add("f2", "oidc-mock", "running", func(c *fCont) { c.labels = map[string]string{LabelWriter: "true"} })
	fe, env := engineFence(t, e, cfg)
	ctx := tctx(t)
	require.NoError(t, fe.Record(ctx, env))

	require.NoError(t, fe.Stop(ctx, env, WaveOne))
	for _, id := range []string{"c3", "c4", "c5", "f2"} {
		require.Equal(t, "exited", e.state(id), id)
	}
	require.Equal(t, "running", e.state("c1"), "main stays for the settle step")
	require.Equal(t, "running", e.state("c2"))
	require.Error(t, fe.Prove(ctx, env))

	require.NoError(t, fe.Stop(ctx, env, WaveTwo))
	require.Equal(t, "exited", e.state("c1"))
	require.Equal(t, "exited", e.state("c2"))
	require.NoError(t, fe.Prove(ctx, env))
	for _, id := range []string{"aaaaaaaaaaaa", "b1", "b2", "b3", "b4", "b5", "b6", "b7", "f1", "e1"} {
		require.Equal(t, "running", e.state(id), "%s is not a writer of this project", id)
	}
}

func TestEngineStopWaitsForARemovingContainer(t *testing.T) {
	e, cfg := newFakeEngine(t)
	e.stack()
	for _, c := range e.containers {
		c.stopLag = 3
	}
	lists := 0
	e.listFn = func(*fakeEngine) { lists++ }
	fe, env := engineFence(t, e, cfg)
	ctx := tctx(t)
	require.NoError(t, fe.Record(ctx, env))
	require.NoError(t, fe.Stop(ctx, env, WaveOne))
	require.Greater(t, lists, 4)
	require.Equal(t, "exited", e.state("c3"))
}

func TestEngineWatcherSeesARestartedWriter(t *testing.T) {
	e, cfg := newFakeEngine(t)
	e.stack()
	fe, env := engineFence(t, e, cfg)
	ctx := tctx(t)
	require.NoError(t, fe.Record(ctx, env))
	require.NoError(t, fe.Stop(ctx, env, WaveOne))
	require.NoError(t, fe.Stop(ctx, env, WaveTwo))
	alarms := make(chan error, 2)
	stop := fe.Watch(ctx, env, nil, func(err error) { alarms <- err })
	defer stop()
	e.mu.Lock()
	for _, c := range e.containers {
		if c.service == "elitea-worker" {
			c.state, c.status = "running", "Up 1 second" // a restart policy, or a person
		}
	}
	e.mu.Unlock()
	select {
	case err := <-alarms:
		require.Contains(t, err.Error(), "container/elitea-worker")
	case <-time.After(2 * time.Second):
		t.Fatal("no alarm")
	}
}

func TestEngineRestoreStartsTheSavedContainers(t *testing.T) {
	e, cfg := newFakeEngine(t)
	e.stack()
	fe, env := engineFence(t, e, cfg)
	ctx := tctx(t)
	require.NoError(t, fe.Record(ctx, env))
	require.NoError(t, fe.Stop(ctx, env, WaveOne))
	require.NoError(t, fe.Stop(ctx, env, WaveTwo))
	// compose removed one of them: it cannot be started, and that is not an error
	e.mu.Lock()
	for i, c := range e.containers {
		if c.service == "elitea-web" {
			e.containers = append(e.containers[:i], e.containers[i+1:]...)
			break
		}
	}
	e.mu.Unlock()
	require.NoError(t, fe.Restore(ctx, env))
	for _, id := range []string{"c1", "c2", "c3", "c5"} {
		require.Equal(t, "running", e.state(id), id)
	}
	require.Equal(t, "exited", e.state("d1"), "a one-shot that was not running is not started")
	require.Equal(t, "running", e.state("e1"))
}

func TestEngineOpenStartsWhatComposeDidNotAndWaitsForHealth(t *testing.T) {
	e, cfg := newFakeEngine(t)
	e.stack()
	fe, env := engineFence(t, e, cfg)
	ctx := tctx(t)
	require.NoError(t, fe.Record(ctx, env))
	require.NoError(t, fe.Stop(ctx, env, WaveOne))
	require.NoError(t, fe.Stop(ctx, env, WaveTwo))
	// `compose up` recreated the worker (a new container) and the others it did not touch
	e.mu.Lock()
	for i, c := range e.containers {
		if c.service == "elitea-worker" {
			e.containers = append(e.containers[:i], e.containers[i+1:]...)
			break
		}
	}
	e.mu.Unlock()
	e.add("c3new", "elitea-worker", "running")
	e.add("c1new", "elitea-main", "running", func(c *fCont) { c.status = "Up 1 second (health: starting)" })
	e.mu.Lock()
	healthy := 0
	e.listFn = func(e *fakeEngine) {
		healthy++
		if healthy > 6 {
			for _, c := range e.containers {
				if strings.HasPrefix(c.id, "c1new") {
					c.status = "Up 5 seconds (healthy)"
				}
			}
		}
	}
	e.mu.Unlock()

	require.NoError(t, fe.Open(ctx, env))
	require.Greater(t, healthy, 6, "it waited for the health check")
	require.Equal(t, "running", e.state("c4"), "an unchanged service that compose left stopped is started")
	require.Equal(t, "running", e.state("c5"))
	require.Equal(t, "exited", e.state("c1"), "the old container of a recreated service stays stopped")
	e.mu.Lock()
	for _, c := range e.calls {
		require.NotContains(t, c, "/containers/c3new/start", "no start of a service that compose already runs")
		require.NotEqual(t, "POST /containers/c3/start", c, "no start of the old container of a service that compose runs")
	}
	e.mu.Unlock()
	require.NoError(t, fe.Open(ctx, env), "idempotent")
	require.NoError(t, fe.Health(ctx, env))
}

func TestEngineOpenFailsForAServiceThatNeverRuns(t *testing.T) {
	e, cfg := newFakeEngine(t)
	e.stack()
	fe, env := engineFence(t, e, cfg)
	ctx := tctx(t)
	require.NoError(t, fe.Record(ctx, env))
	require.NoError(t, fe.Stop(ctx, env, WaveOne))
	require.NoError(t, fe.Stop(ctx, env, WaveTwo))
	e.mu.Lock()
	for i, c := range e.containers {
		if c.service == "elitea-web" {
			e.containers = append(e.containers[:i], e.containers[i+1:]...)
			break
		}
	}
	e.mu.Unlock()
	octx, cancel := context.WithTimeout(ctx, 80*time.Millisecond)
	defer cancel()
	err := fe.Open(octx, env)
	require.Error(t, err)
	require.Contains(t, err.Error(), "elitea-web")
}

func TestEngineSocketFromTheEnvironment(t *testing.T) {
	e, cfg := newFakeEngine(t)
	e.stack()
	cfg2, err := EngineConfigFromEnv(func(k string) (string, bool) {
		switch k {
		case EnvContainerSocket:
			return "unix://" + cfg.Socket, true
		case "HOSTNAME":
			return "aaaaaaaaaaaa", true
		}
		return "", false
	})
	require.NoError(t, err)
	require.Equal(t, cfg.Socket, cfg2.Socket)
	cfg2.Poll = time.Millisecond
	fe, _ := NewEngineFence(cfg2)
	env := fenceEnv(t, newMemLedger())
	require.NoError(t, fastFence(fe).Probe(context.Background(), env), "a request goes over the real socket")

	_, err = EngineConfigFromEnv(func(k string) (string, bool) {
		if k == EnvContainerSocket {
			return filepath.Join(t.TempDir(), "missing.sock"), true
		}
		return "", false
	})
	require.ErrorIs(t, err, ErrRefused)
	require.Contains(t, err.Error(), EnvContainerSocket)
}

// The keep list of this file and the label of the compose file are one list.
func TestComposeKeepIsSorted(t *testing.T) {
	for i := 1; i < len(composeKeep); i++ {
		require.Less(t, composeKeep[i-1], composeKeep[i], "keep the list sorted: the CI check reads it")
	}
}
