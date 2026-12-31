package seed

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// fakeInstallation is a small in-memory installation: the test identity
// provider's sign-in, the session and token routes, and the routes the seed
// writes through. It counts every write, which is how the tests prove that a
// refusal wrote nothing and a second run created nothing.
type fakeInstallation struct {
	t      *testing.T
	server *httptest.Server

	mu          sync.Mutex
	realIdP     bool // the sign-in page has no "Subject" form
	flaky       int  // answer this many 503s before the first real answer
	convLimit   int  // refuse conversation writes once this many were made (0: never)
	users       map[string]*fakeUser
	sessions    map[string]string // session cookie -> email
	tokens      map[string]string // bearer -> email
	projects    map[string]string // name -> id
	apps        map[string]map[string]string
	convs       map[string]map[string]fakeConv // project -> client request id -> conversation
	providers   map[string]string
	models      map[string]string
	members     map[string]map[string]bool
	signIns     int
	tokenMints  int
	writes      int
	nextID      int
	publicID    string
	lastAdminHd http.Header
}

type fakeUser struct {
	id       string
	personal string
	reads    int
}

type fakeConv struct{ id, name string }

func newFake(t *testing.T) *fakeInstallation {
	t.Helper()
	f := &fakeInstallation{
		t: t, users: map[string]*fakeUser{}, sessions: map[string]string{}, tokens: map[string]string{},
		projects: map[string]string{}, apps: map[string]map[string]string{}, convs: map[string]map[string]fakeConv{},
		providers: map[string]string{}, models: map[string]string{}, members: map[string]map[string]bool{},
	}
	f.publicID = f.newID()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /auth/oidc/login", f.login)
	mux.HandleFunc("GET /idp/authorize", f.authorizePage)
	mux.HandleFunc("POST /idp/authorize", f.authorize)
	mux.HandleFunc("GET /auth/oidc/callback", f.callback)
	mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("<html>app</html>")) })
	mux.HandleFunc("GET /auth/info", f.info)
	mux.HandleFunc("GET /api/v2/social/author/", f.author)
	mux.HandleFunc("POST /api/v2/auth/token/", f.mint)
	mux.HandleFunc("GET /api/v2/elitea_core/platform_settings/prompt_lib", f.settings)
	mux.HandleFunc("GET /api/v2/console/gateway/providers", f.listTitles(f.providers))
	mux.HandleFunc("POST /api/v2/console/gateway/providers", f.createTitle(f.providers))
	mux.HandleFunc("GET /api/v2/console/gateway/platform_models", f.listTitles(f.models))
	mux.HandleFunc("POST /api/v2/console/gateway/platform_models", f.createTitle(f.models))
	mux.HandleFunc("GET /api/v2/projects/project/default", f.listProjects)
	mux.HandleFunc("POST /api/v2/projects/project/console", f.createProject)
	mux.HandleFunc("GET /api/v2/elitea_core/applications/prompt_lib/{project}", f.listApps)
	mux.HandleFunc("POST /api/v2/elitea_core/applications/prompt_lib/{project}", f.createApp)
	mux.HandleFunc("GET /api/v2/elitea_core/conversations/prompt_lib/{project}", f.listConvs)
	mux.HandleFunc("POST /api/v2/elitea_core/conversations/prompt_lib/{project}", f.createConv)
	mux.HandleFunc("POST /api/v2/console/invites_bulk/console", f.invite)
	f.server = httptest.NewServer(f.flakyThen(mux))
	t.Cleanup(f.server.Close)
	return f
}

func (f *fakeInstallation) host() string { return strings.TrimPrefix(f.server.URL, "http://") }

func (f *fakeInstallation) newID() string {
	f.nextID++
	return fmt.Sprintf("00000000-0000-4000-8000-%012d", f.nextID)
}

