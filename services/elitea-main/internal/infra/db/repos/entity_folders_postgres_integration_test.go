package repos

import (
	"context"
	"reflect"
	"strconv"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/entityfolders"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/folders"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/applications"
)

// newEntityFoldersFixture is the full legacy-shaped project schema (001_initial
// carries applications, skills and elitea_tools) plus the REAL tenant/0247 file
// applied to p_00000000000000000000000000000001, so the entity tables the folders point at exist.
func newEntityFoldersFixture(t *testing.T) (*ApplicationsRepo, *EntityFoldersRepo, *pgxpool.Pool) {
	t.Helper()
	apps, pool := newApplicationsTestRepo(t)
	return apps, NewEntityFoldersRepo(pool), pool
}

// entityTestProject is the project of these tests: schema p_00000000000000000000000000000001.
var entityTestProject = objectids.ProjectIDFromTestNumber(1).String()

// entityTestOID is the entity with the test number n; its text ends in n.
func entityTestOID(n uint64) objectids.ObjectID {
	return objectids.FromTestNumber[objectids.ObjectID](n)
}

// entityTestNumber is the test number of an entity made by entityTestOID.
func entityTestNumber(id objectids.ObjectID) uint64 {
	n, err := strconv.ParseUint(id.String()[24:], 10, 64)
	if err != nil {
		panic(err)
	}
	return n
}

// entityOID reads the GUID text of an entity the repository answered with.
func entityOID(text string) objectids.ObjectID {
	id, err := objectids.ParseObjectID(text)
	if err != nil {
		panic(err)
	}
	return id
}

func folderNames(items []entityfolders.Folder) []string {
	names := []string{}
	for _, f := range items {
		names = append(names, f.Name)
	}
	return names
}

func TestEntityFoldersRepoPostgres_CreateRenameReorderAndKindScoping(t *testing.T) {
	_, repo, _ := newEntityFoldersFixture(t)
	ctx := testContext(t)

	first, err := repo.Create(ctx, entityTestProject, entityfolders.KindSkill, "Drafts", nil)
	if err != nil {
		t.Fatal(err)
	}
	second, err := repo.Create(ctx, entityTestProject, entityfolders.KindSkill, "Shipped", nil)
	if err != nil {
		t.Fatal(err)
	}
	// A new folder lands at the TOP, one gap above the maximum.
	if second.Position != first.Position+folders.PositionGap {
		t.Fatalf("positions %d then %d", first.Position, second.Position)
	}
	if first.CreatedBy != "00000000-0000-0000-0000-000000000001" {
		t.Fatalf("created_by = %q", first.CreatedBy)
	}
	items, err := repo.List(ctx, entityTestProject, entityfolders.KindSkill)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"Shipped", "Drafts"}; !reflect.DeepEqual(folderNames(items), want) {
		t.Fatalf("order %v want %v", folderNames(items), want)
	}

	// Names are unique per kind, ignoring case; another kind may reuse one.
	_, err = repo.Create(ctx, entityTestProject, entityfolders.KindSkill, "drafts", nil)
	if apiStatus(err) != 409 {
		t.Fatalf("duplicate name: status %d err %v", apiStatus(err), err)
	}
	if _, err = repo.Create(ctx, entityTestProject, entityfolders.KindMCP, "Drafts", nil); err != nil {
		t.Fatalf("same name in another kind: %v", err)
	}
	other, _ := repo.List(ctx, entityTestProject, entityfolders.KindAgent)
	if len(other) != 0 {
		t.Fatalf("agent list sees skill folders: %v", other)
	}

	// A rename (no position) keeps the order; a position moves the folder.
	newName := "Archive"
	renamed, err := repo.Update(ctx, entityTestProject, entityfolders.KindSkill, first.ID, &newName, nil)
	if err != nil || renamed.Name != "Archive" || renamed.Position != first.Position {
		t.Fatalf("rename: %+v %v", renamed, err)
	}
	top := second.Position + folders.PositionGap
	if _, err = repo.Update(ctx, entityTestProject, entityfolders.KindSkill, first.ID, nil, &top); err != nil {
		t.Fatal(err)
	}
	items, _ = repo.List(ctx, entityTestProject, entityfolders.KindSkill)
	if want := []string{"Archive", "Shipped"}; !reflect.DeepEqual(folderNames(items), want) {
		t.Fatalf("after reorder %v want %v", folderNames(items), want)
	}
	// Renaming onto an existing name is a conflict, and a folder of another kind is not found.
	clash := "shipped"
	if _, err = repo.Update(ctx, entityTestProject, entityfolders.KindSkill, first.ID, &clash, nil); apiStatus(err) != 409 {
		t.Fatalf("rename clash: %v", err)
	}
	if _, err = repo.Update(ctx, entityTestProject, entityfolders.KindAgent, first.ID, &newName, nil); apiStatus(err) != 404 {
		t.Fatalf("wrong kind: %v", err)
	}

	rebalanced, err := repo.Rebalance(ctx, entityTestProject, entityfolders.KindSkill)
	if err != nil || len(rebalanced) != 2 || rebalanced[0].Name != "Archive" ||
		rebalanced[0].Position != 2*folders.PositionGap || rebalanced[1].Position != folders.PositionGap {
		t.Fatalf("rebalance: %+v %v", rebalanced, err)
	}
}

