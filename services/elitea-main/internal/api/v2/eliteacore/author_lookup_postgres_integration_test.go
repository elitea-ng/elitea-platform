package eliteacore_test

// The author card is keyed by an author id alone, so the handler decides what
// the caller may learn from how the two relate: the e-mail and the counts
// belong to the author and to the people who share a project with them.
//
// Requires a PostgreSQL service (ELITEA_TEST_DATABASE_URL).

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/eliteacore"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

const (
	authorA   = "00000000-0000-0000-0000-000000000010" // the author: member of projects 1, 7 and 8
	callerB   = "00000000-0000-0000-0000-000000000011" // shares project 7 with the author
	callerC   = "00000000-0000-0000-0000-000000000012" // member of project 9 only: shares nothing
	callerD   = "00000000-0000-0000-0000-000000000013" // member of nothing
	callerE   = "00000000-0000-0000-0000-000000000014" // member of the public project (1) only
	authorMax = 100                                    // eliteacore.authorCountedProjectsMax
)

func authorLookupPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	return newConvertedPool(t, 2, 3, 7, 9)
}

func authorExec(t *testing.T, pool *pgxpool.Pool, statement string, args ...any) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), statement, args...); err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
}

// seedAuthorTenant creates the tenant tables the counts read and gives the
// author `apps` agents (the last `pipelines` of them pipelines), `toolkits`
// toolkits and `collections` collections in project p.
func seedAuthorTenant(t *testing.T, pool *pgxpool.Pool, project, apps, pipelines, toolkits, collections int) {
	t.Helper()
	schema := schemaOf(project)
	authorExec(t, pool, fmt.Sprintf(`
DROP SCHEMA IF EXISTS %[1]s CASCADE;
CREATE SCHEMA %[1]s;
CREATE TABLE %[1]s.applications (id serial PRIMARY KEY, name varchar NOT NULL DEFAULT 'a', meta jsonb);
CREATE TABLE %[1]s.application_versions (
    id serial PRIMARY KEY, application_id integer NOT NULL, author_id uuid NOT NULL,
    agent_type varchar NOT NULL DEFAULT 'openai');
CREATE TABLE %[1]s.elitea_tools (id serial PRIMARY KEY, author_id uuid NOT NULL);`, schema))
	for i := 0; i < apps; i++ {
		agentType := "openai"
		if i >= apps-pipelines {
			agentType = "pipeline"
		}
		authorExec(t, pool, fmt.Sprintf(`
WITH a AS (INSERT INTO %[1]s.applications DEFAULT VALUES RETURNING id)
INSERT INTO %[1]s.application_versions (application_id, author_id, agent_type)
SELECT id, $1, $2 FROM a`, schema), objectids.UserIDFromTestNumber(10), agentType)
	}
	for i := 0; i < toolkits; i++ {
		authorExec(t, pool, fmt.Sprintf(`INSERT INTO %s.elitea_tools (author_id) VALUES ('00000000-0000-0000-0000-000000000010')`, schema))
	}
	if collections > 0 {
		authorExec(t, pool, fmt.Sprintf(`CREATE TABLE %s.prompt_collections (id serial PRIMARY KEY, author_id uuid NOT NULL)`, schema))
		for i := 0; i < collections; i++ {
			authorExec(t, pool, fmt.Sprintf(`INSERT INTO %s.prompt_collections (author_id) VALUES ('00000000-0000-0000-0000-000000000010')`, schema))
		}
	}
}

