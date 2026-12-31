package seed

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// mockAPIKey is the fixed value every mock credential of this stack carries. It
// is not a secret: the mock model ignores it, and the mock's own journal records
// this prefix as it is (deploy/mock-llm/server.py, MOCK_CREDENTIAL_PREFIX).
const mockAPIKey = "mock-key-loadgen"

// memberRole is the role every seeded user holds in their team project.
const memberRole = "editor"

const pageSize = 100

// phases adds up the time the users' steps took, over all the workers, so a
// run can say what its time went to (a long run is slow in one step, not in all).
var phases struct {
	signIn, personal, mint, conversations atomic.Int64 // nanoseconds
	polls, users, conversationsMade       atomic.Int64
}

func resetPhases() {
	for _, v := range []*atomic.Int64{&phases.signIn, &phases.personal, &phases.mint, &phases.conversations,
		&phases.polls, &phases.users, &phases.conversationsMade} {
		v.Store(0)
	}
}

func phaseSummary() string {
	users := phases.users.Load()
	if users == 0 {
		return "phases: no user signed in during this run"
	}
	ms := func(v *atomic.Int64, n int64) int64 {
		if n == 0 {
			return 0
		}
		return v.Load() / n / int64(time.Millisecond)
	}
	return fmt.Sprintf("phases per new user (average, summed over workers): sign-in %d ms, personal project %d ms (%.1f reads), token %d ms; conversations per user %d ms (%d ms each)",
		ms(&phases.signIn, users), ms(&phases.personal, users), float64(phases.polls.Load())/float64(users), ms(&phases.mint, users),
		ms(&phases.conversations, users), ms(&phases.conversations, phases.conversationsMade.Load()))
}

// pacer hands out sign-in turns at an even rate, so that a burst of workers does
// not meet the installation's limit on sign-in starts per client address.
type pacer struct {
	mu    sync.Mutex
	next  time.Time
	every time.Duration
	sleep func(time.Duration)
}

func newPacer(perMinute int, sleep func(time.Duration)) *pacer {
	if perMinute <= 0 {
		return nil
	}
	return &pacer{every: time.Minute / time.Duration(perMinute), sleep: sleep}
}

func (p *pacer) wait() {
	if p == nil {
		return
	}
	p.mu.Lock()
	now := time.Now()
	if p.next.Before(now) {
		p.next = now
	}
	delay := p.next.Sub(now)
	p.next = p.next.Add(p.every)
	p.mu.Unlock()
	if delay > 0 {
		p.sleep(delay)
	}
}

// counts reports what a run found and what it made, for the line it prints.
type counts struct{ found, made atomic.Int64 }

func (c *counts) String() string {
	return fmt.Sprintf("%d new, %d already there", c.made.Load(), c.found.Load())
}

// Run fills the installation. It is idempotent: a second run with the same
// seed finds what the first made (by name, by client request id, or by the token
// in the manifest) and creates nothing.
func Run(ctx context.Context, cfg Config, out io.Writer) error {
	started := time.Now()
	plan := cfg.Plan()
	resetTraffic()
	resetPhases()

	if err := checkDisposable(ctx, cfg); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(out, "guard: the installation answers with the test identity provider's sign-in\n")
	_, _ = fmt.Fprintf(out, "plan: seed %d, %d users, %d projects, %d agents, %d conversations per user\n",
		plan.Seed, plan.Users, plan.Projects, plan.Agents, plan.ConversationsPerUser)
	if cfg.DryRun {
		_, _ = fmt.Fprintln(out, "dry run: nothing was written")
		return nil
	}

	previous, err := ReadManifest(cfg.ManifestPath)
	if err != nil {
		return err
	}
	if previous != nil && previous.Seed != cfg.Seed {
		return fmt.Errorf("the manifest %s was made with seed %d, not %d: use another --manifest or the same --seed",
			cfg.ManifestPath, previous.Seed, cfg.Seed)
	}

	admin, err := newClient(cfg.BaseURL, cfg.Sleep)
	if err != nil {
		return err
	}
	if _, err := signIn(ctx, admin, cfg.AdminEmail); err != nil {
		return fmt.Errorf("the administrator could not sign in: %w", err)
	}
	admin.reason = true

	manifest := &Manifest{Version: 1, Seed: cfg.Seed}
	if manifest.Model, err = ensureModel(ctx, admin, cfg, plan); err != nil {
		return err
	}
	if manifest.Projects, err = ensureProjects(ctx, admin, cfg, plan, out); err != nil {
		return err
	}
	if manifest.Agents, err = ensureAgents(ctx, admin, cfg, plan, manifest, out); err != nil {
		return err
	}
	if err := WriteManifest(cfg.ManifestPath, manifest); err != nil {
		return err
	}

	usersStarted := time.Now()
	if manifest.Users, err = ensureUsers(ctx, admin, cfg, plan, manifest, previous, out); err != nil {
		// What was made before the failure is kept: the next run starts there.
		_ = WriteManifest(cfg.ManifestPath, manifest)
		_, _ = fmt.Fprintf(out, "%s\n%s\n", trafficSummary(), phaseSummary())
		return err
	}
	_, _ = fmt.Fprintf(out, "users and conversations took %s\n", time.Since(usersStarted).Round(time.Second))
	_, _ = fmt.Fprintf(out, "%s\n", phaseSummary())
	if err := ensureMemberships(ctx, admin, manifest, out); err != nil {
		_ = WriteManifest(cfg.ManifestPath, manifest)
		return err
	}
	if err := WriteManifest(cfg.ManifestPath, manifest); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(out, "%s\n", trafficSummary())
	_, _ = fmt.Fprintf(out, "done in %s; manifest written to %s (mode 0600, it holds the users' tokens)\n",
		time.Since(started).Round(time.Second), cfg.ManifestPath)
	return nil
}

