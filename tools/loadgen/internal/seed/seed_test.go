package seed

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func noSleep(time.Duration) {}

// configFor builds the configuration a caller would type for the fake.
func configFor(t *testing.T, f *fakeInstallation, extra ...string) Config {
	t.Helper()
	args := []string{
		"--base-url", f.server.URL,
		"--disposable-test-installation", f.host(),
		"--admin-email", "admin@loadgen.test",
		"--model-api-base", "http://model.invalid:8090",
		"--manifest", filepath.Join(t.TempDir(), "manifest.json"),
		"--scale", "0.01",
		"--conversations-per-user", "3",
	}
	cfg, err := ParseFlags(append(args, extra...), io.Discard)
	if err != nil {
		t.Fatalf("flags: %v", err)
	}
	cfg.Sleep = noSleep
	return cfg
}

func readManifest(t *testing.T, path string) *Manifest {
	t.Helper()
	m, err := ReadManifest(path)
	if err != nil || m == nil {
		t.Fatalf("read manifest: %v (%v)", m, err)
	}
	return m
}

// --- flags --------------------------------------------------------------

func TestFlagsHaveNoDefaultTarget(t *testing.T) {
	for _, args := range [][]string{
		{},
		{"--admin-email", "a@b.test", "--model-api-base", "http://m"},
		{"--base-url", "http://h:1", "--model-api-base", "http://m"},
		{"--base-url", "http://h:1", "--admin-email", "a@b.test"},
	} {
		if _, err := ParseFlags(args, io.Discard); err == nil {
			t.Errorf("%v: accepted without a target, an administrator and a model address", args)
		}
	}
}

func TestFlagsRefuseWhatIsNotAnOrigin(t *testing.T) {
	for _, base := range []string{"host:80", "ftp://h", "http://u:p@h", "http://h/path", "http://h?x=1"} {
		_, err := ParseFlags([]string{"--base-url", base, "--admin-email", "a@b.test", "--model-api-base", "http://m"}, io.Discard)
		if err == nil {
			t.Errorf("%q: accepted", base)
		}
	}
}

func TestScaleSetsTheSizes(t *testing.T) {
	cases := []struct {
		scale                   string
		users, projects, agents int
	}{
		{"1", 5000, 500, 200},
		{"0.01", 50, 5, 2},
		{"0.0001", 1, 1, 1},
	}
	for _, c := range cases {
		cfg, err := ParseFlags([]string{"--base-url", "http://h:1", "--admin-email", "a@b.test",
			"--model-api-base", "http://m", "--scale", c.scale}, io.Discard)
		if err != nil {
			t.Fatal(err)
		}
		if cfg.Users != c.users || cfg.Projects != c.projects || cfg.Agents != c.agents || cfg.Conversions != 20 {
			t.Errorf("scale %s: %d users, %d projects, %d agents, %d conversations", c.scale,
				cfg.Users, cfg.Projects, cfg.Agents, cfg.Conversions)
		}
	}
	if _, err := ParseFlags([]string{"--base-url", "http://h:1", "--admin-email", "a@b.test",
		"--model-api-base", "http://m", "--scale", "2"}, io.Discard); err == nil {
		t.Error("a scale above 1 was accepted")
	}
}

// --- names and ids ---------------------------------------------------------

func TestOneSeedMakesTheSameNamesAndIds(t *testing.T) {
	a := Plan{Seed: 7, Users: 5, Projects: 2, Agents: 2, ConversationsPerUser: 3, EmailDomain: "x.test"}
	b := a
	c := a
	c.Seed = 8
	for i := 0; i < 5; i++ {
		if a.UserEmail(i) != b.UserEmail(i) || a.ConversationKey(i, 1) != b.ConversationKey(i, 1) {
			t.Fatalf("user %d differs between two plans of one seed", i)
		}
		if a.UserEmail(i) == c.UserEmail(i) || a.ConversationKey(i, 1) == c.ConversationKey(i, 1) {
			t.Fatalf("user %d is the same for two seeds", i)
		}
	}
	seen := map[string]bool{}
	for i := 0; i < 50; i++ {
		for n := 0; n < 20; n++ {
			key := a.ConversationKey(i, n)
			if !isGUID(key) || seen[key] {
				t.Fatalf("conversation key %q is not a unique GUID", key)
			}
			seen[key] = true
		}
	}
}

// --- the manifest ----------------------------------------------------------

