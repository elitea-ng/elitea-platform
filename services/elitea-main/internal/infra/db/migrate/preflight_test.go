package migrate

import (
	"reflect"
	"strings"
	"testing"
)

func TestValidateTenantProjectsRejectsFleetBeforePartialMigration(t *testing.T) {
	projects := []TenantProject{
		{Key: "1", SchemaExists: true},
		{Key: "2", SchemaExists: false},
		{Key: "3", SchemaExists: true},
	}
	if _, err := validateTenantProjects(projects); err == nil || !strings.Contains(err.Error(), "[2]") {
		t.Fatalf("preflight error = %v", err)
	}

	want := []string{"1", "3"}
	got, err := validateTenantProjects([]TenantProject{
		{Key: "1", SchemaExists: true},
		{Key: "3", SchemaExists: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("eligible projects = %v, want %v", got, want)
	}
}
