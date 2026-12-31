package eliteacore_test

// The fork handler asks for skills.create and tools.create when its body
// carries skills or toolkits (#4975). The check and the loops that write read
// the body in one way. These cases give the handler a pool that cannot connect:
// a refusal never reaches it, so a refusal needs no database.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/eliteacore"
)

const (
	forkRefusalTarget = "00000000-0000-0000-0000-000000000001"
	forkSkillEntry    = `{"name":"s","import_uuid":"u1"}`
	forkToolkitEntry  = `{"name":"t","type":"github","import_uuid":"u2"}`
	// forkUnreachableDSN names a port nothing listens on, so a request that is
	// not refused fails at its first query instead of hanging.
	forkUnreachableDSN = "postgres://nobody@127.0.0.1:1/none?connect_timeout=1"
)

// forkRefusalBodies are bodies that the loops read as carrying a skill or a
// toolkit to create, or as carrying none. `writes` is what the loops do.
var forkRefusalBodies = []struct {
	name   string
	body   string
	writes bool
}{
	{"a skill", `{"applications":[{"name":"a"}],"skills":[` + forkSkillEntry + `]}`, true},
	{"a toolkit", `{"applications":[{"name":"a"}],"toolkits":[` + forkToolkitEntry + `]}`, true},
	{"a toolkit with no type", `{"applications":[{"name":"a"}],"toolkits":[{"name":"t"}]}`, true},
	{"a toolkit whose type is not a string", `{"applications":[{"name":"a"}],"toolkits":[{"name":"t","type":5}]}`, true},
	{"a toolkit with a null type", `{"applications":[{"name":"a"}],"toolkits":[{"name":"t","type":null}]}`, true},
	{"bytes after the first value", `{"applications":[{"name":"a"}],"skills":[` + forkSkillEntry + `]} {"x":1}`, true},
	{"a key twice, the last one counts", `{"applications":[{"name":"a"}],"toolkits":[],"toolkits":[` + forkToolkitEntry + `]}`, true},
	{"a skill list that holds one object and one text", `{"applications":[{"name":"a"}],"skills":["x",` + forkSkillEntry + `]}`, true},

	// A fork of one skill or one toolkit has no agent (the Fork action of a skill or toolkit page).
	{"a skill and no agent", `{"applications":[],"skills":[` + forkSkillEntry + `]}`, true},
	{"a toolkit and no agent", `{"applications":[],"toolkits":[` + forkToolkitEntry + `]}`, true},

	{"no agent, no skills and no toolkits", `{"applications":[],"skills":[],"toolkits":[]}`, false},
	{"no agent and only a stand-in for a nested agent", `{"applications":[],"toolkits":[{"name":"n","type":"application"}]}`, false},
	{"no skills and no toolkits", `{"applications":[{"name":"a"}]}`, false},
	{"a stand-in for a nested agent", `{"applications":[{"name":"a"}],"toolkits":[{"name":"n","type":"application"}]}`, false},
	{"a toolkit entry that is not an object", `{"applications":[{"name":"a"}],"toolkits":["x",7,null]}`, false},
	{"a skills entry that is not an object", `{"applications":[{"name":"a"}],"skills":["x",7]}`, false},
	{"a key in another case", `{"applications":[{"name":"a"}],"Toolkits":[` + forkToolkitEntry + `],"SKILLS":[` + forkSkillEntry + `]}`, false},
	{"a toolkit and a skill nested in a version", `{"applications":[{"name":"a","versions":[{"name":"v","tools":[` + forkToolkitEntry + `],"skills":[` + forkSkillEntry + `]}]}]}`, false},
	{"the key set to null", `{"applications":[{"name":"a"}],"skills":null,"toolkits":null}`, false},
}

func forkRefusalHandler(t *testing.T, holds func(*http.Request, string) (bool, error)) *eliteacore.Handler {
	t.Helper()
	pool, err := pgxpool.New(context.Background(), forkUnreachableDSN)
	if err != nil {
		t.Fatalf("lazy pool: %v", err)
	}
	t.Cleanup(pool.Close)
	if holds == nil {
		return eliteacore.NewHandler(pool)
	}
	return eliteacore.NewHandler(pool, eliteacore.WithForkCreatePermissions(holds, true))
}