func TestManifestIsWrittenPrivateAndRewrittenPrivate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "m.json")
	// An existing, readable file is replaced by a private one.
	if err := os.WriteFile(path, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	m := &Manifest{Version: 1, Seed: 3, Users: []UserEntry{{Index: 0, Token: "elitea_pat_1_x"}}}
	if err := WriteManifest(path, m); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v, want 0600", info.Mode().Perm())
	}
	back, err := ReadManifest(path)
	if err != nil || back.Seed != 3 || back.Users[0].Token != "elitea_pat_1_x" {
		t.Fatalf("round trip: %+v %v", back, err)
	}
	left, _ := filepath.Glob(filepath.Join(filepath.Dir(path), ".loadgen-manifest-*"))
	if len(left) != 0 {
		t.Fatalf("temporary files left behind: %v", left)
	}
	if none, err := ReadManifest(filepath.Join(t.TempDir(), "missing.json")); err != nil || none != nil {
		t.Fatalf("a missing manifest is a first run, got %v %v", none, err)
	}
}

// --- the guard -------------------------------------------------------------

func TestTheGuardRefusesBeforeWritingAnything(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*Config, *fakeInstallation)
		want   string
	}{
		{"no confirmation", func(c *Config, _ *fakeInstallation) { c.DisposableHost = "" }, "disposable-test-installation"},
		{"the wrong host", func(c *Config, _ *fakeInstallation) { c.DisposableHost = "elsewhere.example:8080" }, "does not match"},
		{"a real identity provider", func(_ *Config, f *fakeInstallation) { f.realIdP = true }, "not the test identity provider"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFake(t)
			cfg := configFor(t, f)
			c.mutate(&cfg, f)
			var out bytes.Buffer
			err := Run(context.Background(), cfg, &out)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("got %v, want a refusal naming %q", err, c.want)
			}
			if writes, signIns, _ := f.snapshot(); writes != 0 || signIns != 0 {
				t.Fatalf("the refusal wrote %d rows and signed %d users in", writes, signIns)
			}
			if _, statErr := os.Stat(cfg.ManifestPath); statErr == nil {
				t.Fatal("the refusal wrote a manifest")
			}
		})
	}
}

func TestADryRunChecksAndWritesNothing(t *testing.T) {
	f := newFake(t)
	cfg := configFor(t, f, "--dry-run")
	var out bytes.Buffer
	if err := Run(context.Background(), cfg, &out); err != nil {
		t.Fatal(err)
	}
	if writes, signIns, _ := f.snapshot(); writes != 0 || signIns != 0 {
		t.Fatalf("a dry run wrote %d rows and signed %d users in", writes, signIns)
	}
	if _, err := os.Stat(cfg.ManifestPath); err == nil {
		t.Fatal("a dry run wrote a manifest")
	}
	if !strings.Contains(out.String(), "dry run") {
		t.Fatalf("output: %s", out.String())
	}
}

// --- a whole run -----------------------------------------------------------

func TestARunMakesTheSetTheManifestDescribes(t *testing.T) {
	f := newFake(t)
	cfg := configFor(t, f)
	var out bytes.Buffer
	if err := Run(context.Background(), cfg, &out); err != nil {
		t.Fatalf("run: %v\n%s", err, out.String())
	}
	m := readManifest(t, cfg.ManifestPath)

	if len(m.Users) != 50 || len(m.Projects) != 5 || len(m.Agents) != 2 {
		t.Fatalf("manifest: %d users, %d projects, %d agents", len(m.Users), len(m.Projects), len(m.Agents))
	}
	for _, u := range m.Users {
		if !isGUID(u.ID) || !isGUID(u.PersonalProjectID) || !isGUID(u.TeamProjectID) {
			t.Fatalf("user %d: ids are not GUIDs: %+v", u.Index, u)
		}
		if !strings.HasPrefix(u.Token, "elitea_pat_") || len(u.Conversations) != 3 {
			t.Fatalf("user %d: token or conversations missing", u.Index)
		}
		for _, id := range u.Conversations {
			if !isGUID(id) {
				t.Fatalf("user %d: conversation id %q is not a GUID", u.Index, id)
			}
		}
	}
	// The server holds exactly what the manifest says.
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.projects) != 5 || len(f.providers) != 1 || len(f.models) != 1 {
		t.Errorf("server: %d projects, %d credentials, %d models", len(f.projects), len(f.providers), len(f.models))
	}
	agents := 0
	for _, byName := range f.apps {
		agents += len(byName)
	}
	conversations := 0
	for _, byKey := range f.convs {
		conversations += len(byKey)
	}
	if agents != 2 || conversations != 150 {
		t.Errorf("server: %d agents, %d conversations", agents, conversations)
	}
	members := 0
	for _, users := range f.members {
		members += len(users)
	}
	if members != 50 {
		t.Errorf("server: %d memberships, want 50", members)
	}
	if f.lastAdminHd.Get("Elitea-Reason-Code") == "" {
		t.Error("the administrator's critical writes carry no reason")
	}
	info, err := os.Stat(cfg.ManifestPath)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("manifest mode: %v %v", info, err)
	}
}

