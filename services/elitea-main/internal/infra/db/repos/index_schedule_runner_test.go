package repos

import (
	"context"
	"encoding/json"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"reflect"
	"testing"
	"time"

	indexscheduleapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/indexschedule"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/db/sqlcgen"
)

func TestCurrentIndexScheduleCatalogUsesGeneratedQueryInterfaces(t *testing.T) {
	t.Parallel()

	shared := &scriptedCurrentIndexScheduleSharedQueries{
		projectIDs: []objectids.ProjectID{pn(2), pn(7)},
	}
	projectQueries := &scriptedCurrentIndexScheduleProjectQueries{
		toolkits: []sqlcgen.ListCurrentIndexScheduleToolkitsRow{{
			ID:   objectids.ToolkitIDFromTestNumber(19),
			Type: "github",
			IndexesMeta: []byte(`{"docs":{"schedules":{"00000000-0000-0000-0000-000000000011":{
				"cron":"0 3 * * *","enabled":true,"created_by":"00000000-0000-0000-0000-000000000011",
				"timezone":"UTC","last_run":"2026-07-27T03:00:00+00:00"
			}}}}`),
		}},
	}
	projectStore := &currentScheduleProjectStore{
		scriptedExecutor: &scriptedExecutor{},
	}
	catalog, err := newCurrentIndexScheduleCatalog(
		shared,
		projectStore,
		func(sqlExecutor) (currentIndexScheduleProjectQueries, error) {
			return projectQueries, nil
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	projectIDs, err := catalog.ListProjectPage(context.Background(), objectids.ProjectIDFromTestNumber(1), 8)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(projectIDs, []objectids.ProjectID{objectids.ProjectIDFromTestNumber(2), objectids.ProjectIDFromTestNumber(7)}) {
		t.Fatalf("project IDs=%v", projectIDs)
	}
	if !reflect.DeepEqual(
		shared.params,
		[]sqlcgen.ListCurrentIndexScheduleProjectsParams{{
			AfterProjectID: objectids.ProjectIDFromTestNumber(1),
			PageLimit:      8,
		}},
	) {
		t.Fatalf("project query params=%+v", shared.params)
	}

	toolkits, err := catalog.ListToolkitSchedulePage(
		context.Background(),
		objectids.ProjectIDFromTestNumber(7),
		objectids.ToolkitIDFromTestNumber(0),
		8,
	)
	if err != nil {
		t.Fatal(err)
	}
	if projectStore.projectID != objectids.ProjectIDFromTestNumber(7) ||
		len(toolkits) != 1 ||
		toolkits[0].ToolkitID != objectids.ToolkitIDFromTestNumber(19) ||
		len(toolkits[0].Candidates) != 1 ||
		toolkits[0].Candidates[0].ScheduleUserID != objectids.UserIDFromTestNumber(11) {
		t.Fatalf("toolkits=%+v project=%s", toolkits, projectStore.projectID)
	}
	if !reflect.DeepEqual(
		projectQueries.listParams,
		[]sqlcgen.ListCurrentIndexScheduleToolkitsParams{{
			AfterToolkitID: objectids.ToolkitIDFromTestNumber(0),
			PageLimit:      8,
		}},
	) {
		t.Fatalf("toolkit query params=%+v", projectQueries.listParams)
	}
}

func TestCurrentToolkitScheduleCandidatesAreDeterministicAndPreserveInvalidRows(t *testing.T) {
	indexesMeta := []byte(`{
	    "wiki": {
	      "schedules": {
	        "00000000-0000-0000-0000-000000000012": {
	          "cron": "0 4 * * *",
	          "enabled": true,
	          "credentials": {"private": true, "elitea_title": "personal"},
	          "created_by": "00000000-0000-0000-0000-000000000012",
	          "timezone": "Europe/Kyiv",
	          "last_run": "2026-07-27T01:00:00+00:00"
	        }
	      }
	    },
	    "docs": {
	      "schedules": {
	        "invalid": {"enabled": true},
	        "-1": {
	          "cron": "0 3 * * *",
	          "enabled": true,
	          "credentials": null,
	          "created_by": "00000000-0000-0000-0000-000000000011",
	          "timezone": "UTC",
	          "last_run": "2026-07-27T03:00:00+00:00"
	        }
	      }
	    }
	}`)
	first, err := currentToolkitScheduleCandidates(objectids.ProjectIDFromTestNumber(7), objectids.ToolkitIDFromTestNumber(9), "github", indexesMeta)
	if err != nil {
		t.Fatal(err)
	}
	second, err := currentToolkitScheduleCandidates(objectids.ProjectIDFromTestNumber(7), objectids.ToolkitIDFromTestNumber(9), "github", indexesMeta)
	if err != nil {
		t.Fatal(err)
	}
	firstJSON, _ := json.Marshal(first)
	secondJSON, _ := json.Marshal(second)
	if string(firstJSON) != string(secondJSON) {
		t.Fatalf("candidate order drifted:\n%s\n%s", firstJSON, secondJSON)
	}
	if len(first) != 3 ||
		first[0].IndexMetaID != "docs" || !first[0].ScheduleUserID.IsZero() ||
		first[1].IndexMetaID != "docs" || !first[1].ScheduleUserID.IsZero() ||
		first[2].IndexMetaID != "wiki" || first[2].ScheduleUserID != objectids.UserIDFromTestNumber(12) {
		t.Fatalf("unexpected candidates: %+v", first)
	}
	if first[2].Schedule.Credentials == nil ||
		first[2].Schedule.Credentials.Private == nil ||
		!*first[2].Schedule.Credentials.Private {
		t.Fatalf("nested private schedule credentials were not preserved: %+v", first[2])
	}
}

type scriptedCurrentIndexScheduleSharedQueries struct {
	projectIDs []objectids.ProjectID
	err        error
	params     []sqlcgen.ListCurrentIndexScheduleProjectsParams
}

func (queries *scriptedCurrentIndexScheduleSharedQueries) ListCurrentIndexScheduleProjects(
	_ context.Context,
	params sqlcgen.ListCurrentIndexScheduleProjectsParams,
) ([]objectids.ProjectID, error) {
	queries.params = append(queries.params, params)
	return queries.projectIDs, queries.err
}

type scriptedCurrentIndexScheduleProjectQueries struct {
	toolkits   []sqlcgen.ListCurrentIndexScheduleToolkitsRow
	listErr    error
	listParams []sqlcgen.ListCurrentIndexScheduleToolkitsParams
}

func (queries *scriptedCurrentIndexScheduleProjectQueries) ListCurrentIndexScheduleToolkits(
	_ context.Context,
	params sqlcgen.ListCurrentIndexScheduleToolkitsParams,
) ([]sqlcgen.ListCurrentIndexScheduleToolkitsRow, error) {
	queries.listParams = append(queries.listParams, params)
	return queries.toolkits, queries.listErr
}

func (*scriptedCurrentIndexScheduleProjectQueries) LockCurrentIndexScheduleToolkitMeta(
	context.Context,
	objectids.ToolkitID,
) ([]byte, error) {
	return nil, nil
}

func (*scriptedCurrentIndexScheduleProjectQueries) UpdateCurrentIndexScheduleToolkitMeta(
	context.Context,
	sqlcgen.UpdateCurrentIndexScheduleToolkitMetaParams,
) (int64, error) {
	return 0, nil
}

func TestSameCurrentScheduleComparesNullableCredentialsByValue(t *testing.T) {
	private := true
	left := indexscheduleapp.Schedule{
		Cron: "0 3 * * *", Enabled: true, CreatedBy: objectids.UserIDFromTestNumber(11), Timezone: "UTC",
		LastRun: "2026-07-27T03:00:00+00:00",
		Credentials: &indexscheduleapp.Credentials{
			Private: &private, EliteaTitle: "github",
		},
	}
	otherPrivate := true
	right := left
	right.Credentials = &indexscheduleapp.Credentials{
		Private: &otherPrivate, EliteaTitle: "github",
	}
	if !sameCurrentSchedule(left, right) {
		t.Fatal("equal credential values were treated as different pointers")
	}
	otherPrivate = false
	if sameCurrentSchedule(left, right) {
		t.Fatal("different private values were treated as equal")
	}
	right.Credentials.Private = nil
	if sameCurrentSchedule(left, right) {
		t.Fatal("null and concrete private values were treated as equal")
	}
}

// #3940: a schedule that the fallback PATCH route stored carries its creator as
// a string. It must be a valid candidate, or it is on and never runs.
func TestStoredScheduleWithATextCreatorIsRunnable(t *testing.T) {
	t.Parallel()
	candidates, err := currentToolkitScheduleCandidates(objectids.ProjectIDFromTestNumber(17), objectids.ToolkitIDFromTestNumber(9), "artifact", []byte(`{"docs":{"schedules":{"-1":{
		"cron":"32 13 * * *","enabled":true,"created_by":"00000000-0000-0000-0000-000000000035","credentials":null,
		"timezone":"Europe/Kiev","last_run":"2026-12-16T11:29:00Z"
	}}}}`))
	if err != nil || len(candidates) != 1 {
		t.Fatalf("candidates=%+v err=%v", candidates, err)
	}
	if candidates[0].Schedule.CreatedBy != objectids.UserIDFromTestNumber(35) || !candidates[0].ScheduleUserID.IsZero() {
		t.Fatalf("candidate=%+v", candidates[0])
	}
	// 13:32 in Kyiv is 11:32 UTC in winter.
	due, ok, err := indexscheduleapp.DueOccurrence(
		candidates[0].Schedule, time.Date(2026, 12, 16, 11, 32, 0, 0, time.UTC))
	if err != nil || !ok || !due.Equal(time.Date(2026, 12, 16, 11, 32, 0, 0, time.UTC)) {
		t.Fatalf("due=%v ok=%t err=%v", due, ok, err)
	}
}
