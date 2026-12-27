//go:build conformance

package adminmcp_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/conformance/adminmcp/mcpclient"
	"github.com/elitea-ng/elitea-platform/conformance/nativeclient/browser"
	"github.com/elitea-ng/elitea-platform/conformance/nativeclient/client"
)

// config is everything the suite reads from its environment. The defaults
// match the browser test stack (apps/elitea-web/scripts/e2e-stack.sh) and the
// repository layout the suite runs from (conformance/adminmcp).
type config struct {
	// Origin is the deployment origin, as the clients file registers its
	// redirect addresses and as the stack states it.
	Origin string
	// ClientID is the registered `mcp` client (deploy/e2e-native-clients).
	ClientID string
	// GoldenDir holds the tools/list goldens of the endpoint's own test.
	GoldenDir string
	// PersonasFile is the fixture that names the built-in role personas.
	PersonasFile string
	// Evidence, when set, is where the run writes what the Playwright journey
	// reads, and the run then keeps one session per person for it.
	Evidence string
}

func env(name, fallback string) string {
	if value := strings.TrimSpace(os.Getenv(name)); value != "" {
		return value
	}
	return fallback
}

func loadConfig(t *testing.T) config {
	t.Helper()
	cfg := config{
		Origin:   strings.TrimRight(env("ELITEA_ADMINMCP_ORIGIN", ""), "/"),
		ClientID: env("ELITEA_ADMINMCP_CLIENT_ID", "e2e.admin.agent"),
		GoldenDir: env("ELITEA_ADMINMCP_GOLDEN_DIR",
			"../../services/elitea-main/internal/api/v2/adminmcp/testdata/tools"),
		PersonasFile: env("ELITEA_ADMINMCP_PERSONAS_FILE",
			"../../apps/elitea-web/e2e/fixtures/adminPersonas.ts"),
		Evidence: env("ELITEA_ADMINMCP_EVIDENCE", ""),
	}
	// A missing origin is a FAILURE, not a skip: this file only compiles under
	// the `conformance` tag, so whoever built it meant to run it.
	if cfg.Origin == "" {
		t.Fatal("ELITEA_ADMINMCP_ORIGIN is not set (e.g. http://localhost:8082)")
	}
	return cfg
}

/* ── the personas ─────────────────────────────────────────────────────────── */

type persona struct {
	Role  string
	Email string
}

var personaPattern = regexp.MustCompile(`role:\s*'([a-z_]+)',\s*email:\s*'([^']+)'`)

// loadPersonas reads the built-in role personas from the fixture the browser
// journeys use, so the suite and the journeys cannot name different people.
func (cfg config) loadPersonas(t *testing.T) []persona {
	t.Helper()
	raw, err := os.ReadFile(cfg.PersonasFile)
	if err != nil {
		t.Fatalf("read the personas fixture: %v", err)
	}
	var personas []persona
	for _, match := range personaPattern.FindAllStringSubmatch(string(raw), -1) {
		personas = append(personas, persona{Role: match[1], Email: match[2]})
	}
	if len(personas) == 0 {
		t.Fatalf("%s names no persona: the fixture changed shape", cfg.PersonasFile)
	}
	return personas
}

/* ── the goldens ──────────────────────────────────────────────────────────── */

// golden is what the endpoint's own test holds for one built-in role: the
// scopes the consent page offers it, and the tool list that those scopes open.
type golden struct {
	Role          string   `json:"role"`
	GrantedScopes []string `json:"granted_scopes"`
	ToolsList     struct {
		Tools []map[string]any `json:"tools"`
	} `json:"tools/list"`
}

// loadGolden reads role_<role>.golden.json; ok is false for a role with no
// golden (emergency_access: its set holds no scope an agent could use).
func (cfg config) loadGolden(t *testing.T, name string) (golden, bool) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(cfg.GoldenDir, name+".golden.json"))
	if os.IsNotExist(err) {
		return golden{}, false
	}
	if err != nil {
		t.Fatalf("read golden %s: %v", name, err)
	}
	var loaded golden
	if err := json.Unmarshal(raw, &loaded); err != nil {
		t.Fatalf("parse golden %s: %v", name, err)
	}
	return loaded, true
}

/* ── the console of a person ──────────────────────────────────────────────── */

// console is a person's browser session used as the console does: the API
// calls the person makes about their own sessions, and the Audit Trail of the
// person who may read it.
type console struct {
	cfg     config
	api     *client.Client
	secrets *mcpclient.Secrets
	b       *browser.Browser
	persona persona
}

const devicesPath = "/api/v2/auth/native/devices"

