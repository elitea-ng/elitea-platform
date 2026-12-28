//go:build conformance

package adminmcp_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/conformance/adminmcp/mcpclient"
)

// The protocol versions every role is run on (ADR-0064 decision 1).
var versions = []string{mcpclient.Version20260728, mcpclient.Version20250618}

// readCase is the read of one area: a tool of the list and the call the
// journey makes with it. view is what the answer must name ("" for a tool
// without views).
type readCase struct {
	tool string
	args map[string]any
	view string
	// permission is what the view's own route asks of the person (the
	// `permission` of the view in internal/agenticadmin/reads). The list is
	// cut by scope only, so a role can be offered a tool whose view it may not
	// read: the call then must be refused, and by that code.
	permission string
}

// readCases holds one read for every tool that reads an area. A tool in the
// golden that is in neither this table nor skippedTools fails the run, so a
// tool added to the endpoint cannot ship with no journey (#3828 extends this
// table for the plan tools).
var readCases = []readCase{
	{tool: "whoami"},
	{tool: "capabilities"},
	{tool: "read_users", args: map[string]any{"view": "accounts", "limit": 5}, view: "accounts", permission: "admin.auth.users"},
	{tool: "read_access", args: map[string]any{"view": "role_definitions"}, view: "role_definitions", permission: "access.roles.view"},
	{tool: "read_budgets", args: map[string]any{"view": "project_budgets", "limit": 5}, view: "project_budgets", permission: "models.admin.project_budgets.view"},
	{tool: "read_security", args: map[string]any{"view": "audit_event_types"}, view: "audit_event_types", permission: "models.admin.audit_trail.view"},
	{tool: "read_platform", args: map[string]any{"view": "email_settings"}, view: "email_settings", permission: "platform.email.manage"},
}

// loginSecretKeys are the keys of the relay login that no answer of
// read_platform holds: the password and the login name (a mailbox of a person).
// Only whether a login is set (relay_login_set) may be said.
var loginSecretKeys = []string{"password", "username"}

// holdsLoginKey reports the first key at any depth whose name is a login key.
func holdsLoginKey(value any) (string, bool) {
	switch typed := value.(type) {
	case map[string]any:
		for key, inner := range typed {
			for _, secret := range loginSecretKeys {
				if strings.Contains(strings.ToLower(key), secret) {
					return key, true
				}
			}
			if found, ok := holdsLoginKey(inner); ok {
				return found, true
			}
		}
	case []any:
		for _, inner := range typed {
			if found, ok := holdsLoginKey(inner); ok {
				return found, true
			}
		}
	}
	return "", false
}

// skippedTools are the tools of a list that no read of this suite calls, and
// why. explain_refusal needs the request id of a refused call.
var skippedTools = map[string]string{
	"explain_refusal": "needs the request id of a refused call; the refusal journey of #3828 calls it",
}

// isPlanTool says whether a tool belongs to the write family. The list the
// stack serves has them (writes are on in the stack), the read goldens do not.
func isPlanTool(name string) bool {
	return strings.HasPrefix(name, "plan_") || name == "show_plan" || name == "apply_plan" || name == "discard_plan"
}

