// Package discoveryclearance holds the rules for a call of a tool that the model
// found itself (ADR-0080): when it runs, when it asks the person, and when it
// does not run at all.
//
// The package reads nothing. The caller collects the Facts from Main's own
// records at the moment of the call, and Judge answers from them.
package discoveryclearance

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"slices"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/toolcategory"
)

// UsePermission is the permission that every call needs that is not a read of a
// toolkit. It is checked at each call.
const UsePermission = "models.applications.tool.execute"

// LedgerReason is the reason of the approval-ledger row of a call that ran on a
// clearance.
const LedgerReason = "discovery_clearance"

// StopOfferedFrom is the number of the question of a turn from which the person
// is also offered to stop the turn.
const StopOfferedFrom = 3

// Decision is what a person answered for one chat.
type Decision string

// The decisions that are kept.
const (
	// AllowTool lets one declared write tool of a toolkit run.
	AllowTool Decision = "allow_tool"
	// AllowAgent lets the declared write tools of one agent or pipeline run.
	AllowAgent Decision = "allow_agent"
	// Consent lets the person's own sign-in be used for one toolkit.
	Consent Decision = "consent"
	// Deny stops one tool, or one agent or pipeline.
	Deny Decision = "deny"
)

// Kind is what a decision is about.
type Kind string

// The kinds of an item.
const (
	KindToolkit Kind = "toolkit"
	// KindAgent is an agent or a pipeline, by its version.
	KindAgent Kind = "agent"
	// KindPlatform is a tool of the platform itself. Nothing is kept for it.
	KindPlatform Kind = "platform"
)

// Verdict is the answer for one call.
type Verdict string

// The verdicts.
const (
	// Run: the call needs no question.
	Run Verdict = "run"
	// Ask: the person decides on this call.
	Ask Verdict = "ask"
	// Refuse: the call does not run, and nobody is asked.
	Refuse Verdict = "refuse"
)

// Refusal says why a call does not run.
type Refusal string

// The refusals.
const (
	RefusedPermission  Refusal = "permission"
	RefusedSuspended   Refusal = "suspended"
	RefusedBlocked     Refusal = "blocked"
	RefusedNotOffered  Refusal = "not_offered"
	RefusedByThePerson Refusal = "denied_in_chat"
)

// Message is the text that the model reads for a call that does not run.
func (r Refusal) Message() string {
	switch r {
	case RefusedPermission:
		return "The person does not have the permission to use this tool in this project. Do not call it again."
	case RefusedSuspended:
		return "An administrator has paused this tool. Do not call it again in this turn."
	case RefusedBlocked:
		return "An administrator has blocked this tool. Do not call it again."
	case RefusedNotOffered:
		return "The settings of the toolkit do not offer this tool. Do not call it again."
	case RefusedByThePerson:
		return "The person does not allow this tool in this chat. Do not call it again."
	default:
		return "This tool cannot be used now."
	}
}

// Facts is what is true about one call at the moment it is made.
type Facts struct {
	Kind Kind
	// Category is the declared category. Declared is false for a tool that
	// declares none.
	Category toolcategory.Category
	Declared bool
	// MayUse: the person holds UsePermission now.
	MayUse bool
	// Suspended, Blocked and Offered are the state of the toolkit and its tool.
	Suspended, Blocked, Offered bool
	// AlwaysAsk: another rule of the platform asks for this tool on every call (a
	// mark of an administrator, the approval policy). An answer for the chat
	// does not change that.
	AlwaysAsk bool
	// Unresolved: Main does not find the toolkit among its own records. Such a
	// call is always asked, and no answer is kept for it.
	Unresolved bool
	// PersonalSignIn: the toolkit uses the person's own sign-in. Consented: the
	// person agreed to that in this chat.
	PersonalSignIn, Consented bool
	// Allowed and Denied are the answers of this person in this chat.
	Allowed, Denied bool
	// Answered: the person has already answered the question for this call.
	Answered bool
}

// Answer is the verdict with what the question may offer.
type Answer struct {
	Verdict Verdict
	Refusal Refusal
	// MayAllow: the question offers "Allow in this chat".
	MayAllow bool
	// NeedsConsent: the question also asks for the use of the person's own sign-in.
	NeedsConsent bool
	// Cleared: the call runs on an answer that the person gave before.
	Cleared bool
}

func (f Facts) read() bool { return f.Declared && f.Category == toolcategory.Read }

// MayAllow reports whether an answer for the whole chat is possible: only for a
// declared write tool that no other rule asks for.
func (f Facts) MayAllow() bool {
	return f.Kind != KindPlatform && !f.Unresolved && !f.AlwaysAsk && f.Declared && f.Category == toolcategory.Write
}

