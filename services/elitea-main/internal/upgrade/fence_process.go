package upgrade

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// The fence for the native script (scripts/e2e/native-stack.mjs): a compose
// stack as plain processes of one user, for the CI pool. The script keeps its
// state in a directory (the layout is in the head of native-stack.mjs):
//
//	run/<service>.json        what was spawned; pid is the process group
//	run/<service>.json.spec   the command, arguments, environment, directory, log
//	exit/<service>            the exit code, written when the service ends
//
// The fence reads that directory. It stops a service as the script does (SIGTERM
// to the process group, SIGKILL after the grace) and it proves a stop by the
// group being gone. A service that is not a writer stays: the stores, the mocks
// and the job itself (composeKeep, the same names as in compose).
const (
	// EnvNativeStateDir is the state directory of the script.
	EnvNativeStateDir = "ELITEA_UPGRADE_NATIVE_STATE_DIR"

	nativeGrace = 10 * time.Second
)

// ProcessConfig is how the fence reaches the script's processes.
type ProcessConfig struct {
	StateDir string
	LastStop string
	// Grace is how long a service has after SIGTERM (default 10 s, as the script).
	Grace time.Duration
	Poll  time.Duration
	// Now is the clock; tests set it.
	Now   func() time.Time
	Extra func(ctx context.Context, env Env) error
}

// NewProcessFence is the fence and the opener for the native script. It does no
// I/O.
func NewProcessFence(cfg ProcessConfig) (Fence, Opener) {
	f := newFence(newProcessPlatform(cfg))
	return f, f
}

// NewProcessFenceFromEnv reads the state directory on first use.
func NewProcessFenceFromEnv(lookup func(string) (string, bool)) (Fence, Opener) {
	return newLazy("process", func() (platform, error) {
		dir, _ := lookup(EnvNativeStateDir)
		if dir == "" {
			return nil, fmt.Errorf("%w: %s is not set", ErrUsage, EnvNativeStateDir)
		}
		cfg := ProcessConfig{StateDir: dir}
		cfg.LastStop, _ = lookup(EnvLastStop)
		return newProcessPlatform(cfg), nil
	})
}

func newProcessPlatform(cfg ProcessConfig) *processPlatform {
	if cfg.Grace <= 0 {
		cfg.Grace = nativeGrace
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	p := &processPlatform{cfg: cfg, last: parseWaveSet(cfg.LastStop, engineWaveTwo...), sleep: sleepCtx, poll: time.Second, termAt: map[string]time.Time{}, keep: map[string]bool{}}
	if cfg.Poll > 0 {
		p.poll = cfg.Poll
	}
	for _, n := range composeKeep {
		p.keep[n] = true
	}
	return p
}

type processPlatform struct {
	cfg    ProcessConfig
	last   waveSet
	keep   map[string]bool
	sleep  func(context.Context, time.Duration) error
	poll   time.Duration
	termAt map[string]time.Time
}

func (p *processPlatform) name() string { return "process" }

type runFile struct {
	PID     int       `json:"pid"`
	Started time.Time `json:"started"`
	Cmd     string    `json:"cmd"`
	Args    []string  `json:"args"`
}

type specFile struct {
	Name string            `json:"name"`
	Cmd  string            `json:"cmd"`
	Args []string          `json:"args"`
	Env  map[string]string `json:"env"`
	Cwd  string            `json:"cwd"`
	Log  string            `json:"log"`
	Exit string            `json:"exit"`
}

func (p *processPlatform) runPath(name string) string {
	return filepath.Join(p.cfg.StateDir, "run", name+".json")
}

// services is the services that have a run file, writers only.
func (p *processPlatform) services() ([]string, error) {
	entries, err := os.ReadDir(filepath.Join(p.cfg.StateDir, "run"))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the state directory: %w", err)
	}
	var out []string
	for _, e := range entries {
		n, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok || e.IsDir() || p.keep[n] {
			continue
		}
		out = append(out, n)
	}
	sort.Strings(out)
	return out, nil
}

func (p *processPlatform) readRun(name string) (runFile, error) {
	var r runFile
	raw, err := os.ReadFile(p.runPath(name))
	if err != nil {
		return r, err
	}
	return r, json.Unmarshal(raw, &r)
}