func TestAdminMCPConformance(t *testing.T) {
	cfg := loadConfig(t)
	agent := mcpclient.New(cfg.Origin, cfg.ClientID)
	personas := cfg.loadPersonas(t)
	t.Logf("origin %s, client %s, %d personas", cfg.Origin, cfg.ClientID, len(personas))

	// The persona table and the goldens must agree: every built-in role has a
	// golden, and only emergency_access has one with no scope and no tool (its
	// set holds nothing an agent could use).
	for _, who := range personas {
		held, has := cfg.loadGolden(t, "role_"+who.Role)
		if !has {
			t.Fatalf("role %s has no tools/list golden", who.Role)
		}
		if empty := len(held.GrantedScopes) == 0; empty != (who.Role == "emergency_access") || (empty && len(held.ToolsList.Tools) != 0) {
			t.Fatalf("role %s: granted scopes %v and %d tools; only emergency_access holds none", who.Role, held.GrantedScopes, len(held.ToolsList.Tools))
		}
	}
	// The person who reads the Audit Trail signs in first.
	slices.SortStableFunc(personas, func(a, b persona) int {
		return boolRank(b.Role == "super_admin") - boolRank(a.Role == "super_admin")
	})
	if personas[0].Role != "super_admin" {
		t.Fatal("the personas fixture has no super_admin: nobody can read the Audit Trail")
	}

	suite := &suite{cfg: cfg, agent: agent, started: time.Now().UTC()}
	t.Run("discovery", func(t *testing.T) {
		ctx := within(t, time.Minute)
		found, err := agent.Discover(ctx)
		if err != nil {
			t.Fatalf("discovery: %v", err)
		}
		suite.found = found
	})
	if suite.found.TokenEndpoint == "" {
		t.Fatal("discovery did not finish: nothing after it can run")
	}

	passed := map[string]bool{}
	for _, who := range personas {
		passed[who.Role] = t.Run(who.Role, func(t *testing.T) { suite.persona(t, who) })
	}
	// The floor: every persona ran and finished. A subtest that returned
	// early records nothing, so a renamed or skipped one cannot pass quietly.
	for _, who := range personas {
		if !passed[who.Role] {
			t.Errorf("persona %s did not pass", who.Role)
		}
		if !suite.finished[who.Role] {
			t.Errorf("persona %s returned without reaching its last assertion", who.Role)
		}
	}
	if cfg.Evidence != "" {
		suite.writeEvidence(t)
	}
}

func boolRank(value bool) int {
	if value {
		return 1
	}
	return 0
}

func within(t *testing.T, limit time.Duration) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	t.Cleanup(cancel)
	return ctx
}

// suite carries what one persona hands the next.
type suite struct {
	cfg      config
	agent    *mcpclient.Agent
	found    mcpclient.Discovery
	started  time.Time
	auditor  *console
	finished map[string]bool
	evidence []personaEvidence
}

func (s *suite) persona(t *testing.T, who persona) {
	if s.finished == nil {
		s.finished = map[string]bool{}
	}
	want, _ := s.cfg.loadGolden(t, "role_"+who.Role)
	ctx := within(t, 6*time.Minute)
	person := signInConsole(ctx, t, s.cfg, s.agent.Secrets, who)
	if who.Role == "super_admin" {
		s.auditor = person
	}
	if s.auditor == nil {
		t.Fatal("the Audit Trail reader is not signed in")
	}
	record := personaEvidence{Role: who.Role, Email: who.Email}

	if len(want.GrantedScopes) == 0 {
		s.nothingToGrant(ctx, t, person, who)
		s.finished[who.Role] = true
		s.evidence = append(s.evidence, record)
		return
	}
	for index, version := range versions {
		t.Run(version, func(t *testing.T) {
			ctx := within(t, 4*time.Minute)
			revokeVia := "revoke"
			if index == 1 {
				revokeVia = "device_list"
			}
			journey := &journey{suite: s, who: who, want: want, person: person, version: version, revokeVia: revokeVia}
			journey.run(ctx, t)
			record.UserID = journey.userID
			record.Sessions = append(record.Sessions, journey.evidence())
		})
	}
	if s.cfg.Evidence != "" {
		record.Kept = s.keepSession(ctx, t, person, who, want)
	}
	s.finished[who.Role] = true
	s.evidence = append(s.evidence, record)
}

