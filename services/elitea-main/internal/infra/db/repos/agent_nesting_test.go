package repos

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/db/sqlcgen"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/applicationcomposition"
	"github.com/jackc/pgx/v5"
)

func nv(n uint64) objectids.ApplicationVersionID {
	return objectids.ApplicationVersionIDFromTestNumber(n)
}

func na(n uint64) objectids.ApplicationID { return objectids.ApplicationIDFromTestNumber(n) }

type currentApplicationNestingQuerierStub struct {
	nodes map[objectids.ApplicationVersionID]sqlcgen.ResolveCurrentApplicationNestingNodeRow
	err   error
}

func (stub *currentApplicationNestingQuerierStub) ResolveCurrentApplicationNestingNode(
	_ context.Context,
	versionID objectids.ApplicationVersionID,
) (sqlcgen.ResolveCurrentApplicationNestingNodeRow, error) {
	if stub.err != nil {
		return sqlcgen.ResolveCurrentApplicationNestingNodeRow{}, stub.err
	}
	node, ok := stub.nodes[versionID]
	if !ok {
		return sqlcgen.ResolveCurrentApplicationNestingNodeRow{}, pgx.ErrNoRows
	}
	return node, nil
}

func currentApplicationNestingTestNode(
	t *testing.T,
	versionID uint64,
	applicationID uint64,
	agentType string,
	children ...currentApplicationNestingReference,
) sqlcgen.ResolveCurrentApplicationNestingNodeRow {
	t.Helper()
	if children == nil {
		children = []currentApplicationNestingReference{}
	}
	encoded, err := json.Marshal(children)
	if err != nil {
		t.Fatal(err)
	}
	return sqlcgen.ResolveCurrentApplicationNestingNodeRow{
		ApplicationVersionID:  nv(versionID),
		ApplicationID:         na(applicationID),
		AgentType:             agentType,
		SkillsJson:            "[]",
		ChildApplicationsJson: string(encoded),
	}
}

func currentApplicationNestingTestReference(
	toolID uint64,
	applicationID uint64,
	versionID uint64,
) currentApplicationNestingReference {
	return currentApplicationNestingReference{
		ToolID: objectids.ToolkitIDFromTestNumber(toolID), ToolName: nil,
		ApplicationID:        na(applicationID),
		ApplicationVersionID: nv(versionID),
	}
}