func (p *processPlatform) probe(ctx context.Context, env Env) error {
	st, err := os.Stat(filepath.Join(p.cfg.StateDir, "run"))
	if err != nil || !st.IsDir() {
		return Refusef("the state directory of the native script (%s) has no run directory: the script has not started a stack here", p.cfg.StateDir)
	}
	sv, err := p.services()
	if err != nil {
		return err
	}
	if len(sv) == 0 {
		env.Log.WarnContext(ctx, "no writer process was found in the state directory", "dir", p.cfg.StateDir)
	}
	for _, n := range sv {
		if _, err := os.Stat(p.runPath(n) + ".spec"); err != nil {
			return Refusef("service %s has no spec file: it cannot be started again after a return", n)
		}
	}
	return nil
}

func (p *processPlatform) list(context.Context) ([]Item, error) {
	sv, err := p.services()
	if err != nil {
		return nil, err
	}
	var items []Item
	for _, n := range sv {
		r, err := p.readRun(n)
		if err != nil || r.PID <= 0 || !groupAlive(r.PID) {
			continue
		}
		st, _ := json.Marshal(map[string]any{"pid": r.PID})
		items = append(items, Item{Key: "process/" + n, Kind: kindProcess, Name: n, Wave: p.last.wave(n), State: st})
	}
	return items, nil
}

func (p *processPlatform) stop(_ context.Context, it Item) error {
	r, err := p.readRun(it.Name)
	if err != nil || r.PID <= 0 || !groupAlive(r.PID) {
		return nil
	}
	now := p.cfg.Now()
	first, asked := p.termAt[it.Name]
	switch {
	case !asked:
		p.termAt[it.Name] = now
		return signalGroup(r.PID, false)
	case now.Sub(first) >= p.cfg.Grace:
		return signalGroup(r.PID, true)
	}
	return nil
}

func (p *processPlatform) alive(context.Context) ([]Alive, error) {
	sv, err := p.services()
	if err != nil {
		return nil, err
	}
	var out []Alive
	for _, n := range sv {
		r, err := p.readRun(n)
		if err != nil || r.PID <= 0 || !groupAlive(r.PID) {
			continue
		}
		out = append(out, Alive{What: fmt.Sprintf("process/%s (pid %d)", n, r.PID), Wave: p.last.wave(n)})
	}
	return out, nil
}

// restore starts a stopped service again from its spec. A running one is left.
func (p *processPlatform) restore(_ context.Context, it Item) error {
	if r, err := p.readRun(it.Name); err == nil && r.PID > 0 && groupAlive(r.PID) {
		return nil
	}
	raw, err := os.ReadFile(p.runPath(it.Name) + ".spec")
	if err != nil {
		return fmt.Errorf("read the spec of %s: %w", it.Name, err)
	}
	var sp specFile
	if err := json.Unmarshal(raw, &sp); err != nil {
		return fmt.Errorf("the spec of %s is damaged: %w", it.Name, err)
	}
	pid, err := spawnDetached(sp)
	if err != nil {
		return fmt.Errorf("start %s: %w", it.Name, err)
	}
	if sp.Exit != "" {
		_ = os.Remove(sp.Exit)
	}
	out, _ := json.Marshal(runFile{PID: pid, Started: p.cfg.Now().UTC(), Cmd: sp.Cmd, Args: sp.Args})
	delete(p.termAt, it.Name)
	return os.WriteFile(p.runPath(it.Name), out, 0o644)
}

// open: the script starts the processes after the pre step. The job waits for
// each service that ran before.
func (p *processPlatform) open(ctx context.Context, _ Env, saved []Item) error {
	return p.waitReady(ctx, saved)
}

func (p *processPlatform) ready(ctx context.Context, env Env, saved []Item) error {
	if err := p.waitReady(ctx, saved); err != nil {
		return err
	}
	if p.cfg.Extra != nil {
		return p.cfg.Extra(ctx, env)
	}
	return nil
}

func (p *processPlatform) waitReady(ctx context.Context, saved []Item) error {
	for {
		var waiting []string
		for _, it := range saved {
			if it.Kind != kindProcess {
				continue
			}
			r, err := p.readRun(it.Name)
			if err != nil || r.PID <= 0 || !groupAlive(r.PID) {
				waiting = append(waiting, it.Name)
			}
		}
		if len(waiting) == 0 {
			return nil
		}
		if err := p.sleep(ctx, p.poll); err != nil {
			return fmt.Errorf("not running: %s: %w", strings.Join(waiting, ", "), err)
		}
	}
}
