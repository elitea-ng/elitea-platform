package securitysignal

// Legal hold keys (ADR-0058 decision 7 "Legal hold on a surrogate subject",
// story E0.7c, issue 2333).
//
// A legal hold (elitea_runtime.legal_holds, scope project, agent or user)
// pins every ledger epoch that holds a row it covers; shared migration 0308
// adds the pin test (security_signal_epoch_pinned) to the delete function
// the ledger's DELETE trigger asks. To find the rows of a hold without
// decoding chained forms, each row repeats in five side columns the values
// a hold matches on. They are written once with the row (a trigger of
// shared 0308 refuses any change) and the verifier checks that they agree with the
// chained form, so a row cannot hide from a hold by its columns alone.

import (
	"regexp"
	"strconv"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// HoldKeys are the queryable hold columns of a ledger row: the person
// surrogates it names and the agents it is about. Empty strings and zero
// ids are NULL.
//
// A row after the switch names an agent by its GUID (AgentID, ActorAgentID,
// columns agent_guid and actor_agent_guid of shared 0433); a row before it
// names the agent by its number (LegacyAgentID, LegacyActorAgentID, columns
// agent_id and actor_agent_id of shared 0308). The two forms never overlap: a
// number is never a GUID. Append writes only the GUID keys; the verifier
// compares both, because it reads rows of both generations.
type HoldKeys struct {
	// ActorSurrogate is actor.id when the actor is a person.
	ActorSurrogate string
	// TargetSurrogate is target.id when the target is a person.
	TargetSurrogate string
	// AuthorSurrogate is signal.provenance.author.
	AuthorSurrogate string
	// AgentID is target.id when the target is an application (agent) and the
	// id is a GUID.
	AgentID objectids.ApplicationID
	// ActorAgentID is actor.id when the actor is an agent and the id is a GUID.
	ActorAgentID objectids.ApplicationID
	// LegacyAgentID and LegacyActorAgentID are the same two values when the
	// id is the number of a row chained before the switch.
	LegacyAgentID      int64
	LegacyActorAgentID int64
}

// agentIDPattern is the number form the legacy hold columns accept, the same
// as the backfill of shared 0308: a positive decimal of at most 18 digits, so it
// always fits a bigint. Anything else names no agent for a hold.
var agentIDPattern = regexp.MustCompile(`^[1-9][0-9]{0,17}$`)

func holdLegacyAgentID(id string) int64 {
	if !agentIDPattern.MatchString(id) {
		return 0
	}
	n, _ := strconv.ParseInt(id, 10, 64)
	return n
}

// holdAgentGUID is the agent of a hold key written as a GUID: canonical text
// of a GUID that is not the nil GUID. Anything else names no agent.
func holdAgentGUID(id string) objectids.ApplicationID {
	parsed, err := objectids.ParseApplicationID(id)
	if err != nil || !parsed.Valid() {
		return objectids.ApplicationID{}
	}
	return parsed
}

// holdKeysOf derives the hold columns from the values of the chained form.
// Append (from the entry) and the verifier (from the stored form) both call
// it, so the two always agree.
func holdKeysOf(actor Actor, target *Target, provenance *SignalProvenance) HoldKeys {
	var k HoldKeys
	if personActor(actor.Type) && surrogateForm(actor.ID) {
		k.ActorSurrogate = actor.ID
	}
	if actor.Type == "agent" {
		k.ActorAgentID, k.LegacyActorAgentID = holdAgentGUID(actor.ID), holdLegacyAgentID(actor.ID)
	}
	if target != nil {
		if personActor(target.Type) && surrogateForm(target.ID) {
			k.TargetSurrogate = target.ID
		}
		if target.Type == "application" {
			k.AgentID, k.LegacyAgentID = holdAgentGUID(target.ID), holdLegacyAgentID(target.ID)
		}
	}
	if provenance != nil && surrogateForm(provenance.Author) {
		k.AuthorSurrogate = provenance.Author
	}
	return k
}

// forForm is the keys a row of the given chained form must hold. A row of the
// form before the switch names an agent by its number; a row of the form after
// it never does, so a number in an id of such a row names no agent for a hold
// and its legacy keys are empty (a GUID row never writes the number columns).
func (k HoldKeys) forForm(form string) HoldKeys {
	if form != LegacyCanonicalForm && form != LegacyEpochLinkForm {
		k.LegacyAgentID, k.LegacyActorAgentID = 0, 0
	}
	return k
}

// args gives the five columns of a new row as SQL parameters, NULL when empty:
// three surrogates and the two agent GUIDs. A number is never written: a row
// after the switch names no agent by a number.
func (k HoldKeys) args() []any {
	text := func(s string) *string {
		if s == "" {
			return nil
		}
		return &s
	}
	agent := func(id objectids.ApplicationID) *string {
		if id.IsZero() {
			return nil
		}
		s := id.String()
		return &s
	}
	return []any{text(k.ActorSurrogate), text(k.TargetSurrogate), text(k.AuthorSurrogate), agent(k.AgentID), agent(k.ActorAgentID)}
}