func forkRefusalDo(t *testing.T, handler *eliteacore.Handler, body string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(http.MethodPost, "/elitea_core/fork/prompt_lib/"+forkRefusalTarget, strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	forkRouter(handler, true).ServeHTTP(recorder, request)
	return recorder
}

func TestForkRefusesWhatTheCallerMayNotCreate(t *testing.T) {
	for _, tc := range forkRefusalBodies {
		t.Run(tc.name, func(t *testing.T) {
			var asked []string
			handler := forkRefusalHandler(t, func(_ *http.Request, permission string) (bool, error) {
				asked = append(asked, permission)
				return false, nil
			})
			recorder := forkRefusalDo(t, handler, tc.body)
			if tc.writes {
				if recorder.Code != http.StatusForbidden {
					t.Fatalf("status = %d, want 403; body=%s", recorder.Code, recorder.Body.String())
				}
				return
			}
			if recorder.Code == http.StatusForbidden || len(asked) != 0 {
				t.Fatalf("status = %d, asked %v: the loops write nothing here, so nothing is checked", recorder.Code, asked)
			}
		})
	}
}

func TestForkLetsACallerWhoMayCreateGoOn(t *testing.T) {
	for _, tc := range forkRefusalBodies {
		if !tc.writes {
			continue
		}
		t.Run(tc.name, func(t *testing.T) {
			handler := forkRefusalHandler(t, func(*http.Request, string) (bool, error) { return true, nil })
			if recorder := forkRefusalDo(t, handler, tc.body); recorder.Code == http.StatusForbidden {
				t.Fatalf("status = 403 for a caller who holds the permissions; body=%s", recorder.Body.String())
			}
		})
	}
}

func TestForkWithoutTheCheckRefusesSkillsAndToolkits(t *testing.T) {
	for _, tc := range forkRefusalBodies {
		if !tc.writes {
			continue
		}
		t.Run(tc.name, func(t *testing.T) {
			if recorder := forkRefusalDo(t, forkRefusalHandler(t, nil), tc.body); recorder.Code != http.StatusForbidden {
				t.Fatalf("status = %d, want 403 from a handler built with no check", recorder.Code)
			}
		})
	}
}

func TestForkAnswersAFailedPermissionReadWithARefusal(t *testing.T) {
	handler := forkRefusalHandler(t, func(*http.Request, string) (bool, error) { return false, context.DeadlineExceeded })
	body := `{"applications":[{"name":"a"}],"skills":[` + forkSkillEntry + `]}`
	if recorder := forkRefusalDo(t, handler, body); recorder.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", recorder.Code)
	}
}

// allowForkCreates is the answer of a caller who holds every create permission.
// The fork tests that are not about the check build their handler with it: a
// handler built with no check refuses a body that carries skills or toolkits.
func allowForkCreates(*http.Request, string) (bool, error) { return true, nil }

// A body that asks for nothing keeps the answer it always had, with or without an agent.
func TestForkWithNothingToWriteAnswersTheEmptyEnvelope(t *testing.T) {
	handler := forkRefusalHandler(t, func(*http.Request, string) (bool, error) { return false, nil })
	for _, body := range []string{`{"applications":[]}`, `{"applications":[],"skills":[],"toolkits":[]}`} {
		if recorder := forkRefusalDo(t, handler, body); recorder.Code != http.StatusCreated {
			t.Fatalf("body %s: status = %d, want 201", body, recorder.Code)
		}
	}
}

// A skill with no agent that names the target project as its own is refused:
// the copy would be written over the source skill.
func TestForkOfASkillIntoItsOwnProjectIsRefused(t *testing.T) {
	handler := forkRefusalHandler(t, allowForkCreates)
	for _, key := range []string{"project_id", "owner_id"} {
		body := `{"applications":[],"skills":[{"name":"s","import_uuid":"u1","` + key + `":"` + forkRefusalTarget + `","versions":[{"name":"base","instructions":"x"}]}]}`
		recorder := forkRefusalDo(t, handler, body)
		if recorder.Code != http.StatusBadRequest {
			t.Fatalf("%s: status = %d, want 400 (nothing was forked); body=%s", key, recorder.Code, recorder.Body.String())
		}
		if !strings.Contains(recorder.Body.String(), "a skill is not forked into the project it is in") {
			t.Fatalf("%s: the answer does not give the reason: %s", key, recorder.Body.String())
		}
	}
}
