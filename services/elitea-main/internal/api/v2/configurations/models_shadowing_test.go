package configurations_test

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"

	apimw "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware/authtest"
	handler "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/configurations"
	configurationapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/configurations"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

// fakeModelResolution answers what the gateway would: a losing row and the row
// that wins its name. It records the rows it was asked about.
type fakeModelResolution struct {
	shadowed map[objectids.ConfigurationID]objectids.ConfigurationID
	err      error
	calls    int
	asked    []objectids.ConfigurationID
}

func (fake *fakeModelResolution) ModelRowResolution(_ context.Context, projectID objectids.ProjectID, rows []objectids.ConfigurationID) (map[objectids.ConfigurationID]objectids.ConfigurationID, error) {
	fake.calls++
	fake.asked = append([]objectids.ConfigurationID(nil), rows...)
	if projectID != objectids.ProjectIDFromTestNumber(7) {
		return nil, errors.New("unexpected project")
	}
	return fake.shadowed, fake.err
}

func row(n uint64) objectids.ConfigurationID { return objectids.ConfigurationIDFromTestNumber(n) }

func shadowingRoute(t *testing.T, items []configurationapp.CurrentModelCatalogItem, options ...handler.CurrentModelCatalogOption) *handler.CurrentModelCatalogRoute {
	t.Helper()
	reader := &currentModelCatalogReaderStub{
		get: func(context.Context, configurationapp.CurrentModelCatalogQuery) (configurationapp.CurrentModelCatalogResponse, error) {
			// A fresh slice per call: the handler marks items in place.
			return configurationapp.CurrentModelCatalogResponse{Total: len(items), Items: append([]configurationapp.CurrentModelCatalogItem(nil), items...)}, nil
		},
	}
	permissions := permissionResolverFunc(func(_ context.Context, user auth.User, _, _ string) (auth.PermissionResolution, error) {
		userID, _ := user.OwningUserID()
		return auth.PermissionResolution{UserID: userID, Permissions: []string{handler.CurrentModelCatalogPermission}}, nil
	})
	principal := currentReadPrincipalValidatorFunc(func(_ context.Context, user auth.User) (auth.User, error) { return user, nil })
	route, err := handler.NewCurrentModelCatalogRoute(
		reader,
		objectids.ProjectIDFromTestNumber(1),
		apimw.AuthConfig{PrincipalValidator: principal, FormSessions: authtest.FormSessions{}},
		permissions,
		options...,
	)
	if err != nil {
		t.Fatal(err)
	}
	return route
}

func twoRowsOfOneName() []configurationapp.CurrentModelCatalogItem {
	own := objectids.ProjectIDFromTestNumber(7)
	return []configurationapp.CurrentModelCatalogItem{
		{Name: "gpt-x", RowID: row(1), ProjectID: own},
		{Name: "gpt-x-later", RowID: row(2), ProjectID: own},
		{Name: "other", RowID: row(3), ProjectID: own},
	}
}

// The answer of the gateway becomes shadowed_by on the losing item, naming the
// winner; the winner and the others carry nothing.
func TestCurrentModelCatalogMarksTheItemTheGatewayNeverUses(t *testing.T) {
	resolution := &fakeModelResolution{shadowed: map[objectids.ConfigurationID]objectids.ConfigurationID{row(2): row(1)}}
	route := shadowingRoute(t, twoRowsOfOneName(), handler.WithModelResolution(resolution))

	code, items := getCatalog(t, route, adminCaller, "")
	if code != http.StatusOK || len(items) != 3 {
		t.Fatalf("status=%d items=%v", code, items)
	}
	if _, marked := items[0]["shadowed_by"]; marked {
		t.Fatalf("the winner is marked: %v", items[0])
	}
	if _, marked := items[2]["shadowed_by"]; marked {
		t.Fatalf("an unrelated item is marked: %v", items[2])
	}
	by, ok := items[1]["shadowed_by"].(map[string]any)
	if !ok || by["name"] != "gpt-x" || by["shared"] != false {
		t.Fatalf("shadowed_by = %v, want the winner gpt-x (not shared)", items[1]["shadowed_by"])
	}
	if len(resolution.asked) != 3 {
		t.Fatalf("the gateway was asked about %d rows, want the 3 listed", len(resolution.asked))
	}
}