// Refused answers the rules that no answer of a person can change. It is also
// the check of a call that a person just approved.
func (f Facts) Refused() (Refusal, bool) {
	switch {
	case !f.MayUse && (!f.read() || f.Kind == KindAgent):
		return RefusedPermission, true
	case f.Suspended:
		return RefusedSuspended, true
	case f.Blocked:
		return RefusedBlocked, true
	case !f.Offered:
		return RefusedNotOffered, true
	case f.Denied:
		return RefusedByThePerson, true
	}
	return "", false
}

// Judge answers one call.
//
// A call whose question the person has already answered stays a question: the
// recorded answer decides then, also when it was a no, and an answer for the
// chat that came in the meantime cannot run a call that was rejected.
func Judge(f Facts) Answer {
	question := Answer{Verdict: Ask, MayAllow: f.MayAllow(), NeedsConsent: f.PersonalSignIn && !f.Consented}
	if f.Answered {
		return question
	}
	if refusal, refused := f.Refused(); refused {
		return Answer{Verdict: Refuse, Refusal: refusal}
	}
	switch {
	case question.NeedsConsent, f.AlwaysAsk, f.Unresolved:
		return question
	case f.read():
		return Answer{Verdict: Run}
	case f.Allowed && question.MayAllow:
		return Answer{Verdict: Run, Cleared: true}
	}
	return question
}

// Fingerprint is the SHA-256 of a state, as `sha256:<hex>`. encoding/json writes
// the keys of a map in order, so the same state has the same fingerprint.
func Fingerprint(state any) (string, error) {
	encoded, err := json.Marshal(state)
	if err != nil {
		return "", fmt.Errorf("fingerprint of an item: %w", err)
	}
	return digest(encoded), nil
}

// CallKey names one call of a turn: the id that the model gave it, the toolkit,
// the name of the tool in the call and the digest of the arguments. The question and the card of the
// same call have the same key.
func CallKey(callID, toolkitName, toolName, argumentDigest string) string {
	// An array of texts has one encoding, so two calls never share a key.
	encoded, err := json.Marshal([]string{callID, toolkitName, toolName, argumentDigest})
	if err != nil { // a []string always encodes
		encoded = nil
	}
	return digest(encoded)
}

func digest(data []byte) string {
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// Credential is one saved credential that the settings of a toolkit name.
type Credential struct {
	// Title is the name in the settings. Own: it is the person's own sign-in.
	Title string `json:"title"`
	Own   bool   `json:"own"`
	// ID and UpdatedAt are the row it is now. Both are empty when there is none.
	ID        string `json:"id"`
	UpdatedAt string `json:"updated_at"`
}

// ToolkitState is everything that a yes for a toolkit is given for. Any change
// makes another fingerprint.
type ToolkitState struct {
	ToolkitID string `json:"toolkit_id"`
	Type      string `json:"type"`
	// Settings is the whole document: the selected tools, the access and the
	// names of the credentials are in it.
	Settings map[string]any `json:"settings"`
	// BlockedTools are the tools of this type that an administrator blocked.
	BlockedTools []string     `json:"blocked_tools"`
	Credentials  []Credential `json:"credentials"`
}

// AgentState is everything that a yes for an agent or a pipeline is given for.
type AgentState struct {
	VersionID string `json:"version_id"`
	// Content is the digest of the stored version, its variables and its links to
	// toolkits. A version can be edited in place, so its id is not enough.
	Content string `json:"content"`
	// Toolkits are the fingerprints of its toolkits, in the order of their ids.
	Toolkits []string `json:"toolkits"`
}

// maxSettingsDepth bounds the walk of a settings document.
const maxSettingsDepth = 16

// Reference is a credential that the settings name.
type Reference struct {
	Title string
	Own   bool
}

// References finds the credentials in a settings document, in the order of the
// keys: an object that holds a title, and `private` when it is the person's own.
func References(settings map[string]any) []Reference {
	var found []Reference
	seen := map[Reference]bool{}
	var walk func(value any, depth int)
	walk = func(value any, depth int) {
		if depth > maxSettingsDepth {
			return
		}
		switch typed := value.(type) {
		case []any:
			for _, entry := range typed {
				walk(entry, depth+1)
			}
		case map[string]any:
			title, _ := typed["elitea_title"].(string)
			if title == "" {
				title, _ = typed["alita_title"].(string)
			}
			if title != "" {
				private, _ := typed["private"].(bool)
				if reference := (Reference{Title: title, Own: private}); !seen[reference] {
					seen[reference] = true
					found = append(found, reference)
				}
			}
			for _, key := range sortedKeys(typed) {
				walk(typed[key], depth+1)
			}
		}
	}
	walk(settings, 0)
	return found
}

func sortedKeys(values map[string]any) []string {
	return slices.Sorted(maps.Keys(values))
}