func TestValidateCurrentApplicationNestingMatchesCurrentTierRules(t *testing.T) {
	tests := []struct {
		name       string
		startDepth int
		nodes      map[objectids.ApplicationVersionID]sqlcgen.ResolveCurrentApplicationNestingNodeRow
		wantErr    bool
	}{
		{
			name:       "six agent tiers",
			startDepth: 1,
			nodes: map[objectids.ApplicationVersionID]sqlcgen.ResolveCurrentApplicationNestingNodeRow{
				nv(1): currentApplicationNestingTestNode(t, 1, 101, "agent", currentApplicationNestingTestReference(12, 102, 2)),
				nv(2): currentApplicationNestingTestNode(t, 2, 102, "agent", currentApplicationNestingTestReference(13, 103, 3)),
				nv(3): currentApplicationNestingTestNode(t, 3, 103, "agent", currentApplicationNestingTestReference(14, 104, 4)),
				nv(4): currentApplicationNestingTestNode(t, 4, 104, "agent", currentApplicationNestingTestReference(15, 105, 5)),
				nv(5): currentApplicationNestingTestNode(t, 5, 105, "agent", currentApplicationNestingTestReference(16, 106, 6)),
				nv(6): currentApplicationNestingTestNode(t, 6, 106, "agent"),
			},
		},
		{
			name:       "seventh agent tier",
			startDepth: 1,
			nodes: map[objectids.ApplicationVersionID]sqlcgen.ResolveCurrentApplicationNestingNodeRow{
				nv(1): currentApplicationNestingTestNode(t, 1, 101, "agent", currentApplicationNestingTestReference(12, 102, 2)),
				nv(2): currentApplicationNestingTestNode(t, 2, 102, "agent", currentApplicationNestingTestReference(13, 103, 3)),
				nv(3): currentApplicationNestingTestNode(t, 3, 103, "agent", currentApplicationNestingTestReference(14, 104, 4)),
				nv(4): currentApplicationNestingTestNode(t, 4, 104, "agent", currentApplicationNestingTestReference(15, 105, 5)),
				nv(5): currentApplicationNestingTestNode(t, 5, 105, "agent", currentApplicationNestingTestReference(16, 106, 6)),
				nv(6): currentApplicationNestingTestNode(t, 6, 106, "agent", currentApplicationNestingTestReference(17, 107, 7)),
				nv(7): currentApplicationNestingTestNode(t, 7, 107, "agent"),
			},
			wantErr: true,
		},
		{
			name:       "pipelines are transparent",
			startDepth: 1,
			nodes: map[objectids.ApplicationVersionID]sqlcgen.ResolveCurrentApplicationNestingNodeRow{
				nv(1): currentApplicationNestingTestNode(t, 1, 101, "agent", currentApplicationNestingTestReference(12, 102, 2)),
				nv(2): currentApplicationNestingTestNode(t, 2, 102, "pipeline", currentApplicationNestingTestReference(13, 103, 3)),
				nv(3): currentApplicationNestingTestNode(t, 3, 103, "pipeline", currentApplicationNestingTestReference(14, 104, 4)),
				nv(4): currentApplicationNestingTestNode(t, 4, 104, "agent", currentApplicationNestingTestReference(15, 105, 5)),
				nv(5): currentApplicationNestingTestNode(t, 5, 105, "agent"),
			},
		},
		{
			name:       "ad hoc root starts at tier two",
			startDepth: 2,
			nodes: map[objectids.ApplicationVersionID]sqlcgen.ResolveCurrentApplicationNestingNodeRow{
				nv(1): currentApplicationNestingTestNode(t, 1, 101, "agent", currentApplicationNestingTestReference(12, 102, 2)),
				nv(2): currentApplicationNestingTestNode(t, 2, 102, "agent", currentApplicationNestingTestReference(13, 103, 3)),
				nv(3): currentApplicationNestingTestNode(t, 3, 103, "agent", currentApplicationNestingTestReference(14, 104, 4)),
				nv(4): currentApplicationNestingTestNode(t, 4, 104, "agent", currentApplicationNestingTestReference(15, 105, 5)),
				nv(5): currentApplicationNestingTestNode(t, 5, 105, "agent"),
			},
		},
		{
			name:       "ad hoc tier six container",
			startDepth: 2,
			nodes: map[objectids.ApplicationVersionID]sqlcgen.ResolveCurrentApplicationNestingNodeRow{
				nv(1): currentApplicationNestingTestNode(t, 1, 101, "agent", currentApplicationNestingTestReference(12, 102, 2)),
				nv(2): currentApplicationNestingTestNode(t, 2, 102, "agent", currentApplicationNestingTestReference(13, 103, 3)),
				nv(3): currentApplicationNestingTestNode(t, 3, 103, "agent", currentApplicationNestingTestReference(14, 104, 4)),
				nv(4): currentApplicationNestingTestNode(t, 4, 104, "agent", currentApplicationNestingTestReference(15, 105, 5)),
				nv(5): currentApplicationNestingTestNode(t, 5, 105, "agent", currentApplicationNestingTestReference(16, 106, 6)),
				nv(6): currentApplicationNestingTestNode(t, 6, 106, "agent"),
			},
			wantErr: true,
		},
		{
			name:       "path local diamond",
			startDepth: 1,
			nodes: map[objectids.ApplicationVersionID]sqlcgen.ResolveCurrentApplicationNestingNodeRow{
				nv(1): currentApplicationNestingTestNode(t, 1, 101, "agent",
					currentApplicationNestingTestReference(12, 102, 2),
					currentApplicationNestingTestReference(13, 103, 3),
				),
				nv(2): currentApplicationNestingTestNode(t, 2, 102, "agent", currentApplicationNestingTestReference(14, 104, 4)),
				nv(3): currentApplicationNestingTestNode(t, 3, 103, "agent", currentApplicationNestingTestReference(15, 104, 4)),
				nv(4): currentApplicationNestingTestNode(t, 4, 104, "agent"),
			},
		},
		{
			name:       "path cycle",
			startDepth: 1,
			nodes: map[objectids.ApplicationVersionID]sqlcgen.ResolveCurrentApplicationNestingNodeRow{
				nv(1): currentApplicationNestingTestNode(t, 1, 101, "pipeline", currentApplicationNestingTestReference(12, 101, 1)),
			},
			wantErr: true,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := validateCurrentApplicationNesting(
				context.Background(),
				&currentApplicationNestingQuerierStub{nodes: test.nodes},
				nv(1),
				test.startDepth,
			)
			if test.wantErr && !errors.Is(err, errInvalidCurrentApplicationNesting) {
				t.Fatalf("error=%v", err)
			}
			// FU-244: every one of these refusals is a composition bound, which
			// the start answers with the typed composition refusal.
			if test.wantErr && !errors.Is(err, errCurrentApplicationCompositionBound) {
				t.Fatalf("not marked as a composition bound: %v", err)
			}
			if !test.wantErr && err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestValidateCurrentApplicationNestingEnforcesRawHopBackstop(t *testing.T) {
	nodes := make(map[objectids.ApplicationVersionID]sqlcgen.ResolveCurrentApplicationNestingNodeRow)
	for versionID := uint64(1); versionID <= currentMaxApplicationNestingHops+2; versionID++ {
		children := []currentApplicationNestingReference(nil)
		if versionID <= currentMaxApplicationNestingHops+1 {
			// The child's own application id: the fixture used the parent's,
			// which a mismatch refusal caught before the hop bound did.
			children = append(children, currentApplicationNestingTestReference(
				versionID+100,
				versionID+1+1000,
				versionID+1,
			))
		}
		nodes[nv(versionID)] = currentApplicationNestingTestNode(
			t,
			versionID,
			versionID+1000,
			"pipeline",
			children...,
		)
	}
	err := validateCurrentApplicationNesting(
		context.Background(),
		&currentApplicationNestingQuerierStub{nodes: nodes},
		nv(1),
		1,
	)
	if !errors.Is(err, errInvalidCurrentApplicationNesting) || !errors.Is(err, errCurrentApplicationCompositionBound) {
		t.Fatalf("error=%v", err)
	}
}

func TestFilterCurrentAdhocApplicationNestingSkipsOnlyInvalidApplication(t *testing.T) {
	tools := json.RawMessage(`[
  {"id":19,"type":"github"},
  {"id":null,"type":"application","name":"leaf","settings":{"application_id":"00000000-0000-0000-0000-000000000101","application_version_id":"00000000-0000-0000-0000-000000000001"}},
  {"id":null,"type":"application","name":"container","settings":{"application_id":"00000000-0000-0000-0000-000000000102","application_version_id":"00000000-0000-0000-0000-000000000002"}}
]`)
	stub := &currentApplicationNestingQuerierStub{nodes: map[objectids.ApplicationVersionID]sqlcgen.ResolveCurrentApplicationNestingNodeRow{
		nv(1): currentApplicationNestingTestNode(t, 1, 101, "agent"),
		nv(2): currentApplicationNestingTestNode(t, 2, 102, "agent", currentApplicationNestingTestReference(23, 103, 3)),
		nv(3): currentApplicationNestingTestNode(t, 3, 103, "agent", currentApplicationNestingTestReference(24, 104, 4)),
		nv(4): currentApplicationNestingTestNode(t, 4, 104, "agent", currentApplicationNestingTestReference(25, 105, 5)),
		nv(5): currentApplicationNestingTestNode(t, 5, 105, "agent", currentApplicationNestingTestReference(26, 106, 6)),
		nv(6): currentApplicationNestingTestNode(t, 6, 106, "agent", currentApplicationNestingTestReference(27, 107, 7)),
		nv(7): currentApplicationNestingTestNode(t, 7, 107, "agent"),
	}}
	filtered, err := filterCurrentAdhocApplicationNesting(context.Background(), stub, compositionFixture{}, tools)
	if err != nil {
		t.Fatal(err)
	}
	var decoded []map[string]any
	if err := json.Unmarshal(filtered, &decoded); err != nil {
		t.Fatal(err)
	}
	if len(decoded) != 2 || decoded[0]["type"] != "github" || decoded[1]["type"] != "application" {
		t.Fatalf("filtered=%s", filtered)
	}
}

func TestFilterCurrentAdhocApplicationNestingFreezesCompactChildSkills(t *testing.T) {
	node := currentApplicationNestingTestNode(t, 1, 101, "agent")
	node.SkillsJson = `[{"skill_id":"00000000-0000-0000-0000-000000000007","name":"Deploy","icon_meta":{"icon":"deploy"}}]`
	filtered, err := filterCurrentAdhocApplicationNesting(
		context.Background(),
		&currentApplicationNestingQuerierStub{
			nodes: map[objectids.ApplicationVersionID]sqlcgen.ResolveCurrentApplicationNestingNodeRow{nv(1): node},
		},
		compositionFixture{},
		json.RawMessage(`[
  {"id":null,"type":"application","name":"child-agent","settings":{"application_id":"00000000-0000-0000-0000-000000000101","application_version_id":"00000000-0000-0000-0000-000000000001"}}
]`),
	)
	if err != nil {
		t.Fatal(err)
	}
	var tools []struct {
		NestedSkills []currentApplicationSkillRegistry `json:"nested_skill_registry"`
	}
	if err := json.Unmarshal(filtered, &tools); err != nil {
		t.Fatal(err)
	}
	if len(tools) != 1 || len(tools[0].NestedSkills) != 1 ||
		tools[0].NestedSkills[0].ApplicationName != "child-agent" ||
		len(tools[0].NestedSkills[0].Skills) != 1 ||
		tools[0].NestedSkills[0].Skills[0].SkillID != objectids.SkillIDFromTestNumber(7) ||
		tools[0].NestedSkills[0].Skills[0].Name != "Deploy" ||
		string(tools[0].NestedSkills[0].Skills[0].IconMeta) != `{"icon":"deploy"}` {
		t.Fatalf("materialized tools=%s", filtered)
	}
	if strings.Contains(string(filtered), "instructions") {
		t.Fatalf("nested skill instructions crossed admission: %s", filtered)
	}
}

func TestValidateCurrentApplicationNestingPropagatesQueryFailure(t *testing.T) {
	databaseErr := errors.New("database unavailable")
	err := validateCurrentApplicationNesting(
		context.Background(),
		&currentApplicationNestingQuerierStub{err: databaseErr},
		nv(1),
		1,
	)
	if !errors.Is(err, databaseErr) || errors.Is(err, errInvalidCurrentApplicationNesting) {
		t.Fatalf("error=%v", err)
	}
}

// compositionFixture is the saved composition by version id; a version it does
// not hold is unreadable, which leaves the tool to the nesting resolution.
type compositionFixture map[objectids.ApplicationVersionID]applicationcomposition.Version

func (f compositionFixture) Version(_ context.Context, id applicationcomposition.Identity) (applicationcomposition.Version, bool, error) {
	version, ok := f[id.VersionID]
	return version, ok, nil
}

// PLAN §8.8 (ad-hoc): a participant that is valid as a root but breaks a bound
// one level below the chat model is not offered to it; the others still are.
func TestFilterCurrentAdhocApplicationNestingOffersOnlyWhatFitsBelowTheChatModel(t *testing.T) {
	agentVersion := func(name string, attached ...uint64) applicationcomposition.Version {
		version := applicationcomposition.Version{Kind: applicationcomposition.KindAgent, Name: name}
		for _, n := range attached {
			version.Attachments = append(version.Attachments, applicationcomposition.Attachment{
				Identity: applicationcomposition.Identity{ApplicationID: na(100 + n), VersionID: nv(n)},
			})
		}
		return version
	}
	composition := compositionFixture{
		nv(1): agentVersion("Leaf"),
		nv(2): agentVersion("Orchestrator", 3), nv(3): agentVersion("Team Lead", 4), nv(4): agentVersion("Specialist", 5),
		nv(5): agentVersion("Sub-specialist", 6), nv(6): agentVersion("Helper", 7), nv(7): agentVersion("Leaf"),
	}
	// The nesting resolution alone would offer both (its rows are leaves).
	stub := &currentApplicationNestingQuerierStub{nodes: map[objectids.ApplicationVersionID]sqlcgen.ResolveCurrentApplicationNestingNodeRow{
		nv(1): currentApplicationNestingTestNode(t, 1, 101, "agent"),
		nv(2): currentApplicationNestingTestNode(t, 2, 102, "agent"),
	}}
	tools := json.RawMessage(`[
  {"id":null,"type":"application","name":"leaf","settings":{"application_id":"00000000-0000-0000-0000-000000000101","application_version_id":"00000000-0000-0000-0000-000000000001"}},
  {"id":null,"type":"application","name":"six-levels","settings":{"application_id":"00000000-0000-0000-0000-000000000102","application_version_id":"00000000-0000-0000-0000-000000000002"}}
]`)
	filtered, err := filterCurrentAdhocApplicationNesting(context.Background(), stub, composition, tools)
	if err != nil {
		t.Fatal(err)
	}
	var decoded []map[string]any
	if err := json.Unmarshal(filtered, &decoded); err != nil {
		t.Fatal(err)
	}
	if len(decoded) != 1 || decoded[0]["name"] != "leaf" {
		t.Fatalf("filtered=%s", filtered)
	}
}

var _ currentApplicationNestingQuerier = pgxExecutor{}
var _ currentApplicationNestingQuerier = (*sqlcgen.Queries)(nil)
