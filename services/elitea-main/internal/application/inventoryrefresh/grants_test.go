package inventoryrefresh

import (
	"context"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

type fakeGrants struct {
	grants map[Key]Grant
	rows   map[objectids.ToolkitID]map[string]any
}

func (f *fakeGrants) Grant(_ context.Context, key Key) (Grant, bool, error) {
	g, ok := f.grants[key]
	return g, ok, nil
}
func (f *fakeGrants) Put(_ context.Context, g Grant) error { f.grants[g.Key] = g; return nil }
func (f *fakeGrants) Keep(_ context.Context, project objectids.ProjectID, toolkit objectids.ToolkitID, keep []objectids.ToolkitID) error {
	for key := range f.grants {
		if key.ProjectID != project || key.ToolkitID != toolkit {
			continue
		}
		kept := false
		for _, id := range keep {
			kept = kept || id == key.SourceID
		}
		if !kept {
			delete(f.grants, key)
		}
	}
	return nil
}
func (f *fakeGrants) SourceRow(_ context.Context, _ objectids.ProjectID, toolkit objectids.ToolkitID) (string, map[string]any, bool, error) {
	row, ok := f.rows[toolkit]
	return "github", row, ok, nil
}

func inventorySettings(entry map[string]any) map[string]any {
	return map[string]any{"sources": []any{tid(41).String()}, "source_configs": map[string]any{tid(41).String(): entry}}
}

func newRecorder() (Recorder, *fakeGrants) {
	store := &fakeGrants{grants: map[Key]Grant{}, rows: map[objectids.ToolkitID]map[string]any{
		tid(41): {"repository": "o/r", "github_configuration": map[string]any{"base_url": "https://api.github.com", "access_token": "ref-1"}},
	}}
	return Recorder{Store: store, Now: func() time.Time { return time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC) }}, store
}

var grantKey = Key{ProjectID: pid(7), ToolkitID: tid(40), SourceID: tid(41)}

// The person who switches it on is the one it runs as, from the server.
func TestTheWriterWhoSwitchesItOnIsTheActor(t *testing.T) {
	recorder, store := newRecorder()
	if err := recorder.Record(context.Background(), pid(7), tid(40), objectids.UserIDFromTestNumber(100), inventorySettings(map[string]any{"auto_refresh": true})); err != nil {
		t.Fatal(err)
	}
	if got := store.grants[grantKey]; got.ActorUserID != objectids.UserIDFromTestNumber(100) || got.Fingerprint == "" || got.ScopeHash == "" {
		t.Fatalf("grant %+v", got)
	}
}

// Another person saving without changing what is read does not take the
// authority over; changing the branch, a pattern or the interval does, and
// the changer is then the one it runs as.
func TestAnotherPersonsChangeOfWhatIsReadMovesTheAuthorityToThem(t *testing.T) {
	cases := map[string]struct {
		entry map[string]any
		want  objectids.UserID
	}{
		"unchanged":              {map[string]any{"auto_refresh": true}, objectids.UserIDFromTestNumber(100)},
		"a note is not a change": {map[string]any{"auto_refresh": true, "auto_refresh_reason": "up_to_date", "auto_refresh_checked_at": "2026-12-23T00:00:00Z"}, objectids.UserIDFromTestNumber(100)},
		"another branch":         {map[string]any{"auto_refresh": true, "branch": "secrets"}, objectids.UserIDFromTestNumber(200)},
		"a file pattern":         {map[string]any{"auto_refresh": true, "file_patterns": "*.env"}, objectids.UserIDFromTestNumber(200)},
		"an exclude":             {map[string]any{"auto_refresh": true, "exclude_patterns": "docs"}, objectids.UserIDFromTestNumber(200)},
		"another interval":       {map[string]any{"auto_refresh": true, "min_interval_minutes": float64(15)}, objectids.UserIDFromTestNumber(200)},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			recorder, store := newRecorder()
			ctx := context.Background()
			if err := recorder.Record(ctx, pid(7), tid(40), objectids.UserIDFromTestNumber(100), inventorySettings(map[string]any{"auto_refresh": true})); err != nil {
				t.Fatal(err)
			}
			if err := recorder.Record(ctx, pid(7), tid(40), objectids.UserIDFromTestNumber(200), inventorySettings(tc.entry)); err != nil {
				t.Fatal(err)
			}
			if got := store.grants[grantKey].ActorUserID; got != tc.want {
				t.Fatalf("runs as %s, want %s", got, tc.want)
			}
		})
	}
}

