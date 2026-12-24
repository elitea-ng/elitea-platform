package upgrade

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// The fence on a container engine: Docker, or Podman through its Docker-compatible
// API socket. A compose project is what the job fences.
//
// Only three calls change anything: list, stop and start of containers. The
// recommended socket is a proxy that allows only those three on labelled
// containers; a socket mounted as it is gives the job root on the host, and the
// compose file says so.
//
// Which containers (design section 5). The containers of the old compose file
// carry no label of this release, so the rule is the compose project label and
// the service names that stay up:
//
//   - the stores: postgres, nats, qdrant and the object store;
//   - the pooler and the other services that no writer is behind of: the mocks,
//     the identity mock and the collector. A service that depends on one of them
//     would find it stopped when compose starts the new ones. The database guard
//     ends the sessions of the pooler, and it cannot connect again;
//   - elitea-vector, which the stamp pass of the job calls. It is the new image
//     already (the job depends on it), and only the stopped writers call it;
//   - the job itself.
//
// A container with the label elitea.upgrade.writer=false stays up whatever its
// name, and one with elitea.upgrade.writer=true is stopped whatever its name.
// scripts/ci/check-native-stack-parity.mjs keeps this list and the labels of the
// compose file equal.
const (
	// LabelWriter is the compose label of a container that writes (true) or does
	// not (false).
	LabelWriter = "elitea.upgrade.writer"
	// EnvContainerSocket is the path of the engine socket (a unix:// prefix is
	// allowed).
	EnvContainerSocket = "ELITEA_CONTAINER_SOCKET"

	labelComposeProject = "com.docker.compose.project"
	labelPodmanProject  = "io.podman.compose.project"
	labelComposeService = "com.docker.compose.service"
)

// composeKeep is the list of compose service names the fence does not stop.
// Keep it equal to the services that carry elitea.upgrade.writer: "false" in
// deploy/docker-compose.standalone-full.yml.
var composeKeep = []string{
	"ado-mock", "elitea-doc-extractor", "elitea-upgrade", "elitea-upgrade-cleanup", "elitea-upgrade-open", "elitea-vector",
	"llm-mock", "llm-real", "mcp-mock", "nats", "nats-health", "oidc-mock", "otel-collector", "pgbouncer", "postgres",
	"qdrant", "qtest-mock", "rustfs",
}

// engineWaveTwo is the default list of compose services that stop in wave two.
var engineWaveTwo = []string{"elitea-main", "elitea-scheduler"}

// EngineConfig is how the fence reaches the engine.
type EngineConfig struct {
	// Socket is the path of the engine socket. Empty means the usual places.
	Socket string
	// BaseURL replaces the address of the engine. Tests use it with Client.
	BaseURL string
	Client  *http.Client
	// Self is the id (or its first characters) of the job's own container: the
	// host name of a container is its id. It is never counted as a writer.
	Self string
	// Project is the compose project, when the job's own container cannot be found.
	Project string
	// LastStop names the compose services of wave two.
	LastStop string
	// StopGrace is how many seconds the engine waits before it kills (default 30).
	StopGrace int
	Poll      time.Duration
	// Extra is an extra health check of the open step.
	Extra func(ctx context.Context, env Env) error
}

// defaultSockets are tried in order when ELITEA_CONTAINER_SOCKET is not set.
func defaultSockets(lookup func(string) (string, bool)) []string {
	out := []string{"/var/run/docker.sock", "/run/podman/podman.sock"}
	if x, ok := lookup("XDG_RUNTIME_DIR"); ok && x != "" {
		out = append(out, filepath.Join(x, "podman", "podman.sock"))
	}
	return out
}