func seedAuthorUniverse(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	authorExec(t, pool, `
CREATE SCHEMA IF NOT EXISTS centry;
CREATE TABLE IF NOT EXISTS public.auth_core__user (id uuid PRIMARY KEY DEFAULT gen_random_uuid(), email text UNIQUE, name text);
CREATE TABLE IF NOT EXISTS public.auth_core__project_user_role (
    id serial PRIMARY KEY, project_id uuid NOT NULL, user_id uuid NOT NULL, role_id uuid NOT NULL DEFAULT 1,
    UNIQUE (project_id, user_id, role_id));
CREATE TABLE IF NOT EXISTS centry.social_users (id serial PRIMARY KEY, user_id uuid NOT NULL UNIQUE, avatar varchar, description varchar);
INSERT INTO public.auth_core__user (id, email, name) VALUES
    ('00000000-0000-0000-0000-000000000010', 'author@example.test', 'Author A'),
    ('00000000-0000-0000-0000-000000000011', 'colleague@example.test', 'Colleague B'),
    ('00000000-0000-0000-0000-000000000012', 'stranger@example.test', 'Stranger C'),
    ('00000000-0000-0000-0000-000000000013', 'loner@example.test', 'Loner D'),
    ('00000000-0000-0000-0000-000000000014', 'enrolled@example.test', 'Enrolled E');
INSERT INTO centry.social_users (user_id, avatar, description) VALUES ('00000000-0000-0000-0000-000000000010', 'avatar-a', 'about A');
`)
	authorExec(t, pool, `INSERT INTO public.auth_core__project_role (project_id, name) VALUES ($1, 'member') ON CONFLICT DO NOTHING`, projectOf(1))
	authorExec(t, pool, `
INSERT INTO public.auth_core__project_user_role (project_id, user_id, role_id)
SELECT v.project_id, v.user_id, (SELECT id FROM public.auth_core__project_role WHERE project_id = $1 AND name = 'member')
  FROM (VALUES ($1::uuid, '00000000-0000-0000-0000-000000000010'::uuid), ($2::uuid, '00000000-0000-0000-0000-000000000010'::uuid), ($3::uuid, '00000000-0000-0000-0000-000000000010'::uuid), ($2::uuid, '00000000-0000-0000-0000-000000000011'::uuid), ($4::uuid, '00000000-0000-0000-0000-000000000012'::uuid), ($1::uuid, '00000000-0000-0000-0000-000000000014'::uuid)) AS v(project_id, user_id)`,
		projectOf(1), projectOf(7), projectOf(8), projectOf(9))
	// Project 7: 2 agents (one a pipeline), 1 toolkit, 2 collections.
	seedAuthorTenant(t, pool, 7, 2, 1, 1, 2)
	// Project 8: 1 agent, 3 toolkits, no collections table at all.
	seedAuthorTenant(t, pool, 8, 1, 0, 3, 0)
	// Project 1 is the public project (PUBLIC_PROJECT_ID defaults to 1). Sign-up
	// enrolment can put every user in it, so sharing it makes nobody a
	// colleague; the author's own card still counts it.
	seedAuthorTenant(t, pool, 1, 5, 0, 5, 0)
}

type authorCard map[string]any

func fetchAuthor(t *testing.T, pool *pgxpool.Pool, caller auth.User, target string) (int, authorCard) {
	t.Helper()
	router := chi.NewRouter()
	router.Get("/elitea_core/author/prompt_lib/{authorID}", eliteacore.NewHandler(pool).Author)
	request := httptest.NewRequest(http.MethodGet, "/elitea_core/author/prompt_lib/"+target, nil)
	request = request.WithContext(auth.ContextWithUser(request.Context(), caller))
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, request)
	var card authorCard
	if recorder.Code == http.StatusOK {
		if err := json.Unmarshal(recorder.Body.Bytes(), &card); err != nil {
			t.Fatalf("decode %q: %v", recorder.Body.String(), err)
		}
	}
	return recorder.Code, card
}

func session(id string) auth.User {
	return auth.User{ID: id, UserID: id, AuthType: "session"}
}

func (c authorCard) counts() [4]int {
	n := func(key string) int { v, _ := c[key].(float64); return int(v) }
	return [4]int{n("total_applications"), n("total_pipelines"), n("total_toolkits"), n("total_collections")}
}