// Switching it off forgets the confirmation, so switching it on again makes
// the person who does it the actor.
func TestSwitchingOffForgetsTheConfirmation(t *testing.T) {
	recorder, store := newRecorder()
	ctx := context.Background()
	_ = recorder.Record(ctx, pid(7), tid(40), objectids.UserIDFromTestNumber(100), inventorySettings(map[string]any{"auto_refresh": true}))
	_ = recorder.Record(ctx, pid(7), tid(40), objectids.UserIDFromTestNumber(200), inventorySettings(map[string]any{"auto_refresh": false}))
	if _, ok := store.grants[grantKey]; ok {
		t.Fatal("a source switched off kept its confirmation")
	}
	_ = recorder.Record(ctx, pid(7), tid(40), objectids.UserIDFromTestNumber(300), inventorySettings(map[string]any{"auto_refresh": true}))
	if got := store.grants[grantKey].ActorUserID; got != objectids.UserIDFromTestNumber(300) {
		t.Fatalf("runs as %s, want 300", got)
	}
}

// The fingerprint follows where the source toolkit reads from, and nothing
// else of it.
func TestTheFingerprintFollowsWhereTheSourceReadsFrom(t *testing.T) {
	base := map[string]any{"repository": "o/r", "active_branch": "main", "description": "x",
		"github_configuration": map[string]any{"base_url": "https://api.github.com", "access_token": "ref-1"}}
	want := Fingerprint("github", base)
	same := map[string]any{"repository": "o/r", "active_branch": "main", "description": "changed",
		"github_configuration": map[string]any{"base_url": "https://api.github.com", "access_token": "ref-1"}, "tools": []any{"a"}}
	if Fingerprint("github", same) != want {
		t.Fatal("a change that does not decide what is read changed the fingerprint")
	}
	for name, change := range map[string]func(map[string]any){
		"repository": func(m map[string]any) { m["repository"] = "o/other" },
		"branch":     func(m map[string]any) { m["active_branch"] = "dev" },
		"host": func(m map[string]any) {
			m["github_configuration"] = map[string]any{"base_url": "https://ghe.example/api/v3", "access_token": "ref-1"}
		},
		"credential": func(m map[string]any) {
			m["github_configuration"] = map[string]any{"base_url": "https://api.github.com", "access_token": "ref-2"}
		},
	} {
		changed := map[string]any{}
		for k, v := range base {
			changed[k] = v
		}
		change(changed)
		if Fingerprint("github", changed) == want {
			t.Fatalf("a change of the %s did not change the fingerprint", name)
		}
	}
}

// An imported or forked toolkit starts with auto-refresh off and keeps the
// rest of its scope.
func TestWithoutAutoRefreshSwitchesEverySourceOffAndKeepsTheRest(t *testing.T) {
	in := map[string]any{"sources": []any{tid(41).String()}, "source_configs": map[string]any{
		tid(41).String(): map[string]any{"auto_refresh": true, "branch": "dev", "min_interval_minutes": float64(30), "auto_refresh_reason": "up_to_date"}}}
	out := WithoutAutoRefresh(in)
	if len(ParseSettings(out)) != 0 {
		t.Fatal("a source is still switched on")
	}
	entry := objectOf(objectOf(out["source_configs"])[tid(41).String()])
	if entry["branch"] != "dev" || entry["min_interval_minutes"] != float64(30) || entry["auto_refresh_reason"] != nil {
		t.Fatalf("entry %v", entry)
	}
	if len(ParseSettings(in)) != 1 {
		t.Fatal("the input was changed")
	}
}
