package audit

import "testing"

// ADR-0058 E11.1b: v3 hashes actor_label, so only the name of a caller that
// is not a person may go in; an address never does.
func TestNonPersonLabelKeepsOnlyNonPersonalNames(t *testing.T) {
	for in, want := range map[string]string{
		"scim:Entra ID":      "scim:Entra ID",
		"token:900":          "token:900",
		"principal:system":   "principal:system",
		" system:scheduler ": "system:scheduler",
		"admin@corp.example": "",
		"scim:":              "",
		"":                   "",
		"user:42":            "",
	} {
		if got := NonPersonLabel(in); got != want {
			t.Errorf("NonPersonLabel(%q) = %q, want %q", in, got, want)
		}
	}
}