// Without the option, or when the gateway says nothing or fails, the list is
// served as it always was, without any mark.
func TestCurrentModelCatalogWithoutAnswerCarriesNoMark(t *testing.T) {
	cases := map[string]handler.CurrentModelCatalogOption{
		"no option":                nil,
		"the gateway says nothing": handler.WithModelResolution(&fakeModelResolution{}),
		"the gateway fails":        handler.WithModelResolution(&fakeModelResolution{err: errors.New("gateway down")}),
	}
	for name, option := range cases {
		t.Run(name, func(t *testing.T) {
			var options []handler.CurrentModelCatalogOption
			if option != nil {
				options = append(options, option)
			}
			code, items := getCatalog(t, shadowingRoute(t, twoRowsOfOneName(), options...), adminCaller, "")
			if code != http.StatusOK || len(items) != 3 {
				t.Fatalf("status=%d items=%v", code, items)
			}
			for _, item := range items {
				if _, marked := item["shadowed_by"]; marked {
					t.Fatalf("item %v is marked", item)
				}
			}
		})
	}
}

// Only the catalogue the caller is served is named: a winner that is not one of
// the listed items is never named, and the loser gets no mark.
func TestCurrentModelCatalogNeverNamesARowItDoesNotList(t *testing.T) {
	resolution := &fakeModelResolution{shadowed: map[objectids.ConfigurationID]objectids.ConfigurationID{row(2): row(99)}}
	route := shadowingRoute(t, twoRowsOfOneName(), handler.WithModelResolution(resolution))
	_, items := getCatalog(t, route, adminCaller, "")
	for _, item := range items {
		if _, marked := item["shadowed_by"]; marked {
			t.Fatalf("item %v names a row the catalogue does not list", item)
		}
	}
}

// The mark is not only for the chat models: the embedding list is marked the
// same way, among its own rows.
func TestCurrentModelCatalogMarksAnotherSectionToo(t *testing.T) {
	resolution := &fakeModelResolution{shadowed: map[objectids.ConfigurationID]objectids.ConfigurationID{row(2): row(1)}}
	route := shadowingRoute(t, twoRowsOfOneName(), handler.WithModelResolution(resolution))
	code, items := getCatalog(t, route, adminCaller, "?section=embedding")
	if code != http.StatusOK || len(items) != 3 {
		t.Fatalf("status=%d items=%v", code, items)
	}
	if _, marked := items[1]["shadowed_by"]; !marked {
		t.Fatalf("an embedding item the gateway never uses is not marked: %v", items[1])
	}
}

// hangingResolution is a gateway that never answers: it returns when the
// context it was given ends, as a gRPC call does.
type hangingResolution struct{ sawDeadline bool }

func (h *hangingResolution) ModelRowResolution(ctx context.Context, _ objectids.ProjectID, _ []objectids.ConfigurationID) (map[objectids.ConfigurationID]objectids.ConfigurationID, error) {
	_, h.sawDeadline = ctx.Deadline()
	<-ctx.Done()
	return nil, ctx.Err()
}

// The list is the read of the model picker. A gateway that does not answer
// costs it the deadline and no more, and the items are served unmarked.
func TestCurrentModelCatalogDoesNotWaitLongerThanItsDeadlineForTheGateway(t *testing.T) {
	hanging := &hangingResolution{}
	route := shadowingRoute(t, twoRowsOfOneName(),
		handler.WithModelResolution(hanging), handler.WithModelResolutionDeadline(50*time.Millisecond))
	started := time.Now()
	code, items := getCatalog(t, route, adminCaller, "")
	elapsed := time.Since(started)
	if code != http.StatusOK || len(items) != 3 {
		t.Fatalf("status=%d items=%v", code, items)
	}
	if !hanging.sawDeadline {
		t.Fatal("the question to the gateway carried no deadline")
	}
	if elapsed > 2*time.Second {
		t.Fatalf("the list waited %s for a gateway that does not answer", elapsed)
	}
	for _, item := range items {
		if _, marked := item["shadowed_by"]; marked {
			t.Fatalf("item %v is marked without an answer", item)
		}
	}
}

// With no option of its own the deadline is the stated one: half a second.
func TestCurrentModelCatalogDefaultDeadlineIsHalfASecond(t *testing.T) {
	if handler.ModelResolutionDeadline != 500*time.Millisecond {
		t.Fatalf("ModelResolutionDeadline = %s, want 500ms", handler.ModelResolutionDeadline)
	}
	hanging := &hangingResolution{}
	route := shadowingRoute(t, twoRowsOfOneName(), handler.WithModelResolution(hanging))
	started := time.Now()
	code, _ := getCatalog(t, route, adminCaller, "")
	elapsed := time.Since(started)
	if code != http.StatusOK {
		t.Fatalf("status=%d", code)
	}
	if elapsed < 450*time.Millisecond || elapsed > 3*time.Second {
		t.Fatalf("the list waited %s, want about half a second", elapsed)
	}
}
