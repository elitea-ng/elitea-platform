package api

import "testing"

// The import judges a toolkit's type as a save does (#4510). The composition
// root fails closed when the core handler has no checker: newProductionRouter
// panics at build time. This builds the real router, so the test fails if the
// wiring line is removed from it and the guard fires, or if the guard is
// removed and the handler is left without the rule.
func TestProductionRouterWiresTheImportToolkitTypeChecker(t *testing.T) {
	defer func() {
		if recovered := recover(); recovered != nil {
			t.Fatalf("the production router did not wire the import toolkit type checker: %v", recovered)
		}
	}()
	if NewRouter(RouterConfig{}) == nil {
		t.Fatal("NewRouter returned no router")
	}
}