func TestAuthorCardTellsEachCallerOnlyWhatTheirRelationAllows(t *testing.T) {
	t.Setenv("PUBLIC_PROJECT_ID", "1")
	pool := authorLookupPool(t)
	seedAuthorUniverse(t, pool)

	t.Run("the author sees everything across all their projects", func(t *testing.T) {
		code, card := fetchAuthor(t, pool, session(authorA), authorA)
		if code != http.StatusOK || card["email"] != "author@example.test" {
			t.Fatalf("status %d card %v, want 200 with the author's own e-mail", code, card)
		}
		// projects 1 + 7 + 8: agents 5+1+1, pipelines 0+1+0 (7's second agent), toolkits 5+1+3, collections 2.
		if got, want := card.counts(), [4]int{5 + 1 + 1, 1, 5 + 1 + 3, 2}; got != want {
			t.Fatalf("counts = %v, want %v", got, want)
		}
	})

	t.Run("a colleague gets the e-mail and the counts of the shared project only", func(t *testing.T) {
		code, card := fetchAuthor(t, pool, session(callerB), authorA)
		if code != http.StatusOK || card["email"] != "author@example.test" {
			t.Fatalf("status %d card %v, want 200 with the e-mail", code, card)
		}
		// Project 7 only: one non-pipeline agent, one pipeline, one toolkit, two collections.
		if got, want := card.counts(), [4]int{1, 1, 1, 2}; got != want {
			t.Fatalf("counts = %v, want %v; projects 1 and 8 are not shared", got, want)
		}
		if card["name"] != "Author A" || card["avatar"] != "avatar-a" {
			t.Fatalf("profile fields missing: %v", card)
		}
	})

	for _, stranger := range []struct{ name, id string }{
		{"member elsewhere", callerC}, {"member of nothing", callerD}, {"fellow member of the public project only", callerE},
	} {
		t.Run(stranger.name+" gets no e-mail key and zero counts", func(t *testing.T) {
			code, card := fetchAuthor(t, pool, session(stranger.id), authorA)
			if code != http.StatusOK {
				t.Fatalf("status = %d, want 200", code)
			}
			if _, present := card["email"]; present {
				t.Fatalf("the e-mail key is present for a caller who shares no project: %v", card)
			}
			if got := card.counts(); got != [4]int{} {
				t.Fatalf("counts = %v, want zeros: the public project is not shared with this caller", got)
			}
			if card["name"] != "Author A" {
				t.Fatalf("the public profile is still served: %v", card)
			}
		})
	}

	t.Run("a token principal is held to the same rule as a session", func(t *testing.T) {
		token := auth.User{ID: callerC, UserID: callerC, TokenID: objectids.TokenIDFromTestNumber(5).String(), AuthType: "token"}
		code, card := fetchAuthor(t, pool, token, authorA)
		if _, present := card["email"]; code != http.StatusOK || present {
			t.Fatalf("status %d card %v, want 200 without an e-mail", code, card)
		}
		colleague := auth.User{ID: callerB, UserID: callerB, TokenID: objectids.TokenIDFromTestNumber(6).String(), AuthType: "token"}
		if _, card := fetchAuthor(t, pool, colleague, authorA); card["email"] != "author@example.test" {
			t.Fatalf("a token owned by a colleague lost the e-mail: %v", card)
		}
	})

	t.Run("an unknown id, a non-number and a stranger's author are not told apart by status", func(t *testing.T) {
		stranger := session(callerC)
		for _, target := range []string{"999", "0", "-3", "abc", "99999999999999999999", authorA} {
			if code, _ := fetchAuthor(t, pool, stranger, target); code != http.StatusOK {
				t.Fatalf("author %q answered %d, want the same 200 as every other id", target, code)
			}
		}
		if _, card := fetchAuthor(t, pool, stranger, "999"); len(card) != 0 {
			t.Fatalf("an unknown id answered %v, want the empty object", card)
		}
	})

	t.Run("a principal with no owning user is refused", func(t *testing.T) {
		orphan := auth.User{ID: objectids.TokenIDFromTestNumber(5).String(), TokenID: objectids.TokenIDFromTestNumber(9).String(), AuthType: "token"}
		if code, _ := fetchAuthor(t, pool, orphan, authorA); code != http.StatusForbidden {
			t.Fatalf("status = %d, want 403", code)
		}
	})
}

// The work one request can cause is bounded: an author in more projects than
// the cap is counted over the lowest-numbered ones.
func TestAuthorCardCountsAtMostTheCapOfSharedProjects(t *testing.T) {
	pool := authorLookupPool(t)
	authorExec(t, pool, `
CREATE SCHEMA IF NOT EXISTS centry;
CREATE TABLE IF NOT EXISTS public.auth_core__user (id uuid PRIMARY KEY DEFAULT gen_random_uuid(), email text UNIQUE, name text);
CREATE TABLE IF NOT EXISTS public.auth_core__project_user_role (
    id serial PRIMARY KEY, project_id uuid NOT NULL, user_id uuid NOT NULL, role_id uuid NOT NULL DEFAULT 1,
    UNIQUE (project_id, user_id, role_id));
CREATE TABLE IF NOT EXISTS centry.social_users (id serial PRIMARY KEY, user_id uuid NOT NULL UNIQUE, avatar varchar, description varchar);
INSERT INTO public.auth_core__user (id, email, name) VALUES ('00000000-0000-0000-0000-000000000010', 'author@example.test', 'Author A');`)
	for i := 0; i < authorMax+20; i++ {
		project := 2000 + i
		authorExec(t, pool, `INSERT INTO public.auth_core__project_role (project_id, name) VALUES ($1, 'member') ON CONFLICT DO NOTHING`, projectOf(project))
		authorExec(t, pool, `
INSERT INTO public.auth_core__project_user_role (project_id, user_id, role_id)
SELECT $1, '00000000-0000-0000-0000-000000000010', id FROM public.auth_core__project_role WHERE project_id = $1 AND name = 'member'`, projectOf(project))
		schema := schemaOf(project)
		authorExec(t, pool, fmt.Sprintf(`CREATE SCHEMA %[1]s;
CREATE TABLE %[1]s.applications (id serial PRIMARY KEY, meta jsonb);
CREATE TABLE %[1]s.application_versions (id serial PRIMARY KEY, application_id integer, author_id uuid, agent_type varchar);
CREATE TABLE %[1]s.elitea_tools (id serial PRIMARY KEY, author_id uuid NOT NULL);
INSERT INTO %[1]s.elitea_tools (author_id) VALUES ('00000000-0000-0000-0000-000000000010');`, schema))
	}
	code, card := fetchAuthor(t, pool, session(authorA), authorA)
	if code != http.StatusOK {
		t.Fatalf("status = %d", code)
	}
	if got := card.counts()[2]; got != authorMax {
		t.Fatalf("toolkits counted = %d, want the cap %d", got, authorMax)
	}
}
