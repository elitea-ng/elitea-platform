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
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// HoldKeys are the queryable hold columns of a ledger row: the person
// surrogates it names and the agents it is about. Empty strings and zero
// ids are NULL.
type HoldKeys struct {
	// ActorSurrogate is actor.id when the actor is a person.
	ActorSurrogate string
	// TargetSurrogate is target.id when the target is a person.
	TargetSurrogate string
	// AuthorSurrogate is signal.provenance.author.
	AuthorSurrogate string
	// AgentID is target.id when the target is an application (agent).
	AgentID objectids.ApplicationID
	// ActorAgentID is actor.id when the actor is an agent.
	ActorAgentID objectids.ApplicationID
}

func holdAgentID(id string) objectids.ApplicationID {
	agent, err := objectids.ParseApplicationID(id)
	if err != nil {
		return objectids.ApplicationID{}
	}
	return agent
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
		k.ActorAgentID = holdAgentID(actor.ID)
	}
	if target != nil {
		if personActor(target.Type) && surrogateForm(target.ID) {
			k.TargetSurrogate = target.ID
		}
		if target.Type == "application" {
			k.AgentID = holdAgentID(target.ID)
		}
	}
	if provenance != nil && surrogateForm(provenance.Author) {
		k.AuthorSurrogate = provenance.Author
	}
	return k
}

// args gives the five columns as SQL parameters, NULL when empty.
func (k HoldKeys) args() []any {
	text := func(s string) *string {
		if s == "" {
			return nil
		}
		return &s
	}
	id := func(a objectids.ApplicationID) *objectids.ApplicationID {
		if !a.Valid() {
			return nil
		}
		return &a
	}
	return []any{text(k.ActorSurrogate), text(k.TargetSurrogate), text(k.AuthorSurrogate), id(k.AgentID), id(k.ActorAgentID)}
}