func (f *fakeInstallation) flakyThen(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		busy := f.flaky > 0 && strings.HasPrefix(r.URL.Path, "/api/v2/")
		if busy {
			f.flaky--
		}
		f.mu.Unlock()
		if busy {
			http.Error(w, "busy", http.StatusServiceUnavailable)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (f *fakeInstallation) json(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func (f *fakeInstallation) login(w http.ResponseWriter, r *http.Request) {
	http.Redirect(w, r, "/idp/authorize?state=1", http.StatusFound)
}

func (f *fakeInstallation) authorizePage(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	real := f.realIdP
	f.mu.Unlock()
	if real {
		_, _ = w.Write([]byte(`<html><form action="/sso" method="post"><input name="username"><input type="password" name="password"></form></html>`))
		return
	}
	_, _ = w.Write([]byte(`<html><form method="post" action="/idp/authorize?state=1">
<label>Subject <input type="text" name="sub" value=""></label>
<textarea name="claims">{}</textarea>
<button type="submit" name="action" value="deny">Deny</button>
<button type="submit" name="action" value="authorize">Authorize</button></form></html>`))
}

func (f *fakeInstallation) authorize(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil || r.PostForm.Get("action") != "authorize" || r.PostForm.Get("sub") == "" {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	http.Redirect(w, r, "/auth/oidc/callback?sub="+r.PostForm.Get("sub"), http.StatusFound)
}

func (f *fakeInstallation) callback(w http.ResponseWriter, r *http.Request) {
	email := r.URL.Query().Get("sub")
	f.mu.Lock()
	f.signIns++
	if f.users[email] == nil {
		f.users[email] = &fakeUser{id: f.newID(), personal: f.newID()}
	}
	session := "s" + strconv.Itoa(f.signIns)
	f.sessions[session] = email
	f.mu.Unlock()
	http.SetCookie(w, &http.Cookie{Name: "session", Value: session, Path: "/"})
	http.Redirect(w, r, "/", http.StatusFound)
}

// who returns the email of the caller, by cookie or bearer token.
func (f *fakeInstallation) who(r *http.Request) (string, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if h := r.Header.Get("Authorization"); strings.HasPrefix(h, "Bearer ") {
		email, ok := f.tokens[strings.TrimPrefix(h, "Bearer ")]
		return email, ok
	}
	if c, err := r.Cookie("session"); err == nil {
		email, ok := f.sessions[c.Value]
		return email, ok
	}
	return "", false
}

func (f *fakeInstallation) info(w http.ResponseWriter, r *http.Request) {
	email, ok := f.who(r)
	if !ok {
		f.json(w, 200, map[string]any{"authenticated": false})
		return
	}
	f.mu.Lock()
	id := f.users[email].id
	f.mu.Unlock()
	f.json(w, 200, map[string]any{"authenticated": true, "user_id": id})
}

func (f *fakeInstallation) auth(w http.ResponseWriter, r *http.Request) (string, bool) {
	email, ok := f.who(r)
	if !ok {
		f.json(w, 401, map[string]any{"error": "unauthorized"})
	}
	return email, ok
}

func (f *fakeInstallation) author(w http.ResponseWriter, r *http.Request) {
	email, ok := f.auth(w, r)
	if !ok {
		return
	}
	f.mu.Lock()
	u := f.users[email]
	u.reads++
	// The first read finds the personal project not provisioned yet and is
	// answered with the public project as the fallback.
	personal := u.personal
	if u.reads == 1 {
		personal = f.publicID
	}
	f.mu.Unlock()
	f.json(w, 200, map[string]any{"personal_project_id": personal})
}

func (f *fakeInstallation) mint(w http.ResponseWriter, r *http.Request) {
	email, ok := f.auth(w, r)
	if !ok {
		return
	}
	var body struct {
		Name string `json:"name"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	f.mu.Lock()
	f.tokenMints++
	f.writes++
	token := fmt.Sprintf("elitea_pat_%d_secret%d", f.tokenMints, f.tokenMints)
	f.tokens[token] = email
	f.mu.Unlock()
	f.json(w, 200, map[string]any{"token": token, "name": body.Name})
}

func (f *fakeInstallation) settings(w http.ResponseWriter, r *http.Request) {
	if _, ok := f.auth(w, r); !ok {
		return
	}
	f.json(w, 200, map[string]any{"public_project_id": f.publicID})
}

func (f *fakeInstallation) listTitles(rows map[string]string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if _, ok := f.auth(w, r); !ok {
			return
		}
		f.mu.Lock()
		items := []map[string]any{}
		for title, id := range rows {
			items = append(items, map[string]any{"id": id, "elitea_title": title})
		}
		f.mu.Unlock()
		f.json(w, 200, map[string]any{"items": items, "total": len(items)})
	}
}

func (f *fakeInstallation) createTitle(rows map[string]string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if _, ok := f.auth(w, r); !ok {
			return
		}
		var body struct {
			Title string `json:"elitea_title"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.mu.Lock()
		f.lastAdminHd = r.Header.Clone()
		f.writes++
		id := f.newID()
		rows[body.Title] = id
		f.mu.Unlock()
		f.json(w, 201, map[string]any{"id": id})
	}
}

func (f *fakeInstallation) listProjects(w http.ResponseWriter, r *http.Request) {
	if _, ok := f.auth(w, r); !ok {
		return
	}
	f.mu.Lock()
	out := []map[string]any{}
	for name, id := range f.projects {
		out = append(out, map[string]any{"id": id, "name": name})
	}
	f.mu.Unlock()
	f.json(w, 200, out)
}

func (f *fakeInstallation) createProject(w http.ResponseWriter, r *http.Request) {
	if _, ok := f.auth(w, r); !ok {
		return
	}
	var body struct {
		Name string `json:"name"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	f.mu.Lock()
	f.writes++
	id := f.newID()
	f.projects[body.Name] = id
	f.mu.Unlock()
	f.json(w, 201, map[string]any{"id": id, "steps": []any{}})
}

func (f *fakeInstallation) listApps(w http.ResponseWriter, r *http.Request) {
	if _, ok := f.auth(w, r); !ok {
		return
	}
	project := r.PathValue("project")
	f.mu.Lock()
	rows := []map[string]any{}
	for name, id := range f.apps[project] {
		rows = append(rows, map[string]any{"id": id, "name": name})
	}
	f.mu.Unlock()
	f.json(w, 200, map[string]any{"rows": rows, "total": len(rows)})
}

func (f *fakeInstallation) createApp(w http.ResponseWriter, r *http.Request) {
	if _, ok := f.auth(w, r); !ok {
		return
	}
	var body struct {
		Name     string `json:"name"`
		Versions []struct {
			LLM map[string]any `json:"llm_settings"`
		} `json:"versions"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	if len(body.Versions) != 1 || body.Versions[0].LLM["model_name"] == "" || body.Versions[0].LLM["model_project_id"] != f.publicID {
		f.json(w, 400, map[string]any{"error": "the agent is not bound to the platform model"})
		return
	}
	project := r.PathValue("project")
	f.mu.Lock()
	f.writes++
	if f.apps[project] == nil {
		f.apps[project] = map[string]string{}
	}
	id := f.newID()
	f.apps[project][body.Name] = id
	f.mu.Unlock()
	f.json(w, 201, map[string]any{"id": id})
}

func (f *fakeInstallation) listConvs(w http.ResponseWriter, r *http.Request) {
	email, ok := f.auth(w, r)
	if !ok {
		return
	}
	project := r.PathValue("project")
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.users[email].personal != project {
		f.json(w, 403, map[string]any{"error": "not your project"})
		return
	}
	rows := []map[string]any{}
	for _, c := range f.convs[project] {
		rows = append(rows, map[string]any{"id": c.id, "name": c.name})
	}
	f.json(w, 200, map[string]any{"rows": rows, "total": len(rows)})
}

func (f *fakeInstallation) createConv(w http.ResponseWriter, r *http.Request) {
	email, ok := f.auth(w, r)
	if !ok {
		return
	}
	var body struct {
		Name string `json:"name"`
		Key  string `json:"client_request_id"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	project := r.PathValue("project")
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.users[email].personal != project {
		f.json(w, 403, map[string]any{"error": "not your project"})
		return
	}
	if f.convs[project] == nil {
		f.convs[project] = map[string]fakeConv{}
	}
	// The same client request id answers the conversation already made.
	c, seen := f.convs[project][body.Key]
	if !seen && f.convLimit > 0 && f.writes >= f.convLimit {
		f.json(w, 403, map[string]any{"error": "the limit of the test"})
		return
	}
	if !seen {
		f.writes++
		c = fakeConv{id: f.newID(), name: body.Name}
		f.convs[project][body.Key] = c
	}
	f.json(w, 201, map[string]any{"id": c.id})
}

func (f *fakeInstallation) invite(w http.ResponseWriter, r *http.Request) {
	if _, ok := f.auth(w, r); !ok {
		return
	}
	var body struct {
		Users    []string `json:"users"`
		Projects []string `json:"projects"`
		Role     string   `json:"role"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	f.mu.Lock()
	defer f.mu.Unlock()
	failed := 0
	for _, project := range body.Projects {
		if f.members[project] == nil {
			f.members[project] = map[string]bool{}
		}
		for _, user := range body.Users {
			if body.Role != "editor" {
				failed++
			}
			if !f.members[project][user] {
				f.writes++
				f.members[project][user] = true
			}
		}
	}
	f.json(w, 200, map[string]any{"ok": failed == 0, "failed": failed})
}

func (f *fakeInstallation) snapshot() (writes, signIns, mints int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.writes, f.signIns, f.tokenMints
}