// nothingToGrant is the role that holds no scope an agent could use: the
// sign-in never reaches the client, and the page offers no box.
func (s *suite) nothingToGrant(ctx context.Context, t *testing.T, person *console, who persona) {
	t.Helper()
	done, err := s.agent.Authorize(ctx, s.found, mcpclient.SignIn{
		Browser: person.b, Persona: who.Email, Request: nil, SessionName: "conformance " + who.Role,
	})
	if !errors.Is(err, mcpclient.ErrNoCode) {
		t.Fatalf("%s: the sign-in of a role with no scope for an agent ended with %v, want a stop of the page", who.Role, err)
	}
	if done.Code != "" || len(done.Offered) != 0 {
		t.Fatalf("%s: the sign-in offered %v and gave a code: a role with nothing to grant was granted something", who.Role, done.Offered)
	}
	if done.Final == nil || done.Final.Status < 400 && len(done.Final.Forms) == 0 {
		t.Fatalf("%s: the sign-in stopped without a refusal or a consent page", who.Role)
	}
}

// journey is one session of one person on one version.
type journey struct {
	suite     *suite
	who       persona
	want      golden
	person    *console
	version   string
	revokeVia string

	session *mcpclient.Session
	userID  string
	name    string
	called  []string
	// held is the person's administration set, from whoami.
	held []string
	// refusedReads are the reads the role may not make: refused, and audited
	// as calls (counted in the Audit Trail), not matched by tool.
	refusedReads []string
}

func (j *journey) sessionName() string {
	return "conformance " + j.who.Role + " " + j.version
}

func (j *journey) run(ctx context.Context, t *testing.T) {
	j.name = j.sessionName()
	done := j.signIn(ctx, t, j.name)
	j.session = done

	/* ── the protocol ─────────────────────────────────────────────────── */
	if err := j.session.Handshake(ctx); err != nil {
		t.Fatalf("handshake on %s: %v", j.version, err)
	}
	j.refusedVersion(ctx, t)
	j.checkList(ctx, t)

	/* ── one read per area ────────────────────────────────────────────── */
	baseline := j.firstCall(ctx, t)
	j.reads(ctx, t)
	j.unlistedToolRefused(ctx, t)

	/* ── refresh keeps the session and its scopes ─────────────────────── */
	if err := j.session.Refresh(ctx); err != nil {
		t.Fatalf("refresh: %v", err)
	}
	j.callRead(ctx, t, "whoami")
	j.checkList(ctx, t)

	/* ── the session is in the person's device list ───────────────────── */
	j.checkDevice(ctx, t, false)

	/* ── every call is in the Audit Trail with the client ─────────────── */
	j.checkAudit(ctx, t, baseline)

	/* ── revocation ends the session ──────────────────────────────────── */
	j.revoke(ctx, t)
}

func (j *journey) signIn(ctx context.Context, t *testing.T, name string) *mcpclient.Session {
	t.Helper()
	s := j.suite
	done, err := s.agent.Authorize(ctx, s.found, mcpclient.SignIn{
		Browser: j.person.b, Persona: j.who.Email, Request: j.want.GrantedScopes, Grant: j.want.GrantedScopes, SessionName: name,
	})
	if err != nil {
		t.Fatalf("sign-in: %v", err)
	}
	if done.Consents != 1 {
		t.Fatalf("sign-in answered %d consent pages, want exactly 1", done.Consents)
	}
	// The page offers exactly the scopes the endpoint's own test holds for the
	// role: its read scopes and the personal data scope, and the write scopes
	// besides, which the golden leaves out.
	var offeredReads []string
	for _, scope := range done.Offered {
		if !strings.HasSuffix(scope, ":write") {
			offeredReads = append(offeredReads, scope)
		}
	}
	slices.Sort(offeredReads)
	if !slices.Equal(offeredReads, j.want.GrantedScopes) {
		t.Fatalf("the consent page offers %v (without writes), the golden grants %v", offeredReads, j.want.GrantedScopes)
	}
	session, err := s.agent.Exchange(ctx, s.found, done, j.version)
	if err != nil {
		t.Fatalf("code exchange: %v", err)
	}
	if !slices.Equal(session.Scopes, j.want.GrantedScopes) {
		t.Fatalf("the session holds %v, the person granted %v", session.Scopes, j.want.GrantedScopes)
	}
	return session
}