func TestNoSecretIsEverPrinted(t *testing.T) {
	f := newFake(t)
	cfg := configFor(t, f)
	var out bytes.Buffer
	if err := Run(context.Background(), cfg, &out); err != nil {
		t.Fatal(err)
	}
	m := readManifest(t, cfg.ManifestPath)
	for _, u := range m.Users {
		if strings.Contains(out.String(), u.Token) {
			t.Fatalf("the output holds the token of user %d", u.Index)
		}
	}
	if strings.Contains(out.String(), "elitea_pat_") {
		t.Fatalf("the output holds something shaped like a token:\n%s", out.String())
	}
}

func TestASecondRunChangesNothing(t *testing.T) {
	f := newFake(t)
	cfg := configFor(t, f)
	var out bytes.Buffer
	if err := Run(context.Background(), cfg, &out); err != nil {
		t.Fatal(err)
	}
	first, err := os.ReadFile(cfg.ManifestPath)
	if err != nil {
		t.Fatal(err)
	}
	writes, signIns, mints := f.snapshot()

	out.Reset()
	if err := Run(context.Background(), cfg, &out); err != nil {
		t.Fatalf("second run: %v", err)
	}
	writes2, signIns2, mints2 := f.snapshot()
	// The only sign-in of the second run is the administrator's.
	if writes2 != writes || mints2 != mints || signIns2 != signIns+1 {
		t.Fatalf("second run: writes %d->%d, tokens %d->%d, sign-ins %d->%d", writes, writes2, mints, mints2, signIns, signIns2)
	}
	second, _ := os.ReadFile(cfg.ManifestPath)
	if !bytes.Equal(first, second) {
		t.Fatal("the manifest changed on a second run")
	}
	if !strings.Contains(out.String(), "0 new") {
		t.Fatalf("the second run says it made something:\n%s", out.String())
	}
}

func TestALostTokenIsReplacedNotFatal(t *testing.T) {
	f := newFake(t)
	cfg := configFor(t, f)
	if err := Run(context.Background(), cfg, io.Discard); err != nil {
		t.Fatal(err)
	}
	// The installation forgets every token (it was reset or they expired).
	f.mu.Lock()
	f.tokens = map[string]string{}
	f.mu.Unlock()
	if err := Run(context.Background(), cfg, io.Discard); err != nil {
		t.Fatalf("second run: %v", err)
	}
	m := readManifest(t, cfg.ManifestPath)
	api, err := newClient(f.server.URL, noSleep)
	if err != nil {
		t.Fatal(err)
	}
	if err := api.withBearer(m.Users[0].Token).do(context.Background(), http.MethodGet, "/api/v2/social/author/", nil, nil); err != nil {
		t.Fatalf("the new token does not work: %v", err)
	}
}

func TestTheSameSeedMakesTheSameNamesAndAnotherSeedOthers(t *testing.T) {
	names := func(seed string) []string {
		f := newFake(t)
		cfg := configFor(t, f, "--seed", seed)
		if err := Run(context.Background(), cfg, io.Discard); err != nil {
			t.Fatal(err)
		}
		m := readManifest(t, cfg.ManifestPath)
		var out []string
		for _, p := range m.Projects {
			out = append(out, p.Name)
		}
		for _, a := range m.Agents {
			out = append(out, a.Name)
		}
		for _, u := range m.Users {
			out = append(out, u.Email)
		}
		return out
	}
	a, b, c := names("42"), names("42"), names("43")
	if strings.Join(a, ",") != strings.Join(b, ",") {
		t.Fatal("one seed made different names on two installations")
	}
	if strings.Join(a, ",") == strings.Join(c, ",") {
		t.Fatal("two seeds made the same names")
	}
}