// signInConsole signs the persona in to the console, as the web app does, and
// proves it with a call that needs the session.
func signInConsole(ctx context.Context, t *testing.T, cfg config, secrets *mcpclient.Secrets, who persona) *console {
	t.Helper()
	b := browser.New()
	start := cfg.Origin + "/auth/login?target_to=" + url.QueryEscape("/app/")
	// The drive ends at the SPA, which no strategy answers: its verdict is not
	// the proof, the authenticated call below is.
	if callback, _, _ := b.Drive(ctx, start, "deny", browser.Chooser("oidc"), browser.OIDCMock(who.Email)); callback != nil {
		t.Fatalf("console sign-in of %s ended at an app callback", who.Role)
	}
	api := client.New(cfg.Origin)
	api.HTTP = b.HTTPClient()
	c := &console{cfg: cfg, api: api, secrets: secrets, b: b, persona: who}
	if response := c.do(ctx, t, http.MethodGet, devicesPath); response.Status != http.StatusOK {
		t.Fatalf("console sign-in of %s did not authenticate: %s", who.Role, response)
	}
	return c
}

// do sends one request as the console and scans the answer for credentials.
func (c *console) do(ctx context.Context, t *testing.T, method, path string) *client.Response {
	t.Helper()
	response, err := c.api.Do(ctx, method, path, nil, nil)
	if err != nil {
		t.Fatalf("console %s %s: %v", method, strings.SplitN(path, "?", 2)[0], err)
	}
	if err := c.secrets.Scan("console "+method+" "+strings.SplitN(path, "?", 2)[0], response.Body); err != nil {
		t.Fatal(err)
	}
	return response
}

// device is one row of the person's device list.
type device struct {
	ID         string   `json:"id"`
	ClientID   string   `json:"client_id"`
	ClientName string   `json:"client_name"`
	DeviceName string   `json:"device_name"`
	Kind       string   `json:"kind"`
	Scopes     []string `json:"scopes"`
	Resource   *string  `json:"resource"`
	RevokedAt  *string  `json:"revoked_at"`
	Current    bool     `json:"current"`
}

func (c *console) devices(ctx context.Context, t *testing.T, includeRevoked bool) []device {
	t.Helper()
	path := devicesPath
	if includeRevoked {
		path += "?include_revoked=true"
	}
	response := c.do(ctx, t, http.MethodGet, path)
	if response.Status != http.StatusOK {
		t.Fatalf("the device list answered %s", response)
	}
	var body struct {
		Devices []device `json:"devices"`
	}
	if err := response.JSON(&body); err != nil {
		t.Fatal(err)
	}
	return body.Devices
}

func deviceByID(devices []device, id string) (device, bool) {
	index := slices.IndexFunc(devices, func(d device) bool { return d.ID == id })
	if index < 0 {
		return device{}, false
	}
	return devices[index], true
}

// auditRow is the part of a row of the Audit Trail the suite reads.
type auditRow struct {
	UserID     string  `json:"user_id"`
	Via        *string `json:"via"`
	MCPClient  *string `json:"mcp_client"`
	Tool       *string `json:"tool"`
	TraceID    *string `json:"trace_id"`
	PlanID     *string `json:"plan_id"`
	StatusCode *int    `json:"status_code"`
	Route      *string `json:"http_route"`
}

type auditPage struct {
	Rows  []auditRow `json:"rows"`
	Total int64      `json:"total"`
}

// agentRows reads the rows an MCP client made for one person, newest first.
func (c *console) agentRows(ctx context.Context, t *testing.T, userID string) auditPage {
	t.Helper()
	query := url.Values{"via": {"mcp"}, "user_id": {userID}, "limit": {"200"}, "sort_by": {"timestamp"}, "sort_order": {"desc"}}
	response := c.do(ctx, t, http.MethodGet, "/api/v2/elitea_core/audit/administration?"+query.Encode())
	if response.Status != http.StatusOK {
		t.Fatalf("the Audit Trail answered %s", response)
	}
	var page auditPage
	if err := response.JSON(&page); err != nil {
		t.Fatal(err)
	}
	return page
}

// waitFor polls until check holds or the deadline passes. The audit row of a
// call is written by the recorder, which is not part of the call's answer, so
// this is the one place the suite waits; it states what it waited for.
func waitFor(ctx context.Context, what string, limit time.Duration, check func() error) error {
	deadline := time.Now().Add(limit)
	for {
		err := check()
		if err == nil {
			return nil
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			return fmt.Errorf("%s: %w", what, err)
		}
		time.Sleep(500 * time.Millisecond)
	}
}
