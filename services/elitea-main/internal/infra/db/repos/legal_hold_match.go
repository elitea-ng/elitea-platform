package repos

// How the readers of the retention jobs match a legal hold to evidence
// (ADR-0068, decision 10, story 20).
//
// A hold keeps two names for its project and its agent: the GUID
// (project_guid, agent_guid) and, for a hold that was made before the switch,
// the old number next to it (project_id, agent_id). A reader matches by either.
//
//   - Evidence that is named by a GUID (every row written after the switch, and
//     every table the switch converted) is held by the GUID of the hold.
//   - Evidence that still carries a number (old audit rows, whose hashes cover
//     the number and which are not changed) is held by the number of the hold.
//     This is the one place after the switch that still reads a number: without
//     it a hold would stop protecting the older evidence.
//
// Both sides are compared as text. A number and a GUID never have the same
// text, so a match is never a mistake, and the comparison does not depend on
// the type of the column on the evidence side, which is a number before the
// switch and a GUID after it. The expression that gives the evidence side is the
// caller's: today `$1::bigint::text` or `h.project_id::text`, and in the story
// that types the ids (#4475) `$1::uuid::text`. The call sites are
// run_steps.go (runHeldSQL), conversation_retention.go (conversationHeldSQL),
// agent_memory.go (the purge of restored agents), agent_workforce_policy.go
// (legalHolds) and agent_workforce.go (legalHold).

import "fmt"

// holdOnProject is an SQL condition that is true when the hold row alias names
// the project that the text expression project gives.
func holdOnProject(alias, project string) string {
	return fmt.Sprintf("(%[1]s.project_guid::text = %[2]s OR %[1]s.project_id::text = %[2]s)", alias, project)
}

// holdOnAgent is the same for the agent.
func holdOnAgent(alias, agent string) string {
	return fmt.Sprintf("(%[1]s.agent_guid::text = %[2]s OR %[1]s.agent_id::text = %[2]s)", alias, agent)
}
