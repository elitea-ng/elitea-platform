package guidswitch

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestTheKindTableIsConsistent(t *testing.T) {
	seen := map[string]bool{}
	for _, k := range kindTable {
		require.NotEmpty(t, k.Name)
		require.Falsef(t, seen[k.Name], "the kind %s is twice in the table", k.Name)
		seen[k.Name] = true
		require.NotEmptyf(t, k.Table, "the kind %s has no table", k.Name)
		if k.SelfScoped {
			require.Truef(t, k.Global, "%s: only a global kind is its own project", k.Name)
		}
		if k.Global {
			require.Emptyf(t, k.ProjectColumn, "%s: a global kind has no project column", k.Name)
			require.Truef(t, k.Shared, "%s: a global kind lives in a shared table", k.Name)
		}
		if k.ProjectColumn != "" {
			require.Truef(t, k.Shared, "%s: a project column is only for a shared table", k.Name)
		}
		if k.Parent != "" {
			require.Falsef(t, k.InMap, "%s: a payload table is not in the map", k.Name)
			require.Falsef(t, k.KeepSeq, "%s: a payload table has no seq of its own", k.Name)
		}
	}
	for _, k := range kindTable {
		if k.Parent != "" {
			require.Truef(t, seen[k.Parent], "%s: the parent %s is not a kind", k.Name, k.Parent)
		}
	}
}

func TestTheFirstNineKindsAreAsTheyWere(t *testing.T) {
	want := []string{KindProject, KindTeam, KindChat, KindAgent, KindAgentVersion, KindToolkit, KindSkill, KindSkillVersion, KindConfiguration}
	var got []string
	for _, k := range activeKinds() {
		got = append(got, k.Name)
		require.True(t, k.InMap)
	}
	require.Equal(t, want, got)
	require.True(t, isSelfScopedObject(KindProject))
	require.False(t, isSelfScopedObject(KindAgent))
	for _, name := range []string{KindUser, KindRole, KindProjectRole, KindScope, KindGroup, KindToken} {
		k, ok := lookupKind(name)
		require.True(t, ok)
		require.True(t, k.Global)
		require.NotEmpty(t, k.Waiting, "the identity kinds wait for the story of the users")
		_, err := kindNamed(name)
		require.ErrorContains(t, err, "waits for")
	}
	require.Empty(t, otherGlobalKindsSQL(), "no other global kind is active, so the SQL of a column with several kinds is as before")
}

func TestMapProjectOfGlobalKinds(t *testing.T) {
	project, _ := lookupKind(KindProject)
	require.EqualValues(t, 7, mapProjectOf(project, 99, 7), "a project is its own project")
	user, _ := lookupKind(KindUser)
	require.EqualValues(t, 0, mapProjectOf(user, 99, 7), "another global kind has project 0")
	agent, _ := lookupKind(KindAgent)
	require.EqualValues(t, 99, mapProjectOf(agent, 99, 7))
}

func TestAPayloadKindIsFoundInTheMapOfItsParent(t *testing.T) {
	before := kindTable
	t.Cleanup(func() { kindTable = before })
	kindTable = append(append([]KindSpec(nil), kindTable...),
		KindSpec{Name: "item", Table: "items", InMap: true},
		KindSpec{Name: "item_text", Table: "item_texts", Parent: "item"})
	k, err := kindNamed("item_text")
	require.NoError(t, err)
	require.Equal(t, "item", k.Name)
	require.Empty(t, ownKindOf(Entry{Scope: ScopeProject, Table: "item_texts"}), "a payload table is not the own table of a kind")
	require.Equal(t, "item", ownKindOf(Entry{Scope: ScopeProject, Table: "items"}))
}

func TestPrefixedIDRewriter(t *testing.T) {
	before := kindTable
	t.Cleanup(func() { kindTable = before })
	kindTable = append(append([]KindSpec(nil), kindTable...), KindSpec{Name: "person", Global: true, Table: "public.people", Shared: true, InMap: true})
	guid := "11111111-1111-4111-8111-111111111111"
	rewrite := PrefixedIDRewriter("person:", "person")
	resolve := fakeResolver(map[string]string{"person:0:5": guid})

	out, err := rewrite("person:5", resolve)
	require.NoError(t, err)
	require.Equal(t, "person:"+guid, out)

	for _, same := range []string{"system", "agent:7", "person:" + guid, ""} {
		out, err = rewrite(same, resolve)
		require.NoError(t, err)
		require.Equal(t, same, out)
	}
	_, err = rewrite("person:6", resolve)
	require.True(t, errors.Is(err, ErrNoObject), "a number without an object is reported, the list decides")
	_, err = rewrite("person:abc", resolve)
	require.ErrorIs(t, err, ErrShape)

	_, err = PrefixedIDRewriter("agent:", "agent")("agent:5", resolve)
	require.ErrorIs(t, err, ErrShape, "a kind of a project has no project in a text key")
}

func TestKindWhen(t *testing.T) {
	require.Equal(t, `CASE WHEN "entity_name" = 'user' THEN 'user' END`, KindWhen("entity_name", "user", KindUser))
	require.Equal(t, `CASE WHEN "a""b" = 'x''y' THEN 'user' END`, KindWhen(`a"b`, "x'y", KindUser))
}