func TestAManifestOfAnotherSeedIsNotOverwritten(t *testing.T) {
	f := newFake(t)
	cfg := configFor(t, f, "--seed", "5")
	if err := Run(context.Background(), cfg, io.Discard); err != nil {
		t.Fatal(err)
	}
	other := cfg
	other.Seed = 6
	err := Run(context.Background(), other, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "seed") {
		t.Fatalf("got %v", err)
	}
}

func TestABusyInstallationIsWaitedFor(t *testing.T) {
	f := newFake(t)
	f.flaky = 4
	cfg := configFor(t, f)
	if err := Run(context.Background(), cfg, io.Discard); err != nil {
		t.Fatalf("a run that met 503 four times failed: %v", err)
	}
}

func TestARefusalIsReportedWithoutTheBody(t *testing.T) {
	server := newFake(t)
	api, err := newClient(server.server.URL, noSleep)
	if err != nil {
		t.Fatal(err)
	}
	err = api.do(context.Background(), http.MethodGet, "/api/v2/social/author/", nil, nil)
	if !isStatus(err, http.StatusUnauthorized) {
		t.Fatalf("got %v", err)
	}
	got := scrub([]byte(`{"detail":"bad elitea_pat_12_secretvalue token"}`))
	if strings.Contains(got, "secretvalue") || !strings.Contains(got, "[token]") {
		t.Fatalf("scrub left a token in %q", got)
	}
	if long := scrub(bytes.Repeat([]byte("x"), 5000)); len(long) > 210 {
		t.Fatalf("scrub kept %d bytes", len(long))
	}
}

func TestTheLoginFormIsFoundWithItsButton(t *testing.T) {
	page := `<form method="post" action="/authorize?x=1&amp;y=2"><input name="sub"><input type="hidden" name="state" value="s1">
<textarea name="claims">{"a":1}</textarea><button name="action" value="deny">Deny</button>
<button name="action" value="authorize"><b>Authorize</b></button></form>`
	base, _ := http.NewRequest(http.MethodGet, "http://idp.example:9/start", nil)
	form, ok := parseLoginForm(page, base.URL)
	if !ok {
		t.Fatal("form not found")
	}
	if form.action != "http://idp.example:9/authorize?x=1&y=2" || form.fields.Get("state") != "s1" ||
		form.fields.Get("claims") != `{"a":1}` || form.submitName != "action" || form.submitValue != "authorize" {
		t.Fatalf("parsed %+v", form)
	}
	if _, ok := parseLoginForm(`<form action="/x"><input name="username"></form>`, base.URL); ok {
		t.Fatal("a form without a subject is not the test provider's")
	}
}

func TestManifestJSONHoldsNoBaseURL(t *testing.T) {
	f := newFake(t)
	cfg := configFor(t, f)
	if err := Run(context.Background(), cfg, io.Discard); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(cfg.ManifestPath)
	var generic map[string]any
	if err := json.Unmarshal(raw, &generic); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), f.host()) {
		t.Fatal("the manifest names the installation's address; the profile takes the target from a variable")
	}
}

func TestANameUnderLocalhostIsTheLoopbackAddress(t *testing.T) {
	f := newFake(t)
	port := f.host()[strings.LastIndex(f.host(), ":")+1:]
	c, err := newClient("http://idp.localhost:"+port, noSleep)
	if err != nil {
		t.Fatal(err)
	}
	var info map[string]any
	if err := c.do(context.Background(), http.MethodGet, "/auth/info", nil, &info); err != nil {
		t.Fatalf("idp.localhost did not reach the loopback server: %v", err)
	}
}

func TestTheRunReportsWhatItMetAndKeepsFinishedUsersWhenItStops(t *testing.T) {
	f := newFake(t)
	f.convLimit = 40
	cfg := configFor(t, f)
	var out bytes.Buffer
	if err := Run(context.Background(), cfg, &out); err == nil {
		t.Fatal("the run was meant to stop")
	}
	m, err := ReadManifest(cfg.ManifestPath)
	if err != nil || m == nil {
		t.Fatalf("no manifest after a stopped run: %v", err)
	}
	if len(m.Users) == 0 || len(m.Users) >= cfg.Plan().Users {
		t.Fatalf("the manifest holds %d of %d users, want some but not all", len(m.Users), cfg.Plan().Users)
	}
	if !strings.Contains(out.String(), "requests:") || !strings.Contains(out.String(), "retried after 429:") {
		t.Fatalf("the run printed no account of what it met:\n%s", out.String())
	}
}