// EngineConfigFromEnv reads the settings. It looks for a socket file; it does
// not connect.
func EngineConfigFromEnv(lookup func(string) (string, bool)) (EngineConfig, error) {
	cfg := EngineConfig{BaseURL: "http://engine"}
	cfg.Self, _ = lookup("HOSTNAME")
	cfg.LastStop, _ = lookup(EnvLastStop)
	sock, _ := lookup(EnvContainerSocket)
	sock = strings.TrimPrefix(strings.TrimSpace(sock), "unix://")
	if sock == "" {
		for _, c := range defaultSockets(lookup) {
			if st, err := os.Stat(c); err == nil && st.Mode()&os.ModeSocket != 0 {
				sock = c
				break
			}
		}
	}
	if sock == "" {
		return cfg, Refusef("no container engine socket was found: mount it and set %s", EnvContainerSocket)
	}
	if st, err := os.Stat(sock); err != nil || st.Mode()&os.ModeSocket == 0 {
		return cfg, Refusef("%s=%s is not a socket", EnvContainerSocket, sock)
	}
	cfg.Socket = sock
	cfg.Client = &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", sock)
		},
	}}
	return cfg, nil
}

// NewEngineFence is the fence and the opener for a compose project. It does no
// I/O.
func NewEngineFence(cfg EngineConfig) (Fence, Opener) {
	f := newFence(newEnginePlatform(cfg))
	return f, f
}

// NewEngineFenceFromEnv reads the settings on first use.
func NewEngineFenceFromEnv(lookup func(string) (string, bool)) (Fence, Opener) {
	return newLazy("engine", func() (platform, error) {
		cfg, err := EngineConfigFromEnv(lookup)
		if err != nil {
			return nil, err
		}
		return newEnginePlatform(cfg), nil
	})
}

func newEnginePlatform(cfg EngineConfig) *enginePlatform {
	if cfg.BaseURL == "" {
		cfg.BaseURL = "http://engine"
	}
	if cfg.StopGrace <= 0 {
		cfg.StopGrace = 30
	}
	p := &enginePlatform{cfg: cfg, last: parseWaveSet(cfg.LastStop, engineWaveTwo...), sleep: sleepCtx, poll: time.Second}
	if cfg.Poll > 0 {
		p.poll = cfg.Poll
	}
	p.keep = map[string]bool{}
	for _, n := range composeKeep {
		p.keep[n] = true
	}
	return p
}

type enginePlatform struct {
	cfg     EngineConfig
	last    waveSet
	keep    map[string]bool
	sleep   func(context.Context, time.Duration) error
	poll    time.Duration
	project string
}

func (e *enginePlatform) name() string { return "engine" }

// container is the part of a list answer that the fence reads.
type container struct {
	ID     string            `json:"Id"`
	Names  []string          `json:"Names"`
	Labels map[string]string `json:"Labels"`
	State  string            `json:"State"`
	Status string            `json:"Status"`
}

func (c container) service() string { return c.Labels[labelComposeService] }

func (c container) running() bool {
	switch c.State {
	case "running", "restarting", "paused", "removing":
		return true
	}
	return false
}

// healthy says that a running container is ready: it has no health check, or
// the check passes.
func (c container) healthy() bool {
	return c.State == "running" && !strings.Contains(c.Status, "(health: starting)") && !strings.Contains(c.Status, "(unhealthy)")
}

func (e *enginePlatform) call(ctx context.Context, method, path string, q url.Values, out any, okStatus ...int) (int, error) {
	u := strings.TrimRight(e.cfg.BaseURL, "/") + path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, u, nil)
	if err != nil {
		return 0, err
	}
	client := e.cfg.Client
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, fmt.Errorf("%s %s: %w", method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxKubeBody))
	if err != nil {
		return resp.StatusCode, fmt.Errorf("%s %s: read the answer: %w", method, path, err)
	}
	for _, ok := range okStatus {
		if resp.StatusCode == ok {
			if out != nil && len(data) > 0 {
				if err := json.Unmarshal(data, out); err != nil {
					return resp.StatusCode, fmt.Errorf("%s %s: the answer is not JSON: %w", method, path, err)
				}
			}
			return resp.StatusCode, nil
		}
	}
	msg := strings.TrimSpace(string(data))
	var m struct {
		Message string `json:"message"`
	}
	if json.Unmarshal([]byte(msg), &m) == nil && m.Message != "" {
		msg = m.Message
	}
	if len(msg) > maxErrorBody {
		msg = msg[:maxErrorBody]
	}
	return resp.StatusCode, fmt.Errorf("%s %s: HTTP %d: %s", method, path, resp.StatusCode, msg)
}