// refusedVersion sends a request that names a version the endpoint does not
// speak and expects the refusal that lists the ones it does.
func (j *journey) refusedVersion(ctx context.Context, t *testing.T) {
	t.Helper()
	session := *j.session
	session.Version = "2099-01-01"
	reply, err := session.Post(ctx, "tools/list", nil)
	if err != nil {
		t.Fatalf("unsupported version: %v", err)
	}
	if reply.Status != http.StatusBadRequest || reply.Error == nil || reply.Error.Code != -32022 {
		t.Fatalf("a request for an unknown version answered %d %+v, want 400 and -32022", reply.Status, reply.Error)
	}
	supported, _ := reply.Error.Data["supported"].([]any)
	for _, version := range versions {
		if !slices.Contains(supported, any(version)) {
			t.Fatalf("the refusal does not list %s among %v", version, supported)
		}
	}
}

// checkList holds the live tools/list to the golden of the role.
func (j *journey) checkList(ctx context.Context, t *testing.T) {
	t.Helper()
	live, err := j.session.ListTools(ctx)
	if err != nil {
		t.Fatalf("tools/list: %v", err)
	}
	byName := map[string]map[string]any{}
	var names []string
	for _, tool := range live {
		name, _ := tool["name"].(string)
		byName[name] = tool
		names = append(names, name)
	}
	var goldenNames []string
	for _, tool := range j.want.ToolsList.Tools {
		name, _ := tool["name"].(string)
		goldenNames = append(goldenNames, name)
		if !reflect.DeepEqual(byName[name], tool) {
			t.Errorf("tool %s of the live list differs from the golden of role %s (present %v)", name, j.who.Role, byName[name] != nil)
		}
	}
	// The stack has writes on: the live list adds the plan tools to the
	// golden's reads, and nothing else.
	for _, name := range names {
		if !slices.Contains(goldenNames, name) && !isPlanTool(name) {
			t.Errorf("the live list offers %s, which the golden of role %s does not and which is no plan tool", name, j.who.Role)
		}
	}
	// A golden of the list with writes on is held in full, in order.
	if withWrites, has := j.suite.cfg.loadGolden(t, "writes_on_role_"+j.who.Role); has {
		var expected []string
		for _, tool := range withWrites.ToolsList.Tools {
			name, _ := tool["name"].(string)
			expected = append(expected, name)
			if !reflect.DeepEqual(byName[name], tool) {
				t.Errorf("tool %s differs from the golden with writes on of role %s", name, j.who.Role)
			}
		}
		if !slices.Equal(names, expected) {
			t.Errorf("the live list is %v, the golden with writes on is %v", names, expected)
		}
	}
}

