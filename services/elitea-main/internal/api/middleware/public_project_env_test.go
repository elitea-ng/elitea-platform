package middleware

// Which environment variable names the shared project.
//
// The two services disagreed: this one read AI_PROJECT_ID (default 1), the LLM
// gateway reads ELITEA_AI_PROJECT_ID (default OFF), and the gateway's config
// comment asserted they were the same variable. A deployment that set only the
// gateway's would publish platform providers into project 1 while the gateway
// resolved them out of another schema — silently, with every other signal on
// the admin screen still correct.

import "testing"

// TestTheGatewaysVariableWins — setting the gateway's variable alone must bring
// this service into line, because the gateway is the one that can be switched
// off and therefore the one an operator sets deliberately.
func TestTheGatewaysVariableWins(t *testing.T) {
	t.Setenv("ELITEA_AI_PROJECT_ID", pid(7).String())
	t.Setenv("AI_PROJECT_ID", pid(3).String())

	if got := PublicProjectID(); got != pid(7) {
		t.Errorf("PublicProjectID() = %s, want the gateway's %s", got, pid(7))
	}
}

// TestTheLegacyVariableStillWorks — no existing deployment changes.
func TestTheLegacyVariableStillWorks(t *testing.T) {
	t.Setenv("ELITEA_AI_PROJECT_ID", "")
	t.Setenv("AI_PROJECT_ID", pid(3).String())

	if got := PublicProjectID(); got != pid(3) {
		t.Errorf("PublicProjectID() = %s, want %s", got, pid(3))
	}
}

// TestAnUnparseableValueFallsThrough — a malformed gateway variable must not
// shadow a usable legacy one, and with nothing usable there is no public
// project (there is no default number).
func TestAnUnparseableValueFallsThrough(t *testing.T) {
	t.Setenv("ELITEA_AI_PROJECT_ID", "not-a-guid")
	t.Setenv("AI_PROJECT_ID", pid(3).String())
	if got := PublicProjectID(); got != pid(3) {
		t.Errorf("PublicProjectID() = %s, want the usable %s", got, pid(3))
	}

	t.Setenv("AI_PROJECT_ID", "")
	if got := PublicProjectID(); got.Valid() {
		t.Errorf("PublicProjectID() = %s, want none", got)
	}
}