// all lists every container of the project, stopped ones too.
func (e *enginePlatform) all(ctx context.Context) ([]container, error) {
	if err := e.findProject(ctx); err != nil {
		return nil, err
	}
	var out []container
	for _, key := range []string{labelComposeProject, labelPodmanProject} {
		var part []container
		f, _ := json.Marshal(map[string][]string{"label": {key + "=" + e.project}})
		if _, err := e.call(ctx, http.MethodGet, "/containers/json", url.Values{"all": {"true"}, "filters": {string(f)}}, &part, http.StatusOK); err != nil {
			return nil, err
		}
		for _, c := range part {
			if !hasID(out, c.ID) {
				out = append(out, c)
			}
		}
	}
	return out, nil
}

func hasID(list []container, id string) bool {
	for _, c := range list {
		if c.ID == id {
			return true
		}
	}
	return false
}

func (e *enginePlatform) isSelf(c container) bool {
	return e.cfg.Self != "" && strings.HasPrefix(c.ID, e.cfg.Self)
}

// findProject finds the compose project of the job's own container.
func (e *enginePlatform) findProject(ctx context.Context) error {
	if e.project != "" {
		return nil
	}
	if e.cfg.Self != "" {
		var all []container
		if _, err := e.call(ctx, http.MethodGet, "/containers/json", url.Values{"all": {"true"}}, &all, http.StatusOK); err != nil {
			return fmt.Errorf("find the job's own container: %w", err)
		}
		for _, c := range all {
			if !e.isSelf(c) {
				continue
			}
			for _, key := range []string{labelComposeProject, labelPodmanProject} {
				if p := c.Labels[key]; p != "" {
					e.project = p
					return nil
				}
			}
		}
	}
	if e.cfg.Project != "" {
		e.project = e.cfg.Project
		return nil
	}
	return Refusef("the compose project of the job cannot be found: the job's own container (host name %q) is not in the engine's list or has no compose label", e.cfg.Self)
}

// stays says whether the fence leaves the container alone.
func (e *enginePlatform) stays(c container) bool {
	if e.isSelf(c) {
		return true
	}
	switch c.Labels[LabelWriter] {
	case "true":
		return false
	case "false":
		return true
	}
	return e.keep[c.service()]
}

func (e *enginePlatform) waveOf(c container) Wave { return e.last.wave(c.service()) }

func (e *enginePlatform) probe(ctx context.Context, env Env) error {
	if _, err := e.call(ctx, http.MethodGet, "/_ping", nil, nil, http.StatusOK); err != nil {
		return fmt.Errorf("the engine does not answer (is the socket mounted and allowed?): %w", err)
	}
	all, err := e.all(ctx)
	if err != nil {
		return err
	}
	var writers int
	var stopped, self *container
	for i := range all {
		c := all[i]
		switch {
		case e.isSelf(c):
			self = &all[i]
		case !e.stays(c) && c.running():
			writers++
		case !c.running() && stopped == nil && !e.isSelf(c):
			stopped = &all[i]
		}
	}
	if writers == 0 {
		env.Log.WarnContext(ctx, "no running writer container was found in the compose project", "project", e.project)
	}
	// Start of a running container and stop of a stopped one answer 304 and
	// change nothing: they test the two rights that the window needs.
	if self != nil {
		if _, err := e.call(ctx, http.MethodPost, "/containers/"+self.ID+"/start", nil, nil, http.StatusNoContent, http.StatusNotModified); err != nil {
			return Refusef("the engine does not let the job start containers: %v", err)
		}
	}
	if stopped != nil {
		if _, err := e.call(ctx, http.MethodPost, "/containers/"+stopped.ID+"/stop", url.Values{"t": {"1"}}, nil, http.StatusNoContent, http.StatusNotModified); err != nil {
			return Refusef("the engine does not let the job stop containers: %v", err)
		}
	}
	return nil
}

func (e *enginePlatform) list(ctx context.Context) ([]Item, error) {
	all, err := e.all(ctx)
	if err != nil {
		return nil, err
	}
	var items []Item
	for _, c := range all {
		if e.stays(c) || !c.running() {
			continue
		}
		st, _ := json.Marshal(map[string]string{"id": c.ID, "service": c.service()})
		items = append(items, Item{Key: "container/" + c.ID, Kind: kindContainer, Name: c.service(), Wave: e.waveOf(c), State: st})
	}
	return items, nil
}