type listed struct {
	Items []namedRow `json:"items"`
	Rows  []namedRow `json:"rows"`
	Total int        `json:"total"`
}

type namedRow struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Title is the key the configuration lists use.
	Title string `json:"elitea_title"`
}

func (l listed) all() []namedRow {
	if len(l.Rows) > 0 {
		return l.Rows
	}
	return l.Items
}

// pages reads every page of a list route and returns its rows.
func pages(ctx context.Context, c *client, path string) ([]namedRow, error) {
	var rows []namedRow
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	for offset := 0; ; offset += pageSize {
		var page listed
		if err := c.do(ctx, http.MethodGet, fmt.Sprintf("%s%slimit=%d&offset=%d", path, sep, pageSize, offset), nil, &page); err != nil {
			return nil, err
		}
		batch := page.all()
		rows = append(rows, batch...)
		if len(batch) < pageSize {
			return rows, nil
		}
	}
}

// ensureModel publishes the mock model as a platform model (a credential and a
// model of the public project, shared), so every user's agent resolves it
// without a model row of their own.
func ensureModel(ctx context.Context, admin *client, cfg Config, plan Plan) (Model, error) {
	var settings struct {
		PublicProjectID string `json:"public_project_id"`
	}
	if err := admin.do(ctx, http.MethodGet, "/api/v2/elitea_core/platform_settings/prompt_lib", nil, &settings); err != nil {
		return Model{}, fmt.Errorf("read the public project: %w", err)
	}
	if !isGUID(settings.PublicProjectID) {
		return Model{}, errors.New("the installation names no public project (or not by a GUID)")
	}
	credentials, err := pages(ctx, admin, "/api/v2/console/gateway/providers")
	if err != nil {
		return Model{}, fmt.Errorf("list the platform credentials: %w", err)
	}
	if !hasTitle(credentials, plan.CredentialTitle()) {
		err := admin.do(ctx, http.MethodPost, "/api/v2/console/gateway/providers", map[string]any{
			"elitea_title": plan.CredentialTitle(),
			"type":         "vllm",
			"data":         map[string]any{"api_key": mockAPIKey, "api_base": cfg.ModelAPIBase},
		}, nil)
		if err != nil {
			return Model{}, fmt.Errorf("publish the platform credential: %w", err)
		}
	}
	models, err := pages(ctx, admin, "/api/v2/console/gateway/platform_models")
	if err != nil {
		return Model{}, fmt.Errorf("list the platform models: %w", err)
	}
	if !hasTitle(models, plan.ModelTitle()) {
		err := admin.do(ctx, http.MethodPost, "/api/v2/console/gateway/platform_models", map[string]any{
			"elitea_title": plan.ModelTitle(),
			"type":         "llm_model",
			"data": map[string]any{
				"name":           cfg.ModelName,
				"ai_credentials": map[string]any{"elitea_title": plan.CredentialTitle()},
			},
		}, nil)
		if err != nil {
			return Model{}, fmt.Errorf("publish the platform model: %w", err)
		}
	}
	return Model{Title: plan.ModelTitle(), Name: cfg.ModelName, PublicProject: settings.PublicProjectID}, nil
}