func TestEntityFoldersRepoPostgres_MoveValidatesKindAndDeleteReturnsItemsToRoot(t *testing.T) {
	apps, repo, pool := newEntityFoldersFixture(t)
	ctx := testContext(t)
	seedUser(t, pool, 1, "first@example.com")

	agent := createTestApplication(t, apps, "Helper", objectids.UserIDFromTestNumber(1), &applications.Version{Name: "base", AgentType: "openai"})
	pipe := createTestApplication(t, apps, "Flow", objectids.UserIDFromTestNumber(1), &applications.Version{Name: "base", AgentType: "pipeline"})
	exec := func(q string) {
		t.Helper()
		if _, err := pool.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO p_00000000000000000000000000000001.elitea_tools (id, type, name, description, settings, author_id, owner_id, meta, created_at) VALUES
		('00000000-0000-0000-0000-000000000501', 'github', 'plain', '', '{}'::jsonb, '00000000-0000-0000-0000-000000000001', '00000000-0000-0000-0000-000000000001', '{}'::jsonb, now() AT TIME ZONE 'UTC'),
		('00000000-0000-0000-0000-000000000502', 'mcp', 'remote', '', '{}'::jsonb, '00000000-0000-0000-0000-000000000001', '00000000-0000-0000-0000-000000000001', '{}'::jsonb, now() AT TIME ZONE 'UTC'),
		('00000000-0000-0000-0000-000000000503', 'custom', 'flagged', '', '{}'::jsonb, '00000000-0000-0000-0000-000000000001', '00000000-0000-0000-0000-000000000001', '{"mcp": true}'::jsonb, now() AT TIME ZONE 'UTC')`)
	exec(`INSERT INTO p_00000000000000000000000000000001.skills (id, name, description, owner_id, author_id, created_at) VALUES ('00000000-0000-0000-0000-000000000601', 'skill-a', '', '00000000-0000-0000-0000-000000000001', '00000000-0000-0000-0000-000000000001', now() AT TIME ZONE 'utc')`)

	mk := func(kind entityfolders.Kind, name string) entityfolders.Folder {
		f, err := repo.Create(ctx, entityTestProject, kind, name, nil)
		if err != nil {
			t.Fatal(err)
		}
		return f
	}
	agentFolder, pipeFolder := mk(entityfolders.KindAgent, "A"), mk(entityfolders.KindPipeline, "P")
	skillFolder, tkFolder, mcpFolder := mk(entityfolders.KindSkill, "S"), mk(entityfolders.KindToolkit, "T"), mk(entityfolders.KindMCP, "M")
	id := entityOID
	move := func(kind entityfolders.Kind, entity objectids.ObjectID, folder *string) error {
		return repo.Move(ctx, entityTestProject, kind, entity, folder, entityfolders.Placement{})
	}

	for _, ok := range []struct {
		kind   entityfolders.Kind
		entity objectids.ObjectID
		folder string
	}{
		{entityfolders.KindAgent, id(agent.ID), agentFolder.ID},
		{entityfolders.KindPipeline, id(pipe.ID), pipeFolder.ID},
		{entityfolders.KindSkill, entityTestOID(601), skillFolder.ID},
		{entityfolders.KindToolkit, entityTestOID(501), tkFolder.ID},
		{entityfolders.KindMCP, entityTestOID(502), mcpFolder.ID},
		{entityfolders.KindMCP, entityTestOID(503), mcpFolder.ID},
	} {
		folder := ok.folder
		if err := move(ok.kind, ok.entity, &folder); err != nil {
			t.Fatalf("move %s %s: %v", ok.kind, ok.entity, err)
		}
	}
	// An entity of another kind, a folder of another kind and a missing entity are all 404.
	for name, err := range map[string]error{
		"pipeline as agent":  move(entityfolders.KindAgent, id(pipe.ID), &agentFolder.ID),
		"agent as pipeline":  move(entityfolders.KindPipeline, id(agent.ID), &pipeFolder.ID),
		"mcp as toolkit":     move(entityfolders.KindToolkit, entityTestOID(502), &tkFolder.ID),
		"toolkit as mcp":     move(entityfolders.KindMCP, entityTestOID(501), &mcpFolder.ID),
		"agent into skill":   move(entityfolders.KindAgent, id(agent.ID), &skillFolder.ID),
		"missing entity":     move(entityfolders.KindSkill, entityTestOID(9999), &skillFolder.ID),
		"missing folder":     move(entityfolders.KindSkill, entityTestOID(601), strPtr("00000000-0000-0000-0000-000000009999")),
		"folder of no GUID":  move(entityfolders.KindSkill, entityTestOID(601), strPtr("1")),
	} {
		if apiStatus(err) != 404 {
			t.Errorf("%s: status %d, err %v", name, apiStatus(err), err)
		}
	}

	items, _ := repo.List(ctx, entityTestProject, entityfolders.KindMCP)
	if len(items) != 1 || !reflect.DeepEqual(items[0].ItemIDs, []objectids.ObjectID{entityTestOID(503), entityTestOID(502)}) {
		t.Fatalf("mcp folder items: %+v", items)
	}

	// Moving again replaces the placement (one folder per entity).
	second := mk(entityfolders.KindSkill, "S2")
	if err := move(entityfolders.KindSkill, entityTestOID(601), &second.ID); err != nil {
		t.Fatal(err)
	}
	items, _ = repo.List(ctx, entityTestProject, entityfolders.KindSkill)
	counts := map[string]int{}
	for _, f := range items {
		counts[f.Name] = len(f.ItemIDs)
	}
	if counts["S"] != 0 || counts["S2"] != 1 {
		t.Fatalf("after move: %v", counts)
	}
	// null takes it back to the root, and doing it twice is fine.
	for range 2 {
		if err := move(entityfolders.KindSkill, entityTestOID(601), nil); err != nil {
			t.Fatal(err)
		}
	}
	items, _ = repo.List(ctx, entityTestProject, entityfolders.KindSkill)
	for _, f := range items {
		if len(f.ItemIDs) != 0 {
			t.Fatalf("root move left %v in %s", f.ItemIDs, f.Name)
		}
	}

	// Deleting a folder returns its entities to the root and deletes none of them.
	if err := move(entityfolders.KindSkill, entityTestOID(601), &second.ID); err != nil {
		t.Fatal(err)
	}
	if err := repo.Delete(ctx, entityTestProject, entityfolders.KindSkill, second.ID); err != nil {
		t.Fatal(err)
	}
	var skills, placements int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM p_00000000000000000000000000000001.skills WHERE id = '00000000-0000-0000-0000-000000000601'`).Scan(&skills); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM p_00000000000000000000000000000001.project_folder_items WHERE entity_kind = 'skill'`).Scan(&placements); err != nil {
		t.Fatal(err)
	}
	if skills != 1 || placements != 0 {
		t.Fatalf("skills=%d placements=%d after folder delete", skills, placements)
	}
	if err := repo.Delete(ctx, entityTestProject, entityfolders.KindSkill, second.ID); apiStatus(err) != 404 {
		t.Fatalf("second delete: %v", err)
	}
	if err := repo.Delete(ctx, entityTestProject, entityfolders.KindAgent, skillFolder.ID); apiStatus(err) != 404 {
		t.Fatalf("delete through the wrong kind: %v", err)
	}
}

func strPtr(s string) *string { return &s }

func TestApplicationsRepoPostgres_ListFiltersByProjectFolder(t *testing.T) {
	apps, repo, pool := newEntityFoldersFixture(t)
	ctx := testContext(t)
	seedUser(t, pool, 1, "first@example.com")

	a := createTestApplication(t, apps, "Alpha", objectids.UserIDFromTestNumber(1), &applications.Version{Name: "base", AgentType: "openai"})
	b := createTestApplication(t, apps, "Beta", objectids.UserIDFromTestNumber(1), &applications.Version{Name: "base", AgentType: "openai"})
	createTestApplication(t, apps, "Gamma", objectids.UserIDFromTestNumber(1), &applications.Version{Name: "base", AgentType: "openai"})
	p := createTestApplication(t, apps, "Flow", objectids.UserIDFromTestNumber(1), &applications.Version{Name: "base", AgentType: "pipeline"})
	agents, err := repo.Create(ctx, entityTestProject, entityfolders.KindAgent, "Mine", nil)
	if err != nil {
		t.Fatal(err)
	}
	pipes, err := repo.Create(ctx, entityTestProject, entityfolders.KindPipeline, "Flows", nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{a.ID, b.ID} {
		if err := repo.Move(ctx, entityTestProject, entityfolders.KindAgent, entityOID(id), &agents.ID, entityfolders.Placement{}); err != nil {
			t.Fatal(err)
		}
	}
	if err := repo.Move(ctx, entityTestProject, entityfolders.KindPipeline, entityOID(p.ID), &pipes.ID, entityfolders.Placement{}); err != nil {
		t.Fatal(err)
	}

	list := func(req applications.ListRequest) (int, []string) {
		t.Helper()
		req.ProjectID, req.SortBy, req.SortOrder = entityTestProject, "name", "asc"
		res, err := apps.List(ctx, req)
		if err != nil {
			t.Fatal(err)
		}
		names := []string{}
		for _, row := range res.Rows {
			names = append(names, row.Name)
		}
		return res.Total, names
	}
	if total, names := list(applications.ListRequest{FolderID: agents.ID, AgentsType: "classic"}); total != 2 || !reflect.DeepEqual(names, []string{"Alpha", "Beta"}) {
		t.Fatalf("agent folder: %d %v", total, names)
	}
	if total, names := list(applications.ListRequest{FolderID: agents.ID, AgentsType: "classic", PageSize: 1}); total != 2 || !reflect.DeepEqual(names, []string{"Alpha"}) {
		t.Fatalf("agent folder, page 1 of 2: %d %v", total, names)
	}
	if total, names := list(applications.ListRequest{FolderID: pipes.ID, AgentsType: "pipeline"}); total != 1 || !reflect.DeepEqual(names, []string{"Flow"}) {
		t.Fatalf("pipeline folder: %d %v", total, names)
	}
	// The agents list never shows a pipeline folder's content, and a folder with no items is empty.
	if total, _ := list(applications.ListRequest{FolderID: pipes.ID, AgentsType: "classic"}); total != 0 {
		t.Fatalf("pipeline folder through the agents list: %d", total)
	}
	if total, names := list(applications.ListRequest{AgentsType: "classic"}); total != 3 {
		t.Fatalf("no folder filter: %d %v", total, names)
	}
	// A text that is not a GUID names no folder.
	for _, folder := range []string{"1", "1; DROP TABLE x"} {
		if total, names := list(applications.ListRequest{FolderID: folder}); total != 0 {
			t.Fatalf("folder %q: %d %v", folder, total, names)
		}
	}
}

func TestEntityFoldersRepoPostgres_ItemIDsDropDeletedAndRekindedEntities(t *testing.T) {
	apps, repo, pool := newEntityFoldersFixture(t)
	ctx := testContext(t)
	seedUser(t, pool, 1, "first@example.com")
	gone := createTestApplication(t, apps, "Goner", objectids.UserIDFromTestNumber(1), &applications.Version{Name: "base", AgentType: "openai"})
	stays := createTestApplication(t, apps, "Stays", objectids.UserIDFromTestNumber(1), &applications.Version{Name: "base", AgentType: "openai"})
	becomes := createTestApplication(t, apps, "Becomes", objectids.UserIDFromTestNumber(1), &applications.Version{Name: "base", AgentType: "openai"})
	folder, err := repo.Create(ctx, entityTestProject, entityfolders.KindAgent, "Mine", nil)
	if err != nil {
		t.Fatal(err)
	}
	num := entityOID
	for _, a := range []applications.Application{gone, stays, becomes} {
		if err := repo.Move(ctx, entityTestProject, entityfolders.KindAgent, num(a.ID), &folder.ID, entityfolders.Placement{}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := pool.Exec(ctx, `DELETE FROM p_00000000000000000000000000000001.applications WHERE id = $1`, num(gone.ID)); err != nil {
		t.Fatal(err)
	}
	if _, err := apps.CreateVersion(ctx, entityTestProject, becomes.ID, applications.Version{Name: "flow", AgentType: "pipeline", AuthorID: objectids.UserIDFromTestNumber(1)}); err != nil {
		t.Fatal(err)
	}
	listed, err := repo.List(ctx, entityTestProject, entityfolders.KindAgent)
	if err != nil || len(listed) != 1 {
		t.Fatalf("list: %v %v", listed, err)
	}
	if want := []objectids.ObjectID{num(stays.ID)}; !reflect.DeepEqual(listed[0].ItemIDs, want) {
		t.Fatalf("item_ids %v, want only the live agent %v", listed[0].ItemIDs, want)
	}
}

func TestEntityFoldersRepoPostgres_OutOfRangeIdsAreNotFoundNotServerErrors(t *testing.T) {
	_, repo, _ := newEntityFoldersFixture(t)
	ctx := testContext(t)
	huge := "2147483648" // a folder id is still a number, so a value past 32 bits is not a folder
	name := "x"
	if _, err := repo.Update(ctx, entityTestProject, entityfolders.KindSkill, huge, &name, nil); apiStatus(err) != 404 {
		t.Fatalf("update: %v", err)
	}
	if err := repo.Delete(ctx, entityTestProject, entityfolders.KindSkill, huge); apiStatus(err) != 404 {
		t.Fatalf("delete: %v", err)
	}
	if err := repo.Move(ctx, entityTestProject, entityfolders.KindSkill, entityTestOID(1), &huge, entityfolders.Placement{}); apiStatus(err) == 500 || apiStatus(err) == 0 {
		t.Fatalf("move: %v", err)
	}
}

// The agents list, the pipelines list and the folder lists classify by one SQL
// fragment; this pins that an agent and a pipeline never overlap in any of them.
func TestApplicationKindClassificationAgreesBetweenListsAndFolders(t *testing.T) {
	apps, repo, pool := newEntityFoldersFixture(t)
	ctx := testContext(t)
	seedUser(t, pool, 1, "first@example.com")
	a := createTestApplication(t, apps, "Plain", objectids.UserIDFromTestNumber(1), &applications.Version{Name: "base", AgentType: "openai"})
	p := createTestApplication(t, apps, "Flow", objectids.UserIDFromTestNumber(1), &applications.Version{Name: "base", AgentType: "pipeline"})
	n := entityOID
	fa, _ := repo.Create(ctx, entityTestProject, entityfolders.KindAgent, "A", nil)
	fp, _ := repo.Create(ctx, entityTestProject, entityfolders.KindPipeline, "P", nil)
	if err := repo.Move(ctx, entityTestProject, entityfolders.KindAgent, n(p.ID), &fa.ID, entityfolders.Placement{}); apiStatus(err) != 404 {
		t.Fatalf("pipeline as agent: %v", err)
	}
	if err := repo.Move(ctx, entityTestProject, entityfolders.KindPipeline, n(a.ID), &fp.ID, entityfolders.Placement{}); apiStatus(err) != 404 {
		t.Fatalf("agent as pipeline: %v", err)
	}
	for kind, want := range map[string]string{"classic": "Plain", "pipeline": "Flow"} {
		res, err := apps.List(ctx, applications.ListRequest{ProjectID: entityTestProject, AgentsType: kind, SortBy: "name", SortOrder: "asc"})
		if err != nil || res.Total != 1 || res.Rows[0].Name != want {
			t.Fatalf("%s list: %+v %v", kind, res, err)
		}
	}
}

// The ledgered corpus alone (what every real tenant migrates through) carries both tables.
func TestEntityFoldersMigrationIsInTheLedgeredCorpus(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	var folders, items *string
	if err := pool.QueryRow(testContext(t), `SELECT to_regclass('p_00000000000000000000000000000001.project_folders')::text, to_regclass('p_00000000000000000000000000000001.project_folder_items')::text`).Scan(&folders, &items); err != nil {
		t.Fatal(err)
	}
	if folders == nil || items == nil {
		t.Fatalf("corpus tables: %v %v", folders, items)
	}
}

func TestEntityFoldersRepoPostgres_ItemsKeepTheirPlaceAndPinsArePrivate(t *testing.T) {
	_, repo, pool := newEntityFoldersFixture(t)
	ctx := testContext(t)
	seedUser(t, pool, 1, "first@example.com")
	seedUser(t, pool, 2, "second@example.com")
	for _, id := range []uint64{701, 702, 703, 704} {
		if _, err := pool.Exec(ctx, `INSERT INTO p_00000000000000000000000000000001.skills (id, name, description, owner_id, author_id, created_at) VALUES ($1, $2, '', '00000000-0000-0000-0000-000000000001', '00000000-0000-0000-0000-000000000001', now() AT TIME ZONE 'utc')`, entityTestOID(id), "skill"); err != nil {
			t.Fatal(err)
		}
	}
	folder, err := repo.Create(ctx, entityTestProject, entityfolders.KindSkill, "Set", nil)
	if err != nil {
		t.Fatal(err)
	}
	move := func(id uint64, place entityfolders.Placement) error {
		return repo.Move(ctx, entityTestProject, entityfolders.KindSkill, entityTestOID(id), &folder.ID, place)
	}
	ids := func() []uint64 {
		t.Helper()
		items, err := repo.List(ctx, entityTestProject, entityfolders.KindSkill)
		if err != nil || len(items) != 1 {
			t.Fatalf("list: %v %+v", err, items)
		}
		out := make([]uint64, 0, len(items[0].ItemIDs))
		for _, id := range items[0].ItemIDs {
			out = append(out, entityTestNumber(id))
		}
		return out
	}
	at := func(v uint64) *objectids.ObjectID { id := entityTestOID(v); return &id }

	// Without neighbours an entity lands at the top.
	for _, id := range []uint64{701, 702, 703} {
		if err := move(id, entityfolders.Placement{}); err != nil {
			t.Fatal(err)
		}
	}
	if got := ids(); !reflect.DeepEqual(got, []uint64{703, 702, 701}) {
		t.Fatalf("top placement: %v", got)
	}
	// Between two neighbours, the ids win; reordering inside the folder works.
	if err := move(701, entityfolders.Placement{Above: at(703), Below: at(702)}); err != nil {
		t.Fatal(err)
	}
	if got := ids(); !reflect.DeepEqual(got, []uint64{703, 701, 702}) {
		t.Fatalf("between placement: %v", got)
	}
	// A neighbour outside the folder is a 400, not a guess.
	if err := move(704, entityfolders.Placement{Above: at(999)}); apiStatus(err) != 400 {
		t.Fatalf("foreign neighbour: status %d, err %v", apiStatus(err), err)
	}
	// Repeated drops straight under the first entity halve the same gap until no
	// integer is left between the neighbours; the folder is then respaced and the
	// order is still the order dropped.
	if err := move(704, entityfolders.Placement{}); err != nil {
		t.Fatal(err)
	}
	rotation := []uint64{701, 702, 704}
	for i := 0; i < 30; i++ {
		moved := rotation[i%len(rotation)]
		order := ids() // 704 sits on top after its own move; the rest follow
		top := order[0]
		below := uint64(0)
		for _, id := range order[1:] {
			if id != moved {
				below = id
				break
			}
		}
		if moved == top {
			continue
		}
		if err := move(moved, entityfolders.Placement{Above: at(top), Below: at(below)}); err != nil {
			t.Fatalf("drop %d: %v", i, err)
		}
		if got := ids(); got[0] != top || got[1] != moved || len(got) != 4 {
			t.Fatalf("drop %d: %v, want %d then %d", i, got, top, moved)
		}
	}

	// The entity named as its own neighbour (a client computing from the list it
	// shows, where the entity still sits) is ignored, not refused.
	if err := move(704, entityfolders.Placement{Above: at(704)}); err != nil {
		t.Fatalf("self neighbour: %v", err)
	}
	// A top position that would leave a 32-bit integer respaces the folder
	// instead of failing every later move with a 500.
	if _, err := pool.Exec(ctx, `UPDATE p_00000000000000000000000000000001.project_folder_items SET position = 2147483000 WHERE folder_id = $1 AND entity_id = $2`, folder.ID, entityTestOID(703)); err != nil {
		t.Fatal(err)
	}
	if err := move(701, entityfolders.Placement{}); err != nil {
		t.Fatalf("top beyond int32: %v", err)
	}
	if got := ids(); got[0] != 701 || len(got) != 4 {
		t.Fatalf("after the overflow respace: %v, want 701 on top", got)
	}

	// Pins: the caller's own, never another member's; a missing entity is a 404.
	if err := repo.SetPin(ctx, entityTestProject, entityfolders.KindSkill, entityTestOID(702), true); err != nil {
		t.Fatal(err)
	}
	if err := repo.SetPin(ctx, entityTestProject, entityfolders.KindSkill, entityTestOID(702), true); err != nil {
		t.Fatalf("pinning twice: %v", err)
	}
	if apiStatus(repo.SetPin(ctx, entityTestProject, entityfolders.KindSkill, entityTestOID(9999), true)) != 404 {
		t.Fatal("pinning a missing skill must be 404")
	}
	if apiStatus(repo.SetPin(ctx, entityTestProject, entityfolders.KindAgent, entityTestOID(702), true)) != 404 {
		t.Fatal("pinning a skill id as an agent must be 404")
	}
	mine, err := repo.Pinned(ctx, entityTestProject, entityfolders.KindSkill)
	if err != nil || !reflect.DeepEqual(mine, []objectids.ObjectID{entityTestOID(702)}) {
		t.Fatalf("my pins: %v %v", mine, err)
	}
	other := auth.ContextWithUser(ctx, auth.User{ID: "00000000-0000-0000-0000-000000000002", UserID: "00000000-0000-0000-0000-000000000002"})
	if theirs, err := repo.Pinned(other, entityTestProject, entityfolders.KindSkill); err != nil || len(theirs) != 0 {
		t.Fatalf("another member sees my pin: %v %v", theirs, err)
	}
	if err := repo.SetPin(ctx, entityTestProject, entityfolders.KindSkill, entityTestOID(702), false); err != nil {
		t.Fatal(err)
	}
	if mine, _ = repo.Pinned(ctx, entityTestProject, entityfolders.KindSkill); len(mine) != 0 {
		t.Fatalf("unpinned still listed: %v", mine)
	}
}

func TestEntityFoldersRepoPostgres_ApplicationsListNarrowsToTheCallersPins(t *testing.T) {
	apps, repo, pool := newEntityFoldersFixture(t)
	ctx := testContext(t)
	seedUser(t, pool, 1, "first@example.com")
	a := createTestApplication(t, apps, "Alpha", objectids.UserIDFromTestNumber(1), &applications.Version{Name: "base", AgentType: "openai"})
	createTestApplication(t, apps, "Beta", objectids.UserIDFromTestNumber(1), &applications.Version{Name: "base", AgentType: "openai"})
	id := entityOID(a.ID)
	if err := repo.SetPin(ctx, entityTestProject, entityfolders.KindAgent, id, true); err != nil {
		t.Fatal(err)
	}
	res, err := apps.List(ctx, applications.ListRequest{ProjectID: entityTestProject, Pinned: true, AgentsType: "classic", SortBy: "name", SortOrder: "asc"})
	if err != nil || res.Total != 1 || res.Rows[0].Name != "Alpha" {
		t.Fatalf("pinned list: %+v err %v", res, err)
	}
	if res, err = apps.List(ctx, applications.ListRequest{ProjectID: entityTestProject, AgentsType: "classic", SortBy: "name", SortOrder: "asc"}); err != nil || res.Total != 2 {
		t.Fatalf("unfiltered list: %+v err %v", res, err)
	}
}

// "Pin to top" (#3793): the unfiltered list puts the caller's pins first, for
// any sort, and another member's list keeps its own order.
func TestEntityFoldersRepoPostgres_ApplicationsListPutsTheCallersPinsFirst(t *testing.T) {
	apps, repo, pool := newEntityFoldersFixture(t)
	ctx := testContext(t)
	seedUser(t, pool, 1, "first@example.com")
	createTestApplication(t, apps, "Alpha", objectids.UserIDFromTestNumber(1), &applications.Version{Name: "base", AgentType: "openai"})
	createTestApplication(t, apps, "Beta", objectids.UserIDFromTestNumber(1), &applications.Version{Name: "base", AgentType: "openai"})
	gamma := createTestApplication(t, apps, "Gamma", objectids.UserIDFromTestNumber(1), &applications.Version{Name: "base", AgentType: "openai"})
	id := entityOID(gamma.ID)
	if err := repo.SetPin(ctx, entityTestProject, entityfolders.KindAgent, id, true); err != nil {
		t.Fatal(err)
	}
	order := func(c context.Context, sortOrder string) []string {
		t.Helper()
		res, err := apps.List(c, applications.ListRequest{ProjectID: entityTestProject, SortBy: "name", SortOrder: sortOrder, PageSize: 10})
		if err != nil {
			t.Fatal(err)
		}
		names := []string{}
		for _, row := range res.Rows {
			names = append(names, row.Name)
		}
		return names
	}
	if got := order(ctx, "asc"); !reflect.DeepEqual(got, []string{"Gamma", "Alpha", "Beta"}) {
		t.Errorf("asc = %v, want the pinned Gamma first", got)
	}
	if got := order(ctx, "desc"); !reflect.DeepEqual(got, []string{"Gamma", "Beta", "Alpha"}) {
		t.Errorf("desc = %v, want the pinned Gamma first", got)
	}
	other := auth.ContextWithUser(ctx, auth.User{ID: "00000000-0000-0000-0000-000000000002", UserID: "00000000-0000-0000-0000-000000000002"})
	if got := order(other, "asc"); !reflect.DeepEqual(got, []string{"Alpha", "Beta", "Gamma"}) {
		t.Errorf("another member's list = %v, want no pin applied", got)
	}
	if err := repo.SetPin(ctx, entityTestProject, entityfolders.KindAgent, id, false); err != nil {
		t.Fatal(err)
	}
	if got := order(ctx, "asc"); !reflect.DeepEqual(got, []string{"Alpha", "Beta", "Gamma"}) {
		t.Errorf("after unpin = %v", got)
	}
}
