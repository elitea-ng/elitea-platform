package userref_test

import (
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth/userref"
)

func TestRoundTrip(t *testing.T) {
	id := objectids.UserIDFromTestNumber(7)
	if got := userref.Ref(id); got != "user:00000000-0000-0000-0000-000000000000-0000-0000-0000-000000000000-0000-0000-0000-000000000007" {
		t.Fatalf("Ref = %q", got)
	}
	if back, ok := userref.ParseRef(userref.Ref(id)); !ok || back != id {
		t.Fatalf("ParseRef = %v %v", back, ok)
	}
	name := userref.PersonalProjectName(id)
	if name != "project_user_00000000-0000-0000-0000-000000000000-0000-0000-0000-000000000000-0000-0000-0000-000000000007" {
		t.Fatalf("PersonalProjectName = %q", name)
	}
	if back, ok := userref.ParsePersonalProjectName(name); !ok || back != id {
		t.Fatalf("ParsePersonalProjectName = %v %v", back, ok)
	}
}

func TestRefusals(t *testing.T) {
	for _, text := range []string{
		"", "7", "user:", "user:00000000-0000-0000-0000-000000000000-0000-0000-0000-000000000007", "user:00000000-0000-0000-0000-000000000000-0000-0000-0000-000000000000-0000-0000-0000-000000000000",
		"user:00000000-0000-0000-0000-000000000000-0000-0000-0000-000000000000-0000-0000-0000-00000000000A", "User:00000000-0000-0000-0000-000000000007",
		" user:00000000-0000-0000-0000-000000000000-0000-0000-0000-000000000000-0000-0000-0000-000000000007",
	} {
		if id, ok := userref.ParseRef(text); ok {
			t.Errorf("ParseRef(%q) = %v, want refusal", text, id)
		}
	}
	for _, text := range []string{
		"", "project_user_", "project_user_00000000-0000-0000-0000-000000000000-0000-0000-0000-000000000007", "project_user_00000000-0000-0000-0000-000000000000-0000-0000-0000-000000000000-0000-0000-0000-000000000000",
		"project_user_00000000-0000-0000-0000-000000000000-0000-0000-0000-000000000000-0000-0000-0000-00000000000A", "Project_user_00000000-0000-0000-0000-000000000007",
		"project_user_00000000-0000-0000-0000-000000000000-0000-0000-0000-000000000000-0000-0000-0000-000000000007x",
	} {
		if id, ok := userref.ParsePersonalProjectName(text); ok {
			t.Errorf("ParsePersonalProjectName(%q) = %v, want refusal", text, id)
		}
	}
}