func hasTitle(rows []namedRow, title string) bool {
	for _, row := range rows {
		if row.Title == title || row.Name == title {
			return true
		}
	}
	return false
}

// ensureProjects makes the team projects, found again by name on a later run.
func ensureProjects(ctx context.Context, admin *client, cfg Config, plan Plan, out io.Writer) ([]ProjectEntry, error) {
	var existing []namedRow
	if err := admin.do(ctx, http.MethodGet, "/api/v2/projects/project/default", nil, &existing); err != nil {
		return nil, fmt.Errorf("list the projects: %w", err)
	}
	byName := map[string]string{}
	for _, row := range existing {
		if strings.HasPrefix(row.Name, plan.ProjectPrefix()) {
			byName[row.Name] = row.ID
		}
	}
	var stats counts
	entries := make([]ProjectEntry, plan.Projects)
	for i := range entries {
		name := plan.ProjectName(i)
		id, ok := byName[name]
		if ok {
			stats.found.Add(1)
		} else {
			var created struct {
				ID string `json:"id"`
			}
			err := admin.do(ctx, http.MethodPost, "/api/v2/projects/project/console", map[string]any{
				"name":                name,
				"project_admin_email": cfg.AdminEmail,
			}, &created)
			if err != nil {
				return nil, fmt.Errorf("create project %s: %w", name, err)
			}
			id = created.ID
			stats.made.Add(1)
		}
		if !isGUID(id) {
			return nil, fmt.Errorf("project %s has an id that is not a GUID", name)
		}
		entries[i] = ProjectEntry{ID: id, Name: name}
	}
	_, _ = fmt.Fprintf(out, "projects: %d (%s)\n", plan.Projects, stats.String())
	return entries, nil
}

// ensureAgents makes the agents, each bound to the mock model, spread over the
// projects in turn.
func ensureAgents(ctx context.Context, admin *client, cfg Config, plan Plan, m *Manifest, out io.Writer) ([]AgentEntry, error) {
	known := map[int]map[string]string{}
	var stats counts
	entries := make([]AgentEntry, plan.Agents)
	for i := range entries {
		p := plan.AgentProject(i)
		project := m.Projects[p]
		if known[p] == nil {
			rows, err := pages(ctx, admin, "/api/v2/elitea_core/applications/prompt_lib/"+project.ID)
			if err != nil {
				return nil, fmt.Errorf("list the agents of project %s: %w", project.Name, err)
			}
			known[p] = map[string]string{}
			for _, row := range rows {
				known[p][row.Name] = row.ID
			}
		}
		name := plan.AgentName(i)
		id, ok := known[p][name]
		if ok {
			stats.found.Add(1)
		} else {
			var created struct {
				ID string `json:"id"`
			}
			err := admin.do(ctx, http.MethodPost, "/api/v2/elitea_core/applications/prompt_lib/"+project.ID, map[string]any{
				"name":        name,
				"description": "An agent of the load test. It answers with the mock model.",
				"type":        "agent",
				"versions": []map[string]any{{
					"name":                  "base",
					"agent_type":            "openai",
					"instructions":          "You are an agent of a load test. Answer briefly.",
					"conversation_starters": []string{},
					"llm_settings": map[string]any{
						"model_name":       m.Model.Name,
						"model_project_id": m.Model.PublicProject,
						"temperature":      0.1,
						"max_tokens":       256,
					},
				}},
			}, &created)
			if err != nil {
				return nil, fmt.Errorf("create agent %s: %w", name, err)
			}
			id = created.ID
			stats.made.Add(1)
		}
		if !isGUID(id) {
			return nil, fmt.Errorf("agent %s has an id that is not a GUID", name)
		}
		entries[i] = AgentEntry{ID: id, Name: name, ProjectID: project.ID}
	}
	_, _ = fmt.Fprintf(out, "agents: %d (%s)\n", plan.Agents, stats.String())
	return entries, nil
}

