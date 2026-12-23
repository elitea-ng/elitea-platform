package api_test

// The read catalogue against the composed router (ADR-0064 decision 3, test
// 1): every view is a GET route that the router mounts, and the permission the
// catalogue names is one the route's own gate accepts. A view that names a
// permission the gate does not take would be admitted by the step runner and
// refused by the route, or the reverse.

import (
	"net/http"
	"slices"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/reads"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/adminsurface"
)

func TestEveryReadViewNamesAPermissionItsRouteGateAccepts(t *testing.T) {
	catalogue, err := reads.Load()
	if err != nil {
		t.Fatal(err)
	}
	driven := drivenComposedSurface(t)
	for _, view := range catalogue.Views() {
		accepted := map[string]bool{}
		found := false
		for _, entry := range driven.result.Surface {
			if entry.Method != http.MethodGet || entry.Pattern != view.Route {
				continue
			}
			found = true
			for _, check := range entry.Checks {
				if !check.Gate || (check.Kind != adminsurface.KindAnyOf && check.Kind != adminsurface.KindAllOf) {
					continue
				}
				for _, permission := range check.Permissions {
					accepted[permission] = true
				}
			}
		}
		if !found {
			t.Errorf("%s: the composed router does not mount GET %s", view.Key(), view.Route)
			continue
		}
		row, _ := adminaccess.Lookup(view.Permission)
		if !accepted[view.Permission] && !slices.ContainsFunc(row.Narrows, func(name string) bool { return accepted[name] }) {
			t.Errorf("%s: the gate of GET %s takes %v, not %s", view.Key(), view.Route, keys(accepted), view.Permission)
		}
	}
}

func keys(set map[string]bool) []string {
	var names []string
	for name := range set {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}
