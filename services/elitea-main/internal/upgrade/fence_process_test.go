//go:build unix

package upgrade

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// stack is the state directory of the native script, with real processes.
type stack struct {
	t   *testing.T
	dir string
}

func newStack(t *testing.T) *stack {
	t.Helper()
	dir := t.TempDir()
	for _, d := range []string{"run", "exit", "logs"} {
		require.NoError(t, os.MkdirAll(filepath.Join(dir, d), 0o755))
	}
	return &stack{t: t, dir: dir}
}

// start runs a shell command as a process group leader that this test reaps, and
// writes the run file and the spec as the script does.
func (s *stack) start(name, script string) int {
	s.t.Helper()
	cmd := exec.Command("sh", "-c", script)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	require.NoError(s.t, cmd.Start())
	go func() { _ = cmd.Wait() }()
	pid := cmd.Process.Pid
	s.t.Cleanup(func() { _ = syscall.Kill(-pid, syscall.SIGKILL) })
	run, _ := json.Marshal(runFile{PID: pid, Started: time.Now(), Cmd: "sh", Args: []string{"-c", script}})
	require.NoError(s.t, os.WriteFile(filepath.Join(s.dir, "run", name+".json"), run, 0o644))
	spec, _ := json.Marshal(specFile{Name: name, Cmd: "sh", Args: []string{"-c", "exec sleep 30"}, Env: map[string]string{"PATH": os.Getenv("PATH")},
		Cwd: s.dir, Log: filepath.Join(s.dir, "logs", name+".log"), Exit: filepath.Join(s.dir, "exit", name)})
	require.NoError(s.t, os.WriteFile(filepath.Join(s.dir, "run", name+".json.spec"), spec, 0o644))
	return pid
}

func (s *stack) fence(grace time.Duration) (*fence, Env) {
	fe, _ := NewProcessFence(ProcessConfig{StateDir: s.dir, Grace: grace, Poll: time.Millisecond})
	return fastFence(fe), fenceEnv(s.t, newMemLedger())
}

func (s *stack) pid(name string) int {
	var r runFile
	raw, err := os.ReadFile(filepath.Join(s.dir, "run", name+".json"))
	require.NoError(s.t, err)
	require.NoError(s.t, json.Unmarshal(raw, &r))
	return r.PID
}

func TestProcessFenceStopsWritersInWavesAndKeepsStores(t *testing.T) {
	s := newStack(t)
	for _, n := range []string{"postgres", "nats", "elitea-main", "elitea-scheduler", "elitea-worker", "elitea-web", "elitea-upgrade"} {
		s.start(n, "exec sleep 30")
	}
	// a service that ended before: its group is gone
	s.start("db-init", "exit 0")
	time.Sleep(100 * time.Millisecond)

	fe, env := s.fence(time.Second)
	ctx := tctx(t)
	require.NoError(t, fe.Probe(ctx, env))
	require.NoError(t, fe.Record(ctx, env))
	saved, _ := env.Ledger.Saved(ctx, ScopeRun, KindWriter)
	require.ElementsMatch(t, []string{"process/elitea-main", "process/elitea-scheduler", "process/elitea-worker", "process/elitea-web"}, keysOf(saved))

	require.NoError(t, fe.Stop(ctx, env, WaveOne))
	require.False(t, groupAlive(s.pid("elitea-worker")))
	require.False(t, groupAlive(s.pid("elitea-web")))
	require.True(t, groupAlive(s.pid("elitea-main")), "main stays for the settle step")
	require.Error(t, fe.Prove(ctx, env))

	require.NoError(t, fe.Stop(ctx, env, WaveTwo))
	require.NoError(t, fe.Prove(ctx, env))
	for _, n := range []string{"postgres", "nats", "elitea-upgrade"} {
		require.True(t, groupAlive(s.pid(n)), n)
	}
}

func keysOf(m map[string][]byte) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}

func TestProcessFenceKillsAServiceThatIgnoresSIGTERM(t *testing.T) {
	s := newStack(t)
	pid := s.start("elitea-worker", "trap '' TERM; while :; do sleep 1; done")
	time.Sleep(100 * time.Millisecond)
	fe, env := s.fence(50 * time.Millisecond)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	require.NoError(t, fe.Record(ctx, env))
	require.NoError(t, fe.Stop(ctx, env, WaveOne), "SIGKILL follows after the grace")
	require.False(t, groupAlive(pid))
}