// ensureUsers signs every user in (or reuses the token of the earlier run),
// finds the user's personal project and makes the user's conversations.
func ensureUsers(ctx context.Context, admin *client, cfg Config, plan Plan, m *Manifest,
	previous *Manifest, out io.Writer) ([]UserEntry, error) {
	earlier := map[int]UserEntry{}
	if previous != nil {
		for _, u := range previous.Users {
			earlier[u.Index] = u
		}
	}
	users := make([]UserEntry, plan.Users)
	finished := make([]bool, plan.Users)
	var stats, conversations counts
	var done atomic.Int64
	var checkpoint sync.Mutex
	// kept returns the users that are finished (or were in the earlier run), in order, so that a run that stops
	// halfway (an error, a timeout) leaves their tokens in the manifest.
	kept := func() []UserEntry {
		var list []UserEntry
		for i, ok := range finished {
			if ok {
				list = append(list, users[i])
			} else if earlier[i].Token != "" {
				// Not reached yet in this run: the earlier run's entry stays.
				list = append(list, earlier[i])
			}
		}
		return list
	}

	begun := time.Now()
	pace := newPacer(cfg.SignInsPerMinute, cfg.Sleep)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var (
		wg       sync.WaitGroup
		failOnce sync.Once
		failure  error
	)
	jobs := make(chan int)
	for w := 0; w < cfg.Concurrency; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range jobs {
				entry, err := seedUser(ctx, admin, cfg, plan, m, i, earlier[i], &stats, &conversations, pace)
				if err != nil {
					failOnce.Do(func() { failure = fmt.Errorf("user %d: %w", i, err); cancel() })
					continue
				}
				checkpoint.Lock()
				users[i], finished[i] = entry, true
				if n := done.Add(1); n%250 == 0 {
					_, _ = fmt.Fprintf(out, "users: %d of %d after %s\n", n, plan.Users, time.Since(begun).Round(time.Second))
					partial := *m
					partial.Users = kept()
					_ = WriteManifest(cfg.ManifestPath, &partial)
				}
				checkpoint.Unlock()
			}
		}()
	}
	for i := 0; i < plan.Users && ctx.Err() == nil; i++ {
		jobs <- i
	}
	close(jobs)
	wg.Wait()
	if failure != nil {
		m.Users = kept()
		return m.Users, failure
	}
	_, _ = fmt.Fprintf(out, "users: %d (%s)\n", plan.Users, stats.String())
	_, _ = fmt.Fprintf(out, "conversations: %d (%s)\n", plan.Users*plan.ConversationsPerUser, conversations.String())
	return users, nil
}

func seedUser(ctx context.Context, admin *client, cfg Config, plan Plan, m *Manifest, i int,
	earlier UserEntry, stats, conversations *counts, pace *pacer) (UserEntry, error) {
	entry := UserEntry{
		Index: i, Email: plan.UserEmail(i), TeamProjectID: m.Projects[plan.UserProject(i)].ID,
	}
	api := admin.withBearer(earlier.Token)
	reuse := earlier.Token != "" && isGUID(earlier.ID) && isGUID(earlier.PersonalProjectID)
	if reuse {
		var author struct {
			PersonalProjectID string `json:"personal_project_id"`
		}
		// A token that no longer works (the installation was reset, the token
		// expired) is replaced by a new sign-in, not by a failed run.
		if err := api.do(ctx, http.MethodGet, "/api/v2/social/author/", nil, &author); err != nil || author.PersonalProjectID != earlier.PersonalProjectID {
			reuse = false
		}
	}
	if reuse {
		entry.ID, entry.PersonalProjectID, entry.Token = earlier.ID, earlier.PersonalProjectID, earlier.Token
		stats.found.Add(1)
	} else {
		session, err := newClient(cfg.BaseURL, cfg.Sleep)
		if err != nil {
			return entry, err
		}
		pace.wait()
		t0 := time.Now()
		if entry.ID, err = signIn(ctx, session, entry.Email); err != nil {
			return entry, err
		}
		phases.signIn.Add(int64(time.Since(t0)))
		phases.users.Add(1)
		t0 = time.Now()
		if entry.PersonalProjectID, err = waitPersonalProject(ctx, session, cfg, m.Model.PublicProject); err != nil {
			return entry, err
		}
		phases.personal.Add(int64(time.Since(t0)))
		t0 = time.Now()
		var minted struct {
			Token string `json:"token"`
		}
		err = session.do(ctx, http.MethodPost, "/api/v2/auth/token/", map[string]any{
			"name":    plan.TokenName(),
			"expires": map[string]any{"measure": "days", "value": cfg.TokenDays},
		}, &minted)
		if err != nil {
			return entry, fmt.Errorf("mint the token: %w", err)
		}
		if !strings.HasPrefix(minted.Token, "elitea_pat_") {
			return entry, errors.New("the installation minted no token")
		}
		phases.mint.Add(int64(time.Since(t0)))
		entry.Token = minted.Token
		stats.made.Add(1)
		api = admin.withBearer(entry.Token)
	}
	var err error
	t0 := time.Now()
	entry.Conversations, err = ensureConversations(ctx, api, plan, i, entry.PersonalProjectID, conversations)
	phases.conversations.Add(int64(time.Since(t0)))
	if !reuse {
		phases.conversationsMade.Add(int64(plan.ConversationsPerUser))
	}
	return entry, err
}

