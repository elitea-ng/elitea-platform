package repos

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/safety"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/chatdiscovery"
)

type searchItem struct{ kind, name, description, tag string }

// seedSearchItems adds items to project 1, numbered from first.
func seedSearchItems(t *testing.T, pool *pgxpool.Pool, first int, items []searchItem) {
	t.Helper()
	var ids, versions, kinds, names, descriptions, tags []string
	for i, item := range items {
		ids = append(ids, objectids.ApplicationIDFromTestNumber(uint64(first+i)).String())
		versions = append(versions, objectids.ApplicationVersionIDFromTestNumber(uint64(first+i)).String())
		kinds = append(kinds, item.kind)
		names = append(names, item.name)
		descriptions = append(descriptions, item.description)
		tags = append(tags, item.tag)
	}
	for _, statement := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO p_00000000000000000000000000000001.applications (id, name, description, owner_id, created_at, updated_at)
SELECT id::uuid, name, description, '00000000-0000-0000-0000-000000000001', now() AT TIME ZONE 'utc', now() AT TIME ZONE 'utc'
FROM unnest($1::text[], $2::text[], $3::text[]) AS item(id, name, description)`, []any{ids, names, descriptions}},
		{`INSERT INTO p_00000000000000000000000000000001.application_versions (id, application_id, name, status, author_id, llm_settings, instructions, agent_type, meta, created_at)
SELECT version::uuid, id::uuid, 'base', 'draft', '00000000-0000-0000-0000-000000000011', '{}'::jsonb, '', kind, '{}'::jsonb, now() AT TIME ZONE 'utc'
FROM unnest($1::text[], $2::text[], $3::text[]) AS item(version, id, kind)`, []any{versions, ids, kinds}},
		{`INSERT INTO p_00000000000000000000000000000001.tags (id, name)
SELECT gen_random_uuid(), tag FROM (SELECT DISTINCT tag FROM unnest($1::text[]) AS item(tag) WHERE tag <> '') AS wanted`, []any{tags}},
		{`INSERT INTO p_00000000000000000000000000000001.application_version_tag_association (version_id, tag_id)
SELECT item.version::uuid, t.id FROM unnest($1::text[], $2::text[]) AS item(version, tag)
JOIN p_00000000000000000000000000000001.tags AS t ON t.name = item.tag`, []any{versions, tags}},
	} {
		if _, err := pool.Exec(t.Context(), tq(statement.sql), statement.args...); err != nil {
			t.Fatalf("seed search items: %v", err)
		}
	}
}

func TestPostgresSearchCapabilitiesByWords(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	seedOrchestratorCapabilitiesPostgresFixture(t, pool)
	if _, err := pool.Exec(t.Context(), tq(`UPDATE p_00000000000000000000000000000001.application_versions SET name = 'base'`)); err != nil {
		t.Fatal(err)
	}
	repo, err := NewOrchestratorCapabilitiesRepository(pool)
	if err != nil {
		t.Fatal(err)
	}
	seedSearchItems(t, pool, 5000, []searchItem{
		{"agent", "Email Sender", "", ""},
		{"agent", "Invoice Checker", "Helper", ""},
		{"pipeline", "Quarterly numbers", "Compares CI/CD spending with the invoice of the vendor.", "money"},
		{"agent", "Zeta Translator", "Translates a text.", "language"},
		{"agent", "Alpha Translator", "Translates a text.", "language"},
		{"agent", "Помічник із рахунками", "Перевіряє рахунки постачальників.", ""},
	})
	actor := 11
	search := func(query string, change ...func(*agentexecutionapp.SearchCapabilitiesRequest)) []string {
		t.Helper()
		req := agentexecutionapp.SearchCapabilitiesRequest{
			ProjectID: pn(1), ActorUserID: objectids.UserIDFromTestNumber(uint64(actor)), Query: query,
			Kinds: []string{"agent", "pipeline"}, Limit: agentexecutionapp.GovernedSearchRows, Mode: chatdiscovery.ModeGoverned,
		}
		for _, apply := range change {
			apply(&req)
		}
		out, err := repo.SearchCapabilities(t.Context(), req)
		if err != nil {
			t.Fatalf("search %q: %v", query, err)
		}
		names := []string{}
		for _, item := range out.Items {
			if !item.ID.Valid() || !item.VersionID.Valid() || item.Trust != "trusted" {
				t.Errorf("%q: row %+v", query, item)
			}
			names = append(names, item.Name)
		}
		if int(out.TotalMatching) < len(names) || (len(names) < req.Limit && int(out.TotalMatching) != len(names)) {
			t.Errorf("%q: %d matching of %d rows", query, out.TotalMatching, len(names))
		}
		return names
	}
	for _, tt := range []struct {
		query string
		want  []string
	}{
		{"send mail", []string{"Email Sender"}},                                                     // word order and parts of words
		{"checker for an invoice", []string{"Invoice Checker", "Quarterly numbers"}},                // the name weighs more; found although its description says nothing
		{"I need something that checks invoices", []string{"Invoice Checker", "Quarterly numbers"}}, // words that no field has
		{"translator", []string{"Alpha Translator", "Zeta Translator"}},                             // a tie goes to the name
		{"money", []string{"Quarterly numbers"}},                                                    // a tag
		{"ci cd", []string{"Quarterly numbers"}},                                                    // punctuation inside a description
		{"рахунок", []string{"Помічник із рахунками"}},                                              // another language, another ending
		{"!!! & | :* '", []string{}},                                                                // no word at all
		{"nothingmatches", []string{}},                                                              //
		{"'); DROP TABLE x; --", []string{}},                                                        // text, never SQL
		{"", []string{"Alpha Translator", "Email Sender", "Invoice Checker", "Quarterly numbers", "Support Agent", "Triage Pipeline", "Zeta Translator", "Помічник із рахунками"}},
	} {
		if got := search(tt.query); !slices.Equal(got, tt.want) {
			t.Errorf("search %q = %q, want %q", tt.query, got, tt.want)
		}
	}
	// A stopped agent is not found, not listed and not among the names.
	repo.WithSuspensionGate(fixedSuspensions{active: []safety.Suspension{agentSuspended(1, 5003, safety.SourceManual)}})
	if got := search("translation"); !slices.Equal(got, []string{"Alpha Translator"}) {
		t.Errorf("with a stopped agent = %q", got)
	}
	nothing, err := repo.SearchCapabilities(t.Context(), agentexecutionapp.SearchCapabilitiesRequest{
		ProjectID: pn(1), ActorUserID: objectids.UserIDFromTestNumber(11), Query: "nothingmatches",
		Kinds: []string{"pipeline"}, Limit: agentexecutionapp.GovernedSearchRows, Mode: chatdiscovery.ModeGoverned,
	})
	if err != nil || nothing.ProjectItems != 7 || slices.Contains(nothing.ProjectNames, "Zeta Translator") || !slices.Contains(nothing.ProjectNames, "Alpha Translator") {
		t.Errorf("nothing found = %+v, %v", nothing, err)
	}
	repo.suspensions = nil
	if got := search("", func(r *agentexecutionapp.SearchCapabilitiesRequest) {
		r.Kinds, r.Tags = []string{"agent"}, []string{" LANGUAGE "}
	}); !slices.Equal(got, []string{"Alpha Translator", "Zeta Translator"}) {
		t.Errorf("tag filter = %q", got)
	}
	if got := search("translator quarterly", func(r *agentexecutionapp.SearchCapabilitiesRequest) { r.Kinds = []string{"pipeline"} }); !slices.Equal(got, []string{"Quarterly numbers"}) {
		t.Errorf("kind filter = %q", got)
	}
	if _, err := pool.Exec(t.Context(), tq(`UPDATE p_00000000000000000000000000000001.applications SET meta = '{"system":"scorer"}'::jsonb WHERE name = 'Zeta Translator'`)); err != nil {
		t.Fatal(err)
	}
	// An item the person may not see is neither returned nor counted.
	if _, err := pool.Exec(t.Context(), tq(`
CREATE TABLE IF NOT EXISTS p_00000000000000000000000000000001.entity_folders (id INTEGER PRIMARY KEY, entity_type VARCHAR(32) NOT NULL);
CREATE TABLE IF NOT EXISTS p_00000000000000000000000000000001.social_folder_items (id INTEGER PRIMARY KEY, folder_id INTEGER NOT NULL, entity VARCHAR(32) NOT NULL, entity_id UUID NOT NULL);
CREATE TABLE IF NOT EXISTS p_00000000000000000000000000000001.folder_access_overrides (id INTEGER PRIMARY KEY, folder_id INTEGER NOT NULL, user_id UUID NOT NULL, access_level VARCHAR(16) NOT NULL);
INSERT INTO p_00000000000000000000000000000001.entity_folders (id, entity_type) VALUES (1, 'application');
INSERT INTO p_00000000000000000000000000000001.social_folder_items (id, folder_id, entity, entity_id) SELECT 1, 1, 'agent', id FROM p_00000000000000000000000000000001.applications WHERE name = 'Alpha Translator';
INSERT INTO p_00000000000000000000000000000001.folder_access_overrides (id, folder_id, user_id, access_level) VALUES (1, 1, '00000000-0000-0000-0000-000000000011', 'no_access');`)); err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{"translator", "translation"} { // the first and the second pass
		if got := search(query); len(got) != 0 {
			t.Errorf("a hidden and a system item were found by %q: %q", query, got)
		}
	}
	actor = 12
	if got := search("translator"); !slices.Equal(got, []string{"Alpha Translator"}) {
		t.Errorf("another person = %q", got)
	}
}

// The marks of the epic (ADR-0080): the wanted item is among the first 8 rows
// for 95% of the queries when its description is good, and for 80% whatever the
// description, at 5,000 items.
func TestPostgresSearchByWordsRecall(t *testing.T) {
	subjects := strings.Split("purchase orders,expense claims,travel bookings,job applications,meeting minutes,security alerts,access requests,server incidents,database backups,customer surveys,product reviews,warranty claims,shipping labels,stock levels,price lists,contract renewals,tax forms,payroll runs,leave requests,training courses,press releases,social posts,newsletter drafts,bug reports,code reviews,test plans,data exports,sales leads,event invitations,office supplies,parking permits,legal clauses,audit findings,vendor contracts,lab results,grant proposals", ",")
	tasks := strings.Split("summarise:Summariser,classify:Classifier,draft:Drafter,check:Checker,route:Router,forecast:Forecaster,archive:Archiver,translate:Translator,validate:Validator,schedule:Scheduler,compare:Comparer,answer questions about:Helper", ",")
	teams := strings.Split("Support,Platform,Finance,Sales,Legal,People,Data,Growth,Design,Security,Mobile,Web,Ops,Billing", ",")
	random := rand.New(rand.NewPCG(20261231, 1))
	type wanted struct {
		name, need, called string
		good               bool
	}
	var all []wanted
	var items []searchItem
	for _, at := range random.Perm(len(subjects) * len(tasks) * len(teams))[:5000] {
		subject, team := subjects[at%len(subjects)], teams[at/len(subjects)%len(teams)]
		verb, noun, _ := strings.Cut(tasks[at/len(subjects)/len(teams)], ":")
		item := searchItem{kind: "agent", name: fmt.Sprintf("%s %s %s", team, strings.ToUpper(subject[:1])+subject[1:], noun)}
		if at%3 == 0 {
			item.kind = "pipeline"
		}
		good := random.IntN(10) < 7
		if good {
			item.description = fmt.Sprintf("This can %s %s for the %s team. It explains its reasoning.", verb, subject, team)
			item.tag = strings.ToLower(team)
		} else if random.IntN(2) == 0 {
			item.description = "Helper"
		}
		items = append(items, item)
		all = append(all, wanted{item.name, fmt.Sprintf("I need something that can %s %s for %s", verb, subject, strings.ToLower(team)), strings.ToLower(item.name), good})
	}
	pool := newMigratedPostgresIntegrationPool(t)
	seedSearchItems(t, pool, 5000, items)
	repo, err := NewOrchestratorCapabilitiesRepository(pool)
	if err != nil {
		t.Fatal(err)
	}
	found, asked := map[bool]int{}, map[bool]int{}
	started := time.Now()
	for _, item := range all[:100] {
		for _, query := range []string{item.need, item.called} {
			out, err := repo.SearchCapabilities(t.Context(), agentexecutionapp.SearchCapabilitiesRequest{
				ProjectID: pn(1), ActorUserID: objectids.UserIDFromTestNumber(11), Query: query,
				Kinds: []string{"agent", "pipeline"}, Limit: agentexecutionapp.GovernedSearchRows, Mode: chatdiscovery.ModeGoverned,
			})
			if err != nil {
				t.Fatal(err)
			}
			asked[item.good]++
			if slices.ContainsFunc(out.Items, func(row agentexecutionapp.CapabilityEntry) bool { return row.Name == item.name }) {
				found[item.good]++
			}
		}
	}
	queries := asked[true] + asked[false]
	t.Logf("5,000 items: good descriptions %d of %d, all %d of %d, %s per search", found[true], asked[true],
		found[true]+found[false], queries, time.Since(started)/time.Duration(queries))
	if found[true]*100 < asked[true]*95 || (found[true]+found[false])*100 < queries*80 {
		t.Errorf("under the marks of 95%% and 80%%")
	}
}
