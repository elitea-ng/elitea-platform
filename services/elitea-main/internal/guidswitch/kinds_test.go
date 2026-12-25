package guidswitch

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	platformmigrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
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
	first := []string{KindProject, KindTeam, KindChat, KindAgent, KindAgentVersion, KindToolkit, KindSkill, KindSkillVersion, KindConfiguration}
	identity := []string{KindUser, KindRole, KindProjectRole, KindScope, KindGroup, KindToken,
		KindSCIMClient, KindSCIMGroupBinding, KindAttestation, KindIdentityProvider, KindNativeAuthorization, KindLegalHold}
	chat := []string{KindParticipant, KindChatFolder, KindMessageFeedback, KindMessageGroup, KindMessageItem, KindTraceStep,
		KindCanvasVersion, KindContextFrame, KindCanvasItem, KindSharedChatLink, KindChatTemplate}
	big := map[string]bool{KindMessageGroup: true, KindMessageItem: true, KindTraceStep: true, KindCanvasVersion: true, KindContextFrame: true, KindCanvasItem: true}
	settings := []string{KindTag, KindAgentMemoryEntry, KindPersonalMemoryEntry, KindProjectFolder, KindPipelineTrigger, KindPipelineSchedule,
		KindWebhookDelivery, KindConversationSkill, KindSkillTrust, KindSkillVersionFile, KindIndexMeta, KindProjectPin, KindProjectFeedback,
		KindSocialLike, KindSocialPin, KindSocialFeedback, KindHTTPActionRule, KindDBActionRule, KindRunCapOverride}
	evaluation := []string{KindEvalDataset, KindEvalDatasetCase, KindEvalDimension, KindEvalSuite, KindEvalRun, KindEvalCaseRun, KindEvalResult, KindEvalHumanScore, KindMonitoringRun, KindMonitoringTurn}
	var got []string
	for _, k := range activeKinds() {
		got = append(got, k.Name)
		require.Equal(t, !big[k.Name], k.InMap, "%s: only the kinds with very many rows are not in the map", k.Name)
		if !k.InMap && k.Parent == "" {
			require.True(t, k.KeepSeq, "%s is found by seq (lookup.go)", k.Name)
			require.False(t, k.Shared, k.Name)
		}
	}
	require.Equal(t, append(append(append(append([]string(nil), first...), identity...), chat...), append(settings, evaluation...)...), got, "the first nine come first and behave as before; the kinds of the later stories follow")
	require.True(t, isSelfScopedObject(KindProject))
	require.False(t, isSelfScopedObject(KindAgent))
	for _, name := range identity {
		k, ok := lookupKind(name)
		require.True(t, ok)
		require.True(t, k.Global, name)
		require.Empty(t, k.Waiting, name)
		_, err := kindNamed(name)
		require.NoError(t, err, name)
	}
	require.Equal(t, "guid", guidColumnOf(KindToken), "a token keeps the signed form in the text column uuid")
	require.Equal(t, "uuid", guidColumnOf(KindUser))
	require.Equal(t, "uuid", guidColumnOf(KindProject))
	other := otherGlobalKindsSQL()
	for _, name := range identity {
		require.Contains(t, other, "'"+name+"'", "a column that holds several kinds reads %s with the project 0", name)
	}
	require.NotContains(t, other, "'project'")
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

func TestTheListIgnoresTheMarkersOfEpic4672(t *testing.T) {
	raw := `[
 {"scope":"shared","table":"public.t","column":"c","type":"integer","object":"user","decision":"stays","on_deleted":"none","waiting_for":"epic #4672, story #4674"},
 {"scope":"shared","table":"public.t","column":"d","type":"bigint","object":"not an object","decision":"stays","on_deleted":"none","internal":"a journal row"}]`
	entries, err := LoadList([]byte(raw))
	require.NoError(t, err)
	require.Len(t, entries, 2)
	for _, e := range entries {
		require.False(t, e.Moves())
	}
	// The marker is only for people: a line that moves needs no marker, and an unknown key is still refused.
	_, err = LoadList([]byte(`[{"scope":"shared","table":"public.t","column":"c","type":"integer","object":"user","decision":"stays","on_deleted":"none","waiting":"x"}]`))
	require.Error(t, err)
}

func TestTheRealListLoadsAndNoWaitingKindMoves(t *testing.T) {
	entries, err := LoadList(platformmigrations.IDColumns)
	require.NoError(t, err)
	for _, e := range entries {
		if k, ok := lookupKind(e.Object); ok && k.Waiting != "" {
			require.Falsef(t, e.Moves(), "%s moves a kind that waits for %s", e.Key(), k.Waiting)
		}
	}
}
