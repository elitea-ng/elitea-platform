package main

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// routerOf answers by method-less path with a fixed status and body, and notes
// the credential each request carried.
type routerOf struct {
	status map[string]int
	body   map[string]string
	bearer map[string]string
}

func (r *routerOf) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if r.bearer != nil {
		r.bearer[req.URL.Path] = req.Header.Get("Authorization")
	}
	code, ok := r.status[req.URL.Path]
	if !ok {
		code = http.StatusNotFound
	}
	w.WriteHeader(code)
	_, _ = w.Write([]byte(r.body[req.URL.Path]))
}

func healthyRouter() *routerOf {
	list := projectListPath(selfCheckTarget{PublicProjectID: objectids.ProjectIDFromTestNumber(7)})
	return &routerOf{
		status: map[string]int{"/healthz": 200, "/readyz": 200, list: 200},
		body:   map[string]string{list: `[{"id":"a"}]`},
		bearer: map[string]string{},
	}
}

func TestSelfCheckCallsPassOnAHealthyRouter(t *testing.T) {
	target := selfCheckTarget{PublicProjectID: objectids.ProjectIDFromTestNumber(7), Log: slog.Default()}
	h := healthyRouter()
	target.Handler = h
	for _, call := range selfCheckCalls {
		if call.want == http.StatusUnauthorized {
			continue // the router above answers 200 for the route; it has no auth middleware
		}
		require.Empty(t, runSelfCheckCall(target, call, "elitea_pat_1_secret"), call.name)
	}
	require.Equal(t, "Bearer elitea_pat_1_secret", h.bearer[projectListPath(target)], "the call of the test identity carries the token")
}

func TestSelfCheckCallFailsWhenTheRouteAnswersWrongly(t *testing.T) {
	target := selfCheckTarget{PublicProjectID: objectids.ProjectIDFromTestNumber(7), Log: slog.Default()}
	h := healthyRouter()
	h.status[projectListPath(target)] = http.StatusInternalServerError
	h.body[projectListPath(target)] = `{"error":"boom"}`
	target.Handler = h
	var identity selfCheckCall
	for _, c := range selfCheckCalls {
		if c.token {
			identity = c
		}
	}
	detail := runSelfCheckCall(target, identity, "t")
	require.Contains(t, detail, "answered 500")
	require.Contains(t, detail, "boom", "the start of an error body is in the reason")

	// A body that is not a list fails the call even with status 200.
	h.status[projectListPath(target)] = 200
	h.body[projectListPath(target)] = `{"items":[]}`
	require.Contains(t, runSelfCheckCall(target, identity, "t"), "not a JSON array")
}

func TestSelfCheckCallRefusesAWithoutCredentialRequestThatIsAnswered(t *testing.T) {
	target := selfCheckTarget{PublicProjectID: objectids.ProjectIDFromTestNumber(7), Log: slog.Default()}
	target.Handler = healthyRouter() // answers 200 with no credential: the auth middleware is missing
	var open selfCheckCall
	for _, c := range selfCheckCalls {
		if !c.token && c.want == http.StatusUnauthorized {
			open = c
		}
	}
	require.NotEmpty(t, open.name, "the list has a call that must be refused without a credential")
	require.Contains(t, runSelfCheckCall(target, open, ""), "answered 200, want 401")
}

func TestSelfCheckHookIsNotSetInAServingProcess(t *testing.T) {
	require.Nil(t, selfCheckHook, "run() serves unless the selfcheck command set the hook")
}

func TestSelfCheckLinesAreJSON(t *testing.T) {
	var out bytes.Buffer
	require.NoError(t, writeSelfCheckLine(&out, selfCheckLine{Check: "x", OK: false, Detail: "d"}))
	var back selfCheckLine
	require.NoError(t, json.Unmarshal(bytes.TrimSpace(out.Bytes()), &back))
	require.Equal(t, selfCheckLine{Check: "x", Detail: "d"}, back)
}

func TestSelfCheckBodyHintNeverShowsAToken(t *testing.T) {
	require.Equal(t, "", bodyHint([]byte("bad elitea_pat_1_abc")))
	require.Equal(t, ": nope", bodyHint([]byte(" nope ")))
	require.LessOrEqual(t, len(bodyHint([]byte(strings.Repeat("x", 500)))), 130)
}

func TestRunSelfCheckNeedsARouterAndADatabase(t *testing.T) {
	var out bytes.Buffer
	require.Error(t, runSelfCheck(context.Background(), selfCheckTarget{}, &out))
}

// The evaluation orchestrator picks up every created or stale run of the
// database it is given and runs it. The self-check composes this root on the
// copy of the upgrade and must change nothing there, so run() starts it only
// when the selfcheck hook is not set. A source test, because the call sits in
// the middle of a composition root that no unit test builds.
func TestTheEvaluationOrchestratorIsNotStartedByTheSelfCheck(t *testing.T) {
	raw, err := os.ReadFile("main.go")
	require.NoError(t, err)
	text := string(raw)
	i := strings.Index(text, "orchestrator.Start(ctx)")
	require.Positive(t, i, "the call moved: update this test")
	window := text[max(0, i-200):i]
	require.Contains(t, window, "if selfCheckHook == nil {", "orchestrator.Start must sit behind the selfcheck hook check")
}

// The service must read the window from the database. Only the self-check, whose
// copy of the database was made inside the window, reads it as closed.
func TestTheServiceReadsTheMaintenanceWindowFromTheDatabase(t *testing.T) {
	if selfCheckMaintenanceState() != nil {
		t.Fatal("the service was given a maintenance state of its own")
	}
	selfCheckHook = func(context.Context, selfCheckTarget) error { return nil }
	t.Cleanup(func() { selfCheckHook = nil })
	state := selfCheckMaintenanceState()
	if state == nil {
		t.Fatal("the self-check reads the open window of the copy")
	}
	if window, err := state(context.Background()); err != nil || window.Enabled {
		t.Fatalf("window = %+v, %v; want closed", window, err)
	}
}

// The self-check composes the root on the copy that becomes the live database,
// so the work that writes on its own (the cleanup reconcilers and the hidden
// project of the admin assistant) does not start under it. Both sit in hooks the
// router calls, in the middle of a composition root no unit test builds, so the
// test reads the source: each hook begins with the check.
func TestTheSelfCheckStartsNoBackgroundWriters(t *testing.T) {
	require.True(t, backgroundWorkMayStart(), "the service starts its background work")
	selfCheckHook = func(context.Context, selfCheckTarget) error { return nil }
	t.Cleanup(func() { selfCheckHook = nil })
	require.False(t, backgroundWorkMayStart(), "the self-check starts none")

	raw, err := os.ReadFile("main.go")
	require.NoError(t, err)
	text := string(raw)
	for _, hook := range []string{
		"startDeletionReconciler := func(provisioner *projectprovisioning.Provisioner) {",
		"startToolkitReconciler := func(journal *toolkitcleanup.Journal) {",
	} {
		i := strings.Index(text, hook)
		require.Positive(t, i, "the hook moved: update this test: %s", hook)
		require.True(t, strings.HasPrefix(text[i+len(hook):], "\n\t\tif !backgroundWorkMayStart() {\n\t\t\treturn\n\t\t}"),
			"the hook must begin with the check: %s", hook)
	}
	i := strings.Index(text, "go ensureAdminAssistantProject(")
	require.Positive(t, i)
	require.Contains(t, text[max(0, i-900):i], "backgroundWorkMayStart()", "the hidden project is made by the same hook")
}
