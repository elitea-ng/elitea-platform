package mcp

import (
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

func rowsOf(app string, versions ...string) []agentRow {
	out := make([]agentRow, 0, len(versions))
	for i, v := range versions {
		out = append(out, agentRow{applicationID: objectids.ApplicationIDFromTestNumber(1), versionID: objectids.ApplicationVersionIDFromTestNumber(uint64(100 - i)), name: app, versionName: v, newest: i == 0, tagged: len(versions)})
	}
	return out
}

func namesOf(tools []Tool) []string {
	out := make([]string, len(tools))
	for i, tool := range tools {
		out[i] = tool.Name
	}
	return out
}

func TestEveryTaggedVersionIsATool(t *testing.T) {
	tools := buildAgentTools(rowsOf("Release Notes", "v3", "v2", "v1"), nil)
	got := strings.Join(namesOf(tools), ",")
	if want := "Release_Notes,Release_Notes__v2,Release_Notes__v1"; got != want {
		t.Fatalf("names = %s, want %s", got, want)
	}
	if tools[0].applicationVersionID != objectids.ApplicationVersionIDFromTestNumber(100) || tools[1].applicationVersionID != objectids.ApplicationVersionIDFromTestNumber(99) || tools[2].applicationVersionID != objectids.ApplicationVersionIDFromTestNumber(98) {
		t.Fatalf("each name must run its own version: %+v", tools)
	}
	for _, tool := range tools {
		if !strings.Contains(tool.Description, "Runs version") {
			t.Errorf("%s: description does not name the version: %q", tool.Name, tool.Description)
		}
	}
}

func TestOneTaggedVersionKeepsItsDescription(t *testing.T) {
	rows := rowsOf("Solo", "latest")
	rows[0].description = "does one thing"
	tools := buildAgentTools(rows, nil)
	if len(tools) != 1 || tools[0].Name != "Solo" || tools[0].Description != "does one thing" {
		t.Fatalf("a single tagged version must not change: %+v", tools)
	}
}

func twoSteps(firstSpaced bool) []agentRow {
	spaced := []agentRow{
		{applicationID: objectids.ApplicationIDFromTestNumber(1), versionID: objectids.ApplicationVersionIDFromTestNumber(10), name: "Two Step", versionName: "new", newest: true, tagged: 2},
		{applicationID: objectids.ApplicationIDFromTestNumber(1), versionID: objectids.ApplicationVersionIDFromTestNumber(9), name: "Two Step", versionName: "a b", tagged: 2},
	}
	underscored := []agentRow{
		{applicationID: objectids.ApplicationIDFromTestNumber(2), versionID: objectids.ApplicationVersionIDFromTestNumber(20), name: "Two_Step", versionName: "new2", newest: true, tagged: 2},
		{applicationID: objectids.ApplicationIDFromTestNumber(2), versionID: objectids.ApplicationVersionIDFromTestNumber(19), name: "Two_Step", versionName: "a_b", tagged: 2},
	}
	if firstSpaced {
		return append(spaced, underscored...)
	}
	return append(underscored, spaced...)
}

// Two older versions whose names sanitise to the same string both get a hash,
// whichever the query returned first, and the same names come back each time.
func TestCollidingVersionNamesGetADeterministicHash(t *testing.T) {
	byVersion := func(rows []agentRow) map[objectids.ApplicationVersionID]string {
		out := map[objectids.ApplicationVersionID]string{}
		for _, tool := range buildAgentTools(rows, nil) {
			out[tool.applicationVersionID] = tool.Name
		}
		return out
	}
	one, two := byVersion(twoSteps(true)), byVersion(twoSteps(false))
	if one[objectids.ApplicationVersionIDFromTestNumber(9)] == one[objectids.ApplicationVersionIDFromTestNumber(19)] {
		t.Fatalf("collision not resolved: %v", one)
	}
	for _, id := range []objectids.ApplicationVersionID{objectids.ApplicationVersionIDFromTestNumber(9), objectids.ApplicationVersionIDFromTestNumber(19)} {
		if one[id] != two[id] {
			t.Errorf("version %d: %s depends on the order (%s)", id, one[id], two[id])
		}
		if !strings.HasPrefix(one[id], "Two_Step__a_b_") || len(one[id]) != len("Two_Step__a_b_")+versionHashLength {
			t.Errorf("version %d: name %q is not the name plus a short hash", id, one[id])
		}
	}
	// The two bare names are the same too; as before, the first one is kept.
	if one[objectids.ApplicationVersionIDFromTestNumber(10)] != "Two_Step" {
		t.Errorf("bare name = %q", one[objectids.ApplicationVersionIDFromTestNumber(10)])
	}
	if _, listed := one[objectids.ApplicationVersionIDFromTestNumber(20)]; listed {
		t.Errorf("the second bare name must stay dropped: %v", one)
	}
}

func TestVersionNameAvoidsABareNameAndAToolkitName(t *testing.T) {
	rows := append(rowsOf("Notes", "new", "v1"), agentRow{applicationID: objectids.ApplicationIDFromTestNumber(2), versionID: objectids.ApplicationVersionIDFromTestNumber(50), name: "Notes__v1", versionName: "only", newest: true, tagged: 1})
	tools := buildAgentTools(rows, map[string]struct{}{"Notes__v1_x": {}})
	got := namesOf(tools)
	if got[1] == "Notes__v1" {
		t.Fatalf("a version name took a bare name: %v", got)
	}
	if got[2] != "Notes__v1" {
		t.Fatalf("the bare name moved: %v", got)
	}
	if !strings.HasPrefix(got[1], "Notes__v1_") {
		t.Fatalf("collision suffix missing: %v", got)
	}
}

func TestLongNamesAreShortenedWithTheHashAndStayWithinTheLimit(t *testing.T) {
	long := strings.Repeat("Quarterly Report Generator ", 6)
	rows := rowsOf(long, "new", strings.Repeat("release candidate ", 5))
	tools := buildAgentTools(rows, nil)
	name := tools[1].Name
	if len(name) > maxToolNameLength || invalidToolNameChars.MatchString(name) {
		t.Fatalf("bad name %q (%d)", name, len(name))
	}
	if !strings.Contains(name, "__") {
		t.Fatalf("name lost its separator: %q", name)
	}
	if strings.Count(tools[1].Description, long[:20]) == 0 || !strings.Contains(tools[1].Description, strings.TrimSpace(strings.Repeat("release candidate ", 5))) {
		t.Fatalf("description must carry the full names: %q", tools[1].Description)
	}
	if tools[0].Name != toolIdentifier(long) {
		t.Fatalf("the bare name must not change: %q", tools[0].Name)
	}
	// A short name that fits and has no collision is not hashed.
	if short := buildAgentTools(rowsOf("A", "new", "b"), nil); short[1].Name != "A__b" {
		t.Fatalf("short = %v", namesOf(short))
	}
}

func TestEmptyVersionNameStillGetsAName(t *testing.T) {
	tools := buildAgentTools(rowsOf("A", "new", ""), nil)
	if len(tools) != 2 || tools[1].Name == tools[0].Name || tools[1].Name == "" {
		t.Fatalf("names = %v", namesOf(tools))
	}
}

// The code is part of a name that MCP clients store, so its value is pinned.
func TestVersionHashIsPinnedAndTellsAgentsAndVersionsApart(t *testing.T) {
	if got := versionHash("Release Notes", "v1", 0); got != "9bc254" {
		t.Fatalf("versionHash = %q, want 9bc254: stored tool names would change", got)
	}
	if versionHash("A", "b", 0) == versionHash("A", "c", 0) || versionHash("A", "b", 0) == versionHash("B", "b", 0) {
		t.Fatal("the hash must include the agent name and the version name")
	}
}