// waitPersonalProject waits for the personal project the sign-in asked for. The
// installation provisions one at a time and a sign-in that finds it busy is not
// retried by the installation, so the seed asks again (the read itself asks for
// the project) until it exists.
func waitPersonalProject(ctx context.Context, c *client, cfg Config, publicProject string) (string, error) {
	attempts := int(cfg.PersonalProjectWait / time.Second)
	if attempts < 1 {
		attempts = 1
	}
	for attempt := 0; attempt < attempts; attempt++ {
		var author struct {
			PersonalProjectID string `json:"personal_project_id"`
		}
		phases.polls.Add(1)
		if err := c.do(ctx, http.MethodGet, "/api/v2/social/author/", nil, &author); err != nil {
			return "", fmt.Errorf("read the author: %w", err)
		}
		// Until the personal project exists the answer is a fallback project.
		if isGUID(author.PersonalProjectID) && author.PersonalProjectID != publicProject {
			return author.PersonalProjectID, nil
		}
		cfg.Sleep(time.Second)
	}
	return "", errors.New("the user never got a personal project of their own")
}

// ensureConversations makes the user's conversations. The client request id is
// the platform's idempotency key: asking again for the same id answers the
// conversation already made, so the listing only saves a request per conversation.
func ensureConversations(ctx context.Context, api *client, plan Plan, user int, project string, stats *counts) ([]string, error) {
	base := "/api/v2/elitea_core/conversations/prompt_lib/" + project
	rows, err := pages(ctx, api, base+"?mine=true")
	if err != nil {
		return nil, fmt.Errorf("list the conversations: %w", err)
	}
	have := map[string]string{}
	for _, row := range rows {
		have[row.Name] = row.ID
	}
	ids := make([]string, plan.ConversationsPerUser)
	for n := range ids {
		name := plan.ConversationName(user, n)
		if id, ok := have[name]; ok && isGUID(id) {
			ids[n] = id
			stats.found.Add(1)
			continue
		}
		var created struct {
			ID string `json:"id"`
		}
		err := api.do(ctx, http.MethodPost, base, map[string]any{
			"name":              name,
			"client_request_id": plan.ConversationKey(user, n),
		}, &created)
		if err != nil {
			return nil, fmt.Errorf("create conversation %d: %w", n, err)
		}
		if !isGUID(created.ID) {
			return nil, fmt.Errorf("conversation %d has an id that is not a GUID", n)
		}
		ids[n] = created.ID
		stats.made.Add(1)
	}
	return ids, nil
}

// ensureMemberships puts every user into their team project. Running it again
// answers "already a member" for every pair.
func ensureMemberships(ctx context.Context, admin *client, m *Manifest, out io.Writer) error {
	byProject := map[string][]string{}
	for _, u := range m.Users {
		byProject[u.TeamProjectID] = append(byProject[u.TeamProjectID], u.ID)
	}
	for _, project := range m.Projects {
		ids := byProject[project.ID]
		if len(ids) == 0 {
			continue
		}
		var summary struct {
			Failed int `json:"failed"`
		}
		err := admin.do(ctx, http.MethodPost, "/api/v2/console/invites_bulk/console", map[string]any{
			"users": ids, "projects": []string{project.ID}, "role": memberRole,
		}, &summary)
		if err != nil {
			return fmt.Errorf("add the members of %s: %w", project.Name, err)
		}
		if summary.Failed > 0 {
			return fmt.Errorf("add the members of %s: %d of %d could not be added", project.Name, summary.Failed, len(ids))
		}
	}
	_, _ = fmt.Fprintf(out, "memberships: %d users in %d projects\n", len(m.Users), len(m.Projects))
	return nil
}