func (j *journey) firstCall(ctx context.Context, t *testing.T) int64 {
	t.Helper()
	result := j.callRead(ctx, t, "whoami")
	person, _ := result.Structured["person"].(map[string]any)
	j.userID, _ = person["user_id"].(string)
	if j.userID == "" {
		t.Fatal("whoami names no person")
	}
	client, _ := result.Structured["client"].(map[string]any)
	if client["id"] != j.suite.cfg.ClientID {
		t.Fatalf("whoami names client %v, want %s", client["id"], j.suite.cfg.ClientID)
	}
	if person["email"] != j.who.Email {
		t.Fatalf("whoami names another person than the one who signed in as %s", j.who.Role)
	}
	scopes := stringList(result.Structured["scopes"])
	slices.Sort(scopes)
	if !slices.Equal(scopes, j.want.GrantedScopes) {
		t.Fatalf("whoami names scopes %v, the person granted %v", scopes, j.want.GrantedScopes)
	}
	j.held = stringList(result.Structured["administration_set"])
	if len(j.held) == 0 {
		t.Fatalf("whoami names no administration set for %s", j.who.Role)
	}
	roles := stringList(result.Structured["roles"])
	if !slices.Contains(roles, j.who.Role) {
		t.Fatalf("whoami names roles %v, want %s among them", roles, j.who.Role)
	}
	// What the Audit Trail holds now is the baseline: the rows of the calls
	// that follow are counted from it.
	j.called, j.refusedReads = nil, nil
	var total int64
	if err := waitFor(ctx, "the first call's row in the Audit Trail", 30*time.Second, func() error {
		page := j.suite.auditor.agentRows(ctx, t, j.userID)
		if page.Total < 1 {
			return errors.New("no row yet")
		}
		total = page.Total
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return total
}

func stringList(value any) []string {
	items, _ := value.([]any)
	out := make([]string, 0, len(items))
	for _, item := range items {
		if text, ok := item.(string); ok {
			out = append(out, text)
		}
	}
	return out
}

// callRead calls one read tool and holds its answer to the case.
func (j *journey) callRead(ctx context.Context, t *testing.T, tool string) *mcpclient.ToolResult {
	t.Helper()
	index := slices.IndexFunc(readCases, func(c readCase) bool { return c.tool == tool })
	if index < 0 {
		t.Fatalf("no read case for tool %s", tool)
	}
	c := readCases[index]
	result, err := j.session.CallTool(ctx, c.tool, c.args)
	if err != nil {
		t.Fatalf("%s: %v", c.tool, err)
	}
	if c.permission != "" && !slices.Contains(j.held, c.permission) {
		// The role is offered the tool by its scope but does not hold what the
		// view's route asks: the call is refused, with that code and no data.
		if !result.IsError || result.Structured["code"] != "admin.permission_not_held" {
			t.Fatalf("%s: the role %s holds no %s, so the call must be refused admin.permission_not_held; got isError %v, code %v",
				c.tool, j.who.Role, c.permission, result.IsError, result.Structured["code"])
		}
		if _, has := result.Structured["data"]; has {
			t.Fatalf("%s: a refused read answered data", c.tool)
		}
		j.refusedReads = append(j.refusedReads, tool)
		return result
	}
	if result.IsError {
		t.Fatalf("%s is a refusal or a failure: code %v, and the role holds %s", c.tool, result.Structured["code"], c.permission)
	}
	if c.view != "" {
		if result.Structured["view"] != c.view {
			t.Fatalf("%s answered view %v, want %s", c.tool, result.Structured["view"], c.view)
		}
		if _, has := result.Structured["data"]; !has {
			t.Fatalf("%s answered no data", c.tool)
		}
	}
	if c.tool == "read_platform" {
		// The answer says whether a relay login is set and nothing of it: no
		// password and no login name, under any key, at any depth.
		if key, found := holdsLoginKey(result.Structured); found {
			t.Fatalf("%s answered the key %q: the relay login is never in the answer", c.tool, key)
		}
		data, _ := result.Structured["data"].(map[string]any)
		if _, has := data["relay_login_set"]; !has {
			t.Fatalf("%s answered no relay_login_set: %v", c.tool, data)
		}
	}
	j.called = append(j.called, tool)
	return result
}

// reads calls one read of every area the role's list covers.
func (j *journey) reads(ctx context.Context, t *testing.T) {
	t.Helper()
	for _, name := range j.listedNames(t) {
		if _, skipped := skippedTools[name]; skipped {
			continue
		}
		if name == "whoami" {
			continue // the first call
		}
		j.callRead(ctx, t, name)
	}
}

func (j *journey) listedNames(t *testing.T) []string {
	t.Helper()
	var names []string
	for _, tool := range j.want.ToolsList.Tools {
		names = append(names, tool["name"].(string))
	}
	for _, name := range names {
		if _, skipped := skippedTools[name]; skipped {
			continue
		}
		if !slices.ContainsFunc(readCases, func(c readCase) bool { return c.tool == name }) {
			t.Fatalf("the golden lists tool %s, which no read case calls and no skip explains", name)
		}
	}
	return names
}

// unlistedToolRefused calls the first read tool the role's list does not offer
// and expects the endpoint to refuse it: the list is what the session may call.
func (j *journey) unlistedToolRefused(ctx context.Context, t *testing.T) {
	t.Helper()
	names := j.listedNames(t)
	for _, c := range readCases {
		if slices.Contains(names, c.tool) {
			continue
		}
		reply, err := j.session.Post(ctx, "tools/call", map[string]any{"name": c.tool, "arguments": c.args})
		if err != nil {
			t.Fatalf("unlisted tool %s: %v", c.tool, err)
		}
		if reply.Status != http.StatusForbidden || !strings.Contains(reply.Header.Get("WWW-Authenticate"), "insufficient_scope") {
			t.Fatalf("the unlisted tool %s answered %d, want 403 insufficient_scope", c.tool, reply.Status)
		}
		return
	}
}

// checkDevice holds the session's row of the person's device list.
func (j *journey) checkDevice(ctx context.Context, t *testing.T, includeRevoked bool) device {
	t.Helper()
	row, has := deviceByID(j.person.devices(ctx, t, includeRevoked), j.session.DeviceID)
	if !has {
		t.Fatalf("the session is not in the device list of %s", j.who.Role)
	}
	if row.Kind != "mcp" || row.ClientID != j.suite.cfg.ClientID || row.DeviceName != j.name {
		t.Fatalf("the device row is kind %q, client %q, name %q", row.Kind, row.ClientID, row.DeviceName)
	}
	scopes := slices.Clone(row.Scopes)
	slices.Sort(scopes)
	if !slices.Equal(scopes, j.want.GrantedScopes) {
		t.Fatalf("the device row shows scopes %v, the person granted %v", scopes, j.want.GrantedScopes)
	}
	if row.Resource == nil || *row.Resource != j.suite.agent.Resource() {
		t.Fatalf("the device row names resource %v, want %s", row.Resource, j.suite.agent.Resource())
	}
	if !includeRevoked && row.RevokedAt != nil {
		t.Fatal("a live session is shown as revoked")
	}
	return row
}

// checkAudit holds the Audit Trail to the calls the session made after the
// baseline: the rows exist, were made through MCP, and name the client and
// the tool.
func (j *journey) checkAudit(ctx context.Context, t *testing.T, baseline int64) {
	t.Helper()
	// The calls after the baseline, and the refused one (it has its own row).
	expected := int64(len(j.called) + len(j.refusedReads))
	err := waitFor(ctx, "the rows of the session's calls in the Audit Trail", 30*time.Second, func() error {
		page := j.suite.auditor.agentRows(ctx, t, j.userID)
		if page.Total < baseline+expected {
			return fmt.Errorf("the Audit Trail holds %d rows of this person made through MCP, want at least %d", page.Total, baseline+expected)
		}
		for _, tool := range j.called {
			if !slices.ContainsFunc(page.Rows, func(row auditRow) bool {
				return row.Via != nil && *row.Via == "mcp" && row.MCPClient != nil && *row.MCPClient == j.suite.cfg.ClientID &&
					row.Tool != nil && *row.Tool == tool && row.UserID == j.userID
			}) {
				return fmt.Errorf("no row of via=mcp, client %s, tool %s", j.suite.cfg.ClientID, tool)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// revoke ends the session the way the journey says and holds the endpoint to
// it: the access token is refused, the refresh token is no longer good, and
// the device list shows the session as ended.
func (j *journey) revoke(ctx context.Context, t *testing.T) {
	t.Helper()
	before := j.session.Snapshot()
	switch j.revokeVia {
	case "revoke":
		response, err := j.session.Revoke(ctx)
		if err != nil {
			t.Fatalf("revoke: %v", err)
		}
		if response.Status != http.StatusOK {
			t.Fatalf("revoke answered %s", response)
		}
	case "device_list":
		response := j.person.do(ctx, t, http.MethodDelete, devicesPath+"/"+j.session.DeviceID)
		if response.Status != http.StatusOK && response.Status != http.StatusNoContent {
			t.Fatalf("removing the session from the device list answered %s", response)
		}
	default:
		t.Fatalf("unknown way to revoke: %s", j.revokeVia)
	}
	reply, err := j.session.PostWith(ctx, before, "tools/list", nil)
	if err != nil {
		t.Fatalf("a call after revocation: %v", err)
	}
	if reply.Status != http.StatusUnauthorized || !strings.Contains(reply.Header.Get("WWW-Authenticate"), `error="invalid_token"`) {
		t.Fatalf("a call after revocation answered %d, want 401 with invalid_token", reply.Status)
	}
	var refused *mcpclient.TokenRefused
	if err := j.session.RefreshWith(ctx, before); !errors.As(err, &refused) {
		t.Fatalf("the refresh token of a revoked session was accepted or failed another way: %v", err)
	}
	if row, has := deviceByID(j.person.devices(ctx, t, true), j.session.DeviceID); !has || row.RevokedAt == nil {
		t.Fatalf("the device list does not show the session as revoked (present %v)", has)
	}
	if _, has := deviceByID(j.person.devices(ctx, t, false), j.session.DeviceID); has {
		t.Fatal("the default device list still shows the revoked session")
	}
}

func (j *journey) evidence() sessionEvidence {
	return sessionEvidence{Version: j.version, DeviceID: j.session.DeviceID, Name: j.name, Scopes: j.session.Scopes, Tools: j.called, Ended: j.revokeVia}
}

/* ── the session kept for the browser journey ─────────────────────────────── */

// keepSession signs one more session in, makes one call so the list shows it
// in use, and leaves it for the browser journey (which ends it).
func (s *suite) keepSession(ctx context.Context, t *testing.T, person *console, who persona, want golden) *sessionEvidence {
	t.Helper()
	j := &journey{suite: s, who: who, want: want, person: person, version: mcpclient.Version20260728}
	j.name = "conformance " + who.Role + " kept for the browser"
	j.session = j.signIn(ctx, t, j.name)
	if err := j.session.Handshake(ctx); err != nil {
		t.Fatalf("handshake of the kept session: %v", err)
	}
	j.callRead(ctx, t, "whoami")
	j.checkDevice(ctx, t, false)
	kept := j.evidence()
	kept.Ended = ""
	return &kept
}

/* ── the evidence ─────────────────────────────────────────────────────────── */

type sessionEvidence struct {
	Version  string   `json:"version"`
	DeviceID string   `json:"device_id"`
	Name     string   `json:"name"`
	Scopes   []string `json:"scopes"`
	Tools    []string `json:"tools"`
	Ended    string   `json:"ended,omitempty"`
}

type personaEvidence struct {
	Role     string            `json:"role"`
	Email    string            `json:"email"`
	UserID   string            `json:"user_id,omitempty"`
	Sessions []sessionEvidence `json:"sessions"`
	Kept     *sessionEvidence  `json:"kept,omitempty"`
}

// writeEvidence records what the browser journey needs: who, which session,
// what it was granted. No token is in it and none can get in: it holds the
// fields above only.
func (s *suite) writeEvidence(t *testing.T) {
	t.Helper()
	document := map[string]any{
		"origin": s.cfg.Origin, "client_id": s.cfg.ClientID, "started": s.started.Format(time.RFC3339), "personas": s.evidence,
	}
	raw, err := json.MarshalIndent(document, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.agent.Secrets.Scan("the evidence file", raw); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(s.cfg.Evidence), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.cfg.Evidence, append(raw, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
}