func TestProcessFenceWatcherSeesAProcessThatStarts(t *testing.T) {
	s := newStack(t)
	s.start("elitea-worker", "exec sleep 30")
	fe, env := s.fence(time.Second)
	ctx := tctx(t)
	require.NoError(t, fe.Record(ctx, env))
	require.NoError(t, fe.Stop(ctx, env, WaveOne))
	require.NoError(t, fe.Stop(ctx, env, WaveTwo))
	alarms := make(chan error, 1)
	stop := fe.Watch(ctx, env, nil, func(err error) { alarms <- err })
	defer stop()
	s.start("elitea-web", "exec sleep 30") // the script started something
	select {
	case err := <-alarms:
		require.Contains(t, err.Error(), "process/elitea-web")
	case <-time.After(2 * time.Second):
		t.Fatal("no alarm")
	}
}

func TestProcessFenceRestoreStartsFromTheSpec(t *testing.T) {
	s := newStack(t)
	s.start("elitea-worker", "exec sleep 30")
	require.NoError(t, os.WriteFile(filepath.Join(s.dir, "exit", "elitea-worker"), []byte("143\n"), 0o644))
	fe, env := s.fence(time.Second)
	ctx := tctx(t)
	require.NoError(t, fe.Record(ctx, env))
	old := s.pid("elitea-worker")
	require.NoError(t, fe.Stop(ctx, env, WaveOne))
	require.False(t, groupAlive(old))

	require.NoError(t, fe.Restore(ctx, env))
	now := s.pid("elitea-worker")
	t.Cleanup(func() { _ = syscall.Kill(-now, syscall.SIGKILL) })
	require.NotEqual(t, old, now)
	require.True(t, groupAlive(now), "the saved service runs again")
	_, err := os.Stat(filepath.Join(s.dir, "exit", "elitea-worker"))
	require.True(t, os.IsNotExist(err), "the old exit code is gone")
	// a running service is left alone
	require.NoError(t, fe.Restore(ctx, env))
	require.Equal(t, now, s.pid("elitea-worker"))
}

func TestProcessFenceOpenWaitsForTheScript(t *testing.T) {
	s := newStack(t)
	s.start("elitea-worker", "exec sleep 30")
	fe, env := s.fence(time.Second)
	ctx := tctx(t)
	require.NoError(t, fe.Record(ctx, env))
	require.NoError(t, fe.Stop(ctx, env, WaveOne))
	go func() { // the script starts its processes after the pre step
		time.Sleep(60 * time.Millisecond)
		s.start("elitea-worker", "exec sleep 30")
	}()
	octx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	require.NoError(t, fe.Open(octx, env))
	require.NoError(t, fe.Health(octx, env))

	require.NoError(t, fe.Stop(ctx, env, WaveOne))
	short, cancel2 := context.WithTimeout(ctx, 60*time.Millisecond)
	defer cancel2()
	err := fe.Open(short, env)
	require.Error(t, err)
	require.Contains(t, err.Error(), "elitea-worker")
}

func TestProcessFenceProbe(t *testing.T) {
	fe, _ := NewProcessFence(ProcessConfig{StateDir: filepath.Join(t.TempDir(), "none")})
	err := fastFence(fe).Probe(context.Background(), fenceEnv(t, newMemLedger()))
	require.ErrorIs(t, err, ErrRefused)

	s := newStack(t)
	s.start("elitea-worker", "exec sleep 30")
	require.NoError(t, os.Remove(filepath.Join(s.dir, "run", "elitea-worker.json.spec")))
	pf, env := s.fence(time.Second)
	err = pf.Probe(context.Background(), env)
	require.ErrorIs(t, err, ErrRefused)
	require.Contains(t, err.Error(), "elitea-worker")

	// the state directory is needed, and says so on first use
	f, _ := NewProcessFenceFromEnv(func(string) (string, bool) { return "", false })
	require.ErrorIs(t, f.Probe(context.Background(), env), ErrUsage)
}

// A run file that holds 1 (or the own group) must never reach kill(-pid): kill(-1)
// signals every process of the user. signalGroup and groupAlive both ask plausibleGroup first.
// The test does not call signalGroup: without the guard it would signal this very process.
func TestARunFileWithAnImplausibleGroupSignalsNothing(t *testing.T) {
	for _, pid := range []int{-5, 0, 1, syscall.Getpgrp()} {
		require.False(t, groupAlive(pid), "pid %d", pid)
		require.False(t, plausibleGroup(pid), "pid %d", pid)
	}
}