func idOf(it Item) string {
	var s struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(it.State, &s)
	return s.ID
}

func (e *enginePlatform) stop(ctx context.Context, it Item) error {
	id := idOf(it)
	if id == "" {
		return fmt.Errorf("the saved container %s has no id", it.Key)
	}
	_, err := e.call(ctx, http.MethodPost, "/containers/"+id+"/stop", url.Values{"t": {fmt.Sprint(e.cfg.StopGrace)}}, nil,
		http.StatusNoContent, http.StatusNotModified, http.StatusNotFound)
	return err
}

func (e *enginePlatform) restore(ctx context.Context, it Item) error {
	id := idOf(it)
	if id == "" {
		return nil
	}
	_, err := e.call(ctx, http.MethodPost, "/containers/"+id+"/start", nil, nil, http.StatusNoContent, http.StatusNotModified, http.StatusNotFound)
	return err
}

func (e *enginePlatform) alive(ctx context.Context) ([]Alive, error) {
	all, err := e.all(ctx)
	if err != nil {
		return nil, err
	}
	var out []Alive
	for _, c := range all {
		if e.stays(c) || !c.running() {
			continue
		}
		out = append(out, Alive{What: "container/" + c.service() + " (" + shortContainerID(c.ID) + ", " + c.State + ")", Wave: e.waveOf(c)})
	}
	return out, nil
}

func shortContainerID(id string) string {
	if len(id) > 12 {
		return id[:12]
	}
	return id
}

// services is the compose services that the saved items name, once each.
func servicesOf(saved []Item) []string {
	seen := map[string]bool{}
	var out []string
	for _, it := range saved {
		if it.Kind == kindContainer && !seen[it.Name] {
			seen[it.Name] = true
			out = append(out, it.Name)
		}
	}
	return out
}

// open starts what compose does not start by itself, and waits until each
// service that ran before runs again and is healthy. `compose up` recreates the
// services whose image or settings changed; a service that did not change is
// found stopped here, and its saved container is started. A service that the
// new compose file no longer has stays down: the wait names it and fails.
func (e *enginePlatform) open(ctx context.Context, env Env, saved []Item) error {
	byService := map[string][]Item{}
	for _, it := range saved {
		if it.Kind == kindContainer {
			byService[it.Name] = append(byService[it.Name], it)
		}
	}
	all, err := e.all(ctx)
	if err != nil {
		return err
	}
	for _, svc := range servicesOf(saved) {
		if anyRunning(all, svc) {
			continue
		}
		env.Log.InfoContext(ctx, "compose did not start a service: the job starts its old container", "service", svc)
		for _, it := range byService[svc] {
			if err := e.restore(ctx, it); err != nil {
				return fmt.Errorf("start %s: %w", svc, err)
			}
		}
	}
	return e.waitReady(ctx, servicesOf(saved))
}

func anyRunning(all []container, svc string) bool {
	for _, c := range all {
		if c.service() == svc && c.running() {
			return true
		}
	}
	return false
}

func (e *enginePlatform) ready(ctx context.Context, env Env, saved []Item) error {
	if err := e.waitReady(ctx, servicesOf(saved)); err != nil {
		return err
	}
	if e.cfg.Extra != nil {
		return e.cfg.Extra(ctx, env)
	}
	return nil
}

func (e *enginePlatform) waitReady(ctx context.Context, services []string) error {
	last := services // until a pass says better, all of them are waited for
	for {
		all, err := e.all(ctx)
		if err != nil {
			if ctx.Err() != nil && len(last) > 0 {
				// the time ended inside a call: say what was waited for
				return fmt.Errorf("not running and healthy: %s: %w", strings.Join(last, ", "), err)
			}
			return err
		}
		var waiting []string
		for _, svc := range services {
			ok := false
			for _, c := range all {
				if c.service() == svc && c.healthy() {
					ok = true
				}
			}
			if !ok {
				waiting = append(waiting, svc)
			}
		}
		if len(waiting) == 0 {
			return nil
		}
		last = waiting
		if err := e.sleep(ctx, e.poll); err != nil {
			return fmt.Errorf("not running and healthy: %s: %w", strings.Join(waiting, ", "), err)
		}
	}
}
