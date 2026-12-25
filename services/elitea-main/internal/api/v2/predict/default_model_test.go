package predict

import (
	"context"
	"errors"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"reflect"
	"testing"

	configurationapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/configurations"
)

type defaultCatalogStub struct {
	result configurationapp.CurrentModelCatalogResponse
	err    error
	query  configurationapp.CurrentModelCatalogQuery
	calls  int
}

func (s *defaultCatalogStub) Get(_ context.Context, query configurationapp.CurrentModelCatalogQuery) (configurationapp.CurrentModelCatalogResponse, error) {
	s.calls++
	s.query = query
	return s.result, s.err
}

func TestDefaultModelCompleter(t *testing.T) {
	name := "configured-model"
	local, public := objectids.ProjectIDFromTestNumber(2), objectids.ProjectIDFromTestNumber(1)
	for _, tc := range []struct {
		name      string
		explicit  string
		project   string
		owner     *objectids.ProjectID
		items     []configurationapp.CurrentModelCatalogItem
		lookupErr error
		wantErr   error
	}{
		{name: "project default", project: local.String(), owner: &local, items: []configurationapp.CurrentModelCatalogItem{{Name: name, ProjectID: local}}},
		{name: "shared default retains requester", project: local.String(), owner: &public, items: []configurationapp.CurrentModelCatalogItem{{Name: name, ProjectID: public}}},
		{name: "explicit bypasses catalog", project: local.String(), explicit: "explicit-model"},
		{name: "missing default", project: local.String(), wantErr: ErrDefaultModelUnavailable},
		{name: "unavailable default", project: local.String(), owner: &public, items: []configurationapp.CurrentModelCatalogItem{{Name: name, ProjectID: local}}, wantErr: ErrDefaultModelUnavailable},
		{name: "lookup failure", project: local.String(), lookupErr: context.DeadlineExceeded, wantErr: context.DeadlineExceeded},
		{name: "invalid project", project: "invalid", wantErr: ErrDefaultModelUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			catalog := &defaultCatalogStub{result: configurationapp.CurrentModelCatalogResponse{DefaultModelName: &name, DefaultModelProjectID: tc.owner, Items: tc.items}, err: tc.lookupErr}
			next := &recordingCompleter{content: "draft"}
			completer, err := WithDefaultModel(next, catalog, public)
			if err != nil {
				t.Fatal(err)
			}
			temp := 0.0
			req := CompletionRequest{ProjectID: tc.project, UserID: "00000000-0000-0000-0000-000000000003", Model: tc.explicit, Messages: []Message{{Role: "user", Content: "draft only"}}, Temperature: &temp}
			result, err := completer.Complete(context.Background(), req)
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) || next.calls != 0 {
					t.Fatalf("err=%v calls=%d", err, next.calls)
				}
				return
			}
			if err != nil || result != "draft" || next.calls != 1 {
				t.Fatalf("result=%q err=%v calls=%d", result, err, next.calls)
			}
			want := req
			if tc.explicit == "" {
				want.Model = name
				expectedQuery := configurationapp.CurrentModelCatalogQuery{Section: configurationapp.CurrentModelSectionLLM, ProjectID: local, PublicProjectID: public, IncludeShared: true}
				if catalog.query != expectedQuery {
					t.Fatalf("query=%+v", catalog.query)
				}
			} else if catalog.calls != 0 {
				t.Fatal("explicit model queried catalog")
			}
			if !reflect.DeepEqual(next.got, want) {
				t.Fatalf("completion changed request: %+v", next.got)
			}
		})
	}
}
